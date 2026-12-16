package sim

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// A simulated server can run from a USB stick: the system is in memory, the
// stick is plugged in, and the server's data is in memory too until the
// agent moves it to a pool. Starting again brings that pool up, or leaves
// the server waiting for it when a disk it needs was pulled out.

// The stick of a simulated server, and the image it starts.
const (
	stickUUID  = "4A1B-22C3"
	stickImage = "1.0.0+20261215"
)

func init() {
	RegisterProgram("/usr/bin/du", duProgram)
	RegisterProgram("/usr/bin/systemctl", unitsProgram)
	RegisterProgram("/usr/bin/hostname", hostnameProgram)
	RegisterProgram("/usr/bin/mount", mountProgram)
	RegisterProgram("/usr/bin/umount", mountProgram)
	RegisterProgram("/usr/sbin/useradd", userProgram)
	RegisterProgram("/usr/sbin/usermod", userProgram)
}

// mountProgram shows a file in the place of another, and stops doing so,
// as the Racksail on the data pool takes the place of the image's. Folders
// and disks are mounted through the Mounts of the machine's backend.
func mountProgram(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	if err := m.lock(ctx); err != nil {
		return system.Output{}, err
	}
	defer m.mu.Unlock()
	switch args := cmd.Args; {
	case strings.HasSuffix(cmd.Path, "/umount") && len(args) == 3 && args[0] == "--lazy" && args[1] == "--":
		i := slices.IndexFunc(m.mounts, func(mt system.Mount) bool { return mt.Target == args[2] })
		if i < 0 {
			return exitWith(32, "umount: %s: not mounted.", args[2])
		}
		m.mounts = slices.Delete(m.mounts, i, i+1)
	case strings.HasSuffix(cmd.Path, "/mount") && len(args) == 7 && slices.Equal(args[:5], []string{"-t", "none", "-o", "bind", "--"}):
		for _, p := range args[5:] {
			if n := m.files[p]; n == nil || !n.mode.IsRegular() {
				return exitWith(32, "mount: %s: mount point does not exist.", p)
			}
		}
		from, _ := m.mountOf(args[5])
		m.mounts = append(m.mounts, system.Mount{Source: from.Source, Target: args[6], FSType: from.FSType, Options: []string{"rw"}})
	default:
		return exitWith(1, "%s: the simulated machine doesn't know %s", cmd.Path, strings.Join(args, " "))
	}
	m.changed()
	return system.Output{}, nil
}

// unitsProgram stops and starts units, as bringing a server back does with
// those that keep the settings of the one that runs. The agent manages every
// other unit through the Units of the machine's backend.
func unitsProgram(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) < 3 || cmd.Args[1] != "--" || !slices.Contains([]string{"stop", "start"}, cmd.Args[0]) {
		return exitWith(1, "systemctl: the simulated machine doesn't know %s", strings.Join(cmd.Args, " "))
	}
	if err := m.lock(ctx); err != nil {
		return system.Output{}, err
	}
	defer m.mu.Unlock()
	for _, name := range cmd.Args[2:] {
		if cmd.Args[0] == "start" {
			m.startUnit(name)
		} else {
			m.stopUnit(name)
		}
	}
	m.changed()
	return system.Output{}, nil
}

// hostnameProgram gives a running server the name in a file.
func hostnameProgram(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) != 2 || cmd.Args[0] != "--file" {
		return exitWith(1, "hostname: the simulated machine doesn't know %s", strings.Join(cmd.Args, " "))
	}
	if err := m.lock(ctx); err != nil {
		return system.Output{}, err
	}
	defer m.mu.Unlock()
	n := m.files[cmd.Args[1]]
	if n == nil {
		return exitWith(1, "hostname: can't open %s", cmd.Args[1])
	}
	m.hostname = strings.TrimSpace(string(n.data))
	m.changed()
	return system.Output{}, nil
}

// duProgram counts what folders take, all of them together.
func duProgram(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	_, dirs := splitArgs(cmd.Args)
	if err := m.lock(ctx); err != nil {
		return system.Output{}, err
	}
	defer m.mu.Unlock()
	var total int64
	for p, n := range m.files {
		if slices.ContainsFunc(dirs, func(dir string) bool { return isUnder(p, dir) }) {
			total += int64(len(n.data))
		}
	}
	return system.Output{Stdout: fmt.Appendf(nil, "%d\ttotal\n", total)}, nil
}

// userProgram is useradd, which makes a login with its home, and usermod,
// which gives one another password.
func userProgram(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	name := cmd.Args[len(cmd.Args)-1]
	value := func(option string) string {
		i := slices.Index(cmd.Args, option)
		if i < 0 || i+1 >= len(cmd.Args) {
			return ""
		}
		return cmd.Args[i+1]
	}
	if strings.HasSuffix(cmd.Path, "/useradd") {
		user := system.User{Name: name, Home: "/home/" + name, Shell: value("--shell"), Groups: strings.Split(value("--groups"), ",")}
		if err := m.Backend().Users.CreateUser(ctx, user); err != nil {
			return exitWith(9, "useradd: %v", err)
		}
		if err := m.Backend().Files.Mkdir(ctx, user.Home, 0o700, system.Owner{User: name, Group: name}); err != nil {
			return exitWith(12, "useradd: %v", err)
		}
	} else if _, err := m.Backend().Users.LookupUser(ctx, name); err != nil {
		return exitWith(6, "usermod: user '%s' does not exist", name)
	}
	if hash := value("--password"); hash != "" {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.loginsState().Hashes[name] = hash
		m.changed()
	}
	return system.Output{}, nil
}

// stickFolders are the folders whose data is on the data pool.
var stickFolders = []string{
	"/var/lib", "/var/lib/racksail", "/var/lib/racksail-db", "/var/log", "/var/spool", "/var/cache", "/var/tmp",
	"/srv", "/opt", "/home", "/root", "/.snapshots", system.ConfigDir,
}

// stickDisk is the stick itself.
func stickDisk() *system.Disk {
	return &system.Disk{
		Name: "sdc", Path: "/dev/sdc", ByID: "/dev/disk/by-id/usb-SIM_USB_16GB_U0001-0:0", Model: "SIM USB 16GB", Serial: "U0001",
		SizeBytes: 16 * 1000 * 1000 * 1000, Removable: true, Transport: "usb",
		Partitions: []system.Partition{
			{Name: "sdc1", Path: "/dev/sdc1", Number: 1, SizeBytes: 1 << 20, PartUUID: "9e2b7c41-0000-4000-8000-000000000003"},
			{Name: "sdc2", Path: "/dev/sdc2", Number: 2, SizeBytes: 15 * 1000 * 1000 * 1000, FSType: "vfat", Label: system.StickLabel, UUID: stickUUID,
				PartUUID: "9e2b7c41-0000-4000-8000-000000000004"},
		},
	}
}

// seedStick puts the system on a stick instead of on the first disk, which
// is empty then.
func (m *Machine) seedStick(now time.Time) {
	m.facts.Stick = &system.StickFact{UUID: stickUUID}
	m.disks[0].System, m.disks[0].Partitions = false, nil
	m.disks = append(m.disks, stickDisk())
	// What manages pools comes with the image, and what packs the layers a
	// server adds to it; the rest is installed when a module wants it, as on
	// every server.
	for _, name := range []string{"mdadm", "mergerfs", "snapraid", "smartmontools", "hd-idle", "cryptsetup-bin", "squashfs-tools"} {
		m.packages[name] = catalogEntry(name).pkg(name, m.facts.Arch)
	}
	m.btrfsFS, m.subvols = map[string]*btrfsFS{}, map[string]*system.Subvolume{}
	for _, dir := range []string{"/dev", "/dev/disk", system.DiskByUUIDDir, "/etc/racksail-usb", "/etc/sudoers.d", "/var/spool", "/var/cache", "/var/tmp", usb.RunDir, usb.PoolDir, usb.DataDir} {
		m.files[dir] = &node{mode: fs.ModeDir | 0o755, modTime: now}
	}
	m.mkdirs(path.Dir(system.StickZFSFile))
	m.mkdirs("/usr/lib/modules/" + m.facts.Kernel)
	for _, p := range usb.StartFiles() {
		m.put(p, []byte("simulated "+path.Base(p)+"\n"))
	}
	m.files[stickLink] = &node{mode: fs.ModeSymlink | 0o777, modTime: now, target: "/dev/sdc2"}
	if err := m.fillStick(stickImage, now); err != nil {
		panic(err) // it is always the same image
	}
	m.startStick()
}

// fillStick writes a stick as one that was just made: with an image and
// what starts it.
func (m *Machine) fillStick(version string, now time.Time) error {
	image := SystemImage(version)
	put := func(name string, data []byte) {
		p := path.Join(usb.StickDir, name)
		for dir := path.Dir(p); m.files[dir] == nil; dir = path.Dir(dir) {
			m.files[dir] = &node{mode: fs.ModeDir | 0o700, modTime: now}
		}
		m.files[p] = &node{mode: 0o600, modTime: now, data: data}
	}
	choice, err := usb.Choice{Image: version}.Render()
	if err != nil {
		return err
	}
	trial, err := usb.Trial{}.Render()
	if err != nil {
		return err
	}
	desc, err := image.Encode()
	if err != nil {
		return err
	}
	dir := "images/" + version + "/"
	put(usb.ChoiceFile, choice)
	put(usb.TrialFile, trial)
	put(dir+usb.LayersFile, image.LayersList())
	put(dir+usb.ManifestFile, desc)
	for _, f := range image.Files() {
		if strings.HasSuffix(f.Name, ".squashfs") {
			put("layers/"+f.Name, ImageFile(version, f.Name))
		} else {
			put(dir+f.Name, ImageFile(version, f.Name))
		}
	}
	return nil
}

// SystemImage describes a simulated image for sticks. Images of one
// Racksail share its layer, and those of one day Debian's.
func SystemImage(version string) usb.Image {
	image := usb.Image{Version: version, Kernel: "6.12.48+deb13-amd64"}
	image.Built, _ = time.Parse("20060102", usb.DebianDate(version))
	for _, name := range []string{usb.KernelFile, usb.InitrdFile, usb.HeadersFile} {
		data := ImageFile(version, name)
		image.Boot = append(image.Boot, usb.File{Name: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Size: int64(len(data))})
	}
	for _, kind := range []string{usb.LayerDebian, usb.LayerRacksail} {
		data := ImageFile(version, kind)
		image.Layers = append(image.Layers, usb.Layer{Kind: kind, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Size: int64(len(data))})
	}
	return image
}

// ImageFile is what a file of such an image holds.
func ImageFile(version, name string) []byte {
	of := usb.DebianDate(version)
	if strings.HasPrefix(name, usb.LayerRacksail) {
		of = usb.RacksailVersion(version)
	}
	kind, _, _ := strings.Cut(name, "-")
	return []byte("simulated " + kind + " of " + of + "\n")
}

// PutImage puts an image on the stick for the next start to try, as the
// agent does with one it downloaded.
func (m *Machine) PutImage(ctx context.Context, version string) error {
	sys, image := m.Backend(), SystemImage(version)
	const dir = "/var/tmp/image"
	if err := sys.Files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	for _, f := range image.Files() {
		if err := sys.Files.WriteFile(ctx, path.Join(dir, f.Name), ImageFile(version, f.Name), 0o600, system.Owner{}); err != nil {
			return err
		}
	}
	return errors.Join(usb.Offer(ctx, sys, image, dir, func(string) {}), sys.Files.RemoveAll(ctx, dir))
}

// stickLink is where programs find the stick while it is plugged in.
const stickLink = system.DiskByUUIDDir + "/" + stickUUID

// PickImage has someone pick an image of the stick in its menu at the next
// start.
func (m *Machine) PickImage(version string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.picked = version
}

// PullStick pulls the stick a server runs from out, or plugs it in again.
func (m *Machine) PullStick(out bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if out {
		m.disks = slices.DeleteFunc(m.disks, func(d *system.Disk) bool { return d.Serial == "U0001" })
		delete(m.files, stickLink)
	} else if _, ok := m.files[stickLink]; !ok {
		m.disks = append(m.disks, stickDisk())
		m.files[stickLink] = &node{mode: fs.ModeSymlink | 0o777, modTime: m.now(), target: "/dev/sdc2"}
	}
	m.changed()
}

// ofImage returns the packages that come with the image of a server that
// runs from a stick, and nil on any other. The caller holds m.mu.
func (m *Machine) ofImage() map[string]json.RawMessage {
	var image struct {
		Packages map[string]json.RawMessage `json:"packages"`
	}
	if m.facts.Stick == nil || json.Unmarshal(m.image, &image) != nil {
		return nil
	}
	return image.Packages
}

// KeepImage makes what the server has now the image it starts with from its
// stick: whatever is added to its memory later is gone after a restart.
func (m *Machine) KeepImage() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keepImage()
}

func (m *Machine) keepImage() error {
	s := m.snapshot()
	s.Image = nil
	image, err := json.Marshal(s)
	if err != nil {
		return err
	}
	m.image = image
	m.changed()
	return nil
}

// becomeOther has a new server start with the settings of another one, when
// someone wrote those to its stick. The caller holds m.mu.
func (m *Machine) becomeOther() error {
	var own usb.Config
	if n := m.files[usb.ConfigFile]; n != nil {
		var err error
		if own, err = usb.ParseConfig(n.data); err != nil {
			return err
		}
	}
	newest := ""
	for p := range m.files {
		if path.Dir(p) == usb.StickDir+"/settings" && path.Ext(p) == ".tar" {
			newest = max(newest, p)
		}
	}
	if own.Pool != nil || newest == "" {
		return nil
	}
	entries, other, err := usb.Unpack(m.files[newest].data)
	if err != nil || other.Pool == nil {
		return err
	}
	for p := range m.files {
		if usb.Kept(p, own.Admin) {
			delete(m.files, p)
		}
	}
	for _, e := range entries {
		m.mkdirs(path.Dir(e.Path))
		m.files[e.Path] = &node{mode: e.Mode, modTime: m.now(), data: e.Data, target: e.Target}
		if e.Path == "/etc/hostname" {
			m.hostname = strings.TrimSpace(string(e.Data))
		}
	}
	if name := other.Admin; name != "" {
		m.groups[name] = &system.Group{Name: name}
		m.users[name] = &system.User{Name: name, Home: "/home/" + name, Shell: "/bin/bash", Groups: []string{"sudo"}}
	}
	return nil
}

// forgetMemory leaves of the server what a start from its stick finds: the
// image, and once its data has a place, the settings on the stick and what
// is on its pools. The caller holds m.mu.
func (m *Machine) forgetMemory() error {
	image, err := load(m.image, Options{Clock: m.clock})
	if err != nil {
		return err
	}
	admin, placed := "", false
	if n, ok := m.files[usb.ConfigFile]; ok {
		cfg, err := usb.ParseConfig(n.data)
		if err != nil {
			return err
		}
		admin, placed = cfg.Admin, cfg.Pool != nil
	}
	for p := range m.files {
		if isUnder(p, usb.StickDir) || isUnder(p, spareFiles) || isUnder(p, system.DataDisksDir) || placed && (usb.OnPool(p) || isUnder(p, usb.DataDir)) || usb.Kept(p, admin) {
			continue
		}
		delete(m.files, p)
	}
	for p, n := range image.files {
		if _, ok := m.files[p]; !ok {
			m.files[p] = n
		}
	}
	for name := range image.units {
		image.stopUnit(name)
	}
	m.units, m.enabled, m.builtin = image.units, image.enabled, image.builtin
	m.packages, m.sources, m.archives, m.holds = image.packages, image.sources, image.archives, image.holds
	m.ruleset, m.sets, m.sysctl = image.ruleset, image.sets, image.sysctl
	if !placed {
		// The stick knows its administrator all the same.
		if u, ok := m.users[admin]; ok {
			image.users[admin], image.groups[admin] = u, m.groups[admin]
			image.loginsState().Hashes[admin] = m.loginsState().Hashes[admin]
		}
		m.users, m.groups, m.logins = image.users, image.groups, image.logins
		m.engines, m.virt = image.engines, image.virt
	}
	return nil
}

// startStick does what a start from the stick does: it looks for the data
// pool its settings name and puts the data in place. The caller holds m.mu.
func (m *Machine) startStick() {
	m.mounts = []system.Mount{
		{Source: "racksail", Target: "/", FSType: "overlay", Options: []string{"rw", "relatime"}},
		{Source: "racksail-pools", Target: system.DataDisksDir, FSType: "tmpfs", Options: []string{"rw", "nosuid", "nodev", "size=64k"}},
	}
	st := usb.State{Phase: usb.PhaseNew, Stick: stickUUID}
	if err := m.startImage(&st); err != nil {
		m.logSystemd("", system.PriorityError, "Starting from the USB stick: %v", err)
	}
	if n, ok := m.files[usb.ConfigFile]; ok {
		if cfg, err := usb.ParseConfig(n.data); err == nil && cfg.Pool != nil {
			st.Phase, st.Pool = usb.PhaseWaiting, cfg.Pool
			if source, degraded, ok := m.stickPool(*cfg.Pool); ok {
				st.Phase, st.Degraded = usb.PhaseReady, degraded
				for _, dir := range append([]string{usb.PoolDir, usb.DataDir}, stickFolders...) {
					m.mounts = append(m.mounts, system.Mount{Source: source, Target: dir, FSType: cfg.Pool.FSType, Options: append([]string{"rw", "noatime"}, cfg.Pool.Options...)})
					if cfg.Pool.FSType == "btrfs" && dir != usb.PoolDir && dir != usb.DataDir && m.subvols[dir] == nil {
						m.addSubvolume(dir, false, "")
					}
				}
				m.noteFailed(st)
			}
		}
	}
	if st.Trial && st.Phase == usb.PhaseReady {
		m.files[usb.ProvingFile] = &node{mode: 0o644, modTime: m.now()}
	}
	m.writeStickState(st)
}

// startImage starts the image GRUB would, as the boot script tells the rest
// of the start about it. The caller holds m.mu.
func (m *Machine) startImage(st *usb.State) error {
	read := func(name string) []byte {
		if n := m.files[path.Join(usb.StickDir, name)]; n != nil {
			return n.data
		}
		return nil
	}
	choice, err := usb.ParseChoice(read(usb.ChoiceFile))
	if err != nil {
		return err
	}
	var trial usb.Trial
	st.Image, trial = choice.Start(usb.ParseTrial(read(usb.TrialFile)))
	block, err := trial.Render()
	if err != nil {
		return err
	}
	m.files[path.Join(usb.StickDir, usb.TrialFile)] = &node{mode: 0o600, modTime: m.now(), data: block}
	if m.picked != "" {
		st.Image, m.picked = m.picked, ""
	}
	dir := "images/" + st.Image + "/"
	st.Started(read(dir+usb.LayersFile), choice, trial)
	m.startZFS(*st)
	m.facts.Stick.Image, m.facts.Stick.MemoryBytes = st.Image, 443<<20
	return nil
}

// noteFailed has the data pool know of an image that the stick gave up on
// before it could say why. The caller holds m.mu.
func (m *Machine) noteFailed(st usb.State) {
	var rec usb.Record
	if n := m.files[usb.RecordFile]; n != nil {
		_ = json.Unmarshal(n.data, &rec)
	}
	if st.Failed == "" || rec.WentBack != nil && rec.WentBack.Image == st.Failed {
		return
	}
	rec.WentBack = &usb.WentBack{Image: st.Failed}
	if data, err := json.Marshal(rec); err == nil {
		m.files[usb.RecordFile] = &node{mode: 0o644, modTime: m.now(), data: data}
	}
}

func (m *Machine) writeStickState(st usb.State) {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	m.files[system.StickStateFile] = &node{mode: 0o644, modTime: m.now(), data: append(data, '\n')}
}

// stickPool brings a data pool up and returns what its file system is
// mounted from; false when too few of its disks are there. The caller holds
// m.mu.
func (m *Machine) stickPool(p usb.Pool) (source string, degraded, ok bool) {
	switch p.Type {
	case usb.PoolZFS:
		for _, z := range m.zpools {
			if z.GUID == p.UUID {
				state := m.zpoolView(z).State
				z.Imported = state == "ONLINE" || state == "DEGRADED"
				return z.Name, state != "ONLINE", z.Imported
			}
		}
	case usb.PoolMD:
		for _, a := range m.arrays {
			if a.UUID == p.Array {
				missing := 0
				for _, mb := range a.Members {
					if mb.Missing {
						missing++
					}
				}
				a.Running = missing <= system.MDRedundancy(a.Level, a.RaidDevices)
				return a.Dev.Path, missing > 0, a.Running
			}
		}
	default:
		d, part := m.findDevice(system.DiskByUUIDDir + "/" + p.UUID)
		if d == nil {
			return "", false, false
		}
		if part != nil {
			source = part.Path
		} else {
			source = d.Path
		}
		if f := m.btrfsFS[source]; f != nil {
			return source, len(f.missing) > 0, true
		}
		return source, false, true
	}
	return "", false, false
}

// moveStick moves the server's data to the pool the agent was told, and
// starts the server again.
func (m *Machine) moveStick() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.files[usb.RunDir+"/move.json"]
	if !ok {
		return notFound("where the server's data goes")
	}
	var plan usb.Plan
	if err := json.Unmarshal(n.data, &plan); err != nil {
		return fmt.Errorf("reading where the server's data goes: %w", err)
	}
	var cfg usb.Config
	if n, ok := m.files[usb.ConfigFile]; ok {
		var err error
		if cfg, err = usb.ParseConfig(n.data); err != nil {
			return err
		}
	}
	cfg.Pool = &plan.Pool
	data, err := cfg.Encode()
	if err != nil {
		return err
	}
	m.files[usb.ConfigFile] = &node{mode: 0o644, modTime: m.now(), data: data}
	m.rebootLocked()
	m.changed()
	return nil
}

// stickPhase brings the stick's facts up to what the start found. The
// caller holds m.mu.
func (m *Machine) stickFact() *system.StickFact {
	if m.facts.Stick == nil {
		return nil
	}
	fact := *m.facts.Stick
	if n, ok := m.files[system.StickStateFile]; ok {
		var st usb.State
		if json.Unmarshal(n.data, &st) == nil {
			fact.Phase, fact.Degraded, fact.Restored = st.Phase, st.Degraded, st.Restored
			if st.Pool != nil {
				fact.Pool, fact.Place = st.Pool.Name, st.Pool.MountName()
			}
		}
	}
	return &fact
}

// isolates reports whether a command that a timer runs later moves the
// data of a server that runs from a stick.
func isolates(command []string) bool {
	return len(command) > 0 && strings.HasSuffix(command[0], "/systemctl") && slices.Contains(command, "isolate") && slices.Contains(command, usb.MoveTarget)
}

// isolateLater moves the data once the timer runs out, which is right away
// unless the server takes as long as a real one.
func (m *Machine) isolateLater(ctx context.Context) error {
	if !m.realistic {
		return m.moveStick()
	}
	go func() {
		time.Sleep(4 * time.Second)
		if err := m.moveStick(); err != nil {
			m.Log(usb.MoveTarget, system.PriorityError, err.Error())
		}
	}()
	return nil
}
