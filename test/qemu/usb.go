package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// USBRun is a server that runs from a USB stick, on a machine whose stick
// and disks the harness plugs in and out.
type USBRun struct {
	c     Config
	m     Machine
	stick string
	// pub is the SSH key the harness signs in with.
	pub string
	// control is where QEMU takes commands, in a folder of its own since
	// the paths of sockets have to be short.
	control string
	logs    string
	ssh     SSH
	panel   string
	// admin is signed in to the panel from its first start on.
	admin *session

	vm     *vm
	qmp    *QMP
	starts int
	// pool is the one with the server's data.
	pool string
	// hostname is the server's last name. It is empty while a start may
	// find another one.
	hostname string
	// first is the image the server starts with, and next the one it is
	// updated to. before is its name when it was, which an older Racksail
	// has again once the server goes back.
	first  string
	next   usb.Image
	before string
	// image is what new sticks are written with.
	image string
	// theirs is what an older run's disks held before the server got them,
	// and media the folder on them that it shares.
	theirs string
	media  share
	// release is what the server of an older run finds on the mirror, in
	// place of next, and older the release it had.
	release release
	mirror  *mirror
	older   string
}

// USBArgs is the command line for a machine that starts from a USB stick,
// with the disks whose numbers are plugged in. The others can be plugged in
// while it runs, and the stick pulled out.
func (m Machine) USBArgs(stick, control string, plugged []int) []string {
	args := m.base()
	args = append(args, "-qmp", "unix:"+control+",server=on,wait=off",
		"-device", "qemu-xhci,id=xhci",
		"-blockdev", "driver=raw,node-name=stick,file.driver=file,file.filename="+stick,
		"-device", deviceArg(stickDevice()))
	for i, disk := range m.Disks {
		id := "disk" + strconv.Itoa(i)
		args = append(args,
			"-blockdev", "driver=qcow2,node-name="+id+",discard=unmap,file.driver=file,file.filename="+disk,
			"-device", fmt.Sprintf("pcie-root-port,id=slot%d,chassis=%d,slot=%d", i, i+1, i+1))
		if slices.Contains(plugged, i) {
			args = append(args, "-device", deviceArg(diskDevice(i)))
		}
	}
	return args
}

// property is one of a device's, in the order the command line has them.
type property struct{ name, value string }

func stickDevice() []property {
	return []property{{"driver", "usb-storage"}, {"id", "stick"}, {"bus", "xhci.0"}, {"drive", "stick"}, {"removable", "on"}, {"bootindex", "0"}}
}

func diskDevice(i int) []property {
	n := strconv.Itoa(i)
	return []property{{"driver", "virtio-blk-pci"}, {"id", "disk" + n}, {"bus", "slot" + n}, {"drive", "disk" + n}, {"serial", DiskSerial(i)}}
}

// deviceArg is the device for the command line.
func deviceArg(device []property) string {
	parts := []string{device[0].value}
	for _, p := range device[1:] {
		parts = append(parts, p.name+"="+p.value)
	}
	return strings.Join(parts, ",")
}

// plugIn and pullOut are what a person does to a running machine.
func (u *USBRun) plugIn(ctx context.Context, device []property) error {
	args := map[string]any{}
	for _, p := range device {
		switch p.name {
		case "removable":
			args[p.name] = p.value == "on"
		case "bootindex":
			args[p.name], _ = strconv.Atoi(p.value)
		default:
			args[p.name] = p.value
		}
	}
	return u.qmp.Do(ctx, "device_add", args)
}

func (u *USBRun) pullOut(ctx context.Context, id string) error {
	return u.qmp.Do(ctx, "device_del", map[string]any{"id": id})
}

// runUSB starts a server from the image for USB sticks and takes it through
// what happens to one: its data moves to a pool, it restarts, its stick is
// pulled out or breaks, and its pool is missing or lost.
func runUSB(ctx context.Context, c Config, m Machine, key, pub string) error {
	if c.USBMedia {
		m.Forwards = map[int]int{portSMB: 0}
	}
	if err := m.findPorts(); err != nil {
		return err
	}
	control, err := os.MkdirTemp("", "racksail-e2e-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(control)
	u := &USBRun{
		c: c, m: m, stick: filepath.Join(c.Work, "stick.img"), pub: pub, control: filepath.Join(control, "qmp"), logs: filepath.Join(c.Work, "logs"),
		ssh: SSH{Key: key, Port: m.SSHPort, User: stickUser}, panel: fmt.Sprintf("https://127.0.0.1:%d", m.PanelPort), hostname: "racksail-usb",
		image: c.USBImage,
	}
	if c.USBRelease != "" {
		if u.release, err = readRelease(c.USBRelease, m.Arch); err != nil {
			return err
		}
		if u.mirror, err = startMirror(c.USBRelease, u.release); err != nil {
			return err
		}
		defer u.mirror.stop()
	}
	steps, err := u.steps()
	if err != nil {
		return err
	}
	log.Printf("writing %s to a stick of %d GB", filepath.Base(u.image), c.StickSizeGB)
	if err := WriteStick(ctx, u.image, u.stick, c.StickSizeGB, pub); err != nil {
		return err
	}
	for _, d := range m.Disks {
		if err := Disk(ctx, d, "", c.DiskSizeGB); err != nil {
			return err
		}
	}
	defer u.off()
	for _, step := range steps {
		started := time.Now()
		log.Print(step.what)
		within, cancel := context.WithTimeout(ctx, c.BootTimeout)
		err := step.do(within)
		cancel()
		if err != nil {
			u.collect(ctx)
			err = fmt.Errorf("%s: %w\nlast console lines:\n%s", step.what, err, tail(u.m.SerialLog, 30))
			if c.Keep {
				log.Print(err)
				u.keep(ctx)
			}
			return err
		}
		log.Printf("  done in %s", time.Since(started).Round(time.Second))
	}
	u.collect(ctx)
	if c.Keep {
		u.keep(ctx)
	}
	return nil
}

// step is one of the things that happen to a server on a stick.
type step struct {
	what string
	do   func(context.Context) error
}

// steps are what the run takes the server through.
func (u *USBRun) steps() ([]step, error) {
	if u.c.USBUpdate != "" {
		manifest, err := os.ReadFile(filepath.Join(u.c.USBUpdate, usb.ManifestFile))
		if err != nil {
			return nil, err
		}
		if u.next, err = usb.ParseImage(manifest); err != nil {
			return nil, err
		}
	}
	if u.c.USBOlder {
		return u.olderSteps(), nil
	}
	var steps []step
	if u.m.Firmware != "secureboot" {
		// Secure Boot refuses the memory test, so the menu leaves it out.
		steps = append(steps, step{"the stick starts its memory test", u.memoryTest})
	}
	steps = append(steps,
		step{"a new server starts from the stick", u.newServer},
		step{"its data moves to a pool", u.moveData},
		step{"it keeps its settings across a restart", u.restart},
		step{"its stick is pulled out and comes back", u.pullStick})
	if u.c.USBUpdate != "" {
		steps = append(steps,
			step{"it is updated to the image " + u.next.Version, u.update},
			step{"it gets an image that doesn't work", u.brokenUpdate},
			step{"it goes back to its first image", u.goBack})
	}
	steps = append(steps, step{"it starts from a spare stick", u.spareStick})
	if u.c.USBPool != "zfs" || u.c.compilesInMemory() {
		// A new stick has no ZFS yet.
		steps = append(steps, step{"it comes back on a new stick", u.newStick})
	}
	return append(steps,
		step{"its pool is missing and comes back", u.missingPool},
		step{"its pool lacks a disk", u.missingDisk},
		step{"its settings come back from a copy, onto new disks", u.fromCopy}), nil
}

// keep leaves the machine running for someone to look at.
func (u *USBRun) keep(ctx context.Context) {
	log.Printf("the machine keeps running: ssh -i %s -p %d %s@127.0.0.1, panel at %s; interrupt to stop it", u.ssh.Key, u.ssh.Port, stickUser, u.panel)
	<-ctx.Done()
}

// on starts the machine with some of its disks plugged in.
func (u *USBRun) on(ctx context.Context, disks ...int) error {
	u.starts++
	name := "usb-" + strconv.Itoa(u.starts)
	u.m.SerialLog = filepath.Join(u.logs, name+"-serial.log")
	// The machine outlives the step that starts it.
	vm, err := startArgs(context.WithoutCancel(ctx), u.m.Binary(), u.m.USBArgs(u.stick, u.control, disks), filepath.Join(u.logs, name+"-qemu.txt"))
	if err != nil {
		return err
	}
	u.vm = vm
	ctx, over := vm.while(ctx)
	defer over()
	u.qmp, err = DialQMP(ctx, u.control)
	return err
}

func (u *USBRun) off() {
	if u.qmp != nil {
		u.qmp.Close()
		u.qmp = nil
	}
	if u.vm != nil {
		u.vm.stop()
		u.vm = nil
	}
}

// soon has the server restart or turn itself off in a moment, so that it
// doesn't cut the connection that asks for it.
func (u *USBRun) soon(ctx context.Context, verb string) error {
	_, err := u.says(ctx, "sudo systemd-run --quiet --on-active=1s --timer-property=AccuracySec=100ms /usr/bin/systemctl "+verb)
	return err
}

// shutDown turns the server off as a person does, and waits until it is.
func (u *USBRun) shutDown(ctx context.Context) error {
	if err := u.soon(ctx, "poweroff"); err != nil {
		return err
	}
	select {
	case <-u.vm.done:
	case <-ctx.Done():
		return fmt.Errorf("the server doesn't turn off: %w", ctx.Err())
	}
	err := u.vm.err
	u.off()
	return err
}

func (u *USBRun) collect(ctx context.Context) {
	if u.vm == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sshGrace)
	defer cancel()
	if err := u.ssh.CollectLogs(ctx, u.logs); err != nil {
		log.Printf("collecting logs: %v", err)
	}
	if out, err := u.ssh.Run(ctx, "cat "+system.StickStateFile+"; findmnt --real; sudo journalctl -b -u 'racksail-usb*' --no-pager"); err == nil {
		_ = os.WriteFile(filepath.Join(u.logs, "usb.txt"), out, 0o644)
	}
}

// says runs a command on the server and returns what it prints.
func (u *USBRun) says(ctx context.Context, command string) (string, error) {
	out, err := u.ssh.Run(ctx, command)
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", command, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// until asks until something is so.
func until(ctx context.Context, what string, so func() (bool, error)) error {
	for {
		ok, err := so()
		if ok && err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", what, errors.Join(err, ctx.Err()))
		case <-time.After(2 * time.Second):
		}
	}
}

// bootID changes with every start of the server.
func (u *USBRun) bootID(ctx context.Context) (string, error) {
	return u.says(ctx, "cat /proc/sys/kernel/random/boot_id")
}

// startsAgain waits until the server has started anew.
func (u *USBRun) startsAgain(ctx context.Context, before string) error {
	return until(ctx, "the server doesn't restart", func() (bool, error) {
		now, err := u.bootID(ctx)
		return err == nil && now != "" && now != before, err
	})
}

// restarts has the panel do something with its stick that restarts the
// server, and waits until that has started anew.
func (u *USBRun) restarts(ctx context.Context, action string, input any) error {
	stick, err := u.panelStick(ctx)
	if err != nil {
		return err
	}
	before, err := u.bootID(ctx)
	if err != nil {
		return err
	}
	if err := u.admin.change(ctx, "/core/usb-stick/"+stick.ID+"/actions/"+action, input, time.Second); err != nil {
		return err
	}
	return u.startsAgain(ctx, before)
}

// ready waits until the server has started, and checks what every start
// must leave.
func (u *USBRun) ready(ctx context.Context, phase string) (usb.State, error) {
	if err := u.ssh.Wait(ctx, 2*time.Second); err != nil {
		return usb.State{}, err
	}
	st, err := u.state(ctx)
	if err != nil {
		return st, err
	}
	if st.Phase != phase {
		return st, fmt.Errorf("the start found %+v", st)
	}
	if err := until(ctx, "the server doesn't finish starting", func() (bool, error) {
		out, _ := u.ssh.Run(ctx, "systemctl is-system-running")
		state := strings.TrimSpace(string(out))
		return state == "running" || state == "degraded", nil
	}); err != nil {
		return st, err
	}
	if failed, err := u.says(ctx, "systemctl --failed --plain --no-legend"); err != nil || failed != "" {
		return st, errors.Join(err, fmt.Errorf("these units failed:\n%s", failed))
	}
	if name, err := u.says(ctx, "hostname"); err != nil || u.hostname != "" && name != u.hostname {
		return st, errors.Join(err, fmt.Errorf("the server is called %q, not %q", name, u.hostname))
	}
	// Nothing may hold the stick for longer than it takes to write to it, so
	// that it can be pulled out.
	within, cancel := context.WithTimeout(ctx, stickKeeps)
	defer cancel()
	if err := until(within, "the stick stays mounted", func() (bool, error) {
		_, err := u.ssh.Run(within, "findmnt --real --source LABEL=RACKSAILUSB")
		return err != nil, nil
	}); err != nil {
		return st, err
	}
	memory, err := u.says(ctx, "free -m | awk 'NR == 2 {print $2 \" MB, \" $3 \" used, \" $5 \" shared, \" $7 \" available\"}'")
	if err != nil {
		return st, err
	}
	seconds, err := u.says(ctx, "systemd-analyze time | head -1")
	if err != nil {
		return st, err
	}
	log.Printf("  memory: %s; %s", memory, seconds)
	return st, nil
}

// answers waits until the panel is healthy with its modules on.
func (u *USBRun) answers(ctx context.Context) error {
	if err := WaitForPanel(ctx, u.panel, 2*time.Second); err != nil {
		return err
	}
	return WaitForSetUp(ctx, u.panel, 2*time.Second)
}

// allDisks are the numbers of the machine's disks.
func (u *USBRun) allDisks() []int {
	var all []int
	for i := range u.m.Disks {
		all = append(all, i)
	}
	return all
}

func (u *USBRun) newServer(ctx context.Context) error {
	if err := u.on(ctx, u.allDisks()...); err != nil {
		return err
	}
	if _, err := u.ready(ctx, usb.PhaseNew); err != nil {
		return err
	}
	if u.c.Firmware == "secureboot" {
		if on, err := u.ssh.SecureBootOn(ctx); err != nil || !on {
			return errors.Join(err, errors.New("the server didn't start with Secure Boot on"))
		}
	}
	if err := u.answers(ctx); err != nil {
		return err
	}
	admin, err := signIn(ctx, u.ssh, u.panel, rand.Text())
	u.admin = admin
	return err
}

// memoryTest picks the memory test in the menu of a stick that has no
// server yet.
func (u *USBRun) memoryTest(ctx context.Context) error {
	menu := func(more string) error {
		return PutOnStick(ctx, u.stick, map[string][]byte{grubLocal: []byte(serialMenu + more)})
	}
	if err := menu("set default=memtest\n"); err != nil {
		return err
	}
	if err := u.on(ctx); err != nil {
		return err
	}
	err := until(ctx, "it doesn't start", func() (bool, error) {
		console, err := os.ReadFile(u.m.SerialLog)
		return bytes.Contains(console, []byte("Memtest86")), err
	})
	u.off()
	return errors.Join(err, menu(""))
}

// panelStick is what the panel knows of the server's stick.
type panelStick struct {
	ID     string
	Status struct {
		Image, Pool, Next, Previous string
		Present, Trial, Restored    bool
		WentBack                    *usb.WentBack
		CopiedAt                    *time.Time
	}
}

func (u *USBRun) panelStick(ctx context.Context) (panelStick, error) { return u.admin.stick(ctx) }

func (p *session) stick(ctx context.Context) (panelStick, error) {
	var sticks struct{ Items []panelStick }
	if err := p.call(ctx, http.MethodGet, "/core/usb-stick", nil, &sticks); err != nil {
		return panelStick{}, err
	}
	if len(sticks.Items) != 1 {
		return panelStick{}, fmt.Errorf("the panel has %d sticks", len(sticks.Items))
	}
	return sticks.Items[0], nil
}

// moveData makes a pool and has the server keep its data there from then
// on, which it restarts for.
func (u *USBRun) moveData(ctx context.Context) error {
	if err := u.admin.change(ctx, "/modules/storage/actions/turn_on", struct{}{}, time.Second); err != nil {
		return err
	}
	var disks []map[string]string
	for i := range u.m.Disks {
		disks = append(disks, map[string]string{"serial": DiskSerial(i)})
	}
	if u.c.USBPool == "zfs" {
		// The data goes to a pool of one disk first, and from there to a
		// mirror. A server with too little memory to compile ZFS in needs
		// that pool to be of another kind.
		last := len(disks) - 1
		first := map[string]any{"type": "btrfs", "layout": "single", "disks": disks[last:]}
		if u.c.compilesInMemory() {
			first["type"] = "zfs"
			if err := u.admin.allowZFS(ctx); err != nil {
				return err
			}
		}
		if err := u.makePool(ctx, "first", first); err != nil {
			return err
		}
		if err := u.usePool(ctx, "first"); err != nil {
			return err
		}
		if !u.c.compilesInMemory() {
			if err := u.admin.allowZFS(ctx); err != nil {
				return err
			}
		}
		disks = disks[:last]
	}
	spec := map[string]any{"type": u.c.USBPool, "layout": "raid1", "disks": disks}
	switch u.c.USBPool {
	case "mdadm":
		spec["fileSystem"] = "xfs"
	case "zfs":
		spec["layout"] = "mirror"
	}
	if err := u.makePool(ctx, "tank", spec); err != nil {
		return err
	}
	return u.usePool(ctx, "tank")
}

// makePool makes a pool with a note on it. The first one on ZFS has the
// server compile ZFS.
func (u *USBRun) makePool(ctx context.Context, name string, spec map[string]any) error {
	spec["name"] = name
	started := time.Now()
	if err := u.admin.change(ctx, "/storage/pools", map[string]any{"confirm": name, "spec": spec}, time.Second); err != nil {
		return err
	}
	log.Printf("  making the pool %s took %s", name, time.Since(started).Round(time.Second))
	_, err := u.says(ctx, "echo kept | sudo tee /mnt/racksail/"+name+"/note")
	return err
}

// usePool has the server keep its data on a pool.
func (u *USBRun) usePool(ctx context.Context, name string) error {
	id, err := u.admin.poolID(ctx, name)
	if err != nil {
		return err
	}
	if err := u.restarts(ctx, "use_pool", map[string]string{"pool": id}); err != nil {
		return err
	}
	u.pool = name
	return u.withData(ctx, false)
}

// compilesInMemory reports whether a new server has the memory to compile
// ZFS in: 1.7 GB have to be free beside what it takes itself.
func (c Config) compilesInMemory() bool { return c.MemoryMB >= 3400 }

// allowZFS lets the panel install ZFS once a pool needs it.
func (p *session) allowZFS(ctx context.Context) error {
	var modules struct {
		Items []struct {
			ID   string
			Spec map[string]any
		}
	}
	if err := p.call(ctx, http.MethodGet, "/core/modules?module=storage", nil, &modules); err != nil {
		return err
	}
	if len(modules.Items) != 1 {
		return fmt.Errorf("the panel has %d storage modules", len(modules.Items))
	}
	mod := modules.Items[0]
	mod.Spec["optIn"] = []string{"zfs"}
	return p.apply(ctx, http.MethodPut, "/core/modules/"+mod.ID, map[string]any{"spec": mod.Spec}, time.Second)
}

// withData checks a server that started with its data.
func (u *USBRun) withData(ctx context.Context, degraded bool) error {
	st, err := u.ready(ctx, usb.PhaseReady)
	if err != nil {
		return err
	}
	if st.Pool == nil || st.Pool.Name != u.pool || st.Degraded != degraded || st.MoveProblem != "" {
		return fmt.Errorf("the start found %+v", st)
	}
	if err := u.answers(ctx); err != nil {
		return err
	}
	// Whoever was signed in still is, so the panel's data came along.
	if err := until(ctx, "the panel doesn't see its stick", func() (bool, error) {
		stick, err := u.panelStick(ctx)
		return stick.Status.Pool == u.pool && stick.Status.Image == st.Image && stick.Status.Present, err
	}); err != nil {
		return err
	}
	if err := until(ctx, "the pool isn't in its place", func() (bool, error) {
		note, err := u.says(ctx, "cat /mnt/racksail/"+u.pool+"/note")
		return note == "kept", err
	}); err != nil {
		return err
	}
	if err := u.keepsApart(ctx); err != nil {
		return err
	}
	if kept, err := u.says(ctx, "sudo ls -A "+usb.DataDir); err != nil || kept == "" {
		return errors.Join(err, errors.New("the server's own data isn't in "+usb.DataDir))
	}
	// Files that are written while a file system goes away are cut short.
	for _, sign := range []string{"corrupted or uncleanly shut down", "recovery required", "Starting recovery", "log replay", "recover(ing|y) journal"} {
		if out, err := u.ssh.Run(ctx, "sudo journalctl -b --no-pager -o cat | grep -E '"+sign+"'"); err == nil {
			return fmt.Errorf("the last shutdown wasn't clean: %s", out)
		}
	}
	return nil
}

// showsData is the last release whose servers had their own data on their
// pool for every app and share of it to read.
const showsData = "0.2.0-beta.2"

// hidesData reports whether a version of Racksail keeps that from them. What
// was built from the source, which has no release's version, does.
func hidesData(version string) (bool, error) {
	if strings.HasSuffix(version, "-dev") {
		return true, nil
	}
	v, err := updates.ParseVersion(version)
	if err != nil {
		return false, err
	}
	last, err := updates.ParseVersion(showsData)
	return v.Compare(last) > 0, err
}

// keepsApart checks that the pool is there for apps and shares without what
// the server keeps on it, also where the disks of a parity pool are by
// themselves.
func (u *USBRun) keepsApart(ctx context.Context) error {
	version, err := PanelVersion(ctx, u.panel)
	if err != nil {
		return err
	}
	if hides, err := hidesData(version); err != nil || !hides {
		return err
	}
	at := "/mnt/racksail/" + u.pool
	return until(ctx, "the server's own data shows on its pool", func() (bool, error) {
		found, err := u.says(ctx, "sudo sh -c 'find "+at+"/"+usb.DataFolder+" "+at+".disk*/"+usb.DataFolder+" -mindepth 1 2>/dev/null | head -n 5'")
		if err == nil && found != "" {
			err = fmt.Errorf("there is %s", strings.Join(strings.Fields(found), " "))
		}
		return err == nil, err
	})
}

type networkSettings struct {
	ID   string
	Spec map[string]any
}

func (u *USBRun) networkSettings(ctx context.Context) (networkSettings, error) {
	var settings struct{ Items []networkSettings }
	if err := u.admin.call(ctx, http.MethodGet, "/network/settings", nil, &settings); err != nil {
		return networkSettings{}, err
	}
	if len(settings.Items) != 1 {
		return networkSettings{}, fmt.Errorf("the panel has %d network settings", len(settings.Items))
	}
	return settings.Items[0], nil
}

// rename gives the server another name in the panel, which the stick keeps.
func (u *USBRun) rename(ctx context.Context, name string) error {
	s, err := u.networkSettings(ctx)
	if err != nil {
		return err
	}
	s.Spec["hostname"] = name
	if err := u.admin.apply(ctx, http.MethodPut, "/network/settings/"+s.ID, map[string]any{"spec": s.Spec}, time.Second); err != nil {
		return err
	}
	if have, err := u.says(ctx, "cat /etc/hostname"); err != nil || have != name {
		return errors.Join(err, fmt.Errorf("the server is called %q after its name was changed to %q", have, name))
	}
	u.hostname = name
	return nil
}

// kept waits until the stick has all settings.
func (u *USBRun) kept(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, stickKeeps)
	defer cancel()
	return until(ctx, "the stick lacks settings", func() (bool, error) {
		out, err := u.ssh.Run(ctx, "systemctl is-active racksail-usb-keep.service; sudo test -e /run/racksail-usb/pending && echo pending; true")
		return strings.TrimSpace(string(out)) == "inactive", err
	})
}

func (u *USBRun) restart(ctx context.Context) error {
	if err := u.rename(ctx, "nas"); err != nil {
		return err
	}
	if err := u.kept(ctx); err != nil {
		return err
	}
	return u.reboot(ctx)
}

// reboot restarts the server as a person does, and checks that it comes
// back with its data.
func (u *USBRun) reboot(ctx context.Context) error {
	before, err := u.bootID(ctx)
	if err != nil {
		return err
	}
	if err := u.soon(ctx, "reboot"); err != nil {
		return err
	}
	if err := u.startsAgain(ctx, before); err != nil {
		return err
	}
	return u.withData(ctx, false)
}

// pullStick takes the stick out of the running server, which doesn't need
// it until something changes.
func (u *USBRun) pullStick(ctx context.Context) error {
	if err := u.pullOut(ctx, "stick"); err != nil {
		return err
	}
	if err := until(ctx, "the stick is still there", func() (bool, error) {
		_, err := u.ssh.Run(ctx, stickLabelled)
		return err != nil, nil
	}); err != nil {
		return err
	}
	if err := u.rename(ctx, "nas-away"); err != nil {
		return err
	}
	if err := until(ctx, "the server doesn't notice that its stick lacks settings", func() (bool, error) {
		_, err := u.ssh.Run(ctx, "sudo test -e /run/racksail-usb/pending")
		return err == nil, nil
	}); err != nil {
		return err
	}
	if err := u.answers(ctx); err != nil {
		return fmt.Errorf("without its stick: %w", err)
	}
	if err := u.plugIn(ctx, stickDevice()); err != nil {
		return err
	}
	return u.kept(ctx)
}

// state is what the server's start found, with what has changed since.
func (u *USBRun) state(ctx context.Context) (usb.State, error) {
	raw, err := u.says(ctx, "cat "+system.StickStateFile)
	if err != nil {
		return usb.State{}, err
	}
	return usb.ParseState([]byte(raw))
}

// runs checks which image the server runs, and which it can go back to.
func (u *USBRun) runs(ctx context.Context, image, previous string) (usb.State, error) {
	st, err := u.state(ctx)
	if err == nil && (st.Image != image || st.Previous != previous) {
		err = fmt.Errorf("the server runs %s after %s, not %s after %s: %+v", st.Image, st.Previous, image, previous, st)
	}
	return st, err
}

// imageDir is where the files of an image are on the server.
const imageDir = "/srv/image"

// update has the server try another image, which it starts for good once
// the panel says that it works.
func (u *USBRun) update(ctx context.Context) error {
	st, err := u.state(ctx)
	if err != nil {
		return err
	}
	u.first, u.before = st.Image, u.hostname
	if err := u.ssh.CopyIn(ctx, u.c.USBUpdate, imageDir); err != nil {
		return err
	}
	if err := u.tryNext(ctx); err != nil {
		return err
	}
	if err := u.rename(ctx, "nas-updated"); err != nil {
		return err
	}
	if err := u.kept(ctx); err != nil {
		return err
	}
	if err := u.reboot(ctx); err != nil {
		return err
	}
	if st, err = u.runs(ctx, u.next.Version, u.first); err != nil {
		return err
	}
	if st.Trial || st.Failed != "" {
		return fmt.Errorf("the server still tries its new image: %+v", st)
	}
	return nil
}

// tryNext puts the image in imageDir on the server's stick, starts it, and
// waits until it has proved itself.
func (u *USBRun) tryNext(ctx context.Context) error {
	if _, err := u.says(ctx, "sudo racksail usb update "+imageDir); err != nil {
		return err
	}
	if err := until(ctx, "the panel doesn't see the new image", func() (bool, error) {
		stick, err := u.panelStick(ctx)
		return stick.Status.Next == u.next.Version, err
	}); err != nil {
		return err
	}
	return u.startNext(ctx)
}

// startNext restarts the server into the image that waits on its stick, and
// waits until that has proved itself.
func (u *USBRun) startNext(ctx context.Context) error {
	// The panel offers the restart that this needs.
	if err := u.restarts(ctx, "restart", nil); err != nil {
		return err
	}
	if err := u.withData(ctx, false); err != nil {
		return err
	}
	tried := time.Now()
	if _, err := u.runs(ctx, u.next.Version, u.first); err != nil {
		return err
	}
	if err := until(ctx, "the new image doesn't prove itself", func() (bool, error) {
		stick, err := u.panelStick(ctx)
		return err == nil && !stick.Status.Trial, err
	}); err != nil {
		return err
	}
	log.Printf("  the image proved itself %s after the panel was ready", time.Since(tried).Round(time.Second))
	return nil
}

// brokenImage makes an image of the one in imageDir whose Racksail can't
// run, and that has a minute to prove itself instead of fifteen.
const brokenImage = `set -eu
dir=/srv/broken
mkdir "$dir"
racksail usb layer "$dir/root"
printf '#!/bin/sh\nexit 1\n' >"$dir/root/usr/local/bin/racksail"
sed -i 's/^OnActiveSec=.*/OnActiveSec=1min/' "$dir/root/etc/systemd/system/racksail-usb-guard.timer"
mksquashfs "$dir/root" "$dir/racksail.squashfs" -comp zstd -noappend -no-progress -quiet -all-root
ln "$1/vmlinuz" "$1/initrd" "$1/headers" "$dir/"
ln "$1"/debian-*.squashfs "$dir/debian.squashfs"
racksail usb image --version "$2" --kernel "$3" "$dir"
racksail usb update "$dir"
`

// brokenUpdate gives the server an image whose Racksail can't even run. It
// must come back with the one it had, all by itself.
func (u *USBRun) brokenUpdate(ctx context.Context) error {
	broken := "99.0.0+" + usb.DebianDate(u.next.Version)
	if out, err := u.ssh.Script(ctx, brokenImage, imageDir, broken, u.next.Kernel); err != nil {
		return fmt.Errorf("making an image that doesn't work: %w: %s", err, out)
	}
	if err := u.reboot(ctx); err != nil {
		return err
	}
	st, err := u.runs(ctx, u.next.Version, u.first)
	if err != nil {
		return err
	}
	if st.Failed != broken || st.Trial {
		return fmt.Errorf("the server didn't try the image %s: %+v", broken, st)
	}
	return until(ctx, "the panel doesn't say that the image didn't work", func() (bool, error) {
		stick, err := u.panelStick(ctx)
		return stick.Status.WentBack != nil && stick.Status.WentBack.Image == broken && stick.Status.Next == "", err
	})
}

// goBack has the panel start the image before. When that one has an older
// Racksail, the panel has its settings from before the update.
func (u *USBRun) goBack(ctx context.Context) error {
	if err := u.restarts(ctx, "go_back", nil); err != nil {
		return err
	}
	u.hostname = ""
	if err := u.withData(ctx, false); err != nil {
		return err
	}
	if _, err := u.runs(ctx, u.first, u.next.Version); err != nil {
		return err
	}
	name := u.before
	if usb.RacksailVersion(u.first) == usb.RacksailVersion(u.next.Version) {
		name = "nas-updated"
	}
	return u.namedAgain(ctx, name)
}

// namedAgain checks that the server has the name from its settings of before.
func (u *USBRun) namedAgain(ctx context.Context, name string) error {
	u.hostname = name
	s, err := u.networkSettings(ctx)
	if err != nil {
		return err
	}
	if s.Spec["hostname"] != u.hostname {
		return fmt.Errorf("the panel calls the server %v, not %s", s.Spec["hostname"], u.hostname)
	}
	if err := until(ctx, "the server doesn't get the settings the panel has", func() (bool, error) {
		name, err := u.says(ctx, "hostname")
		return name == u.hostname, err
	}); err != nil {
		return err
	}
	return u.kept(ctx)
}

// dataDisks is how many of the machine's disks the pool with the server's
// data is on, from the first one on.
func (u *USBRun) dataDisks() int {
	switch {
	case u.c.USBOlder:
		return 1
	case u.c.USBPool == "zfs":
		return len(u.m.Disks) - 1
	}
	return len(u.m.Disks)
}

// missingPool starts the server without its disks, and plugs them in again
// while it waits for them.
func (u *USBRun) missingPool(ctx context.Context) error {
	if err := u.shutDown(ctx); err != nil {
		return err
	}
	if err := u.on(ctx); err != nil {
		return err
	}
	st, err := u.ready(ctx, usb.PhaseWaiting)
	if err != nil {
		return err
	}
	if st.Problem != "" {
		return fmt.Errorf("the server can't use its pool: %s", st.Problem)
	}
	var page string
	if err := until(ctx, "no page says what is missing", func() (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.panel+"/", nil)
		if err != nil {
			return false, err
		}
		resp, err := panelClient.Do(req)
		if err != nil {
			return false, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		page = string(body)
		return resp.StatusCode == http.StatusServiceUnavailable, err
	}); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(u.logs, "waiting.html"), []byte(page), 0o644); err != nil {
		return err
	}
	for i := range u.dataDisks() {
		serial := DiskSerial(i)
		if end := serial[len(serial)-4:]; !strings.Contains(page, u.pool) || !strings.Contains(page, end) {
			return fmt.Errorf("the page doesn't name the pool or the disk that ends in %s:\n%s", end, page)
		}
	}
	if out, err := u.ssh.Run(ctx, "sudo test -e /var/lib/racksail/state.db"); err == nil {
		return fmt.Errorf("without its data the panel made a new database %s", out)
	}
	screen, err := u.says(ctx, "sudo racksail console --once")
	if err != nil || !strings.Contains(screen, u.pool) {
		return errors.Join(err, fmt.Errorf("the server's screen doesn't name the pool:\n%s", screen))
	}
	before, err := u.bootID(ctx)
	if err != nil {
		return err
	}
	for i := range u.m.Disks {
		if err := u.plugIn(ctx, diskDevice(i)); err != nil {
			return err
		}
	}
	if err := u.startsAgain(ctx, before); err != nil {
		return err
	}
	return u.withData(ctx, false)
}

// missingDisk starts the server with one of its mirror's disks, which has
// all of its data.
func (u *USBRun) missingDisk(ctx context.Context) error {
	if err := u.shutDown(ctx); err != nil {
		return err
	}
	if err := u.on(ctx, 0); err != nil {
		return err
	}
	return u.withData(ctx, true)
}
