package backups

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// PlaceInput puts what a restore brought back in place.
type PlaceInput struct {
	// From is what the restore brought back, a file or a directory in
	// the backups' staging.
	From string `json:"from" doc:"What a restore brought back: a file or directory in the backups' staging"`
	// To is where it goes, which is made when missing.
	To string `json:"to" doc:"Where it goes; made when missing"`
	// Replace overwrites files that are there; otherwise they stay and
	// only what is missing is placed.
	Replace bool `json:"replace,omitempty" doc:"Whether files that are there are replaced; otherwise only what is missing is placed"`
	// Owner, when set, owns everything placed, as when an account's files
	// are restored into its own directory; otherwise each keeps the owner
	// it had.
	Owner system.Owner `json:"owner,omitzero" doc:"Who owns everything placed; each keeps the owner it had when left out"`
}

// Validate implements agent.Input.
func (in PlaceInput) Validate() error {
	if !path.IsAbs(in.From) || path.Clean(in.From) != in.From || !(strings.HasPrefix(in.From, StagingDir+"/") || fromSnapshot(in.From)) {
		return fmt.Errorf("what is placed comes from %s or from a snapshot", StagingDir)
	}
	if fromSnapshot(in.From) {
		if err := agent.CheckRead(in.From); err != nil {
			return err
		}
	}
	if !path.IsAbs(in.To) || path.Clean(in.To) != in.To || in.To == "/" {
		return fmt.Errorf("%q must be an absolute, clean path", in.To)
	}
	if underAny(in.To, []string{WorkDir}) {
		return fmt.Errorf("restored data doesn't go back into the backups' own directories")
	}
	// A restore puts back what backups keep, private directories too, but
	// those only in their place, from what the restore kept aside of them,
	// and with the owners the backup holds.
	if err := agent.CheckWritePrivate(in.To); err != nil {
		return err
	}
	if agent.ReachesPrivate(in.To) {
		if _, ok := restoredFrom(in.From, in.To); !ok {
			return fmt.Errorf("%s is or holds a private directory, which goes back in its place from a restore: from %s/<restore>%s", in.To, StagingDir, in.To)
		}
		if in.Owner != (system.Owner{}) {
			return fmt.Errorf("what goes back in a private directory keeps the owner the backup holds")
		}
	}
	if in.Owner.User != "" && !userPattern.MatchString(in.Owner.User) || in.Owner.Group != "" && !userPattern.MatchString(in.Owner.Group) {
		return fmt.Errorf("owner %s:%s", in.Owner.User, in.Owner.Group)
	}
	return nil
}

// PlaceResult says what was placed.
type PlaceResult struct {
	agent.Result
	Files   int64 `json:"files" doc:"Files placed"`
	Bytes   int64 `json:"bytes" doc:"Bytes placed"`
	Kept    int64 `json:"kept,omitempty" doc:"Files that were there already and stayed"`
	Skipped int64 `json:"skipped,omitempty" doc:"Links that would have pointed outside where they were placed, which were left out"`
	Logs    int64 `json:"logs,omitempty" doc:"Files of databases' logs that were there and were written for other files than those placed: gone with what was replaced, or set aside when nothing is"`
}

// PlaceFiles copies what a restore brought back into its place, through
// trees that never follow a symbolic link, so neither the restored data
// nor what is at the destination can send a write elsewhere.
var PlaceFiles = agent.Register(agent.Def[PlaceInput, PlaceResult]{
	Name:    "backups.PlaceFiles",
	Summary: "Put restored files in place",
	Description: "Copies files and directories a restore brought back into the backups' staging to where they belong, keeping or replacing what is there, " +
		"with their modes, extended attributes, access lists, the times they last changed and their owners or the owner given. Symbolic links are copied as links, never followed, and those that would point outside are left out. " +
		"The private directories, such as the VPN's keys, go back only in their place and only from what the restore kept aside of them in the agent's own state, " +
		"with the owners and modes the backup holds: what the staging holds there is never put back.",
	Effects: func(in PlaceInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "restore", Target: in.To, Destructive: in.Replace}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PlaceInput) (PlaceResult, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "restore", Target: in.To, Destructive: in.Replace}
		src, err := placedFrom(ctx, env, in.From)
		if err != nil {
			return PlaceResult{}, err
		}
		defer src.close()
		info, err := src.stat(in.From)
		if err != nil {
			return PlaceResult{}, err
		}
		if env.Check {
			return PlaceResult{Result: agent.Changed(effect)}, nil
		}
		dest, err := agent.Beneath(env, in.To, false)
		if err != nil {
			return PlaceResult{}, err
		}
		var res PlaceResult
		// The private directories go back from what the restore kept aside,
		// after the rest.
		parts := agent.PrivateParts(in.To)
		private := func() error {
			for _, p := range parts {
				if err := placePrivate(ctx, env, src, dest, in, p, &res); err != nil {
					return err
				}
			}
			return nil
		}
		switch {
		case agent.IsPrivate(in.To):
			err = private()
		case !info.IsDir() && len(parts) > 0:
			err = fmt.Errorf("%s holds a private directory, which a file doesn't replace: %w", in.To, system.ErrInvalid)
		default:
			err = place(ctx, src, dest, placing{from: in.From, to: in.To, replace: in.Replace, owner: in.Owner}, private, &res)
		}
		if err != nil || !info.IsDir() && res.Files == 0 {
			return res, err
		}
		effect.DiskBytes = res.Bytes
		res.Result = agent.Changed(effect)
		return res, nil
	},
})

// brought is what is put in place: what a restore brought back, or what
// snapshots hold, read through the directory it is in, held open.
type brought struct {
	tree system.Tree
	dir  string
}

// broughtIn opens the directory dir of files as what is put in place.
func broughtIn(ctx context.Context, files system.Files, dir string) (brought, error) {
	tree, err := files.OpenTree(ctx, dir)
	return brought{tree: tree, dir: dir}, err
}

// placedFrom opens what PlaceFiles puts in place from: the backups' staging,
// or the snapshots on the disk the path is on.
func placedFrom(ctx context.Context, env *agent.Env, from string) (brought, error) {
	if !fromSnapshot(from) {
		return broughtIn(ctx, env.System.Files.Beneath(StagingDir), StagingDir)
	}
	files, err := agent.Beneath(env, from, true)
	if err != nil {
		return brought{}, err
	}
	const snapshots = "/.snapshots/racksail"
	return broughtIn(ctx, files, from[:strings.Index(from, snapshots+"/")]+snapshots)
}

func (b brought) close() { b.tree.Close() }

// name is what a path is called in the tree.
func (b brought) name(p string) (string, error) {
	if p == b.dir {
		return ".", nil
	}
	if name, ok := strings.CutPrefix(p, b.dir+"/"); ok {
		return name, nil
	}
	return "", fmt.Errorf("%s isn't in %s: %w", p, b.dir, system.ErrNotFound)
}

// stat describes what is at a path, itself when that is a link.
func (b brought) stat(p string) (system.FileInfo, error) {
	name, err := b.name(p)
	if err != nil {
		return system.FileInfo{}, err
	}
	return b.tree.Lstat(name)
}

// placing is what goes from where to where.
type placing struct {
	from, to string
	replace  bool
	owner    system.Owner
	// move takes the files away from where they were brought back to.
	move bool
	// leave are directories that stay as they are, whatever was brought back
	// for them.
	leave []string
}

// place puts a file or a directory in its place in dest, a view of the
// server's files. private puts the private directories in it in theirs, once
// everything else is.
func place(ctx context.Context, src brought, dest system.Files, in placing, private func() error, res *PlaceResult) error {
	name, err := src.name(in.from)
	if err != nil {
		return err
	}
	info, err := src.tree.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() && !info.Mode.IsRegular() {
		return fmt.Errorf("%s isn't a file or a directory: %w", in.from, system.ErrInvalid)
	}
	there, err := dest.Stat(ctx, in.to)
	missing := errors.Is(err, system.ErrNotFound)
	if err != nil && !missing {
		return err
	}
	if missing {
		if err := ensureAbove(ctx, dest, src, in.to, in.from, in.owner); err != nil {
			return err
		}
	}
	plan := copyPlan{to: in.to, replace: in.replace, owner: in.owner, move: in.move, skipPrivate: agent.ReachesPrivate(in.to), leave: in.leave}
	if !info.IsDir() {
		if !missing && in.replace && there.IsDir() {
			return fmt.Errorf("%s is a directory: %w", in.to, system.ErrExists)
		}
		plan.to = path.Dir(in.to)
		to, err := dest.OpenTree(ctx, plan.to)
		if err != nil {
			return err
		}
		defer to.Close()
		return plan.one(src.tree, name, to, path.Base(in.to), info, res)
	}
	empty := false
	switch {
	case missing:
		mode, owner := dirOf(in.to, info, in.owner)
		if err := dest.Mkdir(ctx, in.to, mode, owner); err != nil {
			return err
		}
	case !there.IsDir():
		return fmt.Errorf("%s isn't a directory: %w", in.to, system.ErrExists)
	default:
		// An empty directory has nothing to keep. One is there for each
		// subvolume, too, which the snapshot around it holds as an empty
		// directory: what was in it comes after what was around it.
		entries, err := dest.ReadDir(ctx, in.to)
		if err != nil {
			return err
		}
		empty = len(entries) == 0
	}
	to, err := dest.OpenTree(ctx, in.to)
	if err != nil {
		return err
	}
	defer to.Close()
	bare, err := copyTree(ctx, src.tree, name, to, ".", !missing && !empty, plan, res)
	if err != nil {
		return err
	}
	if private != nil {
		if err := private(); err != nil {
			return err
		}
	}
	if missing || empty || in.replace && !standIn(info, bare) {
		return plan.dirAs(src.tree, name, to, ".", info, missing)
	}
	return nil
}

// fromSnapshot reports whether a path is inside a snapshot Racksail took,
// on the system disk or a data disk, rather than the system's own.
func fromSnapshot(p string) bool {
	i := strings.Index(p, "/.snapshots/racksail/")
	return i >= 0 && !strings.HasPrefix(p, "/.snapshots/racksail-system")
}

// ownerOf is who owns a placed file: the owner given, or the one it had.
func ownerOf(info system.FileInfo, owner system.Owner) system.Owner {
	if owner.User != "" {
		return owner
	}
	return system.Owner{User: info.Owner, Group: info.Group}
}

// ensureAbove makes the directories missing above to, where what the source
// holds at from goes. One called as the directory from is in is that one, or
// its copy, and is made as it was. Any other gets the owner of the directory
// it is made in. With an owner given, that one owns them all.
func ensureAbove(ctx context.Context, dest system.Files, src brought, to, from string, owner system.Owner) error {
	dir := path.Dir(to)
	if info, err := dest.Stat(ctx, dir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s isn't a directory: %w", dir, system.ErrExists)
		}
		return nil
	} else if !errors.Is(err, system.ErrNotFound) {
		return err
	}
	was := ""
	if path.Base(from) == path.Base(to) {
		was = path.Dir(from)
	}
	if err := ensureAbove(ctx, dest, src, dir, was, owner); err != nil {
		return err
	}
	info, err := src.stat(was)
	if err != nil || !info.IsDir() || path.Base(was) != path.Base(dir) {
		if info, err = dest.Stat(ctx, path.Dir(dir)); err != nil {
			return err
		}
		info.Mode = fs.ModeDir | 0o755
	}
	mode, owner := dirOf(dir, info, owner)
	if err := dest.Mkdir(ctx, dir, mode, owner); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// copyPlan is how copyTree copies: where the tree it copies into is,
// whether files there are replaced, who owns what it places when not each
// its own owner, whether files are taken away from the tree they come from,
// and whether it leaves the private directories out, which go back from what
// the restore kept aside of them, and which others.
type copyPlan struct {
	to          string
	replace     bool
	owner       system.Owner
	move        bool
	skipPrivate bool
	leave       []string
}

// dirOf is the mode and owner a directory made at p gets, as info has them.
// One that goes to the owner given loses the set-group-ID bit, as the group
// it was to give to what is made in it isn't its own any more. One that
// holds a private directory is root's, whatever was restored.
func dirOf(p string, info system.FileInfo, owner system.Owner) (fs.FileMode, system.Owner) {
	mode := system.SettableMode(info.Mode, true)
	switch {
	case holdsPrivate(p):
		return mode.Perm() &^ 0o022, system.Owner{}
	case owner.User != "":
		mode &^= fs.ModeSetgid
	}
	return mode, ownerOf(info, owner)
}

// holdsPrivate reports whether there is a private directory in p. Whoever
// could change p could move that one aside and put their own in its place,
// so p stays root's.
func holdsPrivate(p string) bool { return agent.ReachesPrivate(p) && !agent.IsPrivate(p) }

// setTime says of name in a tree that it last changed when info says.
func setTime(t system.Tree, name string, info system.FileInfo) error {
	if times, ok := t.(system.TreeTimes); ok && !info.ModTime.IsZero() {
		return times.SetModTime(name, info.ModTime)
	}
	return nil
}

// keepAttrs gives name in to the extended attributes and access lists that
// src in from has, as Samba, a Mac or a person set them.
func keepAttrs(from system.Tree, src string, to system.Tree, name string) error {
	if attrs, ok := to.(system.TreeAttrs); ok {
		return attrs.CopyAttrs(from, src, name)
	}
	return nil
}

// file puts a file in its place, moving it there when the plan says so and a
// rename leads there. What is there stays unless the plan has it replaced,
// and a directory always does, as what is in it may be nowhere else.
func (plan copyPlan) file(from system.Tree, src string, to system.Tree, name string, info system.FileInfo, res *PlaceResult) error {
	if existing, err := to.Lstat(name); err == nil && (!plan.replace || existing.IsDir()) {
		res.Kept++
		return nil
	}
	owner := ownerOf(info, plan.owner)
	if moves, ok := to.(system.TreeMoves); ok && plan.move {
		err := moves.MoveFrom(from, src, name, info.Perm(), owner)
		if err == nil {
			res.Files++
			res.Bytes += info.Size
		}
		if !errors.Is(err, system.ErrOtherFilesystem) {
			return err
		}
	}
	r, err := from.Open(src)
	if err != nil {
		return err
	}
	n, err := to.Create(name, r, info.Perm(), owner)
	r.Close()
	if err != nil {
		return err
	}
	if err := errors.Join(keepAttrs(from, src, to, name), setTime(to, name, info)); err != nil {
		return err
	}
	if plan.move {
		// Its copy takes the room it had.
		if err := from.Remove(src); err != nil {
			return err
		}
	}
	res.Files++
	res.Bytes += n
	return nil
}

// dirAs finishes a directory that everything below src in from was copied
// into: it last changed when that one did, and has its attributes. One that
// wasn't made for it gets the restored one's mode, too, and its owner when
// what is placed keeps each its own.
func (plan copyPlan) dirAs(from system.Tree, src string, to system.Tree, name string, info system.FileInfo, made bool) error {
	p := path.Join(plan.to, name)
	if !made && !holdsPrivate(p) {
		if owners, ok := to.(system.TreeOwners); ok && plan.owner.User == "" {
			if err := owners.SetOwnerIDs(name, info.UID, info.GID); err != nil {
				return err
			}
		}
		if modes, ok := to.(system.TreeModes); ok {
			mode, _ := dirOf(p, info, plan.owner)
			if err := modes.SetMode(name, mode); err != nil {
				return err
			}
		}
	}
	if !holdsPrivate(p) {
		// An access list may let others than root change it.
		if err := keepAttrs(from, src, to, name); err != nil {
			return err
		}
	}
	return setTime(to, name, info)
}

// standIn reports whether a directory a backup holds, bare when nothing is
// in it, may only stand for the one there was: a Btrfs snapshot shows an
// empty directory, everyone's to open, for each subvolume inside what it was
// taken of, and backups were made from snapshots without taking those too.
// So it says nothing of whose the one that is there now is, an account's
// home say, and who may open it.
func standIn(info system.FileInfo, bare bool) bool {
	return bare && system.SettableMode(info.Mode, true) == 0o755
}

// copyTree copies what is in the directory src of from into the directory
// name of to, keeping what is there unless the plan says to replace it, and
// reports whether nothing is in src. A directory is never replaced by a file
// or a link, as what is in it may be nowhere else. used says that something
// may be in name already.
func copyTree(ctx context.Context, from system.Tree, src string, to system.Tree, name string, used bool, plan copyPlan, res *PlaceResult) (bare bool, err error) {
	entries, err := from.ReadDir(src)
	if err != nil {
		return false, err
	}
	var logs logPlan
	if used {
		there, err := to.ReadDir(name)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(entries, maybeLog) || slices.ContainsFunc(there, maybeLog) {
			if logs, err = plan.logsIn(path.Join(plan.to, name), sideOf(from, src, entries), sideOf(to, name, there)); err != nil {
				return false, err
			}
			// A disk lists what is in a directory in any order.
			slices.SortFunc(entries, func(a, b system.FileInfo) int { return strings.Compare(path.Base(a.Path), path.Base(b.Path)) })
		}
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		inner, child := path.Join(src, path.Base(e.Path)), path.Join(name, path.Base(e.Path))
		if place := path.Join(plan.to, child); plan.skipPrivate && agent.IsPrivate(place) || slices.Contains(plan.leave, place) {
			continue
		}
		if path.Base(inner) == system.RestoreDir {
			// A snapshot has what a restore was about to put in place.
			continue
		}
		switch {
		case e.IsDir():
			// What is in a directory's place and isn't one stays, or goes for
			// it.
			existing, err := to.Lstat(child)
			made := err != nil || !existing.IsDir()
			if err == nil && made {
				if !plan.replace {
					res.Kept++
					continue
				}
				if err := to.Remove(child); err != nil {
					return false, err
				}
			}
			if made {
				mode, owner := dirOf(path.Join(plan.to, child), e, plan.owner)
				if err := to.Mkdir(child, mode, owner); err != nil {
					return false, err
				}
			}
			bare, err := copyTree(ctx, from, inner, to, child, !made, plan, res)
			if err != nil {
				return false, err
			}
			if made || plan.replace && !standIn(e, bare) {
				if err := plan.dirAs(from, inner, to, child, e, made); err != nil {
					return false, err
				}
			}
		case e.IsSymlink():
			if !system.LinkStaysInside(child, e.Target) {
				res.Skipped++
				continue
			}
			if existing, err := to.Lstat(child); err == nil {
				if !plan.replace || existing.IsDir() {
					res.Kept++
					continue
				}
				if err := to.Remove(child); err != nil {
					return false, err
				}
			}
			if err := to.Symlink(e.Target, child, ownerOf(e, plan.owner)); err != nil {
				return false, err
			}
			if err := setTime(to, child, e); err != nil {
				return false, err
			}
			res.Files++
		case e.Mode.IsRegular():
			if logs.left[path.Base(inner)] {
				res.Kept++
				continue
			}
			if err := plan.clear(to, name, logs.before[path.Base(inner)], res); err != nil {
				return false, err
			}
			if err := plan.file(from, inner, to, child, e, res); err != nil {
				return false, err
			}
		default:
			res.Skipped++
		}
	}
	return len(entries) == 0, nil
}

// countingReader counts what is read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// HashInput names files whose checksums are wanted.
type HashInput struct {
	Dir   string   `json:"dir" doc:"The directory the files are in"`
	Names []string `json:"names" doc:"The files, relative to the directory"`
}

// Validate implements agent.Input.
func (in HashInput) Validate() error {
	if !path.IsAbs(in.Dir) || path.Clean(in.Dir) != in.Dir || !strings.HasPrefix(in.Dir, WorkDir+"/") {
		return fmt.Errorf("files are hashed in the backups' own directories")
	}
	if len(in.Names) > 100000 {
		return fmt.Errorf("too many files")
	}
	for _, n := range in.Names {
		if clean, err := system.TreeName(n); err != nil || clean != n || n == "." {
			return fmt.Errorf("file name %q", n)
		}
	}
	return nil
}

// FileSum is a file's checksum and size.
type FileSum struct {
	Name   string `json:"name" doc:"The file, relative to the directory"`
	SHA256 string `json:"sha256" doc:"Its SHA-256, in hex"`
	Size   int64  `json:"size" doc:"Its size, in bytes"`
}

// HashResult lists checksums.
type HashResult struct {
	Files []FileSum `json:"files" doc:"The files' checksums, in the order asked"`
}

// HashFiles reads files of the backups' own and answers with their
// checksums, as an archive's manifest lists its contents.
var HashFiles = agent.Register(agent.Def[HashInput, HashResult]{
	Name:        "backups.HashFiles",
	Summary:     "Checksum files in the backups' directories",
	Description: "Reads files in the backups' own directories, such as an archive's contents, and answers with each one's SHA-256 and size.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in HashInput) (HashResult, error) {
		t, err := env.System.Files.Beneath(system.StateDir).OpenTree(ctx, in.Dir)
		if err != nil {
			return HashResult{}, err
		}
		defer t.Close()
		out := HashResult{Files: make([]FileSum, 0, len(in.Names))}
		for _, n := range in.Names {
			info, err := t.Lstat(n)
			if err != nil {
				return HashResult{}, err
			}
			if !info.Mode.IsRegular() {
				return HashResult{}, fmt.Errorf("%s isn't a file: %w", n, system.ErrInvalid)
			}
			r, err := t.Open(n)
			if err != nil {
				return HashResult{}, err
			}
			h := sha256.New()
			size, err := io.Copy(h, r)
			r.Close()
			if err != nil {
				return HashResult{}, err
			}
			out.Files = append(out.Files, FileSum{Name: n, SHA256: hex.EncodeToString(h.Sum(nil)), Size: size})
		}
		return out, nil
	},
})

// HeldInput names places data would be put back in.
type HeldInput struct {
	Paths []string `json:"paths" doc:"The files and directories to look at, below /srv/racksail or /mnt/racksail"`
}

// maxHeld is how many places HoldsFiles looks at in one call.
const maxHeld = 500

// Validate implements agent.Input.
func (in HeldInput) Validate() error {
	if len(in.Paths) == 0 || len(in.Paths) > maxHeld {
		return fmt.Errorf("name between 1 and %d places to look at", maxHeld)
	}
	for _, p := range in.Paths {
		if err := checkPath(p); err != nil {
			return err
		}
		if !isData(p) {
			return fmt.Errorf("%s isn't data below /srv/racksail or /mnt/racksail", p)
		}
	}
	return nil
}

// HeldResult says which places have something in them.
type HeldResult struct {
	Paths []string `json:"paths,omitempty" doc:"Those of the places that are a file, or a directory with more in it than directories, however deep. What Racksail keeps for itself at the top of a storage pool doesn't count"`
}

// HoldsFiles tells which places have files in them, which a restore of a
// server leaves as they are when they are on a disk the server didn't lose.
var HoldsFiles = agent.Register(agent.Def[HeldInput, HeldResult]{
	Name:        "backups.HoldsFiles",
	Summary:     "Tell which places have files in them",
	Description: "Looks into directories below /srv/racksail and /mnt/racksail until it finds a file, and answers with those that have one. It reads no file.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in HeldInput) (HeldResult, error) {
		var out HeldResult
		for _, p := range in.Paths {
			files, err := agent.Beneath(env, p, true)
			if err != nil {
				return out, err
			}
			held, err := holdsFiles(ctx, files, p)
			if err != nil {
				return out, err
			}
			if held {
				out.Paths = append(out.Paths, p)
			}
		}
		return out, nil
	},
})

// holdsFiles reports whether something is a file, or a directory with one in
// it. What Racksail keeps for itself at the top of a storage pool is none,
// which a pool has that was only just made.
func holdsFiles(ctx context.Context, files system.Files, p string) (bool, error) {
	info, err := files.Stat(ctx, p)
	if errors.Is(err, system.ErrNotFound) {
		return false, nil
	}
	if err != nil || !info.IsDir() {
		return err == nil, err
	}
	t, err := files.OpenTree(ctx, p)
	if err != nil {
		return false, err
	}
	defer t.Close()
	for next := []string{"."}; len(next) > 0; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		dir := next[len(next)-1]
		next = next[:len(next)-1]
		entries, err := t.ReadDir(dir)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return false, err
		}
		for _, e := range entries {
			name := path.Base(e.Path)
			if dir == "." && path.Dir(p) == system.DataDisksDir && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "snapraid.")) {
				continue
			}
			if !e.IsDir() {
				return true, nil
			}
			next = append(next, path.Join(dir, name))
		}
	}
	return false, nil
}

// SecretsInput writes an archive's secrets file.
type SecretsInput struct {
	Path    string `json:"path" doc:"The secrets file, in an archive being made"`
	Content []byte `json:"content" doc:"What it holds"`
}

// Validate implements agent.Input.
func (in SecretsInput) Validate() error {
	if !path.IsAbs(in.Path) || path.Clean(in.Path) != in.Path || !strings.HasPrefix(in.Path, ArchivesDir+"/") && !strings.HasPrefix(in.Path, StagingDir+"/") {
		return fmt.Errorf("secrets files are written in archives and backups being made")
	}
	switch path.Base(in.Path) {
	case "secrets.json", "secrets.json.age":
	default:
		return fmt.Errorf("%s isn't a secrets file", in.Path)
	}
	if len(in.Content) > 64<<20 {
		return fmt.Errorf("the secrets file is too large")
	}
	return nil
}

// WriteSecrets writes the file of an archive or a backup that holds the
// secret values its items need, readable by root alone. It takes secrets,
// so the audit trail keeps no hash of what it writes.
var WriteSecrets = agent.Register(agent.Def[SecretsInput, agent.Result]{
	Name:        "backups.WriteSecrets",
	Summary:     "Write an archive's secrets",
	Description: "Writes the file beside an archive's or a backup's manifest that holds the secret values its items need, encrypted or not, readable by root alone.",
	Sensitive:   true,
	Effects: func(in SecretsInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Path}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SecretsInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.Path}
		if env.Check {
			return agent.Changed(effect), nil
		}
		files := env.System.Files.Beneath(system.StateDir)
		if err := ensureDir(ctx, files, path.Dir(in.Path), 0o700); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), files.WriteFile(ctx, in.Path, in.Content, 0o600, system.Owner{})
	},
})

// HostKeyInput names an SSH server.
type HostKeyInput struct {
	Host string `json:"host" doc:"The server's name or address"`
	Port int    `json:"port,omitempty" doc:"The SSH port; 22 when left out"`
}

// Validate implements agent.Input.
func (in HostKeyInput) Validate() error {
	if !validHost(in.Host) || strings.HasPrefix(in.Host, "-") {
		return fmt.Errorf("host %q", in.Host)
	}
	if in.Port < 0 || in.Port > 65535 {
		return fmt.Errorf("port %d", in.Port)
	}
	return nil
}

// HostKey is a key an SSH server answered with.
type HostKey struct {
	Key         string `json:"key" doc:"The key as known_hosts and the destination's hostKey take it, such as ssh-ed25519 AAAA..."`
	Type        string `json:"type" doc:"The key's type"`
	Fingerprint string `json:"fingerprint" doc:"Its SHA-256 fingerprint, as ssh shows it, to compare with what the server's owner says" example:"SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"`
}

// HostKeysResult lists a server's keys.
type HostKeysResult struct {
	Keys []HostKey `json:"keys" doc:"The keys the server answered with"`
}

// ScanHostKey asks an SSH server for its keys, so a person can check one
// and pin it in an SFTP destination.
var ScanHostKey = agent.Register(agent.Def[HostKeyInput, HostKeysResult]{
	Name:        "backups.ScanHostKey",
	Summary:     "Read an SSH server's keys",
	Description: "Asks an SSH server for its public keys with ssh-keyscan, with their fingerprints, for a person to check against what the server's owner says before an SFTP destination pins one. It changes nothing.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in HostKeyInput) (HostKeysResult, error) {
		port := in.Port
		if port == 0 {
			port = 22
		}
		out, err := env.System.Exec.Run(ctx, system.Command{
			Path: "/usr/bin/ssh-keyscan", Args: []string{"-T", "10", "-p", strconv.Itoa(port), "-t", "ed25519,ecdsa,rsa", "--", in.Host},
			Timeout: 30 * time.Second, MaxOutput: 64 << 10,
		})
		if err != nil && len(out.Stdout) == 0 {
			return HostKeysResult{}, ErrHostKey.New("host", in.Host, "reason", "it didn't answer")
		}
		keys := parseKeyscan(out.Stdout)
		if len(keys) == 0 {
			return HostKeysResult{}, ErrHostKey.New("host", in.Host, "reason", "it answered with no key")
		}
		return HostKeysResult{Keys: keys}, nil
	},
})

// parseKeyscan reads what ssh-keyscan prints: a host, a key type and the
// key, one key a line.
func parseKeyscan(out []byte) []HostKey {
	var keys []HostKey
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 || strings.HasPrefix(f[0], "#") {
			continue
		}
		key := f[1] + " " + f[2]
		if !hostKeyPattern.MatchString(key) {
			continue
		}
		fp, err := fingerprint(f[2])
		if err != nil || slices.ContainsFunc(keys, func(k HostKey) bool { return k.Key == key }) {
			continue
		}
		keys = append(keys, HostKey{Key: key, Type: f[1], Fingerprint: fp})
	}
	return keys
}

// fingerprint is an SSH key's SHA-256 fingerprint as ssh prints it.
func fingerprint(blob string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(blob)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

// ReadArchiveInput asks for files at the top of an archive, read out of it
// without unpacking anything.
type ReadArchiveInput struct {
	// Path is the archive, such as one uploaded into an account's files.
	Path   string               `json:"path" doc:"The archive's file, under /srv/racksail or /mnt/racksail"`
	Format system.ArchiveFormat `json:"format" enum:"tar,tar.gz,tar.zst" doc:"The archive's format"`
	// Names are read until each is found, or the archive ends.
	Names []string `json:"names" doc:"Files at the archive's top to read; reading stops once each of them is found"`
	// MaxRead bounds each file read, MaxBytes what the archive may unpack
	// to before reading stops, and MaxEntries how many entries it may
	// have, so an archive that expands to far more than it weighs costs
	// no more than an import could take.
	MaxRead    int64 `json:"maxRead" doc:"The most read of each file, in bytes"`
	MaxBytes   int64 `json:"maxBytes" doc:"The most the archive may unpack to before reading stops, in bytes"`
	MaxEntries int   `json:"maxEntries" doc:"The most entries read before reading stops"`
}

// Validate implements agent.Input.
func (in ReadArchiveInput) Validate() error {
	if err := checkPath(in.Path); err != nil {
		return err
	}
	if !underAny(path.Dir(in.Path), restoreRoots) {
		return fmt.Errorf("%s isn't under /srv/racksail or /mnt/racksail", in.Path)
	}
	if !in.Format.Valid() || in.Format == system.FormatZip {
		return fmt.Errorf("archive format %q", in.Format)
	}
	if len(in.Names) == 0 || len(in.Names) > 8 {
		return fmt.Errorf("name between one and eight files to read")
	}
	for _, n := range in.Names {
		if clean, err := system.CleanTreeName(n); err != nil || clean != n || n == "." || strings.Contains(n, "/") {
			return fmt.Errorf("%q isn't a name at the archive's top", n)
		}
	}
	switch {
	case in.MaxRead <= 0 || in.MaxRead > 64<<20:
		return fmt.Errorf("maxRead must be between 1 byte and 64 MiB")
	case in.MaxBytes <= 0:
		return fmt.Errorf("maxBytes must be positive")
	case in.MaxEntries <= 0 || in.MaxEntries > system.DefaultArchiveMaxEntries:
		return fmt.Errorf("maxEntries must be between 1 and %d", system.DefaultArchiveMaxEntries)
	}
	return nil
}

// ReadArchiveResult holds the files read.
type ReadArchiveResult struct {
	// Files are the files found, by name; one the archive doesn't have is
	// missing.
	Files map[string][]byte `json:"files" doc:"The files found, by name"`
	Size  int64             `json:"size" doc:"The archive's size, in bytes"`
	// TooBig says reading stopped because the archive unpacks to more
	// than MaxBytes or has more than MaxEntries entries.
	TooBig bool `json:"tooBig,omitempty" doc:"Whether reading stopped because the archive unpacks to more than maxBytes, or has more than maxEntries entries"`
}

// ReadArchive reads files at the top of an archive without unpacking it,
// such as an account archive's manifest before it is imported.
var ReadArchive = agent.Register(agent.Def[ReadArchiveInput, ReadArchiveResult]{
	Name:        "backups.ReadArchive",
	Summary:     "Read files out of an archive",
	Description: "Reads files at the top of a tar, tar.gz or tar.zst archive under /srv/racksail or /mnt/racksail without unpacking anything, stopping once it has them or the archive unpacks to more than it may.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ReadArchiveInput) (ReadArchiveResult, error) {
		root := restoreRoots[0]
		if !underAny(in.Path, restoreRoots[:1]) {
			root = restoreRoots[1]
		}
		t, err := env.System.Files.Beneath(root).OpenTree(ctx, path.Dir(in.Path))
		if err != nil {
			return ReadArchiveResult{}, err
		}
		defer t.Close()
		name := path.Base(in.Path)
		info, err := t.Lstat(name)
		if err != nil {
			return ReadArchiveResult{}, err
		}
		if !info.Mode.IsRegular() {
			return ReadArchiveResult{}, fmt.Errorf("%s isn't a file: %w", in.Path, system.ErrInvalid)
		}
		f, err := t.Open(name)
		if err != nil {
			return ReadArchiveResult{}, err
		}
		defer f.Close()
		dr, err := system.Decompress(in.Format, f)
		if err != nil {
			return ReadArchiveResult{}, fmt.Errorf("reading %s: %v: %w", in.Path, err, system.ErrInvalid)
		}
		defer dr.Close()
		out := ReadArchiveResult{Files: map[string][]byte{}, Size: info.Size}
		tr := tar.NewReader(dr)
		var total int64
		for entries := 1; len(out.Files) < len(in.Names); entries++ {
			if err := ctx.Err(); err != nil {
				return ReadArchiveResult{}, err
			}
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return ReadArchiveResult{}, fmt.Errorf("reading %s: %v: %w", in.Path, err, system.ErrInvalid)
			}
			if total += max(h.Size, 0); entries > in.MaxEntries || total > in.MaxBytes {
				out.TooBig = true
				return out, nil
			}
			n := strings.TrimPrefix(h.Name, "./")
			if h.Typeflag != tar.TypeReg || !slices.Contains(in.Names, n) {
				continue
			}
			if _, seen := out.Files[n]; seen {
				return ReadArchiveResult{}, fmt.Errorf("it holds %s twice: %w", n, system.ErrInvalid)
			}
			if h.Size > in.MaxRead {
				return ReadArchiveResult{}, fmt.Errorf("%s is larger than %d bytes: %w", n, in.MaxRead, system.ErrTooLarge)
			}
			body, err := io.ReadAll(io.LimitReader(tr, in.MaxRead))
			if err != nil {
				return ReadArchiveResult{}, fmt.Errorf("reading %s: %v: %w", in.Path, err, system.ErrInvalid)
			}
			out.Files[n] = body
		}
		return out, nil
	},
})
