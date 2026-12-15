package sim

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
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
	RegisterProgram("/usr/sbin/useradd", userProgram)
	RegisterProgram("/usr/sbin/usermod", userProgram)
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
	m.facts.Stick = &system.StickFact{UUID: stickUUID, Image: stickImage, MemoryBytes: 443 << 20}
	m.disks[0].System, m.disks[0].Partitions = false, nil
	m.disks = append(m.disks, stickDisk())
	// What manages pools comes with the image; the rest of it is installed
	// when a module wants it, as on every server.
	for _, name := range []string{"mdadm", "mergerfs", "snapraid", "smartmontools", "hd-idle", "cryptsetup-bin"} {
		m.packages[name] = catalogEntry(name).pkg(name, m.facts.Arch)
	}
	m.btrfsFS, m.subvols = map[string]*btrfsFS{}, map[string]*system.Subvolume{}
	for _, dir := range []string{"/dev", "/dev/disk", system.DiskByUUIDDir, "/etc/racksail-usb", "/etc/sudoers.d", "/var/spool", "/var/cache", "/var/tmp", usb.RunDir, usb.PoolDir} {
		m.files[dir] = &node{mode: fs.ModeDir | 0o755, modTime: now}
	}
	m.files[stickLink] = &node{mode: fs.ModeSymlink | 0o777, modTime: now, target: "/dev/sdc2"}
	m.startStick()
}

// stickLink is where programs find the stick while it is plugged in.
const stickLink = system.DiskByUUIDDir + "/" + stickUUID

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
		if isUnder(p, system.DataDisksDir) || placed && usb.OnPool(p) || usb.Kept(p, admin) {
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
	// ZFS is a layer of its own on the stick once it has been built.
	for name, pkg := range m.packages {
		if strings.HasPrefix(name, "zfs") {
			image.packages[name] = pkg
		}
	}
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
	st := usb.State{Phase: usb.PhaseNew, Stick: stickUUID, Image: stickImage}
	if n, ok := m.files[usb.ConfigFile]; ok {
		if cfg, err := usb.ParseConfig(n.data); err == nil && cfg.Pool != nil {
			st.Phase, st.Pool = usb.PhaseWaiting, cfg.Pool
			if source, degraded, ok := m.stickPool(*cfg.Pool); ok {
				st.Phase, st.Degraded = usb.PhaseReady, degraded
				for _, dir := range append([]string{usb.PoolDir}, stickFolders...) {
					m.mounts = append(m.mounts, system.Mount{Source: source, Target: dir, FSType: cfg.Pool.FSType, Options: append([]string{"rw", "noatime"}, cfg.Pool.Options...)})
				}
			}
		}
	}
	m.writeStickState(st)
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
			fact.Phase, fact.Degraded = st.Phase, st.Degraded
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
