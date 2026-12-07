package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A mounted source is a directory on this server: the old server's disk
// or share mounted here by a person, or the disks of a server moved in,
// which the storage module mounts read-only. The agent reads it as root
// without following a link anywhere, and copies from it into a staging
// directory what a migration takes, as the migration's own user.

// MountRoots are where a mounted source's directory may be: where people
// mount disks and shares, and where the storage module mounts the disks
// it takes in, under /mnt/racksail.
var MountRoots = []string{"/mnt", "/media"}

// CheckMounted checks a directory a mounted source is read from.
func CheckMounted(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsFunc(p, unicode.IsControl) || len(p) > 4096 {
		return fmt.Errorf("%q isn't a clean absolute path", p)
	}
	if mountRoot(p) == "" {
		return fmt.Errorf("%s isn't below %s, where disks and shares are mounted", p, strings.Join(MountRoots, " or "))
	}
	return nil
}

// mountRoot is the one of MountRoots a path is below, or "".
func mountRoot(p string) string {
	for _, root := range MountRoots {
		if strings.HasPrefix(p, root+"/") {
			return root
		}
	}
	return ""
}

// openMounted opens a mounted source's directory. The disk mounted there
// is the old server's, whose links point where its owner chose, so none is
// followed on the way from where disks are mounted: a link there to /etc
// or /root would otherwise have the agent read or copy them as root.
func openMounted(ctx context.Context, env *agent.Env, root string) (system.Tree, error) {
	if err := CheckMounted(root); err != nil {
		return nil, err
	}
	return env.System.Files.Beneath(mountRoot(root)).OpenTree(ctx, root)
}

// checkRel checks a path below a mounted directory: clean and relative,
// or empty for the directory itself.
func checkRel(p string) error {
	if p == "" {
		return nil
	}
	if c, err := cleanEntry(p); err != nil || c != p {
		return fmt.Errorf("%q isn't a clean relative path", p)
	}
	return nil
}

// ListMountedInput lists a mounted directory.
type ListMountedInput struct {
	Root string `json:"root" doc:"The mounted directory"`
	Path string `json:"path,omitempty" doc:"The directory below it to list; itself when left out"`
	// Depth lists what is below the directories too, this many levels.
	Depth int `json:"depth,omitempty" minimum:"0" maximum:"64" doc:"How many levels below are listed too; none when left out"`
}

// Validate implements agent.Input.
func (in ListMountedInput) Validate() error {
	if err := CheckMounted(in.Root); err != nil {
		return err
	}
	if in.Depth < 0 || in.Depth > 64 {
		return errors.New("a listing goes up to 64 levels down")
	}
	return checkRel(in.Path)
}

// ListMountedOutput is what a mounted directory holds.
type ListMountedOutput struct {
	ListArchiveOutput
	// MountPoint says a filesystem is mounted at the directory listed.
	// Where a disk should be mounted and isn't, the directory is an empty
	// folder of the filesystem above it, which says nothing of the disk.
	MountPoint bool `json:"mountPoint,omitempty" doc:"Whether a filesystem is mounted at the directory listed"`
}

// ListMounted lists a directory mounted on this server.
var ListMounted = agent.Register(agent.Def[ListMountedInput, ListMountedOutput]{
	Name:    "migration.ListMounted",
	Summary: "List a mounted source's directory",
	Description: "Lists a directory of a source mounted on this server, such as the old server's disk, without following links, " +
		"and says whether a filesystem is mounted at it.",
	Effects: func(ListMountedInput) []system.Effect { return nil },
	Run: func(ctx context.Context, env *agent.Env, in ListMountedInput) (ListMountedOutput, error) {
		var out ListMountedOutput
		tree, err := openMounted(ctx, env, in.Root)
		if err != nil {
			return out, err
		}
		defer tree.Close()
		if mounts, err := env.System.Mounts.List(ctx); err == nil {
			dir := path.Join(in.Root, in.Path)
			out.MountPoint = slices.ContainsFunc(mounts, func(mt system.Mount) bool { return mt.Target == dir })
		}
		start := in.Path
		if start == "" {
			start = "."
		}
		var walk func(dir string, depth int) error
		walk = func(dir string, depth int) error {
			list, err := tree.ReadDir(dir)
			if err != nil {
				return err
			}
			for _, f := range list {
				if len(out.Entries) == maxListed {
					out.Truncated = true
					return errStop
				}
				name := path.Join(dir, path.Base(f.Path))
				e := entryOf(name, f)
				out.Entries = append(out.Entries, e)
				if e.Type == EntryDir && depth > 0 {
					if err := walk(name, depth-1); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := walk(start, in.Depth); err != nil && !errors.Is(err, errStop) {
			return out, err
		}
		return out, nil
	},
})

func entryOf(name string, f system.FileInfo) ArchiveEntry {
	e := ArchiveEntry{Name: name, Mode: uint32(f.Perm())}
	switch {
	case f.IsDir():
		e.Type = EntryDir
	case f.IsSymlink():
		e.Type, e.Target = EntryLink, f.Target
	case f.Mode.Type() == 0:
		e.Type, e.Size = EntryFile, f.Size
	default:
		e.Type = EntryOther
	}
	return e
}

// ReadMountedInput reads files of a mounted directory.
type ReadMountedInput struct {
	Root  string   `json:"root" doc:"The mounted directory"`
	Names []string `json:"names" minItems:"1" maxItems:"1000" doc:"The files to read, by their paths below it"`
	Max   int64    `json:"max,omitempty" minimum:"0" doc:"The most read of each file, in bytes; 8 MiB when left out"`
}

// Validate implements agent.Input.
func (in ReadMountedInput) Validate() error {
	if err := CheckMounted(in.Root); err != nil {
		return err
	}
	if len(in.Names) == 0 || len(in.Names) > 1000 {
		return errors.New("read 1 to 1000 files at a time")
	}
	for _, n := range in.Names {
		if err := checkRel(n); err != nil || n == "" {
			return fmt.Errorf("%q isn't a clean relative path", n)
		}
	}
	if in.Max < 0 || in.Max > maxArchiveRead {
		return fmt.Errorf("a file is read up to %d bytes", maxArchiveRead)
	}
	return nil
}

// ReadMounted reads files of a directory mounted on this server.
var ReadMounted = agent.Register(agent.Def[ReadMountedInput, ReadOutput]{
	Name:        "migration.ReadMounted",
	Summary:     "Read a mounted source's files",
	Description: "Reads files of a source mounted on this server, without following links.",
	Effects:     func(ReadMountedInput) []system.Effect { return nil },
	Run: func(ctx context.Context, env *agent.Env, in ReadMountedInput) (ReadOutput, error) {
		out := ReadOutput{Files: map[string][]byte{}}
		limit := in.Max
		if limit == 0 {
			limit = defaultOutput
		}
		tree, err := openMounted(ctx, env, in.Root)
		if err != nil {
			return out, err
		}
		defer tree.Close()
		budget := readBudget{out: &out}
		for _, n := range in.Names {
			// Only files are read, never through a link, and one that can't
			// fit what is left of the answer is left for the next read.
			info, err := tree.Lstat(n)
			if err != nil || info.Mode.Type() != 0 || !budget.fits(n, min(info.Size, limit)) {
				continue
			}
			r, err := tree.Open(n)
			if err != nil {
				continue
			}
			data, err := io.ReadAll(io.LimitReader(r, limit+1))
			r.Close()
			if err != nil {
				return out, err
			}
			if int64(len(data)) > limit {
				return out, fmt.Errorf("%s is larger than %d bytes", n, limit)
			}
			if budget.fits(n, int64(len(data))) {
				budget.add(n, data)
			}
		}
		return out, nil
	},
})

// CopyMountedInput copies from a mounted directory into a staging
// directory.
type CopyMountedInput struct {
	Root string `json:"root" doc:"The mounted directory"`
	// Path is the directory or file below Root; Root itself when empty.
	Path string `json:"path,omitempty" doc:"The directory or file below it; itself when left out"`
	Dest string `json:"dest" doc:"Where it goes, in a migration's staging directory"`
	// Directory mirrors a directory's contents into Dest, removing what
	// the source no longer has.
	Directory bool     `json:"directory,omitempty" doc:"Whether a directory's contents are mirrored"`
	Exclude   []string `json:"exclude,omitempty" doc:"Patterns of what is left out"`
	// MaxBytes is the room the copy has on the disk it writes to. What
	// the copies it replaces and the files it removes give back counts,
	// so a copy again may write more than this.
	MaxBytes int64 `json:"maxBytes" minimum:"1" doc:"The most the copy may add to the disk it writes to, in bytes"`
}

// Validate implements agent.Input.
func (in CopyMountedInput) Validate() error {
	if err := CheckMounted(in.Root); err != nil {
		return err
	}
	if err := checkRel(in.Path); err != nil {
		return err
	}
	if in.MaxBytes <= 0 || in.MaxBytes > MaxCopyBytes {
		return fmt.Errorf("a copy has 1 to %d bytes of room", int64(MaxCopyBytes))
	}
	if err := checkExcludes(in.Exclude); err != nil {
		return err
	}
	return checkStaging(in.Dest)
}

// CopyStats is what a copy from a mounted directory brought.
type CopyStats struct {
	Files   int64 `json:"files" doc:"Files there are"`
	Copied  int64 `json:"copied" doc:"Files copied this time, as they changed since the last"`
	Links   int64 `json:"links,omitempty" doc:"Links kept, which stay inside"`
	Bytes   int64 `json:"bytes" doc:"Bytes of the files there are"`
	Skipped int64 `json:"skipped,omitempty" doc:"What was left out: links leading outside, devices and pipes"`
}

// CopyMounted copies from a directory mounted on this server.
var CopyMounted = agent.Register(agent.Def[CopyMountedInput, CopyStats]{
	Name:    "migration.CopyMounted",
	Summary: "Copy files from a mounted source",
	Description: "Copies a directory or file of a source mounted on this server, such as the old server's disk, into a migration's staging " +
		"directory as the migration's own user, never following a link: links that stay inside are kept as links, the rest left out with " +
		"devices and pipes. Files and directories keep their permissions, as rsync's copies do, without set-ID and sticky bits and always " +
		"open to their owner. Copying again only copies what changed, brings the permissions of the rest up to date, and removes what " +
		"the source no longer has. A copy that would add more to the disk than the room it is given, with what the copies it replaced " +
		"and the files it removed gave back, stops before the file that would take it past.",
	Effects: func(in CopyMountedInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "copy", Target: in.Dest, Source: path.Join(in.Root, in.Path)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in CopyMountedInput) (CopyStats, error) {
		var st CopyStats
		if env.Check {
			return st, nil
		}
		src, err := openMounted(ctx, env, in.Root)
		if err != nil {
			return st, err
		}
		defer src.Close()
		from := in.Path
		if from == "" {
			from = "."
		}
		info, err := src.Lstat(from)
		if err != nil {
			return st, err
		}
		files := env.System.Files.Beneath(StagingRoot)
		if err := stagingParents(ctx, files, in.Dest); err != nil {
			return st, err
		}
		destDir, destName := path.Dir(in.Dest), path.Base(in.Dest)
		dst, err := files.OpenTree(ctx, destDir)
		if err != nil {
			return st, err
		}
		defer dst.Close()
		c := &mountedCopy{
			ctx: ctx, src: src, dst: dst, owner: system.Owner{User: User}, exclude: in.Exclude, st: &st,
			room: &copyRoom{room: in.MaxBytes, measure: diskUse(ctx, env, in.Dest)},
		}
		c.times, _ = dst.(system.TreeTimes)
		c.modes, _ = dst.(system.TreeModes)
		if !in.Directory {
			if info.Mode.Type() != 0 {
				return st, fmt.Errorf("%s isn't a file", path.Join(in.Root, in.Path))
			}
			return st, c.file(from, destName, info, true)
		}
		if !info.IsDir() {
			return st, fmt.Errorf("%s isn't a directory", path.Join(in.Root, in.Path))
		}
		if err := c.ensureDir(destName, dirMode(info)); err != nil {
			return st, err
		}
		if err := c.dir(from, destName, ""); err != nil {
			return st, err
		}
		return st, c.keepTime(destName, info.ModTime)
	},
})

// mountedCopy copies a mounted tree into a staging tree.
type mountedCopy struct {
	ctx      context.Context
	src, dst system.Tree
	owner    system.Owner
	exclude  []string
	room     *copyRoom
	st       *CopyStats
	// times keeps files' and directories' modification times, as rsync -a
	// does, when the staging tree can.
	times system.TreeTimes
	// modes brings the permissions of what an earlier copy made up to the
	// source's, when the staging tree can.
	modes system.TreeModes
}

// dirMode and fileMode are the permissions a copy gives what it makes:
// the source's, as rsync's --perms with --chmod=ug-s,a-t keeps them, and
// the owner's to read and write, which the migration's user is until the
// owners are kept and needs to be to copy again. A directory made 0700
// would keep out an app whose user isn't its owner, as one Docker made
// root's holding files of 99:100.
func dirMode(src system.FileInfo) fs.FileMode  { return src.Perm() | 0o700 }
func fileMode(src system.FileInfo) fs.FileMode { return src.Perm() | 0o600 }

// keepMode gives what is there the permissions the source's has now.
func (c *mountedCopy) keepMode(name string, cur system.FileInfo, perm fs.FileMode) error {
	const bits = fs.ModePerm | fs.ModeSticky | fs.ModeSetuid | fs.ModeSetgid
	if c.modes == nil || cur.Mode&bits == perm {
		return nil
	}
	return c.modes.SetMode(name, perm)
}

func (c *mountedCopy) keepTime(name string, t time.Time) error {
	if c.times == nil || t.IsZero() {
		return nil
	}
	return c.times.SetModTime(name, t)
}

// same reports whether the copy there is the source's file as it was:
// its size and time, as rsync's quick check has it, or, when the times
// aren't kept, as large and newer.
func (c *mountedCopy) same(cur, src system.FileInfo) bool {
	if cur.Mode.Type() != 0 || cur.Size != src.Size {
		return false
	}
	if c.times != nil {
		return cur.ModTime.Equal(src.ModTime)
	}
	return !cur.ModTime.Before(src.ModTime)
}

func (c *mountedCopy) ensureDir(name string, perm fs.FileMode) error {
	info, err := c.dst.Lstat(name)
	if err == nil && info.IsDir() {
		return c.keepMode(name, info, perm)
	}
	if err == nil {
		if err := c.dst.Remove(name); err != nil {
			return err
		}
	}
	if err := c.dst.Mkdir(name, perm, c.owner); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// dir mirrors the source directory from into the staging directory to;
// rel is where it is below what is copied, for the patterns.
func (c *mountedCopy) dir(from, to, rel string) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	list, err := c.src.ReadDir(from)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, f := range list {
		base := path.Base(f.Path)
		r := path.Join(rel, base)
		if excludedPath(c.exclude, r, f.IsDir()) || strings.HasPrefix(base, system.TreeTempPrefix) {
			continue
		}
		s, d := path.Join(from, base), path.Join(to, base)
		switch {
		case f.IsDir():
			keep[base] = true
			if err := c.ensureDir(d, dirMode(f)); err != nil {
				return err
			}
			if err := c.dir(s, d, r); err != nil {
				return err
			}
		case f.IsSymlink():
			if !system.LinkStaysInside(r, f.Target) {
				c.st.Skipped++
				continue
			}
			keep[base] = true
			if cur, err := c.dst.Lstat(d); err == nil && cur.IsSymlink() && cur.Target == f.Target {
				c.st.Links++
				continue
			}
			_ = c.removeAll(d)
			if err := c.dst.Symlink(f.Target, d, c.owner); err != nil {
				c.st.Skipped++
				continue
			}
			c.st.Links++
		case f.Mode.Type() == 0:
			keep[base] = true
			if err := c.file(s, d, f, false); err != nil {
				return err
			}
		default:
			c.st.Skipped++
		}
	}
	// What the source no longer has goes, as rsync's mirror does.
	have, err := c.dst.ReadDir(to)
	if err != nil {
		return err
	}
	for _, f := range have {
		if base := path.Base(f.Path); !keep[base] {
			if err := c.removeAll(path.Join(to, base)); err != nil {
				return err
			}
		}
	}
	return nil
}

// file copies one file, unless the copy there is the same.
func (c *mountedCopy) file(from, to string, info system.FileInfo, alone bool) error {
	c.st.Files++
	c.st.Bytes += info.Size
	cur, err := c.dst.Lstat(to)
	if err == nil && c.same(cur, info) {
		return c.keepMode(to, cur, fileMode(info))
	}
	// The copy there goes once the new one takes its place; anything else
	// goes first.
	var replaced int64
	if err == nil && cur.Mode.Type() == 0 {
		replaced = cur.Size
	} else if err == nil {
		if err := c.removeAll(to); err != nil {
			return err
		}
	}
	if !c.room.take(info.Size) {
		return fmt.Errorf("copying %s: %w", from, errPastRoom)
	}
	r, err := c.src.Open(from)
	if err != nil {
		c.room.give(info.Size)
		if alone {
			return err
		}
		// A file that went or can't be read is left out, as the copy of a
		// live disk finds.
		c.st.Files--
		c.st.Bytes -= info.Size
		c.st.Skipped++
		return nil
	}
	defer r.Close()
	n, err := c.dst.Create(to, r, fileMode(info), c.owner)
	if err != nil {
		return fmt.Errorf("copying %s: %w", from, err)
	}
	// A file that grew while it was read takes what it wrote.
	c.room.give(info.Size - n + replaced)
	if err := c.keepTime(to, info.ModTime); err != nil {
		return fmt.Errorf("copying %s: %w", from, err)
	}
	c.st.Copied++
	return nil
}

// removeAll removes a name of the staging tree and what is below it, and
// gives the room its files took back.
func (c *mountedCopy) removeAll(name string) error {
	info, err := c.dst.Lstat(name)
	if err != nil {
		return nil
	}
	if info.IsDir() {
		list, err := c.dst.ReadDir(name)
		if err != nil {
			return err
		}
		for _, f := range list {
			if err := c.removeAll(path.Join(name, path.Base(f.Path))); err != nil {
				return err
			}
		}
	}
	if err := c.dst.Remove(name); err != nil {
		return err
	}
	if info.Mode.Type() == 0 {
		c.room.give(info.Size)
	}
	return nil
}

// Mounted is a source's directory mounted on this server.
type Mounted struct {
	client agent.Client
	owner  store.ID
	root   string
}

// OpenMounted returns a mounted directory, once the agent finds it.
func OpenMounted(ctx context.Context, client agent.Client, owner store.ID, root string) (*Mounted, error) {
	if err := CheckMounted(root); err != nil {
		return nil, err
	}
	m := &Mounted{client: client, owner: owner, root: root}
	if _, err := ListMounted.Call(ctx, client, ListMountedInput{Root: root}, m.opts()); err != nil {
		return nil, fmt.Errorf("reading %s: %w", root, err)
	}
	return m, nil
}

// Root is the mounted directory.
func (m *Mounted) Root() string { return m.root }

func (m *Mounted) opts() agent.CallOptions { return agent.CallOptions{Owner: m.owner} }

// List returns what is in a directory below the root, "" for the root,
// and depth levels below it, and whether there is more than it lists.
func (m *Mounted) List(ctx context.Context, dir string, depth int) ([]ArchiveEntry, bool, error) {
	out, err := ListMounted.Call(ctx, m.client, ListMountedInput{Root: m.root, Path: dir, Depth: depth}, m.opts())
	return out.Entries, out.Truncated, err
}

// ListTop returns what is at the top of the root, whether there is more
// than it lists, and whether a filesystem is mounted at the root, as it
// isn't where a disk didn't mount.
func (m *Mounted) ListTop(ctx context.Context) (entries []ArchiveEntry, truncated, mountPoint bool, err error) {
	out, err := ListMounted.Call(ctx, m.client, ListMountedInput{Root: m.root}, m.opts())
	return out.Entries, out.Truncated, out.MountPoint, err
}

// ReadFiles reads files below the root, each up to max bytes (8 MiB when
// zero), by their paths; those that aren't there are left out.
func (m *Mounted) ReadFiles(ctx context.Context, max int64, names ...string) (map[string][]byte, error) {
	return readAll(names, func(batch []string) (ReadOutput, error) {
		return ReadMounted.Call(ctx, m.client, ReadMountedInput{Root: m.root, Names: batch, Max: max}, m.opts())
	})
}

// CopyMountedPath copies a directory's contents, or a file, of a
// directory mounted here into dest, in the migration's staging directory.
func CopyMountedPath(ctx context.Context, client agent.Client, owner store.ID, in CopyMountedInput) (CopyStats, error) {
	return CopyMounted.Call(ctx, client, in, agent.CallOptions{Owner: owner})
}
