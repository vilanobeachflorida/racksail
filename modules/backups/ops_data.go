package backups

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What a restore brings back takes the room it needs before any of it is in
// its place, and a shared folder can hold more than the system disk has room
// for. So data goes to the disk it belongs on from the start, into a
// directory at the top of that disk that only root can open, and is moved
// into its place from there. Every restore has one of its own in it, called
// as its directory in the staging. Data that belongs on the disk the staging
// is on is brought back to the staging, like everything else.

// mostKeptFree is the most a restore leaves free on a disk, however large
// that is.
const mostKeptFree = 10 << 30

// DataPlace is a file or a directory of a backup that goes to one of the
// server's disks for data.
type DataPlace struct {
	From string `json:"from" doc:"What is restored, at the path the backup has it at"`
	To   string `json:"to" doc:"Where it goes, below /srv/racksail or /mnt/racksail; made when missing"`
	// Owner, when set, owns everything placed.
	Owner system.Owner `json:"owner,omitzero" doc:"Who owns everything placed; each keeps the owner it had when left out"`
}

// checkData checks where a restore of data brings it back to, and the places
// it goes from there.
func checkData(target string, places []DataPlace) error {
	if err := (RestoredInput{Target: target}).Validate(); err != nil {
		return err
	}
	if path.Dir(target) != StagingDir {
		return fmt.Errorf("a restore of data has a directory of its own in %s", StagingDir)
	}
	if len(places) == 0 || len(places) > maxPaths {
		return fmt.Errorf("%d places", len(places))
	}
	for _, p := range places {
		if err := checkPath(p.From); err != nil {
			return err
		}
		if err := (PlaceInput{From: target + p.From, To: p.To, Owner: p.Owner}).Validate(); err != nil {
			return err
		}
		if !isData(p.To) || slices.Contains(strings.Split(p.To, "/"), system.RestoreDir) {
			return fmt.Errorf("%s isn't a place for data", p.To)
		}
	}
	return nil
}

// isData reports whether what goes to a path is data, which RestoreData
// brings back to the disk it goes to.
func isData(to string) bool { return underAny(to, restoreRoots) && !agent.ReachesPrivate(to) }

// DataInput brings back data of a backup.
type DataInput struct {
	Repo     Repo        `json:"repo" doc:"The repository and how to reach it"`
	Snapshot string      `json:"snapshot" doc:"The backup's ID"`
	Target   string      `json:"target" doc:"The restore's own directory in the backups' staging, which its directories on other disks are called as"`
	Places   []DataPlace `json:"places" doc:"What is restored, and where it goes"`
}

// Validate implements agent.Input.
func (in DataInput) Validate() error {
	if err := in.Repo.Validate(); err != nil {
		return err
	}
	if !snapshotIDPattern.MatchString(in.Snapshot) {
		return fmt.Errorf("snapshot %q", in.Snapshot)
	}
	return checkData(in.Target, in.Places)
}

// RestoreData brings data of a backup back to the disks it goes to.
var RestoreData = agent.Register(agent.Def[DataInput, RestoreResult]{
	Name:    "backups.RestoreData",
	Summary: "Restore data from a backup beside where it goes",
	Description: "Restores paths of a backup that go below /srv/racksail or /mnt/racksail, each to the disk it goes to: into a directory at the top of that disk " +
		"which only root can open, or into the backups' staging when that is on the same disk. Every file is read back. " +
		"What the restore writes is added up first, and it is refused when it doesn't fit on a disk with what stays free there. " +
		"PlaceData moves the data into its place from there, and ForgetRestored deletes what is left.",
	Sensitive: true,
	Effects: func(in DataInput) []system.Effect {
		var out []system.Effect
		for _, p := range in.Places {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "restore", Target: in.Target, Detail: p.From})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in DataInput) (RestoreResult, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "restore", Target: in.Target}
		if env.Check {
			return RestoreResult{Result: agent.Changed(effect)}, nil
		}
		mounts, err := env.System.Mounts.List(ctx)
		if err != nil {
			return RestoreResult{}, err
		}
		// The restore's directory in the staging is there before any other:
		// when the restore is cut off, it is what the rest is found by.
		if err := ensureDir(ctx, env.System.Files.Beneath(system.StateDir), in.Target, 0o700); err != nil {
			return RestoreResult{}, err
		}
		all := stages{env: env, mounts: mounts, name: path.Base(in.Target), make: true}
		defer all.close()
		var used []*stage
		for _, p := range in.Places {
			st, err := all.of(ctx, p.To)
			if err != nil {
				return RestoreResult{}, err
			}
			if !slices.Contains(used, st) {
				used = append(used, st)
			}
			st.include = append(st.include, p.From)
			st.takes(mounts, st.path(), p.To)
			st.takes(mounts, p.To, p.To)
		}
		run := func(st *stage, options ...string) (RestoreSummary, error) {
			return st.fill(ctx, env, RestoreInput{Repo: in.Repo, Snapshot: in.Snapshot, Include: dedupe(st.include), Foreground: true}, options...)
		}
		need := map[string]space{}
		for _, st := range used {
			sum, err := run(st, dryRun)
			if err != nil {
				return RestoreResult{}, err
			}
			taken, err := st.taken(ctx, st.name, st.include)
			if err != nil {
				return RestoreResult{}, err
			}
			at := spaceOf(mountOf(mounts, st.path()))
			for key, s := range st.spaces {
				s.bytes = need[key].bytes + sum.TotalBytes
				if key == at {
					s.bytes -= min(taken, sum.TotalBytes)
				}
				need[key] = s
			}
		}
		if err := checkRoom(ctx, env, need); err != nil {
			return RestoreResult{}, err
		}
		var res RestoreResult
		for _, st := range used {
			sum, err := run(st, "--verify")
			if err != nil {
				return RestoreResult{}, err
			}
			res.Summary.add(sum)
			// A database that is restored on its own comes with its log.
			logs, err := st.logs()
			if err != nil {
				return RestoreResult{}, err
			}
			if len(logs) > 0 {
				st.include = logs
				if sum, err = run(st, "--verify"); err != nil {
					return RestoreResult{}, err
				}
				res.Summary.add(sum)
			}
		}
		effect.DiskBytes = res.Summary.BytesRestored
		res.Result = agent.Changed(effect)
		return res, nil
	},
})

// PlaceDataInput moves the data a restore brought back into its place.
type PlaceDataInput struct {
	Target string      `json:"target" doc:"The restore's own directory in the backups' staging, as RestoreData was given it"`
	Places []DataPlace `json:"places" doc:"What was restored, and where it goes"`
	// Replace overwrites files that are there; otherwise they stay and only
	// what is missing is placed.
	Replace bool `json:"replace,omitempty" doc:"Whether files that are there are replaced; otherwise only what is missing is placed"`
}

// Validate implements agent.Input.
func (in PlaceDataInput) Validate() error { return checkData(in.Target, in.Places) }

// PlacedData is what became of one place.
type PlacedData struct {
	Held    bool  `json:"held" doc:"Whether the restore brought anything back for it"`
	Files   int64 `json:"files" doc:"Files placed"`
	Bytes   int64 `json:"bytes" doc:"Bytes placed"`
	Kept    int64 `json:"kept,omitempty" doc:"Files that were there already and stayed"`
	Skipped int64 `json:"skipped,omitempty" doc:"Links that would have pointed outside where they were placed, which were left out"`
	Logs    int64 `json:"logs,omitempty" doc:"Files of databases' logs that were there and were written for other files than those placed: gone with what was replaced, or set aside when nothing is"`
}

// PlaceDataResult is what became of what RestoreData brought back.
type PlaceDataResult struct {
	agent.Result
	Places []PlacedData `json:"places" doc:"What became of each place, in the order they were given"`
}

// PlaceData moves what RestoreData brought back into its place.
var PlaceData = agent.Register(agent.Def[PlaceDataInput, PlaceDataResult]{
	Name:    "backups.PlaceData",
	Summary: "Put restored data in place",
	Description: "Moves the files and directories RestoreData brought back to where they belong, keeping or replacing what is there, with their modes, extended attributes, access lists, " +
		"the times they last changed and their owners or the owner given. A file that can't be moved, such as one that goes to another filesystem, is copied. " +
		"Symbolic links are copied as links, never followed, and those that would point outside are left out.",
	Effects: func(in PlaceDataInput) []system.Effect {
		var out []system.Effect
		for _, p := range in.Places {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "restore", Target: p.To, Destructive: in.Replace})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in PlaceDataInput) (PlaceDataResult, error) {
		var out PlaceDataResult
		mounts, err := env.System.Mounts.List(ctx)
		if err != nil {
			return out, err
		}
		// A backup of a whole pool from before the server's own data was kept
		// out of sight there has all of it, which is in use now.
		leave, err := agent.ServersFolders(ctx, env)
		if err != nil {
			return out, err
		}
		all := stages{env: env, mounts: mounts, name: path.Base(in.Target)}
		defer all.close()
		var effects []system.Effect
		for i, p := range in.Places {
			st, err := all.of(ctx, p.To)
			if err != nil {
				return out, err
			}
			from := st.path() + p.From
			if _, err := st.stat(from); errors.Is(err, system.ErrNotFound) {
				out.Places = append(out.Places, PlacedData{})
				continue
			} else if err != nil {
				return out, err
			}
			placed := PlaceResult{}
			if !env.Check {
				// restic leaves it to the system when what it wrote reaches
				// the disk. It has to be there before it replaces anything.
				if err := st.flush(); err != nil {
					return out, err
				}
				dest, err := agent.Beneath(env, p.To, false)
				if err != nil {
					return out, err
				}
				// What another place needs as well is copied.
				again := slices.ContainsFunc(in.Places[i+1:], func(o DataPlace) bool {
					return underAny(o.From, []string{p.From}) || underAny(p.From, []string{o.From})
				})
				if err := place(ctx, st.brought, dest, placing{from: from, to: p.To, replace: in.Replace, owner: p.Owner, move: !again, leave: leave}, nil, &placed); err != nil {
					return out, err
				}
			}
			out.Places = append(out.Places, PlacedData{Held: true, Files: placed.Files, Bytes: placed.Bytes, Kept: placed.Kept, Skipped: placed.Skipped, Logs: placed.Logs})
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "restore", Target: p.To, Destructive: in.Replace, DiskBytes: placed.Bytes})
		}
		if err := all.flush(); err != nil {
			return out, err
		}
		if len(effects) > 0 {
			out.Result = agent.Changed(effects...)
		}
		return out, nil
	},
})

// stage is a directory a restore brings data back to, in one that only root
// can open, which is held open: whatever becomes of its path, what is read
// and written through it is the restore's.
type stage struct {
	brought
	name    string
	flushed bool
	// include are what is brought back to it, and spaces where that takes
	// room, by spaceOf.
	include []string
	spaces  map[string]space
}

func (st *stage) path() string { return st.dir + "/" + st.name }

// fill runs restic to restore into the stage.
func (st *stage) fill(ctx context.Context, env *agent.Env, in RestoreInput, options ...string) (RestoreSummary, error) {
	var b [16]byte
	_, _ = rand.Read(b[:])
	mark := system.TreeTempPrefix + hex.EncodeToString(b[:])
	if _, err := st.tree.Create(st.name+"/"+mark, strings.NewReader(""), 0o600, system.Owner{}); err != nil {
		return RestoreSummary{}, err
	}
	defer st.tree.Remove(st.name + "/" + mark)
	in.Target = st.path()
	u := in.run(mark, options...)
	u.Timeout = longestJob
	return runRestore(ctx, env, u)
}

// logs are where the backup would have the logs of the SQLite databases that
// were brought back as single files, which what was asked for is without.
func (st *stage) logs() ([]string, error) {
	var out []string
	for _, p := range st.include {
		name := st.name + p
		if info, err := st.tree.Lstat(name); errors.Is(err, system.ErrNotFound) || err == nil && !info.Mode.IsRegular() {
			continue
		} else if err != nil {
			return nil, err
		}
		if is, err := startsWith(st.tree, name, sqliteHeader); err != nil {
			return nil, err
		} else if !is {
			continue
		}
		for _, l := range sqliteLogs {
			if log := p + l.suffix; !slices.Contains(st.include, log) {
				out = append(out, log)
			}
		}
	}
	return out, nil
}

// flush writes what was brought back out to the disk, the first time.
func (st *stage) flush() error {
	if st.flushed {
		return nil
	}
	st.flushed = true
	if t, ok := st.tree.(system.TreeMoves); ok {
		return t.Flush()
	}
	return nil
}

// stages are the directories one restore brings data back to.
type stages struct {
	env    *agent.Env
	mounts []system.Mount
	name   string
	// make has the ones that are missing made.
	make   bool
	opened map[string]*stage
}

// of returns the stage for what goes to a path.
func (s *stages) of(ctx context.Context, to string) (*stage, error) {
	return s.at(ctx, besideOf(s.mounts, to))
}

// at returns the stage in a directory, or the one in the staging when there
// is none in it or can't be.
func (s *stages) at(ctx context.Context, dir string) (*stage, error) {
	if st, ok := s.opened[dir]; ok {
		return st, nil
	}
	st := &stage{name: s.name, spaces: map[string]space{}}
	var err error
	if dir == "" {
		st.brought, err = broughtIn(ctx, s.env.System.Files.Beneath(StagingDir), StagingDir)
	} else if st.brought, err = openBeside(ctx, s.env, dir, s.name, s.make); err != nil && ctx.Err() == nil {
		if s.make && s.env.Log != nil {
			s.env.Log.Warn("a restore can't bring data back beside where it goes", "directory", dir, "error", err)
		}
		st, err = s.at(ctx, "")
	}
	if err != nil {
		return nil, err
	}
	if s.opened == nil {
		s.opened = map[string]*stage{}
	}
	s.opened[dir] = st
	return st, nil
}

// flush writes out what was put in place from the stages.
func (s *stages) flush() error {
	var errs []error
	for _, st := range s.opened {
		if st.flushed {
			st.flushed = false
			errs = append(errs, st.flush())
		}
	}
	return errors.Join(errs...)
}

func (s *stages) close() {
	closed := map[*stage]bool{}
	for _, st := range s.opened {
		if !closed[st] {
			closed[st] = true
			st.close()
		}
	}
}

// errNotRoots is why a directory at the top of a disk isn't used.
var errNotRoots = errors.New("the directory isn't root's alone")

// openBeside opens the directory restores use at the top of a disk, with the
// one called name in it. Everyone may be allowed to write at the top of the
// disk, so a directory that isn't root's alone was put there by someone and
// is left as it is.
func openBeside(ctx context.Context, env *agent.Env, dir, name string, mk bool) (brought, error) {
	files, err := agent.Beneath(env, dir, false)
	if err != nil {
		return brought{}, err
	}
	for tries := 1; ; tries++ {
		if mk {
			if err := files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				return brought{}, err
			}
		}
		b, err := broughtIn(ctx, files, dir)
		if err != nil {
			if info, serr := files.Stat(ctx, dir); serr == nil && !info.IsDir() {
				err = errNotRoots
			}
		} else {
			if err = b.rootsAlone(); err == nil && mk {
				if err = b.tree.Mkdir(name, 0o700, system.Owner{}); errors.Is(err, system.ErrExists) {
					err = nil
				}
			}
			if err == nil {
				_, err = b.tree.Lstat(name)
			}
			if err == nil {
				return b, nil
			}
			b.close()
		}
		// Another restore that is over removes the directory once it is
		// empty, maybe just before this one's is in it.
		if !mk || !errors.Is(err, system.ErrNotFound) || tries == 5 {
			return brought{}, err
		}
	}
}

// rootsAlone fails unless only root can open the directory.
func (b brought) rootsAlone() error {
	info, err := b.tree.Lstat(".")
	if err == nil && (info.UID != 0 || info.GID != 0 || info.Perm() != 0o700) {
		err = errNotRoots
	}
	return err
}

// besideFilesystems are those that keep all a restore gives a file, and where
// moving one between directories takes no copy.
var besideFilesystems = []string{"btrfs", "ext2", "ext3", "ext4", "xfs", "zfs", "f2fs", "bcachefs", "fuse.mergerfs"}

// besideOf is the directory data that goes to a path is brought back to
// beside it, at the top of the disk the path is on, or "" when it is brought
// back to the staging: the staging is on that disk too, or there is no such
// place there.
func besideOf(mounts []system.Mount, to string) string {
	const data = "/srv/racksail"
	at, staging := mountOf(mounts, to), mountOf(mounts, StagingDir)
	if at.Source == staging.Source || !slices.Contains(besideFilesystems, at.FSType) {
		return ""
	}
	top := at.Target
	switch {
	case underAny(top, []string{data}) || strings.HasPrefix(top, system.DataDisksDir+"/"):
	case underAny(to, []string{data}):
		// The disk holds more than Racksail's data.
		top = data
	default:
		return ""
	}
	dir := top + "/" + system.RestoreDir
	if checkPlainPath(dir) != nil {
		return ""
	}
	return dir
}

// besides are the directories restores may have brought data back to on the
// disks there are.
func besides(mounts []system.Mount) []string {
	var out []string
	for _, mt := range append(slices.Clone(mounts), system.Mount{Target: "/srv/racksail"}) {
		if dir := besideOf(mounts, mt.Target); dir != "" && !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	return out
}

// removeBeside removes what the restore called name brought back to one of
// those directories, and the directory when no other restore uses it. It
// reports whether there was anything.
func removeBeside(ctx context.Context, env *agent.Env, dir, name string) (bool, error) {
	b, err := openBeside(ctx, env, dir, name, false)
	if errors.Is(err, system.ErrNotFound) || errors.Is(err, errNotRoots) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	b.close()
	if env.Check {
		return true, nil
	}
	files, err := agent.Beneath(env, dir, false)
	if err != nil {
		return false, err
	}
	if err := files.RemoveAll(ctx, dir+"/"+name); err != nil && !errors.Is(err, system.ErrNotFound) {
		return false, err
	}
	// It stays while another restore's is in it.
	_ = files.Remove(ctx, dir)
	return true, nil
}

// mountOf is the mount a path is on. Of several at the same place, the last
// one hides the others.
func mountOf(mounts []system.Mount, p string) system.Mount {
	var best system.Mount
	for _, mt := range mounts {
		if (mt.Target == "/" || underAny(p, []string{mt.Target})) && len(mt.Target) >= len(best.Target) {
			best = mt
		}
	}
	return best
}

// space is a filesystem a restore takes room on, and how much. path is what
// goes there.
type space struct {
	mount system.Mount
	path  string
	bytes int64
}

// spaceOf names what the files on a mount take room from: the same one for
// all the filesystems of a ZFS pool, and for all that is mounted of one
// Btrfs.
func spaceOf(mt system.Mount) string {
	if mt.FSType == "zfs" {
		pool, _, _ := strings.Cut(mt.Source, "/")
		return "zfs " + pool
	}
	return mt.Source
}

// takes notes that what is brought back to the stage takes room where a path
// is, for what goes to to.
func (st *stage) takes(mounts []system.Mount, p, to string) {
	mt := mountOf(mounts, p)
	if key := spaceOf(mt); st.spaces[key].path == "" {
		st.spaces[key] = space{mount: mt, path: to}
	}
}

// taken is the room that what is in a directory at some paths takes, or at all
// of them when none are given: what a restore that was cut off brought back is
// there already when it goes on.
func (b brought) taken(ctx context.Context, dir string, paths []string) (int64, error) {
	var sum int64
	var add func(name string, info system.FileInfo) error
	add = func(name string, info system.FileInfo) error {
		if info.Mode.IsRegular() {
			sum += info.Taken
		}
		if !info.IsDir() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		list, err := b.tree.ReadDir(name)
		if err != nil {
			return err
		}
		for _, e := range list {
			if err := add(name+"/"+path.Base(e.Path), e); err != nil {
				return err
			}
		}
		return nil
	}
	if len(paths) == 0 {
		paths = []string{""}
	}
	var above []string
	for _, p := range slices.SortedFunc(slices.Values(paths), byPath) {
		if underAny(p, above) {
			continue
		}
		above = []string{p}
		info, err := b.tree.Lstat(dir + p)
		if errors.Is(err, system.ErrNotFound) {
			continue
		}
		if err == nil {
			err = add(dir+p, info)
		}
		if err != nil {
			return 0, err
		}
	}
	return sum, nil
}

// checkRoom refuses a restore that doesn't fit on a filesystem with what
// stays free there, which is half of what is free where that is little. It
// goes ahead where nothing tells how much is free.
func checkRoom(ctx context.Context, env *agent.Env, need map[string]space) error {
	for _, key := range slices.Sorted(maps.Keys(need)) {
		s := need[key]
		u, err := env.System.Mounts.Usage(ctx, s.mount.Target)
		if err != nil || u.SizeBytes <= 0 {
			continue
		}
		kept := min(agent.KeptFree(u.SizeBytes), mostKeptFree, u.FreeBytes/2)
		if room := u.FreeBytes - kept; s.bytes > room {
			return ErrNoRoom.New("size", sizeText(s.bytes), "path", s.path, "room", sizeText(room), "kept", sizeText(kept))
		}
	}
	return nil
}
