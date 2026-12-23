package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// A server can run from a USB stick instead of a system disk (decision R6).
// The pool with its own data is up before the agent is and stays mounted
// for as long as the server runs, so the operations on pools treat that one
// apart: they show it where the storage module has its pools, and never let
// go of it. On a server that was installed to a disk none of this does
// anything.

const progSystemdRun = "/usr/bin/systemd-run"

// adminGroups are the groups of whoever administers the server.
const adminGroups = "sudo,adm,systemd-journal"

// dataPool returns the pool a server that runs from a USB stick keeps its
// own data on, or nil on any other server.
func dataPool(ctx context.Context, sys *system.Backend) (*usb.Pool, error) {
	st, ok, err := usb.ReadState(ctx, sys.Files)
	if err != nil || !ok || st.Phase != usb.PhaseReady {
		return nil, err
	}
	return st.Pool, nil
}

// keepDataPool refuses an operation that would take the pool with the
// server's own data away from it.
func keepDataPool(ctx context.Context, env *Env, op string, is func(usb.Pool) bool) error {
	p, err := dataPool(ctx, env.System)
	if err != nil || p == nil || !is(*p) {
		return err
	}
	return ErrConflict.New("op", op, "reason", "the server keeps its own data on the pool "+p.Name+"; give that another pool first")
}

// ServersFolders are where the folder with the server's own data would show:
// in the place of the disk or pool it is on, and in that of a pool which has
// that disk beside others. Nothing of it shows there, but snapshots of the
// pool have it, and so may backups. There are none when the data isn't in a
// folder of a pool, as on a server with a system disk.
func ServersFolders(ctx context.Context, env *Env) ([]string, error) {
	p, err := dataPool(ctx, env.System)
	if err != nil || p == nil || p.Type == usb.PoolZFS {
		return nil, err
	}
	in := func(name string) string { return path.Join(system.DataDisksDir, name, usb.DataFolder) }
	return slices.Compact([]string{in(p.Name), in(p.MountName())}), nil
}

// keepServersDataset refuses an operation on a dataset with a server's own
// data, in use or set aside, and on what is below it. A volume of that name
// is mounted in its pool's place, and such a dataset isn't.
func keepServersDataset(ctx context.Context, env *Env, op, dataset string) error {
	pool, rest, _ := strings.Cut(dataset, "/")
	name, _, _ := strings.Cut(rest, "/")
	if !usb.IsDataset(name) {
		return nil
	}
	all, err := env.System.ZFS.Datasets(ctx, pool)
	if err != nil {
		return err
	}
	own := pool + "/" + name
	if !slices.ContainsFunc(all, func(d system.ZDataset) bool { return d.Name == own && d.Mountpoint == "" }) {
		return nil
	}
	return ErrConflict.New("op", op, "reason", "the dataset "+own+" has the own data of a server that runs from a USB stick; use another name")
}

// isDataPool reports whether a device holds the file system with the
// server's own data.
func isDataPool(ctx context.Context, sys *system.Backend, p usb.Pool, device string) (bool, error) {
	if device == path.Join(system.DiskByUUIDDir, p.UUID) {
		return true, nil
	}
	if p.Type == usb.PoolMD {
		a, found, err := findArray(ctx, sys, device)
		return found && a.UUID == p.Array, err
	}
	disks, err := sys.Disks.List(ctx)
	if err != nil {
		return false, err
	}
	d, ok := system.FindDevice(disks, device)
	return ok && strings.EqualFold(d.UUID(), p.UUID), nil
}

// addZFS compiles the ZFS module for the image of a server that runs from a
// USB stick and puts it there, where a server with a system disk installs
// the package that does so.
func addZFS(ctx context.Context, env *Env, fresh *bool) ([]system.Effect, error) {
	var needed []system.Package
	err := withFreshLists(ctx, env.System.Packages, fresh, func() (err error) {
		needed, err = env.System.Packages.Candidates(ctx, system.ZFSModulePackage)
		return err
	})
	if err != nil {
		return nil, err
	}
	// The compiler and all that comes with it is gone again afterwards.
	download := system.Effect{Type: system.EffectDownload, Action: "compile", Target: system.ZFSModulePackage}
	for _, p := range needed {
		download.DownloadBytes += p.DownloadBytes
		if p.Name == system.ZFSModulePackage {
			download.Detail, download.Source = p.Version, p.Origin
		}
	}
	effects := []system.Effect{download, {Type: system.EffectStorage, Action: "add-zfs", Target: "usb stick"}}
	if env.Check {
		return effects, nil
	}
	return effects, usb.AddZFS(ctx, env.System, env.say)
}

// kernelOptions are the mount options of a pool that change how its file
// system works, without those for systemd and those every mount here has.
func kernelOptions(options []string) []string {
	return slices.DeleteFunc(slices.Clone(options), func(o string) bool {
		return slices.Contains([]string{"ro", "rw", "noatime", "nosuid", "nodev", "nofail", "degraded"}, o) || strings.HasPrefix(o, "x-")
	})
}

// showDataPool puts the pool with the server's own data, which the start
// has mounted, where the storage module expects it. The server writes to it
// whatever is asked here, so a pool that is read-only for everyone else is
// so in this place alone.
func showDataPool(ctx context.Context, env *Env, p usb.Pool, in PoolMountInput) (Result, error) {
	if same, err := isDataPool(ctx, env.System, p, in.Source); err != nil {
		return Result{}, err
	} else if !same || in.FSType != p.FSType {
		return Result{}, ErrConflict.New("op", "EnsurePoolMount", "reason", in.Source+" isn't the pool "+p.Name+" with the server's own data, whose place this is")
	}
	effects, err := bindDataPool(ctx, env, usb.PoolDir, system.DataDisksDir+"/"+in.Name, in.ReadOnly)
	if err != nil {
		return Result{}, err
	}
	options := kernelOptions(in.Options)
	if !slices.Equal(options, p.Options) {
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "mount", Target: usb.PoolDir, Detail: strings.Join(options, ",")})
		if !env.Check {
			remount := append([]string{"remount", "noatime"}, options...)
			if p.FSType == "btrfs" && !slices.ContainsFunc(options, func(o string) bool { return strings.HasPrefix(o, "compress") }) {
				remount = append(remount, "compress=no")
			}
			if err := env.System.Mounts.Mount(ctx, system.Mount{Source: usb.PoolDir, Target: usb.PoolDir, FSType: "none", Options: remount}); err != nil {
				return Result{}, err
			}
			p.Options = options
		}
	}
	return shown(ctx, env, p, effects)
}

// showDataZpool does the same for a ZFS pool, whose datasets nothing has
// mounted yet but the one with the server's own data.
func showDataZpool(ctx context.Context, env *Env, p usb.Pool, in ImportZpoolInput) (Result, error) {
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return Result{}, err
	}
	var effects []system.Effect
	i := slices.IndexFunc(mounts, func(m system.Mount) bool { return m.Target == in.Mountpoint })
	if i < 0 || slices.Contains(mounts[i].Options, "ro") != in.ReadOnly {
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "mount", Target: in.Mountpoint})
		if !env.Check {
			if err := env.System.ZFS.Mount(ctx, in.Name, in.Mountpoint, in.ReadOnly); err != nil {
				return Result{}, err
			}
		}
	}
	return shown(ctx, env, p, effects)
}

// shown ends showing the data pool: the stick's settings get what changed
// of what the next start has to know of the pool, such as a disk that took
// another's place.
func shown(ctx context.Context, env *Env, p usb.Pool, effects []system.Effect) (Result, error) {
	if !env.Check {
		now, whole, err := describePool(ctx, env.System, p.Name, p.MountName())
		if err != nil {
			return Result{}, err
		}
		if whole {
			p.Disks = now.Disks
		}
		if err := usb.ChangePool(ctx, env.System.Files, func(have *usb.Pool) { *have = p }); err != nil {
			return Result{}, err
		}
	}
	if len(effects) == 0 {
		return Unchanged(), nil
	}
	return Changed(effects...), nil
}

// bindDataPool mounts what is at from a second time at where, read-only or
// not, or switches what is mounted there. Nothing of the folder with the
// server's own data shows there: an app that has the whole pool, a share or
// a backup of it would get at everything the server keeps.
func bindDataPool(ctx context.Context, env *Env, from, where string, readOnly bool) ([]system.Effect, error) {
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return nil, err
	}
	find := func(target string) (system.Mount, bool) {
		i := slices.IndexFunc(mounts, func(m system.Mount) bool { return m.Target == target })
		if i < 0 {
			return system.Mount{}, false
		}
		return mounts[i], true
	}
	source, ok := find(from)
	if !ok {
		return nil, ErrConflict.New("op", "EnsurePoolMount", "reason", "the pool with the server's own data isn't mounted")
	}
	options := []string{"bind", "nosuid", "nodev", "noatime", "rw"}
	if readOnly {
		options[4] = "ro"
	}
	now, shown := find(where)
	if shown {
		if now.Source != source.Source {
			return nil, ErrConflict.New("op", "EnsurePoolMount", "reason", where+" is mounted from "+now.Source)
		}
		options = append([]string{"remount"}, options...)
	}
	as := shown && slices.Contains(now.Options, "ro") == readOnly
	cover := system.Mount{
		Source: "racksail-data", Target: path.Join(where, usb.DataFolder), FSType: "tmpfs",
		Options: []string{"ro", "size=4k", "mode=0700", "nosuid", "nodev", "noexec"},
	}
	_, covered := find(cover.Target)
	if as && covered {
		return nil, nil
	}
	effects := []system.Effect{{Type: system.EffectStorage, Action: "mount", Target: where}}
	if env.Check {
		return effects, nil
	}
	if !as {
		if err := mkdirAll(ctx, env.System.Files, where); err != nil {
			return nil, err
		}
		if err := env.System.Mounts.Mount(ctx, system.Mount{Source: from, Target: where, FSType: "none", Options: options}); err != nil {
			return nil, err
		}
	}
	if !covered {
		if err := env.System.Mounts.Mount(ctx, cover); err != nil {
			err = fmt.Errorf("covering the server's own data on the pool: %w", err)
			if !shown {
				err = errors.Join(err, env.System.Mounts.Unmount(context.WithoutCancel(ctx), where))
			}
			return nil, err
		}
	}
	return effects, nil
}

// describePool reads off the machine what it takes to bring up the pool
// whose file system is mounted under a name in system.DataDisksDir, and
// whether all of its disks are there.
func describePool(ctx context.Context, sys *system.Backend, name, mount string) (p usb.Pool, whole bool, err error) {
	p = usb.Pool{Name: name}
	if mount != name {
		p.Mount = mount
	}
	refuse := func(reason string) (usb.Pool, bool, error) {
		return p, false, ErrConflict.New("op", "MoveServerData", "reason", reason)
	}
	mounts, err := sys.Mounts.List(ctx)
	if err != nil {
		return p, false, err
	}
	i := slices.IndexFunc(mounts, func(m system.Mount) bool { return m.Target == system.DataDisksDir+"/"+mount })
	if i < 0 {
		return refuse("the pool " + name + " isn't mounted")
	}
	m := mounts[i]
	disks, err := sys.Disks.List(ctx)
	if err != nil {
		return p, false, err
	}
	add := func(device string) {
		d, ok := system.FindDevice(disks, device)
		if ok && !slices.ContainsFunc(p.Disks, func(have usb.PoolDisk) bool { return have.Serial == d.Disk.Serial }) {
			p.Disks = append(p.Disks, usb.PoolDisk{Serial: d.Disk.Serial, Model: d.Disk.Model})
		}
	}
	p.FSType, whole = m.FSType, true
	for _, o := range m.Options {
		if strings.HasPrefix(o, "compress") {
			p.Options = append(p.Options, o)
		}
	}
	switch {
	case m.FSType == "zfs":
		pools, err := sys.ZFS.Pools(ctx)
		if err != nil {
			return p, false, err
		}
		i := slices.IndexFunc(pools, func(z system.ZPool) bool { return z.Name == m.Source })
		if i < 0 {
			return refuse(m.Source + " isn't a ZFS pool")
		}
		p.Type, p.UUID, p.Options, whole = usb.PoolZFS, pools[i].GUID, nil, pools[i].State == "ONLINE"
		for _, v := range pools[i].Vdevs {
			for _, d := range v.Devices {
				add(d.Path)
			}
		}
	case strings.HasPrefix(m.Source, "/dev/mapper/"):
		return refuse("the disks of the pool " + name + " are encrypted, and the key that opens them would be on it")
	case strings.HasPrefix(m.Source, "/dev/md"):
		a, found, err := findArray(ctx, sys, m.Source)
		if err != nil {
			return p, false, err
		}
		if !found {
			return refuse("the array of the pool " + name + " isn't running")
		}
		p.Type, p.Array, p.UUID, whole = usb.PoolMD, a.UUID, a.FSUUID, !a.Degraded
		for _, d := range a.Members {
			add(d.Device)
		}
	default:
		d, ok := system.FindDevice(disks, m.Source)
		if !ok {
			return refuse("the pool " + name + " isn't on disks of this server")
		}
		p.Type, p.UUID = usb.PoolSingle, d.UUID()
		if m.FSType == "btrfs" {
			p.Type = usb.PoolBtrfs
			used, err := sys.Btrfs.Usage(ctx, m.Target)
			if err != nil {
				return p, false, err
			}
			whole = used.MissingDevices == 0
		}
		for _, d := range system.FilesystemDevices(disks, d) {
			add(d.Path())
		}
	}
	// The kernel may list them in another order after each start.
	slices.SortFunc(p.Disks, func(a, b usb.PoolDisk) int { return strings.Compare(a.Serial, b.Serial) })
	if err := p.Validate(); err != nil {
		return refuse(err.Error())
	}
	return p, whole, nil
}

// ServerDataInput says where the data of a server that runs from a USB
// stick goes.
type ServerDataInput struct {
	Pool string `json:"pool" doc:"The pool's name"`
	// Mount is where the pool's file system is when it isn't at the pool's
	// own name: a pool that is one disk shows what is at that disk's place.
	Mount string `json:"mount,omitempty" doc:"The name in /mnt/racksail of the file system that holds the data, when it isn't the pool's"`
}

func (in ServerDataInput) mount() string {
	if in.Mount != "" {
		return in.Mount
	}
	return in.Pool
}

// Validate implements Input.
func (in ServerDataInput) Validate() error {
	for _, name := range []string{in.Pool, in.mount()} {
		if err := checkMountPoint(system.DataDisksDir + "/" + name); err != nil {
			return err
		}
	}
	return nil
}

// moveDelay is how long after it was asked for the move starts, so the
// panel can say that it does.
const moveDelay = 3 * time.Second

// soon has systemctl do something in moveDelay. It runs as a unit of its
// own, since the agent may be among what that stops.
func soon(ctx context.Context, sys *system.Backend, unit string, args ...string) error {
	_, err := sys.Exec.Run(ctx, system.Command{Path: progSystemdRun, Args: append([]string{
		"--unit=" + unit, "--collect", "--quiet", fmt.Sprintf("--on-active=%ds", int(moveDelay.Seconds())), "--timer-property=AccuracySec=1s", progSystemctl,
	}, args...), Timeout: time.Minute})
	return err
}

// MoveServerDataInput says where the data goes, and what becomes of data
// that is there already.
type MoveServerDataInput struct {
	ServerDataInput
	// Instead sets another server's data aside.
	Instead bool `json:"instead,omitempty" doc:"When the pool has the data of another server that ran from a USB stick, give that another name and go on; without it such a pool is refused"`
}

// MoveServerData puts the data of a server that runs from a USB stick on a
// pool, from memory or from the pool it was on.
var MoveServerData = Register(Def[MoveServerDataInput, Result]{
	Name:    "MoveServerData",
	Summary: "Move the server's own data to a pool",
	Description: "On a server that runs from a USB stick, puts Racksail's database, the services' data, logs and everything else that has to last on a pool: " +
		"a few seconds later every service stops, the data is copied into a folder of its own on the pool, the stick's settings name the pool, and the server " +
		"restarts. When that fails the data stays where it was and the services start again. The pool must be mounted, unencrypted and have room. Another server's " +
		"data on it is only set aside when asked to.",
	Effects: func(in MoveServerDataInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "move-server-data", Target: in.Pool, Detail: "the server restarts"}}
	},
	Run: func(ctx context.Context, env *Env, in MoveServerDataInput) (Result, error) {
		refuse := func(reason string) (Result, error) {
			return Result{}, ErrConflict.New("op", "MoveServerData", "reason", reason)
		}
		sys := env.System
		st, ok, err := usb.ReadState(ctx, sys.Files)
		switch {
		case err != nil:
			return Result{}, err
		case !ok:
			return refuse("this server runs from a disk")
		case st.Phase == usb.PhaseWaiting:
			return refuse("this server runs without its data, whose pool isn't there")
		case st.Pool != nil && st.Pool.Name == in.Pool && st.Pool.MountName() == in.mount():
			return Unchanged(), nil
		}
		pool, whole, err := describePool(ctx, sys, in.Pool, in.mount())
		if err != nil {
			return Result{}, err
		}
		if !whole {
			return refuse("the pool " + in.Pool + " lacks a disk")
		}
		found, err := usb.FindServer(ctx, sys, pool, path.Join(system.DataDisksDir, in.mount()))
		if err != nil {
			return Result{}, err
		}
		if found != nil && !in.Instead {
			return refuse("the pool " + in.Pool + " has the data of a server that ran from a USB stick already")
		}
		space, err := sys.Mounts.Usage(ctx, path.Join(system.DataDisksDir, in.mount()))
		if err != nil {
			return Result{}, err
		}
		need, err := usb.Need(ctx, sys, st, space.FreeBytes)
		if err != nil {
			return Result{}, err
		}
		if space.FreeBytes < need {
			return refuse(fmt.Sprintf("the pool %s has %d MB free, and the server's data needs %d MB", in.Pool, space.FreeBytes>>20, need>>20))
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "move-server-data", Target: in.Pool, Detail: "the server restarts"}
		if env.Check {
			return Changed(effect), nil
		}
		if err := usb.WritePlan(ctx, sys.Files, usb.Plan{Pool: pool, Instead: in.Instead}); err != nil {
			return Result{}, err
		}
		return Changed(effect), soon(ctx, sys, "racksail-usb-move-soon", "--no-block", "isolate", "--", usb.MoveTarget)
	},
})

// FindServer looks for the data of a server whose stick broke.
var FindServer = Register(Def[ServerDataInput, ServerOnPool]{
	Name:    "FindServer",
	Summary: "Look for another server's data on a pool",
	Description: "On a server that runs from a USB stick, says whether a pool it has mounted holds the data of a server that ran from a stick, and which: its name, the " +
		"version of Racksail it had, and when it ran last. The pool with the server's own data isn't one.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in ServerDataInput) (ServerOnPool, error) {
		own, err := dataPool(ctx, env.System)
		if err != nil || own != nil && own.MountName() == in.mount() {
			return ServerOnPool{}, err
		}
		pool, _, err := describePool(ctx, env.System, in.Pool, in.mount())
		if err != nil {
			return ServerOnPool{}, err
		}
		found, err := usb.FindServer(ctx, env.System, pool, path.Join(system.DataDisksDir, in.mount()))
		return ServerOnPool{Server: found}, err
	},
})

// ServerOnPool is the server whose data is on a pool, if any is.
type ServerOnPool struct {
	Server *usb.FoundServer `json:"server,omitempty" doc:"The server whose data is on the pool; none when there is no such data"`
}

// BringServerBack has a new stick start the server whose data is on a pool.
var BringServerBack = Register(Def[ServerDataInput, Result]{
	Name:    "BringServerBack",
	Summary: "Start the server whose data is on a pool",
	Description: "On a server that runs from a USB stick and keeps nothing yet, writes the settings of the server whose data is on a pool to the stick, and restarts a " +
		"few seconds later: as that server, with its name, network, login and data. What the server had in memory until then is gone. The pool must be mounted.",
	Effects: func(in ServerDataInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "bring-server-back", Target: in.Pool, Detail: "the server restarts"}}
	},
	Run: func(ctx context.Context, env *Env, in ServerDataInput) (Result, error) {
		refuse := func(reason string) (Result, error) {
			return Result{}, ErrConflict.New("op", "BringServerBack", "reason", reason)
		}
		sys := env.System
		st, ok, err := usb.ReadState(ctx, sys.Files)
		switch {
		case err != nil:
			return Result{}, err
		case !ok:
			return refuse("this server runs from a disk")
		case st.Phase != usb.PhaseNew:
			return refuse("this server has data of its own")
		}
		pool, _, err := describePool(ctx, sys, in.Pool, in.mount())
		if err != nil {
			return Result{}, err
		}
		at := path.Join(system.DataDisksDir, in.mount())
		found, err := usb.FindServer(ctx, sys, pool, at)
		switch {
		case err != nil:
			return Result{}, err
		case found == nil:
			return refuse("the pool " + in.Pool + " has no data of a server that ran from a USB stick")
		case found.Damaged:
			return refuse("the settings of the server whose data is on the pool " + in.Pool + " are missing or damaged")
		case found.Newer:
			return refuse("the server used Racksail " + found.Racksail + " last, and this stick has " + usb.RacksailVersion(st.Image))
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "bring-server-back", Target: in.Pool, Detail: "the server restarts"}
		if env.Check {
			return Changed(effect), nil
		}
		switch err := usb.BringBack(ctx, sys, pool, at); {
		case errors.Is(err, usb.ErrNoStick):
			return refuse("the USB stick isn't plugged in")
		case err != nil:
			return Result{}, err
		}
		return Changed(effect), soon(ctx, sys, "racksail-usb-bring-back", "reboot")
	},
})

// StickState is how a server that runs from a USB stick and its stick are
// doing.
type StickState struct {
	usb.State
	// Admin is who administers the server over SSH and at its screen.
	Admin string `json:"admin,omitempty" doc:"The login that administers the server over SSH and at its screen"`
	// Present says the stick is plugged in, and Pending that it lacks
	// settings the server has.
	Present bool `json:"present" doc:"Whether the stick is plugged in"`
	Pending bool `json:"pending" doc:"Whether the stick lacks settings the server has, which are written once it is plugged in again"`
	// Missing are the disks of the data pool that aren't there now.
	Missing []usb.PoolDisk `json:"missing,omitempty" doc:"The disks of the pool with the server's data that aren't connected now"`
	// Next is the image the next start tries.
	Next string `json:"next,omitempty" doc:"The image the next start tries, when it is another one"`
	// WentBack is the last image the server gave up on.
	WentBack *usb.WentBack `json:"wentBack,omitempty" doc:"The last image the server went back from, and why"`
}

// StickStatus reads how a server that runs from a USB stick is doing.
var StickStatus = Register(Def[Empty, StickState]{
	Name:    "StickStatus",
	Summary: "Read how the server and its USB stick are doing",
	Description: "On a server that runs from a USB stick, says which image it runs, which pool has its data and which of its disks aren't connected, whether the " +
		"stick is plugged in, and why the last move of its data failed. It doesn't read the stick itself. Every other server answers with an empty phase.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, _ Empty) (StickState, error) {
		st, ok, err := usb.ReadState(ctx, env.System.Files)
		if err != nil || !ok {
			return StickState{}, err
		}
		out := StickState{State: st, Pending: usb.Pending(ctx, env.System.Files)}
		if out.Next, _, err = usb.Next(ctx, env.System.Files); err != nil {
			return StickState{}, err
		}
		if st.Phase == usb.PhaseReady {
			rec, err := usb.ReadRecord(ctx, env.System.Files)
			if err != nil {
				return StickState{}, err
			}
			out.WentBack = rec.WentBack
		}
		if st.Pool != nil {
			disks, err := env.System.Disks.List(ctx)
			if err != nil {
				return StickState{}, err
			}
			out.Missing = st.Pool.Missing(disks)
		}
		cfg, err := usb.ReadConfig(ctx, env.System.Files)
		// A server that can't read its settings waits, and says so.
		if err != nil && st.Phase != usb.PhaseWaiting {
			return StickState{}, err
		}
		out.Admin = cfg.Admin
		stick, err := usb.Open(env.System, st.Stick)
		if err != nil {
			return StickState{}, err
		}
		out.Present = stick.Present(ctx)
		return out, nil
	},
})

// ConfirmImageInput says how the image a server tries is doing.
type ConfirmImageInput struct {
	// Problem becomes the reason when the server goes back.
	Problem string `json:"problem,omitempty" maxLength:"1000" doc:"What still speaks against the image, as the panel sees it; empty once all is well"`
}

// Validate implements Input.
func (in ConfirmImageInput) Validate() error {
	if len(in.Problem) > maxProblem {
		return fmt.Errorf("the problem is longer than %d characters", maxProblem)
	}
	return nil
}

const maxProblem = 1000

// ConfirmImage records that the image a server tries works.
var ConfirmImage = Register(Def[ConfirmImageInput, Result]{
	Name:    "ConfirmImage",
	Summary: "Confirm that a new system image works",
	Description: "On a server that runs from a USB stick and tries a new image, has the stick start that image from now on, with the one before it as the way back. " +
		"With the stick pulled out, it is told once it is plugged in again. A server that doesn't confirm its image within fifteen minutes restarts into the one before. " +
		"With a problem nothing is confirmed, and the problem is kept as the reason should it come to that.",
	Effects: func(in ConfirmImageInput) []system.Effect {
		if in.Problem != "" {
			return nil
		}
		return []system.Effect{{Type: system.EffectStorage, Action: "keep-image", Target: "usb stick"}}
	},
	Run: func(ctx context.Context, env *Env, in ConfirmImageInput) (Result, error) {
		st, ok, err := usb.ReadState(ctx, env.System.Files)
		if err != nil || !ok || !st.Trial {
			return Unchanged(), err
		}
		if in.Problem != "" {
			if env.Check {
				return Unchanged(), nil
			}
			return Unchanged(), usb.NoteProblem(ctx, env.System.Files, in.Problem)
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "keep-image", Target: st.Image}
		if env.Check {
			return Changed(effect), nil
		}
		if err := usb.ProveImage(ctx, env.System); err != nil && !errors.Is(err, usb.ErrNoStick) {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// GoBackToImage has a server start the image before the one it runs.
var GoBackToImage = Register(Def[Empty, Result]{
	Name:    "GoBackToImage",
	Summary: "Start the system image before again",
	Description: "On a server that runs from a USB stick, has the stick start the image before the one that runs, and restarts the server a few seconds later. " +
		"When that image has an earlier Racksail, the panel gets its database back as that one left it. The stick must be plugged in.",
	Effects: func(Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "start-image", Target: "usb stick", Detail: "the server restarts"}}
	},
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		refuse := func(reason string) (Result, error) {
			return Result{}, ErrConflict.New("op", "GoBackToImage", "reason", reason)
		}
		st, ok, err := usb.ReadState(ctx, env.System.Files)
		switch {
		case err != nil:
			return Result{}, err
		case !ok:
			return refuse("this server runs from a disk")
		case st.Phase != usb.PhaseReady:
			return refuse("the server has no pool with its own data")
		case st.Previous == "":
			return refuse("the stick has no image before " + st.Image)
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "start-image", Target: st.Previous, Detail: "the server restarts"}
		if env.Check {
			return Changed(effect), nil
		}
		if _, err := usb.GoBack(ctx, env.System); errors.Is(err, usb.ErrNoStick) {
			return refuse("the USB stick isn't plugged in")
		} else if err != nil {
			return Result{}, err
		}
		return Changed(effect), soon(ctx, env.System, "racksail-usb-go-back", "reboot")
	},
})

// RestartServer restarts a server that runs from a stick, which is how it
// takes a new image.
var RestartServer = Register(Def[Empty, Result]{
	Name:    "RestartServer",
	Summary: "Restart a server that runs from a USB stick",
	Description: "On a server that runs from a USB stick, restarts it a few seconds later. It tries the new image on the stick then, if there is one. " +
		"The stick must be plugged in, since the server can't start without it.",
	Effects: func(Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "reboot", Target: "machine"}}
	},
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		refuse := func(reason string) (Result, error) {
			return Result{}, ErrConflict.New("op", "RestartServer", "reason", reason)
		}
		st, ok, err := usb.ReadState(ctx, env.System.Files)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return refuse("this server runs from a disk")
		}
		if stick, err := usb.Open(env.System, st.Stick); err != nil {
			return Result{}, err
		} else if !stick.Present(ctx) {
			return refuse("the USB stick isn't plugged in")
		}
		effect := system.Effect{Type: system.EffectService, Action: "reboot", Target: "machine"}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), soon(ctx, env.System, "racksail-usb-restart", "reboot")
	},
})

// StayOnImage has the stick start the image that someone picked in its
// menu from now on.
var StayOnImage = Register(Def[Empty, Result]{
	Name:    "StayOnImage",
	Summary: "Start the running system image from now on",
	Description: "On a server that runs from a USB stick, whose image someone picked in the menu the stick starts with, has the stick start that image from now on, " +
		"with the one it starts otherwise as the way back. The panel goes on with the settings it has. The stick must be plugged in.",
	Effects: func(Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "keep-image", Target: "usb stick"}}
	},
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		st, ok, err := usb.ReadState(ctx, env.System.Files)
		if err != nil || !ok || !st.Chosen {
			return Unchanged(), err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "keep-image", Target: st.Image}
		if env.Check {
			return Changed(effect), nil
		}
		if err := usb.Stay(ctx, env.System); errors.Is(err, usb.ErrNoStick) {
			return Result{}, ErrConflict.New("op", "StayOnImage", "reason", "the USB stick isn't plugged in")
		} else if err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// StartOver has a server that waits for the pool with its data go on
// without it.
var StartOver = Register(Def[Empty, Result]{
	Name:    "StartOver",
	Summary: "Have the server forget the pool with its data",
	Description: "On a server that runs from a USB stick and started without its data, since the pool with it isn't there, takes that pool out of the settings on " +
		"the stick: the next start finds a server with its name, its network and its administrator's login, and nothing else. What is on the pool stays as it is. " +
		"The stick must be plugged in.",
	Effects: func(Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "start-over", Target: "server", Detail: "the next start is a new server's"}}
	},
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		refuse := func(reason string) (Result, error) {
			return Result{}, ErrConflict.New("op", "StartOver", "reason", reason)
		}
		st, ok, err := usb.ReadState(ctx, env.System.Files)
		switch {
		case err != nil:
			return Result{}, err
		case !ok:
			return refuse("this server runs from a disk")
		case st.Phase != usb.PhaseWaiting:
			return refuse("the server has its data")
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "start-over", Target: "server", Detail: "the next start is a new server's"}
		if env.Check {
			return Changed(effect), nil
		}
		if err := usb.StartOver(ctx, env.System); errors.Is(err, usb.ErrNoStick) {
			return refuse("the USB stick isn't plugged in")
		} else if err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// ServerLoginInput is the login of whoever administers the server.
type ServerLoginInput TargetAdmin

// Validate implements Input.
func (in ServerLoginInput) Validate() error { return TargetAdmin(in).validate() }

// SetServerLogin gives a server that runs from a USB stick a login like the
// one the installer makes on a system disk.
var SetServerLogin = Register(Def[ServerLoginInput, Result]{
	Name:    "SetServerLogin",
	Summary: "Make the login that administers the server",
	Description: "On a server that runs from a USB stick, makes the login of whoever administers it over SSH and at its screen, who may use sudo, or gives the " +
		"one it has another password and other SSH keys. The stick keeps it, so it works when the server starts without its data too. A name that another " +
		"user of the server has is refused.",
	Sensitive: true,
	Effects: func(in ServerLoginInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "set-login", Target: in.Username}}
	},
	Run: func(ctx context.Context, env *Env, in ServerLoginInput) (Result, error) {
		refuse := func(reason string) (Result, error) {
			return Result{}, ErrConflict.New("op", "SetServerLogin", "reason", reason)
		}
		sys := env.System
		st, ok, err := usb.ReadState(ctx, sys.Files)
		switch {
		case err != nil:
			return Result{}, err
		case !ok:
			return refuse("this server runs from a disk")
		case st.Phase == usb.PhaseWaiting:
			return refuse("this server runs without its data, whose pool isn't there")
		}
		user, err := sys.Users.LookupUser(ctx, in.Username)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return Result{}, err
		}
		exists := err == nil
		if exists && !slices.Contains(user.Groups, "sudo") {
			return refuse("the server has another user called " + in.Username)
		}
		effect := system.Effect{Type: system.EffectUser, Action: "set-login", Target: in.Username}
		if env.Check {
			return Changed(effect), nil
		}
		if err := makeLogin(ctx, sys, TargetAdmin(in), exists); err != nil {
			return Result{}, err
		}
		return Changed(effect), usb.SetAdmin(ctx, sys.Files, in.Username)
	},
})

// makeLogin makes the login of whoever administers the server, as the
// installer makes it on a system disk, or gives one that is there already
// the password and keys.
func makeLogin(ctx context.Context, sys *system.Backend, a TargetAdmin, exists bool) error {
	run := func(prog string, args ...string) error {
		_, err := sys.Exec.Run(ctx, system.Command{Path: prog, Args: args})
		return err
	}
	var password []string
	if a.PasswordHash != "" {
		password = []string{"--password", a.PasswordHash}
	}
	switch {
	case !exists:
		args := append([]string{"--create-home", "--shell", "/bin/bash", "--groups", adminGroups}, password...)
		if err := run(progUseradd, append(args, "--", a.Username)...); err != nil {
			return fmt.Errorf("making the login %s: %w", a.Username, err)
		}
	case password != nil:
		if err := run(progUsermod, append(password, "--", a.Username)...); err != nil {
			return fmt.Errorf("setting the password of %s: %w", a.Username, err)
		}
	}
	owner := system.Owner{User: a.Username, Group: a.Username}
	if len(a.SSHKeys) > 0 {
		dir := "/home/" + a.Username + "/.ssh"
		if err := sys.Files.Mkdir(ctx, dir, 0o700, owner); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
		if err := sys.Files.WriteFile(ctx, dir+"/authorized_keys", []byte(strings.Join(a.SSHKeys, "\n")+"\n"), 0o600, owner); err != nil {
			return err
		}
	}
	if a.PasswordHash == "" {
		return sys.Files.WriteFile(ctx, adminSudoers, keyOnlySudoers(a.Username), 0o440, system.Owner{})
	}
	if err := sys.Files.Remove(ctx, adminSudoers); err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	return nil
}

// ForgetGone drops from the ledger in the agent's state directory what
// isn't there any more on a server that runs from a USB stick and has
// started again: what was written to its memory. It is all written again
// from the panel's settings, and none of it was changed by hand. It runs
// before the agent does.
func ForgetGone(ctx context.Context, files system.Files, stateDir string) error {
	list, err := files.ReadDir(ctx, path.Join(stateDir, ledgerDir))
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range list {
		data, err := files.ReadFile(ctx, f.Path, 1<<20)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var r ledgerRecord
		if json.Unmarshal(data, &r) == nil && r.Entry.Kind == ledgerFile && usb.OnPool(r.Target) {
			continue
		}
		errs = append(errs, files.Remove(ctx, f.Path))
	}
	return errors.Join(errs...)
}
