package usb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The unit that moves a server's data, and the target the server changes to
// meanwhile, with nothing running that could write to what is copied.
const (
	MoveTarget = "racksail-usb-move.target"
	moveUnit   = "racksail-usb-move.service"
)

// planFile says where the data moves, as the agent leaves it for the unit.
const planFile = RunDir + "/move.json"

// Plan is a move of a server's data to another place: from memory to its
// first pool, or from one pool to another.
type Plan struct {
	Pool Pool `json:"pool"`
	// Instead has the data take the place of another server's there, which
	// keeps its own under another name.
	Instead bool `json:"instead,omitempty"`
}

// Errors a move stops with before anything has changed.
var (
	// ErrOtherServer says the pool has the data of a server already.
	ErrOtherServer = errors.New("the pool has the data of a server that ran from a USB stick already")
	// ErrNotNow says the server's data is nowhere it could move from.
	ErrNotNow = errors.New("the server runs without its data")
	// ErrNotWaiting says a server has its data, which it doesn't start over
	// without.
	ErrNotWaiting = errors.New("the server doesn't wait for a pool with its data")
)

// WritePlan leaves a plan for the unit that carries it out.
func WritePlan(ctx context.Context, files system.Files, p Plan) error {
	if err := p.Pool.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return files.WriteFile(ctx, planFile, append(data, '\n'), 0o600, system.Owner{})
}

// Room is the space a pool needs for a server's data besides what it takes
// already: its packages, logs and database grow.
const Room = 4 << 30

// Need returns the space a server's data needs on another pool. Counting it
// takes a while on a server with much of it, so when all of its present pool
// would fit in free, that is the answer.
func Need(ctx context.Context, sys *system.Backend, st State, free int64) (int64, error) {
	args := []string{"--summarize", "--total", "--block-size=1"}
	if st.Phase == PhaseReady {
		used, err := sys.Mounts.Usage(ctx, DataDir)
		if err != nil {
			return 0, err
		}
		if used.UsedBytes+Room <= free {
			return used.UsedBytes + Room, nil
		}
		for _, f := range folders {
			if f.Path != snapshotsDir {
				args = append(args, path.Join(DataDir, f.name()))
			}
		}
	} else {
		// What is mounted in them from elsewhere isn't in memory.
		args = append(args, "--one-file-system")
		for _, f := range folders {
			args = append(args, f.Path)
		}
	}
	// du counts what it can when a file goes away meanwhile.
	out, err := sys.Exec.Run(ctx, system.Command{Path: progDu, Args: args, Timeout: time.Hour})
	total := int64(-1)
	for line := range strings.Lines(string(out.Stdout)) {
		if n, what, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok && what == "total" {
			total, _ = strconv.ParseInt(n, 10, 64)
		}
	}
	if total < 0 {
		return 0, fmt.Errorf("counting the server's data: %w", errors.Join(err, system.ErrInvalid))
	}
	return total + Room, nil
}

// ReadConfig returns what the server knows of itself, which is nothing on a
// new one.
func ReadConfig(ctx context.Context, files system.Files) (Config, error) {
	raw, err := files.ReadFile(ctx, ConfigFile, maxSettings)
	if errors.Is(err, system.ErrNotFound) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	return ParseConfig(raw)
}

// SetAdmin notes who administers the server over SSH and at its screen, so
// that the stick keeps their login. It is there without the data pool too.
func SetAdmin(ctx context.Context, files system.Files, name string) error {
	cfg, err := ReadConfig(ctx, files)
	if err != nil || cfg.Admin == name {
		return err
	}
	cfg.Admin = name
	data, err := cfg.Encode()
	if err != nil {
		return err
	}
	if err := mkdirAll(ctx, files, ConfigDir); err != nil {
		return err
	}
	return files.WriteFile(ctx, ConfigFile, data, 0o644, system.Owner{})
}

// ChangePool changes what the server knows of its data pool, for the next
// start. The stick gets it like every other setting.
func ChangePool(ctx context.Context, files system.Files, change func(*Pool)) error {
	raw, err := files.ReadFile(ctx, ConfigFile, maxSettings)
	if err != nil {
		return err
	}
	cfg, err := ParseConfig(raw)
	if err != nil {
		return err
	}
	st, ok, err := ReadState(ctx, files)
	if err != nil {
		return err
	}
	if !ok || cfg.Pool == nil {
		return errors.New("this server has no data pool")
	}
	change(cfg.Pool)
	data, err := cfg.Encode()
	if err != nil {
		return err
	}
	if bytes.Equal(data, raw) {
		return nil
	}
	st.Pool = cfg.Pool
	return errors.Join(files.WriteFile(ctx, ConfigFile, data, 0o644, system.Owner{}), writeState(ctx, files, st))
}

// Move carries the plan out: it opens the pool the way the start will,
// copies the server's data there and writes the settings that name it to
// the stick. Nothing else may run meanwhile, and the server has to start
// again afterwards.
//
// When it fails, the server is as it was: its data stays where it is, and
// what was copied is removed. ReadState says why.
func Move(ctx context.Context, sys *system.Backend, log func(string)) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("this server doesn't run from a USB stick")
	}
	err = move(ctx, sys, st, log)
	st.MoveProblem = ""
	if err != nil {
		st.MoveProblem = err.Error()
	}
	return errors.Join(err, writeState(context.WithoutCancel(ctx), sys.Files, st))
}

func move(ctx context.Context, sys *system.Backend, st State, log func(string)) (err error) {
	raw, err := sys.Files.ReadFile(ctx, planFile, maxSettings)
	if err != nil {
		return err
	}
	var plan Plan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return fmt.Errorf("reading where the data goes: %w", err)
	}
	if st.Phase == PhaseWaiting {
		return ErrNotNow
	}
	if st.Pool != nil && st.Pool.UUID == plan.Pool.UUID {
		return fmt.Errorf("the server's data is on the pool %s already: %w", plan.Pool.Name, system.ErrExists)
	}
	if plan.Pool.Type == PoolZFS && !st.Has(LayerZFS) {
		return fmt.Errorf("the pool %s is a ZFS pool, and the image on the stick has no ZFS yet: %w", plan.Pool.Name, system.ErrInvalid)
	}
	if err := letGoOfPool(ctx, sys, plan.Pool); err != nil {
		return err
	}
	// Whatever happens, the pool is left as it was found. A server whose
	// data did move starts again, which lets go of it too.
	made, aside := false, ""
	defer func() {
		ctx := context.WithoutCancel(ctx)
		unmount(ctx, sys, next.data)
		if err != nil && made {
			dropData(ctx, sys, plan.Pool, next)
		}
		if err != nil && aside != "" {
			err = errors.Join(err, renameData(ctx, sys, plan.Pool, next, aside, ""))
		}
		unmount(ctx, sys, next.pool)
		if plan.Pool.Type == PoolZFS {
			_, _ = run(ctx, sys, progZpool, "export", "--", plan.Pool.Name)
		}
	}()
	degraded, err := openPool(ctx, sys, plan.Pool, next, PoolWait)
	if err != nil {
		return fmt.Errorf("opening the pool %s: %w", plan.Pool.Name, err)
	}
	if degraded {
		return fmt.Errorf("the pool %s lacks a disk", plan.Pool.Name)
	}
	switch err := hasData(ctx, sys, plan.Pool, next.pool); {
	case err == nil && plan.Instead:
		if aside, err = setAside(ctx, sys, plan.Pool, next); err != nil {
			return err
		}
		log("another server's data on the pool is called " + DataFolder + aside + " from now on")
	case err == nil:
		return ErrOtherServer
	case !errors.Is(err, errNoData):
		return err
	}
	if err := makeData(ctx, sys, plan.Pool, next); err != nil {
		return fmt.Errorf("making the folder %s on the pool %s: %w", DataFolder, plan.Pool.Name, err)
	}
	made = true
	if err := openData(ctx, sys, plan.Pool, next); err != nil {
		return err
	}
	log("copying the server's data to the pool " + plan.Pool.Name)
	if st.Phase == PhaseReady {
		var inside map[string][]string
		if plan.Pool.FSType == "btrfs" {
			inside = ownSubvolumes(ctx, sys)
		}
		err = copyFolders(ctx, sys, DataDir, next.data, inside, log)
	} else {
		if err = openRoot(ctx, sys); err == nil {
			err = fillFolders(ctx, sys, rootDir, next.data)
			unmount(ctx, sys, rootDir)
		}
	}
	if err != nil {
		return err
	}
	if err := keepAccounts(ctx, sys, next.data); err != nil {
		return err
	}
	if err := sys.Files.WriteFile(ctx, path.Join(next.data, seenName), []byte(st.Image+"\n"), 0o644, system.Owner{}); err != nil {
		return err
	}
	log("writing the settings to the USB stick")
	if err := moveSettings(ctx, sys, st, plan); err != nil {
		return err
	}
	if st.Phase == PhaseReady && st.Pool != nil {
		// Nothing must take the folder that stays behind for the server's.
		if _, err := setAside(ctx, sys, *st.Pool, inUse); err != nil {
			log("the old pool keeps the folder " + DataFolder + ": " + err.Error())
		}
	}
	return nil
}

// moveSettings writes settings that say where the data is now to its new
// place and to the stick, which decides where the next start looks. The
// server's own file is only right once the stick has them.
func moveSettings(ctx context.Context, sys *system.Backend, st State, plan Plan) (err error) {
	old, err := sys.Files.ReadFile(ctx, ConfigFile, maxSettings)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	was := err == nil
	var cfg Config
	if was {
		if cfg, err = ParseConfig(old); err != nil {
			return err
		}
	}
	cfg.Pool = &plan.Pool
	data, err := cfg.Encode()
	if err != nil {
		return err
	}
	if err := mkdirAll(ctx, sys.Files, ConfigDir); err != nil {
		return err
	}
	if err := sys.Files.WriteFile(ctx, ConfigFile, data, 0o644, system.Owner{}); err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		ctx := context.WithoutCancel(ctx)
		if was {
			err = errors.Join(err, sys.Files.WriteFile(ctx, ConfigFile, old, 0o644, system.Owner{}))
		} else {
			err = errors.Join(err, sys.Files.Remove(ctx, ConfigFile))
		}
	}()
	entries, err := Collect(ctx, sys.Files)
	if err != nil {
		return err
	}
	packed, err := Pack(entries)
	if err != nil {
		return err
	}
	onStick, err := readName(ctx, sys.Files)
	if err != nil {
		return err
	}
	number, _, _ := settingsNumber(onStick)
	if st.Phase == PhaseReady {
		// The pool may have settings the stick never got.
		last, _, err := newestSettings(ctx, sys.Files, path.Join(DataDir, keptSettings))
		if err != nil {
			return err
		}
		n, _, _ := settingsNumber(last)
		number = max(number, n)
	}
	name, err := keepSettings(ctx, sys, path.Join(next.data, keptSettings), number, packed)
	if err != nil {
		return err
	}
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	err = stick.PutSettings(ctx, name, packed)
	// A stick that is pulled out or breaks at the wrong moment may have them
	// all the same. If it says so, the move is done. If it can't be asked,
	// what is written to it next has to count as newer.
	_ = sys.Files.WriteFile(ctx, onStickFile, []byte(name+"\n"), 0o644, system.Owner{})
	if err != nil {
		if on, _, rerr := stick.Settings(context.WithoutCancel(ctx)); rerr == nil && on == name {
			return nil
		}
	}
	return err
}

// StartOver has a server whose data pool isn't coming back forget it: the
// next start finds a server with its name, network and login, and nothing
// else. What is on the pool stays there.
func StartOver(ctx context.Context, sys *system.Backend) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if !ok || st.Phase != PhaseWaiting {
		return ErrNotWaiting
	}
	old, err := sys.Files.ReadFile(ctx, ConfigFile, maxSettings)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	// The settings may be what is damaged.
	cfg, err := ParseConfig(old)
	if err != nil {
		cfg = Config{}
	}
	cfg.Pool = nil
	data, err := cfg.Encode()
	if err != nil {
		return err
	}
	if err := mkdirAll(ctx, sys.Files, ConfigDir); err != nil {
		return err
	}
	if err := sys.Files.WriteFile(ctx, ConfigFile, data, 0o644, system.Owner{}); err != nil {
		return err
	}
	err = putOver(ctx, sys, st)
	if err != nil && len(old) > 0 {
		err = errors.Join(err, sys.Files.WriteFile(context.WithoutCancel(ctx), ConfigFile, old, 0o644, system.Owner{}))
	}
	return err
}

// putOver writes the settings the server has now to its stick as the
// newest ones.
func putOver(ctx context.Context, sys *system.Backend, st State) error {
	entries, err := Collect(ctx, sys.Files)
	if err != nil {
		return err
	}
	packed, err := Pack(entries)
	if err != nil {
		return err
	}
	onStick, err := readName(ctx, sys.Files)
	if err != nil {
		return err
	}
	number, _, _ := settingsNumber(onStick)
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	return stick.PutSettings(ctx, Named(number+1, packed), packed)
}

// letGoOfPool unmounts what the storage module has mounted, so that the
// pool can be opened as the start will open it. What another program still
// uses stays mounted, and matters only if it is this pool.
func letGoOfPool(ctx context.Context, sys *system.Backend, p Pool) error {
	mounts, err := sys.Mounts.List(ctx)
	if err != nil {
		return err
	}
	for _, m := range slices.Backward(mounts) {
		if strings.HasPrefix(m.Target, system.DataDisksDir+"/") {
			_ = sys.Mounts.Unmount(ctx, m.Target)
		}
	}
	if p.Type == PoolMD {
		// One that was taken in read-only runs that way.
		arrays, err := sys.RAID.Arrays(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(arrays, func(a system.MDArray) bool { return a.UUID == p.Array })
		if i >= 0 && arrays[i].ReadOnly {
			return sys.RAID.SetReadOnly(ctx, arrays[i].Name, false)
		}
	}
	if p.Type != PoolZFS {
		return nil
	}
	if _, err := run(ctx, sys, progZpool, "list", "-H", "-o", "name", "--", p.Name); err != nil {
		return nil
	}
	if _, err := run(ctx, sys, progZpool, "export", "--", p.Name); err != nil {
		return fmt.Errorf("letting go of the pool %s: %w", p.Name, err)
	}
	return nil
}

// openRoot makes the system's own files reachable at rootDir, without what
// is mounted over them.
func openRoot(ctx context.Context, sys *system.Backend) error {
	if err := mkdirAll(ctx, sys.Files, rootDir); err != nil {
		return err
	}
	return mountAlone(ctx, sys, bound("/", rootDir))
}

// copyFolders copies the folders of a server's data from one pool to
// another, where the subvolumes inside them are subvolumes too. Their
// snapshots stay behind: they share what they have with the folders, and
// copied they would take all of it again, each.
func copyFolders(ctx context.Context, sys *system.Backend, from, data string, inside map[string][]string, log func(string)) error {
	for _, f := range folders {
		source := path.Join(from, f.name())
		if _, err := sys.Files.Stat(ctx, source); errors.Is(err, system.ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		to := path.Join(data, f.name())
		if err := makeFolder(ctx, sys, f, to); err != nil {
			return err
		}
		if f.Path == snapshotsDir {
			if err := sys.Files.Chmod(ctx, to, fileMode(f.Mode)); err != nil {
				return err
			}
			continue
		}
		for _, name := range inside[f.Path] {
			if err := makeSubvolume(ctx, sys, path.Join(source, name), path.Join(to, name)); err != nil {
				log("the new pool has a plain folder for " + path.Join(f.Path, name) + ": " + err.Error())
			}
		}
		// Folders that are there already get their owners, modes and times
		// from this too.
		if _, err := run(ctx, sys, progCp, "-a", "--", source+"/.", to+"/"); err != nil {
			return fmt.Errorf("copying %s: %w", f.Path, err)
		}
	}
	return nil
}

// ownSubvolumes returns the subvolumes that are in the folders of the
// server's data, by folder and from the outermost in, such as those an
// account's quota goes by. Only Btrfs has any.
func ownSubvolumes(ctx context.Context, sys *system.Backend) map[string][]string {
	all, err := sys.Btrfs.Subvolumes(ctx, PoolDir)
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, sv := range all {
		folder, name := "", ""
		for _, f := range folders {
			if sv.Path == f.Path {
				name = ""
				break
			}
			if rel, ok := strings.CutPrefix(sv.Path, f.Path+"/"); ok && len(f.Path) > len(folder) {
				folder, name = f.Path, rel
			}
		}
		if name != "" {
			out[folder] = append(out[folder], name)
		}
	}
	for _, names := range out {
		slices.Sort(names)
	}
	return out
}

// makeSubvolume makes an empty subvolume at to for what is in the one at
// from, which holds databases or disks of VMs if files in it aren't copied
// on write.
func makeSubvolume(ctx context.Context, sys *system.Backend, from, to string) error {
	if err := mkdirAll(ctx, sys.Files, path.Dir(to)); err != nil {
		return err
	}
	if err := sys.Btrfs.CreateSubvolume(ctx, to); err != nil {
		return err
	}
	flags, err := run(ctx, sys, progLsattr, "-d", "--", from)
	if err != nil {
		return err
	}
	if flags, _, _ = strings.Cut(flags, " "); strings.Contains(flags, "C") {
		return sys.Btrfs.SetNoCOW(ctx, to)
	}
	return nil
}

// dropData removes the data folder a move that failed had made.
func dropData(ctx context.Context, sys *system.Backend, p Pool, at dirs) {
	if p.Type == PoolZFS {
		_, _ = run(ctx, sys, progZfs, "destroy", "--", p.Name+zfsData)
		return
	}
	_ = removeFolder(ctx, sys, path.Join(at.pool, DataFolder))
}

// setAside gives the data folder on a pool another name, so that nothing
// takes it for the server's, and returns what the name ends in. It can be
// deleted.
func setAside(ctx context.Context, sys *system.Backend, p Pool, at dirs) (string, error) {
	end := "-" + time.Now().UTC().Format("20060102-150405")
	return end, renameData(ctx, sys, p, at, "", end)
}

// renameData changes what the name of the data folder on a pool ends in.
func renameData(ctx context.Context, sys *system.Backend, p Pool, at dirs, from, to string) error {
	if p.Type == PoolZFS {
		_, err := run(ctx, sys, progZfs, "rename", "--", p.Name+zfsData+from, p.Name+zfsData+to)
		return err
	}
	folder := path.Join(at.pool, DataFolder)
	return sys.Files.Rename(ctx, folder+from, folder+to)
}

func unmount(ctx context.Context, sys *system.Backend, at string) {
	mounts, err := sys.Mounts.List(ctx)
	if err != nil {
		return
	}
	if slices.ContainsFunc(mounts, func(m system.Mount) bool { return m.Target == at }) {
		_ = sys.Mounts.Unmount(ctx, at)
	}
}
