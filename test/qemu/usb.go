package main

import (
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

	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// USBRun is a server that runs from a USB stick, on a machine whose stick
// and disks the harness plugs in and out.
type USBRun struct {
	c     Config
	m     Machine
	stick string
	// control is where QEMU takes commands, in a folder of its own since
	// the paths of sockets have to be short.
	control string
	logs    string
	ssh     SSH
	panel   string
	// admin is signed in to the panel from its first start on.
	admin *session

	vm   *vm
	qmp  *QMP
	runs int
	// hostname is the server's last name.
	hostname string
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
// pulled out, and its pool is missing.
func runUSB(ctx context.Context, c Config, m Machine, key, pub string) error {
	control, err := os.MkdirTemp("", "racksail-e2e-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(control)
	u := &USBRun{
		c: c, m: m, stick: filepath.Join(c.Work, "stick.img"), control: filepath.Join(control, "qmp"), logs: filepath.Join(c.Work, "logs"),
		ssh: SSH{Key: key, Port: m.SSHPort, User: stickUser}, panel: fmt.Sprintf("https://127.0.0.1:%d", m.PanelPort), hostname: "racksail-usb",
	}
	log.Printf("writing %s to a stick of %d GB", filepath.Base(c.USBImage), c.StickSizeGB)
	if err := WriteStick(ctx, c.USBImage, u.stick, c.StickSizeGB, pub); err != nil {
		return err
	}
	for _, d := range m.Disks {
		if err := Disk(ctx, d, "", c.DiskSizeGB); err != nil {
			return err
		}
	}
	defer u.off()
	for _, step := range []struct {
		what string
		do   func(context.Context) error
	}{
		{"a new server starts from the stick", u.newServer},
		{"its data moves to a pool", u.moveData},
		{"it keeps its settings across a restart", u.restart},
		{"its stick is pulled out and comes back", u.pullStick},
		{"its pool is missing and comes back", u.missingPool},
		{"its pool lacks a disk", u.missingDisk},
	} {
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

// keep leaves the machine running for someone to look at.
func (u *USBRun) keep(ctx context.Context) {
	log.Printf("the machine keeps running: ssh -i %s -p %d %s@127.0.0.1, panel at %s; interrupt to stop it", u.ssh.Key, u.ssh.Port, stickUser, u.panel)
	<-ctx.Done()
}

// on starts the machine with some of its disks plugged in.
func (u *USBRun) on(ctx context.Context, disks ...int) error {
	u.runs++
	name := "usb-" + strconv.Itoa(u.runs)
	u.m.SerialLog = filepath.Join(u.logs, name+"-serial.log")
	// The machine outlives the step that starts it.
	vm, err := startArgs(context.WithoutCancel(ctx), u.m.Binary(), u.m.USBArgs(u.stick, u.control, disks), filepath.Join(u.logs, name+"-qemu.txt"))
	if err != nil {
		return err
	}
	u.vm = vm
	if u.qmp, err = DialQMP(ctx, u.control); err != nil {
		return fmt.Errorf("%w\n%s", err, tail(filepath.Join(u.logs, name+"-qemu.txt"), 10))
	}
	return nil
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
	if out, err := u.ssh.Run(ctx, "sudo cat /run/racksail-usb/state.json; findmnt --real; sudo journalctl -b -u 'racksail-usb*' --no-pager"); err == nil {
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

// ready waits until the server has started, and checks what every start
// must leave.
func (u *USBRun) ready(ctx context.Context, phase string) (usb.State, error) {
	var st usb.State
	if err := u.ssh.Wait(ctx, 2*time.Second); err != nil {
		return st, err
	}
	raw, err := u.says(ctx, "cat /run/racksail-usb/state.json")
	if err != nil {
		return st, err
	}
	if st, err = usb.ParseState([]byte(raw)); err != nil {
		return st, err
	}
	if st.Phase != phase {
		return st, fmt.Errorf("the start found %s", raw)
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
	if name, err := u.says(ctx, "hostname"); err != nil || name != u.hostname {
		return st, errors.Join(err, fmt.Errorf("the server is called %q, not %q", name, u.hostname))
	}
	// Nothing may hold the stick, so that it can be pulled out.
	if out, err := u.ssh.Run(ctx, "findmnt --real --source LABEL=RACKSAILUSB"); err == nil {
		return st, fmt.Errorf("the stick is mounted:\n%s", out)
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

func (u *USBRun) newServer(ctx context.Context) error {
	var all []int
	for i := range u.m.Disks {
		all = append(all, i)
	}
	if err := u.on(ctx, all...); err != nil {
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
	spec := map[string]any{"name": "tank", "type": u.c.USBPool, "layout": "raid1", "disks": disks}
	if u.c.USBPool == "mdadm" {
		spec["fileSystem"] = "xfs"
	}
	if err := u.admin.change(ctx, "/storage/pools", map[string]any{"confirm": "tank", "spec": spec}, time.Second); err != nil {
		return err
	}
	if _, err := u.says(ctx, "echo kept | sudo tee /mnt/racksail/tank/note"); err != nil {
		return err
	}
	var pools struct{ Items []struct{ ID string } }
	if err := u.admin.call(ctx, http.MethodGet, "/storage/pools", nil, &pools); err != nil {
		return err
	}
	var sticks struct{ Items []struct{ ID string } }
	if err := u.admin.call(ctx, http.MethodGet, "/core/usb-stick", nil, &sticks); err != nil {
		return err
	}
	if len(pools.Items) != 1 || len(sticks.Items) != 1 {
		return fmt.Errorf("the panel has %d pools and %d sticks", len(pools.Items), len(sticks.Items))
	}
	before, err := u.bootID(ctx)
	if err != nil {
		return err
	}
	if err := u.admin.change(ctx, "/core/usb-stick/"+sticks.Items[0].ID+"/actions/use_pool", map[string]string{"pool": pools.Items[0].ID}, time.Second); err != nil {
		return err
	}
	if err := u.startsAgain(ctx, before); err != nil {
		return err
	}
	return u.withData(ctx, false)
}

// withData checks a server that started with its data.
func (u *USBRun) withData(ctx context.Context, degraded bool) error {
	st, err := u.ready(ctx, usb.PhaseReady)
	if err != nil {
		return err
	}
	if st.Pool == nil || st.Pool.Name != "tank" || st.Degraded != degraded || st.MoveProblem != "" {
		return fmt.Errorf("the start found %+v", st)
	}
	if err := u.answers(ctx); err != nil {
		return err
	}
	// Whoever was signed in still is, so the panel's data came along.
	var sticks struct {
		Items []struct {
			Status struct {
				Data, Pool string
				Present    bool
			}
		}
	}
	if err := until(ctx, "the panel doesn't see its stick", func() (bool, error) {
		if err := u.admin.call(ctx, http.MethodGet, "/core/usb-stick", nil, &sticks); err != nil {
			return false, err
		}
		return len(sticks.Items) == 1 && sticks.Items[0].Status.Pool == "tank" && sticks.Items[0].Status.Present, nil
	}); err != nil {
		return err
	}
	if err := until(ctx, "the pool isn't in its place", func() (bool, error) {
		note, err := u.says(ctx, "cat /mnt/racksail/tank/note")
		return note == "kept", err
	}); err != nil {
		return err
	}
	// Files that are written while a file system goes away are cut short.
	for _, sign := range []string{"corrupted or uncleanly shut down", "recovery required", "Starting recovery", "log replay", "recover(ing|y) journal"} {
		if out, err := u.ssh.Run(ctx, "sudo journalctl -b --no-pager -o cat | grep -E '"+sign+"'"); err == nil {
			return fmt.Errorf("the last shutdown wasn't clean: %s", out)
		}
	}
	return nil
}

// rename gives the server another name in the panel, which the stick keeps.
func (u *USBRun) rename(ctx context.Context, name string) error {
	var settings struct {
		Items []struct {
			ID   string
			Spec map[string]any
		}
	}
	if err := u.admin.call(ctx, http.MethodGet, "/network/settings", nil, &settings); err != nil {
		return err
	}
	if len(settings.Items) != 1 {
		return fmt.Errorf("the panel has %d network settings", len(settings.Items))
	}
	s := settings.Items[0]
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
	for i := range u.m.Disks {
		serial := DiskSerial(i)
		if end := serial[len(serial)-4:]; !strings.Contains(page, "tank") || !strings.Contains(page, end) {
			return fmt.Errorf("the page doesn't name the pool or the disk that ends in %s:\n%s", end, page)
		}
	}
	if out, err := u.ssh.Run(ctx, "sudo test -e /var/lib/racksail/state.db"); err == nil {
		return fmt.Errorf("without its data the panel made a new database %s", out)
	}
	screen, err := u.says(ctx, "sudo racksail console --once")
	if err != nil || !strings.Contains(screen, "tank") {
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
