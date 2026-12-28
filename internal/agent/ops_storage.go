package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// SubvolumeInput names a Btrfs subvolume to delete: one in a location
// Racksail manages, or a snapshot SnapshotPaths took of the system.
type SubvolumeInput struct {
	Path string `json:"path" doc:"Absolute path of the subvolume"`
}

// Validate implements Input.
func (in SubvolumeInput) Validate() error {
	if systemSnapshot(in.Path) {
		return nil
	}
	if err := checkWrite(in.Path); err != nil {
		return err
	}
	if isWriteRoot(in.Path) {
		return fmt.Errorf("%s is a Racksail root directory", in.Path)
	}
	return nil
}

// subvolumeView returns the view of files a subvolume is deleted through.
// Snapshots of the system are reached below their own directory, which no
// other operation reaches.
func subvolumeView(env *Env, p string) (system.Files, error) {
	if systemSnapshot(p) {
		return env.System.Files.Beneath(SystemSnapshotDir), nil
	}
	return beneath(env, p, false)
}

func isSubvolume(ctx context.Context, b system.Btrfs, p string) (bool, error) {
	svs, err := b.Subvolumes(ctx, path.Dir(p))
	if err != nil {
		return false, err
	}
	for _, sv := range svs {
		if sv.Path == p {
			return true, nil
		}
	}
	return false, nil
}

// DeleteSubvolume removes a Btrfs subvolume and everything in it.
var DeleteSubvolume = Register(Def[SubvolumeInput, Result]{
	Name:    "DeleteSubvolume",
	Summary: "Delete a Btrfs subvolume",
	Description: "Deletes a subvolume in a location Racksail manages, or a snapshot of the system that SnapshotPaths took, " +
		"with everything in it.",
	Effects: func(in SubvolumeInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "delete-subvolume", Target: in.Path, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in SubvolumeInput) (Result, error) {
		files, err := subvolumeView(env, in.Path)
		if err != nil {
			return Result{}, err
		}
		info, err := files.Stat(ctx, in.Path)
		switch {
		case errors.Is(err, system.ErrNotFound):
			return Unchanged(), nil
		case err != nil:
			return Result{}, err
		case !info.IsDir():
			return Result{}, fmt.Errorf("%s isn't a subvolume: %w", in.Path, system.ErrInvalid)
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "delete-subvolume", Target: in.Path, Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		if err := env.System.Btrfs.DeleteSubvolume(ctx, in.Path); err != nil {
			return Changed(effect), err
		}
		if systemSnapshot(in.Path) {
			// The directory of its label goes with the last snapshot in it,
			// as no other operation reaches it. Until then it isn't empty.
			_ = files.Remove(ctx, path.Dir(in.Path))
		}
		return Changed(effect), nil
	},
})

// SnapshotInput is a snapshot to take.
type SnapshotInput struct {
	Source   string `json:"source" doc:"Subvolume to snapshot"`
	Dest     string `json:"dest" doc:"Where the snapshot goes"`
	ReadOnly bool   `json:"readOnly,omitempty" doc:"Make the snapshot read-only, as backups and send need"`
}

// Validate implements Input.
func (in SnapshotInput) Validate() error {
	if err := checkRead(in.Source); err != nil {
		return err
	}
	// A snapshot holds a copy of everything in its subvolume, where the
	// file operations read it.
	if holdsPrivate(in.Source) {
		return errPrivate(in.Source)
	}
	return checkWrite(in.Dest)
}

// CreateSnapshot snapshots a subvolume. Taking a snapshot that already exists
// does nothing, so retried steps are safe.
var CreateSnapshot = Register(Def[SnapshotInput, Result]{
	Name:    "CreateSnapshot",
	Summary: "Snapshot a Btrfs subvolume",
	Effects: func(in SnapshotInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "snapshot", Target: in.Dest, Detail: in.Source}}
	},
	Run: func(ctx context.Context, env *Env, in SnapshotInput) (Result, error) {
		source, err := beneath(env, in.Source, true)
		if err != nil {
			return Result{}, err
		}
		if info, err := source.Stat(ctx, in.Source); err != nil {
			return Result{}, err
		} else if !info.IsDir() {
			return Result{}, fmt.Errorf("%s isn't a subvolume: %w", in.Source, system.ErrInvalid)
		}
		dest, err := beneath(env, in.Dest, false)
		if err != nil {
			return Result{}, err
		}
		if _, err := dest.Stat(ctx, in.Dest); err == nil {
			return Unchanged(), nil
		} else if !errors.Is(err, system.ErrNotFound) {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "snapshot", Target: in.Dest, Detail: in.Source}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.Btrfs.Snapshot(ctx, in.Source, in.Dest, in.ReadOnly)
	},
})

// SnapshotPathsInput asks for read-only snapshots of the Btrfs subvolumes
// that hold some paths, taken before a change removes data under them.
type SnapshotPathsInput struct {
	Paths []string `json:"paths" doc:"Paths a change is about to remove"`
	Label string   `json:"label" doc:"Names the directory the snapshots go in, such as the ID of the change set they protect"`
}

// maxSnapshotPaths bounds one call: an account's mailboxes alone may have
// a few thousand paths, two each.
const maxSnapshotPaths = 16384

var snapshotLabelPattern = lazyregexp.New(`^[a-z][a-z0-9_]{0,63}$`)

// Validate implements Input.
func (in SnapshotPathsInput) Validate() error {
	if len(in.Paths) == 0 || len(in.Paths) > maxSnapshotPaths {
		return fmt.Errorf("give between 1 and %d paths", maxSnapshotPaths)
	}
	for _, p := range in.Paths {
		if err := cleanAbs(p); err != nil {
			return err
		}
	}
	if !snapshotLabelPattern.MatchString(in.Label) {
		return fmt.Errorf("label %q must be lowercase letters, digits and underscores, starting with a letter", in.Label)
	}
	return nil
}

// Snapshot is a read-only snapshot of a subvolume.
type Snapshot struct {
	Source string `json:"source" doc:"The subvolume, such as /srv/racksail"`
	Path   string `json:"path" doc:"Where the snapshot is"`
	// Server is set by the panel, which keeps snapshots of several servers.
	Server string `json:"server,omitempty" doc:"The cluster server the snapshot is on, as the panel records it; empty for the panel's own server"`
}

// SnapshotResult is what SnapshotPaths took, or in check mode would take.
type SnapshotResult struct {
	Result
	Snapshots []Snapshot `json:"snapshots" doc:"The snapshots, one per subvolume"`
	// Unprotected are paths no snapshot covers whole: given ones that aren't
	// on a Btrfs filesystem Racksail manages, are snapshots themselves or
	// hold more subvolumes than one call takes, and what is below a given
	// one and can't be snapshotted, such as another filesystem.
	Unprotected []string `json:"unprotected,omitempty" doc:"Paths no snapshot covers, because they aren't on Btrfs, can't be snapshotted or hold too many subvolumes; also those below the paths given"`
	// Disks are those of the snapshots that hold what lies directly on a
	// disk, in none of its subvolumes: all of it, not only what was asked
	// for.
	Disks []string `json:"disks,omitempty" doc:"Where those of the snapshots are that hold everything lying directly on a disk, in no subvolume, rather than one subvolume"`
	// Left are the read-only subvolumes below the paths given. They are
	// snapshots or copies of others, and a snapshot of what is around them
	// shows them as empty directories.
	Left []string `json:"left,omitempty" doc:"Read-only subvolumes below the paths, such as other snapshots, which were left out"`
}

// SnapshotDir is where pre-change snapshots of the system disk's subvolumes
// that Racksail manages go, such as the accounts' area. Other Btrfs
// filesystems keep theirs in .snapshots/racksail at their mount point.
const SnapshotDir = "/.snapshots/racksail"

// SystemSnapshotDir is where snapshots of the system's own subvolumes go,
// such as the root filesystem before an upgrade. They hold everything on
// the system, root's secrets included, so only the agent reaches them: no
// operation reads, sends or copies them, and DeleteSubvolume removes them.
const SystemSnapshotDir = "/.snapshots/racksail-system"

// systemSnapshot reports whether p is a snapshot SnapshotPaths took of the
// system: SystemSnapshotDir/<label>/<name>.
func systemSnapshot(p string) bool {
	rest, ok := strings.CutPrefix(p, SystemSnapshotDir+"/")
	if !ok || cleanAbs(p) != nil {
		return false
	}
	label, name, ok := strings.Cut(rest, "/")
	return ok && snapshotLabelPattern.MatchString(label) && snapshotNamePattern.MatchString(name)
}

// snapshotNamePattern is what snapshotName makes of any subvolume's path,
// one with spaces or umlauts included.
var snapshotNamePattern = lazyregexp.New(`^[^/]{1,200}-[0-9a-f]{8}$`)

// SnapshotPaths snapshots the subvolumes that hold the given paths and those
// below them, once each, so data a change removes can be brought back. What
// lies directly on a disk is in the one all the others there are in, so its
// snapshot holds everything else that does as well.
// Snapshots of the system disk go to /.snapshots/racksail/<label>, or
// /.snapshots/racksail-system/<label> for the system's own subvolumes, others
// next to their filesystem. Taking them again does nothing, and a call that
// fails leaves none it took.
var SnapshotPaths = Register(Def[SnapshotPathsInput, SnapshotResult]{
	Name:    "SnapshotPaths",
	Summary: "Snapshot what a change is about to remove",
	Description: "Takes read-only Btrfs snapshots of the subvolumes holding the given paths and of those below them, once per subvolume, " +
		"before a risky change removes data under them. Paths that aren't on Btrfs are reported as unprotected, as are other filesystems below them. " +
		"Snapshots of the system's own subvolumes, such as the root filesystem, go where only the agent reaches them, without what is below the paths there.",
	Run: func(ctx context.Context, env *Env, in SnapshotPathsInput) (SnapshotResult, error) {
		mounts, err := env.System.Mounts.List(ctx)
		if err != nil {
			return SnapshotResult{}, err
		}
		t := snapshotTaker{
			env: env, label: in.Label, mounts: mounts, onSystemDisk: systemDiskOf(mounts),
			subvolumes: map[string][]system.Subvolume{}, tops: map[string]bool{}, taken: map[string]bool{}, out: SnapshotResult{Snapshots: []Snapshot{}},
		}
		err = t.takeAll(ctx, in.Paths)
		if err != nil {
			t.undo(context.WithoutCancel(ctx))
		}
		return t.out, err
	},
})

// maxBelow is how many subvolumes below one path a call snapshots. A path
// with more holds what a program keeps, such as the layers of containers,
// whose snapshots every hour would slow the filesystem down.
const maxBelow = 256

// localFilesystems are the types of the filesystems that keep files on this
// server's disks, unlike the kernel's own and those programs make.
var localFilesystems = []string{"ext2", "ext3", "ext4", "xfs", "zfs", "f2fs", "bcachefs", "jfs", "ntfs3", "fuseblk", "exfat", "vfat", "fuse.mergerfs"}

// snapshotTaker takes the snapshots of one call of SnapshotPaths.
type snapshotTaker struct {
	env          *Env
	label        string
	mounts       []system.Mount
	onSystemDisk func(system.Mount) bool
	// subvolumes are those that each mount asked about lists.
	subvolumes map[string][]system.Subvolume
	// tops says of each mount asked about whether its filesystem is mounted
	// there from its top.
	tops  map[string]bool
	taken map[string]bool
	// made are the snapshots this call made, rather than found.
	made []string
	out  SnapshotResult
}

func (t *snapshotTaker) takeAll(ctx context.Context, paths []string) error {
	for _, p := range paths {
		if err := t.take(ctx, p); err != nil {
			return err
		}
	}
	below, err := t.below(ctx, paths)
	if err != nil {
		return err
	}
	for _, p := range below {
		err := t.take(ctx, p)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return err
		}
		// One that went since it was listed has nothing to keep. One that
		// is there and can't be snapshotted, as while the server swaps to a
		// file in it, holds back none of the others.
		if _, serr := t.env.System.Files.Beneath("/").Stat(ctx, p); !errors.Is(serr, system.ErrNotFound) {
			t.out.Unprotected = append(t.out.Unprotected, p)
			t.warn("a subvolume below what is snapshotted can't be", "subvolume", p, "error", err)
		}
	}
	return nil
}

// take snapshots the subvolume that holds a path, once.
func (t *snapshotTaker) take(ctx context.Context, p string) error {
	mt, ok := mountOf(t.mounts, p)
	if !ok || mt.FSType != "btrfs" || inSnapshots(p) {
		t.out.Unprotected = append(t.out.Unprotected, p)
		return nil
	}
	svs, err := t.list(ctx, mt)
	if err != nil {
		return err
	}
	source := ""
	for _, sv := range svs {
		if (p == sv.Path || strings.HasPrefix(p, strings.TrimSuffix(sv.Path, "/")+"/")) && len(sv.Path) > len(source) {
			source = sv.Path
		}
	}
	onDisk := false
	if source == "" {
		if onDisk, err = t.topLevel(ctx, mt); err != nil {
			return err
		}
		if onDisk {
			source = mt.Target
		}
	}
	// A snapshot has an empty directory where another subvolume is, so what
	// lies in one that wasn't listed is as good as left out.
	if source != "" && !t.holds(ctx, source, p) {
		t.warn("what is to be snapshotted isn't in the subvolume it was found in", "path", p, "subvolume", source)
		source = ""
	}
	// A subvolume Racksail may read in full is snapshotted where
	// Racksail reads; the system's own, and those that hold a
	// private directory, are kept from the panel. A system that lies
	// directly on its disk has none.
	systemDisk := t.onSystemDisk(mt)
	sealed := source != "" && (checkRead(source) != nil || holdsPrivate(source))
	dir := path.Join(SnapshotDir, t.label)
	switch {
	case sealed && (!systemDisk || onDisk):
		source = ""
	case !systemDisk:
		dir = path.Join(mt.Target, ".snapshots", "racksail", t.label)
	case sealed:
		dir = path.Join(SystemSnapshotDir, t.label)
	}
	// Nothing can be made on a disk that is mounted read-only.
	at, _ := mountOf(t.mounts, dir)
	if source == "" || (!sealed && checkWrite(dir) != nil) || slices.Contains(at.Options, "ro") {
		t.out.Unprotected = append(t.out.Unprotected, p)
		return nil
	}
	if t.taken[source] {
		return nil
	}
	t.taken[source] = true
	dest := path.Join(dir, snapshotName(source))
	files, err := snapshotView(t.env, dest, systemDisk)
	if err != nil {
		return err
	}
	if _, err := files.Stat(ctx, dest); errors.Is(err, system.ErrNotFound) {
		if !t.env.Check {
			if err := makeSnapshotDir(ctx, files, dir, systemDisk); err != nil {
				return err
			}
			if err := t.env.System.Btrfs.Snapshot(ctx, source, dest, true); err != nil {
				return err
			}
			t.made = append(t.made, dest)
		}
		t.out.Changed = true
		t.out.Effects = append(t.out.Effects, system.Effect{Type: system.EffectStorage, Action: "snapshot", Target: dest, Detail: source})
	} else if err != nil {
		return err
	}
	t.out.Snapshots = append(t.out.Snapshots, Snapshot{Source: source, Path: dest})
	if onDisk {
		t.out.Disks = append(t.out.Disks, dest)
	}
	return nil
}

// holds reports whether a path is in a subvolume itself, rather than in one
// or on a filesystem further down. What isn't there is in none of those.
func (t *snapshotTaker) holds(ctx context.Context, subvolume, p string) bool {
	files := t.env.System.Files.Beneath("/")
	top, err := files.Stat(ctx, subvolume)
	if err != nil {
		return true
	}
	info, err := files.Stat(ctx, p)
	return err != nil || info.Dev == top.Dev
}

// topLevel reports whether a mount shows its filesystem from the top. What
// lies there is in no subvolume the filesystem lists.
func (t *snapshotTaker) topLevel(ctx context.Context, mt system.Mount) (bool, error) {
	top, ok := t.tops[mt.Target]
	if !ok {
		var err error
		if top, err = t.env.System.Btrfs.TopLevel(ctx, mt.Target); err != nil {
			return false, err
		}
		t.tops[mt.Target] = top
	}
	return top, nil
}

// list lists the subvolumes of the Btrfs filesystem of a mount. Every mount
// of a filesystem lists all of them, those it shows itself where it does.
func (t *snapshotTaker) list(ctx context.Context, mt system.Mount) ([]system.Subvolume, error) {
	if svs, ok := t.subvolumes[mt.Target]; ok {
		return svs, nil
	}
	svs, err := t.env.System.Btrfs.Subvolumes(ctx, mt.Target)
	if err != nil {
		return nil, err
	}
	t.subvolumes[mt.Target] = svs
	return svs, nil
}

// below lists the subvolumes below paths, which a snapshot of the one around
// them shows as empty directories. It notes the read-only ones as left, and
// what else is mounted there as unprotected. The system's own directories
// are the system's: what programs keep in subvolumes there, such as the
// machines and containers in /var/lib, is no part of a snapshot of it.
func (t *snapshotTaker) below(ctx context.Context, paths []string) ([]string, error) {
	given, above := map[string]bool{}, map[string]bool{}
	for _, p := range paths {
		if checkRead(p) == nil && !inSnapshots(p) {
			given[p] = true
		}
		for d := p; d != "/"; d = path.Dir(d) {
			above[d] = true
		}
	}
	// within is the closest path given that p is below.
	within := func(p string) string {
		for p != "/" {
			if p = path.Dir(p); given[p] {
				return p
			}
		}
		return ""
	}
	// The mounts that matter are those a path is on and those below one.
	on := map[string]system.Mount{}
	for p := range given {
		if mt, ok := mountOf(t.mounts, p); ok && mt.FSType == "btrfs" {
			on[mt.Target] = mt
		}
	}
	var others []string
	for _, mt := range t.mounts {
		switch {
		case within(mt.Target) == "":
		case mt.FSType == "btrfs":
			others = append(others, mt.Target)
			on[mt.Target] = mt
		case slices.Contains(localFilesystems, mt.FSType):
			others = append(others, mt.Target)
		}
	}
	found := map[string][]string{}
	seen := map[string]bool{}
	for _, at := range slices.Sorted(maps.Keys(on)) {
		svs, err := t.list(ctx, on[at])
		if err != nil {
			return nil, err
		}
		for _, sv := range svs {
			in := within(sv.Path)
			if in == "" || seen[sv.Path] {
				continue
			}
			seen[sv.Path] = true
			switch {
			case given[sv.Path]:
			case !sv.ReadOnly && !inSnapshots(sv.Path):
				found[in] = append(found[in], sv.Path)
			case !above[sv.Path]:
				t.out.Left = append(t.out.Left, sv.Path)
			}
		}
	}
	// A mount that is no subvolume is another filesystem, or a directory
	// from elsewhere.
	for _, p := range others {
		if !seen[p] && !given[p] && !slices.Contains(t.out.Unprotected, p) {
			t.out.Unprotected = append(t.out.Unprotected, p)
		}
	}
	var out []string
	for _, in := range slices.Sorted(maps.Keys(found)) {
		if len(found[in]) > maxBelow {
			if !slices.Contains(t.out.Unprotected, in) {
				t.out.Unprotected = append(t.out.Unprotected, in)
			}
			continue
		}
		out = append(out, found[in]...)
	}
	slices.Sort(out)
	slices.Sort(t.out.Left)
	return out, nil
}

// undo deletes the snapshots a call that failed made, which nothing would
// know of.
func (t *snapshotTaker) undo(ctx context.Context) {
	for _, p := range t.made {
		if err := t.env.System.Btrfs.DeleteSubvolume(ctx, p); err != nil {
			t.warn("deleting a snapshot of a call that failed", "path", p, "error", err)
		}
	}
	t.out = SnapshotResult{}
}

func (t *snapshotTaker) warn(msg string, args ...any) {
	if t.env.Log != nil {
		t.env.Log.Warn(msg, args...)
	}
}

// inSnapshots reports whether p is in or is a directory snapshots are kept
// in.
func inSnapshots(p string) bool { return strings.Contains(p+"/", "/.snapshots/") }

// systemDiskOf tells the mounts of the disk with the system from others. A
// server that runs from a USB stick has none: its pool with the server's own
// data takes that place, but for where everything else on the pool shows.
func systemDiskOf(mounts []system.Mount) func(system.Mount) bool {
	var root, data string
	for _, m := range mounts {
		switch m.Target {
		case "/":
			root = m.Source
		case usb.PoolDir:
			data = m.Source
		}
	}
	return func(m system.Mount) bool {
		return m.Source == root || data != "" && m.Source == data && !strings.HasPrefix(m.Target, system.DataDisksDir+"/")
	}
}

// snapshotView returns the view of files below which a snapshot goes. On
// the system disk the agent picks every directory on the way, so they are
// reached from / without following links.
func snapshotView(env *Env, dest string, systemDisk bool) (system.Files, error) {
	if systemDisk {
		return env.System.Files.Beneath("/"), nil
	}
	return beneath(env, dest, false)
}

// mountOf returns the mount a path is on: the deepest mount point above it.
func mountOf(mounts []system.Mount, p string) (system.Mount, bool) {
	var best system.Mount
	found := false
	for _, m := range mounts {
		if (m.Target == "/" || p == m.Target || strings.HasPrefix(p, m.Target+"/")) && (!found || len(m.Target) > len(best.Target)) {
			best, found = m, true
		}
	}
	return best, found
}

// SnapshotOf is the name a snapshot of the subvolume at source has in the
// directory of its label, as SnapshotPaths names it, so what reads
// snapshots back finds the one of a path.
func SnapshotOf(source string) string { return snapshotName(source) }

// maxSnapshotName leaves room for the hash after a subvolume's path in the
// 255 bytes a name may have.
const maxSnapshotName = 200

// snapshotName names the snapshot of a subvolume after its path, such as
// srv-racksail-abdff825 for /srv/racksail and root-8a5edab2 for /. The hash
// of the path keeps names apart that would otherwise read the same, such as
// those of /srv/a-b and /srv/a/b, however many calls the snapshots of one
// label take.
func snapshotName(source string) string {
	name := strings.ReplaceAll(strings.Trim(source, "/"), "/", "-")
	if name == "" {
		name = "root"
	}
	if len(name) > maxSnapshotName {
		name = strings.ToValidUTF8(name[:maxSnapshotName], "")
	}
	sum := sha256.Sum256([]byte(source))
	return name + "-" + hex.EncodeToString(sum[:4])
}

// makeSnapshotDir creates the directory snapshots go in, readable by root
// only: a snapshot holds a copy of everything in its subvolume. f is a view
// below the directory's managed root, or below / on the system disk, where
// the agent creates whatever is missing on the way.
func makeSnapshotDir(ctx context.Context, f system.Files, dir string, systemDisk bool) error {
	var missing []string
	for d := dir; d != "/" && (systemDisk || checkWrite(d) == nil); d = path.Dir(d) {
		if _, err := f.Stat(ctx, d); err == nil {
			break
		} else if !errors.Is(err, system.ErrNotFound) {
			return err
		}
		missing = append([]string{d}, missing...)
	}
	for _, d := range missing {
		if err := f.Mkdir(ctx, d, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
	}
	return nil
}

// MountPointInput names a mounted filesystem.
type MountPointInput struct {
	Mount string `json:"mount" doc:"Where the filesystem is mounted"`
}

// Validate implements Input.
func (in MountPointInput) Validate() error { return cleanAbs(in.Mount) }

// SubvolumeList lists subvolumes.
type SubvolumeList struct {
	Subvolumes []system.Subvolume `json:"subvolumes"`
}

// ListSubvolumes lists the subvolumes of a Btrfs filesystem.
var ListSubvolumes = Register(Def[MountPointInput, SubvolumeList]{
	Name:     "ListSubvolumes",
	Summary:  "List Btrfs subvolumes",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in MountPointInput) (SubvolumeList, error) {
		svs, err := env.System.Btrfs.Subvolumes(ctx, in.Mount)
		if svs == nil {
			svs = []system.Subvolume{}
		}
		return SubvolumeList{Subvolumes: svs}, err
	},
})

// FilesystemUsage reports the space use of a Btrfs filesystem.
var FilesystemUsage = Register(Def[MountPointInput, system.FilesystemUsage]{
	Name:     "FilesystemUsage",
	Summary:  "Report the space use of a filesystem",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in MountPointInput) (system.FilesystemUsage, error) {
		return env.System.Btrfs.Usage(ctx, in.Mount)
	},
})

var devicePattern = lazyregexp.New(`^/dev/(disk/by-id/)?[A-Za-z0-9][A-Za-z0-9_.:-]*$`)

func checkDevicePath(dev string) error {
	if !devicePattern.MatchString(dev) || strings.Contains(dev, "..") {
		return fmt.Errorf("device %q", dev)
	}
	return nil
}

// ScrubStatus reports the progress of a scrub.
var ScrubStatus = Register(Def[MountPointInput, system.ScrubStatus]{
	Name:     "ScrubStatus",
	Summary:  "Report scrub progress",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in MountPointInput) (system.ScrubStatus, error) {
		return env.System.Btrfs.ScrubStatus(ctx, in.Mount)
	},
})

// MountInput is a filesystem to mount.
type MountInput struct {
	Mount system.Mount `json:"mount"`
}

// Validate implements Input.
func (in MountInput) Validate() error {
	if err := checkMountPoint(in.Mount.Target); err != nil {
		return err
	}
	_, err := system.CheckMount(in.Mount)
	return err
}

// checkMountPoint validates where a filesystem is mounted: a directory right
// below the data disks' location, or the accounts' area itself, never the
// platform's state. Mount points are kept where no operation can put a
// symbolic link, since mount and systemd follow one at a mount point:
// nothing but the agent writes in /, /mnt or /srv, and in the data disks'
// location only directories are made.
func checkMountPoint(p string) error {
	if err := cleanAbs(p); err != nil {
		return err
	}
	if p == accountsArea || (path.Dir(p) == system.DataDisksDir && mountNamePattern.MatchString(path.Base(p))) {
		return nil
	}
	return fmt.Errorf("filesystems are mounted at %s/<name> or at %s, not at %s", system.DataDisksDir, accountsArea, p)
}

var mountNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// mountPointParent reports whether p is the directory mount points are made
// in, where only directories may be made.
func mountPointParent(p string) bool { return p == system.DataDisksDir }

// checkDataDevice checks the device a mount names against the machine.
// Mount points are also where file operations write, so whatever a mount
// brings there becomes theirs to change: only a data disk may come, never
// the system disk, nor a filesystem that is only mounted somewhere else,
// where it would be someone else's. The device must be a disk or partition of
// the inventory, off the system disk, with nothing such as RAID or LVM built
// on it, and hold the filesystem the mount names. It returns the kernel paths
// of the devices holding the filesystem, as the mount table shows them. In check
// mode an earlier step may still create the partition or the filesystem,
// so only what is already there is checked.
func checkDataDevice(ctx context.Context, sys *system.Backend, m system.Mount, check bool) ([]string, error) {
	disks, err := sys.Disks.List(ctx)
	if err != nil {
		return nil, err
	}
	dev, ok := system.FindDevice(disks, m.Source)
	if !ok {
		if arr, found, err := findArray(ctx, sys, m.Source); err != nil {
			return nil, err
		} else if found {
			return checkArrayDevice(ctx, sys, disks, arr, m.Target)
		}
		if volumes, err := findCrypt(ctx, sys, m.Source); err != nil {
			return nil, err
		} else if len(volumes) > 0 {
			return checkCryptVolumes(ctx, sys, disks, volumes, m, check)
		}
		if check {
			return nil, checkPlannedDevice(disks, m.Source)
		}
		return nil, fmt.Errorf("%s isn't a disk or partition of this server: %w", m.Source, system.ErrNotFound)
	}
	switch {
	case dev.Disk.System:
		return nil, fmt.Errorf("%s is on %s, the disk the system runs from: %w", m.Source, dev.Disk.Path, system.ErrInvalid)
	case dev.Partition == nil && len(dev.Disk.Partitions) > 0:
		return nil, fmt.Errorf("%s has partitions; mount one of them: %w", m.Source, system.ErrInvalid)
	case len(dev.Holders()) > 0:
		return nil, fmt.Errorf("%s is in use by %s: %w", m.Source, strings.Join(dev.Holders(), ", "), system.ErrExists)
	case dev.FSType() != m.FSType && !(check && dev.FSType() == ""):
		fstype := dev.FSType()
		if fstype == "" {
			fstype = "no filesystem"
		}
		return nil, fmt.Errorf("%s holds %s, not %s: %w", m.Source, fstype, m.FSType, system.ErrInvalid)
	}
	mounts, err := sys.Mounts.List(ctx)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, d := range system.FilesystemDevices(disks, dev) {
		if d.Disk.System {
			return nil, fmt.Errorf("%s shares its filesystem with %s, on the disk the system runs from: %w", m.Source, d.Path(), system.ErrInvalid)
		}
		if len(d.Holders()) > 0 {
			return nil, fmt.Errorf("%s shares its filesystem with %s, which is in use by %s: %w", m.Source, d.Path(), strings.Join(d.Holders(), ", "), system.ErrExists)
		}
		if at := mountedElsewhere(append(mountedAt(mounts, d.Path()), d.MountPoints()...), m.Target); at != "" {
			return nil, fmt.Errorf("%s is already mounted at %s: %w", m.Source, at, system.ErrExists)
		}
		paths = append(paths, d.Path())
	}
	return paths, nil
}

// mountedAt lists where the mount table has a device.
func mountedAt(mounts []system.Mount, device string) []string {
	var out []string
	for _, mt := range mounts {
		if mt.Source == device {
			out = append(out, mt.Target)
		}
	}
	return out
}

// mountedElsewhere returns which of the mount points of a device keeps it from
// being mounted at target, or "". Once it is mounted there, folders of it may
// be mounted in other places as well, by an administrator say. Those that
// apps, SFTP logins and VMs have mounted never count: they are of what was
// mounted at target when they started. Without a target every mount counts,
// as whoever uses the device would lose it.
func mountedElsewhere(at []string, target string) string {
	if target != "" && slices.Contains(at, target) {
		return ""
	}
	i := slices.IndexFunc(at, func(p string) bool { return target == "" || !system.IsSecondMountPoint(p) })
	if i < 0 {
		return ""
	}
	return at[i]
}

// checkPlannedDevice checks, in check mode, a device that isn't there yet,
// such as the first partition of a disk an earlier step partitions: as far
// as its name tells, it must not be on the system disk.
func checkPlannedDevice(disks []system.Disk, source string) error {
	for _, d := range disks {
		if d.ByID != "" && strings.HasPrefix(source, d.ByID+"-part") && d.System {
			return fmt.Errorf("%s is on %s, the disk the system runs from: %w", source, d.Path, system.ErrInvalid)
		}
	}
	return nil
}

// EnsureMounted mounts a filesystem at runtime. Mounts that survive reboots
// are .mount units installed with EnsureUnit.
var EnsureMounted = Register(Def[MountInput, Result]{
	Name:    "EnsureMounted",
	Summary: "Mount a filesystem",
	Description: "Mounts a data disk at " + system.DataDisksDir + "/<name> or over the accounts' area, always with nosuid and nodev, " +
		"so nothing on it runs with privileges it brought along. The disk is named by its link under /dev/disk; the system disk, " +
		"a disk with RAID or LVM on it and a filesystem that is mounted somewhere else and not there are refused, as is a mount point " +
		"that is a symbolic link.",
	Effects: func(in MountInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "mount", Target: in.Mount.Target, Detail: in.Mount.Source}}
	},
	Run: func(ctx context.Context, env *Env, in MountInput) (Result, error) {
		mount, err := system.CheckMount(in.Mount)
		if err != nil {
			return Result{}, err
		}
		if err := checkNoSymlinks(ctx, env, mount.Target); err != nil {
			return Result{}, err
		}
		devices, err := checkDataDevice(ctx, env.System, mount, env.Check)
		if err != nil {
			return Result{}, err
		}
		mounts, err := env.System.Mounts.List(ctx)
		if err != nil {
			return Result{}, err
		}
		for _, m := range mounts {
			if m.Target == mount.Target {
				if slices.Contains(devices, m.Source) && m.FSType == mount.FSType {
					return Unchanged(), nil
				}
				return Result{}, fmt.Errorf("%s is already mounted from %s: %w", m.Target, m.Source, system.ErrExists)
			}
		}
		var effects []system.Effect
		if mount.FSType == "btrfs" {
			// The operations that manage a Btrfs pool run the btrfs tools, which a
			// disk brought from another machine doesn't bring along, so it gets
			// them with its first mount, as a disk formatted here does.
			pkg, err := ensurePackage(ctx, env, "btrfs-progs")
			if err != nil {
				return Result{}, err
			}
			effects = append(effects, pkg...)
		}
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "mount", Target: mount.Target, Detail: mount.Source})
		if env.Check {
			return Changed(effects...), nil
		}
		return Changed(effects...), env.System.Mounts.Mount(ctx, mount)
	},
})

// UnmountInput names a mount point.
type UnmountInput struct {
	Target string `json:"target" doc:"Mount point"`
}

// Validate implements Input.
func (in UnmountInput) Validate() error { return checkMountPoint(in.Target) }

// Unmount unmounts a data disk Racksail mounted.
var Unmount = Register(Def[UnmountInput, Result]{
	Name:        "Unmount",
	Summary:     "Unmount a filesystem",
	Description: "Unmounts a data disk mounted at " + system.DataDisksDir + "/<name> or over the accounts' area. Filesystems of the system disk stay where they are.",
	Effects: func(in UnmountInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "unmount", Target: in.Target}}
	},
	Run: func(ctx context.Context, env *Env, in UnmountInput) (Result, error) {
		mounts, err := env.System.Mounts.List(ctx)
		if err != nil {
			return Result{}, err
		}
		i := slices.IndexFunc(mounts, func(m system.Mount) bool { return m.Target == in.Target })
		if i < 0 {
			return Unchanged(), nil
		}
		disks, err := env.System.Disks.List(ctx)
		if err != nil {
			return Result{}, err
		}
		if dev, ok := system.FindDevice(disks, mounts[i].Source); ok && dev.Disk.System {
			return Result{}, fmt.Errorf("%s holds the system disk's %s: %w", in.Target, mounts[i].Source, system.ErrInvalid)
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "unmount", Target: in.Target}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.Mounts.Unmount(ctx, in.Target)
	},
})

// MountList lists mounted filesystems.
type MountList struct {
	Mounts []system.Mount `json:"mounts"`
}

// ListMounts lists mounted filesystems.
var ListMounts = Register(Def[Empty, MountList]{
	Name:     "ListMounts",
	Summary:  "List mounted filesystems",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, _ Empty) (MountList, error) {
		mounts, err := env.System.Mounts.List(ctx)
		if mounts == nil {
			mounts = []system.Mount{}
		}
		return MountList{Mounts: mounts}, err
	},
})

// DiskList lists disks.
type DiskList struct {
	Disks []system.Disk `json:"disks"`
}

// ListDisks lists block devices with their partitions.
var ListDisks = Register(Def[Empty, DiskList]{
	Name:     "ListDisks",
	Summary:  "List disks",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, _ Empty) (DiskList, error) {
		disks, err := env.System.Disks.List(ctx)
		if disks == nil {
			disks = []system.Disk{}
		}
		return DiskList{Disks: disks}, err
	},
})

// DiskInput names a disk.
type DiskInput struct {
	Name string `json:"name" doc:"Kernel name, such as sda or nvme0n1"`
}

var diskNamePattern = lazyregexp.New(`^[a-z][a-z0-9]{1,31}$`)

// Validate implements Input.
func (in DiskInput) Validate() error {
	if !diskNamePattern.MatchString(in.Name) {
		return fmt.Errorf("disk name %q", in.Name)
	}
	return nil
}

// smartPackage provides smartctl, which Debian 13 doesn't install by
// default.
const smartPackage = "smartmontools"

// DiskHealth reads a disk's SMART report. A read changes nothing, so it
// doesn't install smartmontools itself; it says that it's missing, and a
// self-test installs it.
var DiskHealth = Register(Def[DiskInput, system.SMARTReport]{
	Name:    "DiskHealth",
	Summary: "Read a disk's health",
	Description: "Reads a disk's SMART report with smartctl, from smartmontools, which Debian doesn't install by default: " +
		"StartDiskSelfTest installs it the first time, and until then the report is refused as not found.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in DiskInput) (system.SMARTReport, error) {
		installed, err := env.System.Packages.Installed(ctx, smartPackage)
		if err != nil {
			return system.SMARTReport{}, err
		}
		if len(installed) == 0 {
			return system.SMARTReport{}, ErrNotFound.New("op", "DiskHealth", "reason", "smartmontools isn't installed, which a disk self-test installs")
		}
		return env.System.Disks.SMART(ctx, in.Name)
	},
})

// SelfTestInput starts a SMART self-test.
type SelfTestInput struct {
	Name string `json:"name" doc:"Kernel name of the disk"`
	Long bool   `json:"long,omitempty" doc:"Run the long test, which takes hours"`
}

// Validate implements Input.
func (in SelfTestInput) Validate() error { return DiskInput{Name: in.Name}.Validate() }

// StartDiskSelfTest starts a SMART self-test, as burn-in and health checks
// do, installing smartmontools the first time.
var StartDiskSelfTest = Register(Def[SelfTestInput, Result]{
	Name:        "StartDiskSelfTest",
	Summary:     "Start a disk self-test",
	Description: "Starts a disk's short or long SMART self-test with smartctl, installing smartmontools first when it isn't there.",
	Effects: func(in SelfTestInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "self-test", Target: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in SelfTestInput) (Result, error) {
		pkg, err := ensurePackage(ctx, env, smartPackage)
		if err != nil {
			return Result{}, err
		}
		effects := append(pkg, system.Effect{Type: system.EffectStorage, Action: "self-test", Target: in.Name})
		if env.Check {
			return Changed(effects...), nil
		}
		return Changed(effects...), env.System.Disks.SelfTest(ctx, in.Name, in.Long)
	},
})

// kernelDevice returns the kernel's path of a device named by a link under
// /dev/disk, as Btrfs lists its devices, or dev itself when the inventory
// doesn't know it.
func kernelDevice(ctx context.Context, sys *system.Backend, dev string) string {
	disks, err := sys.Disks.List(ctx)
	if err != nil {
		return dev
	}
	if d, ok := system.FindDevice(disks, dev); ok {
		return d.Path()
	}
	if volumes, err := findCrypt(ctx, sys, dev); err == nil && len(volumes) == 1 {
		return volumes[0].Volume.Path
	}
	return dev
}

// deviceUnused refuses devices that hold the system, are mounted, carry a
// RAID array, LVM or an encrypted volume, or belong to a mounted filesystem
// (members of a multi-device Btrfs pool share its UUID), so destructive disk
// operations can only hit spare disks. A whole disk is in use when any of
// its partitions is.
func deviceUnused(ctx context.Context, sys *system.Backend, device string) error {
	disks, err := sys.Disks.List(ctx)
	if err != nil {
		return err
	}
	found, ok := system.FindDevice(disks, device)
	if !ok {
		if arr, isArray, err := findArray(ctx, sys, device); err != nil {
			return err
		} else if isArray {
			_, err := checkArrayDevice(ctx, sys, disks, arr, "")
			return err
		}
		if volumes, err := findCrypt(ctx, sys, device); err != nil {
			return err
		} else if len(volumes) == 1 {
			return cryptVolumeUnused(ctx, sys, disks, volumes[0])
		}
		return fmt.Errorf("device %s: %w", device, system.ErrNotFound)
	}
	if found.Disk.System {
		return fmt.Errorf("%s holds the running system: %w", found.Disk.Path, system.ErrExists)
	}
	if found.FSType() == "zfs_member" {
		if pool, err := zpoolHolding(ctx, sys, disks, found.Path()); err != nil {
			return err
		} else if pool != "" {
			return fmt.Errorf("%s is in use by the ZFS pool %s: %w", found.Path(), pool, system.ErrExists)
		}
	}
	mountedUUIDs := map[string]bool{}
	for _, d := range disks {
		all := []system.BlockDevice{{Disk: d}}
		for i := range d.Partitions {
			all = append(all, system.BlockDevice{Disk: d, Partition: &d.Partitions[i]})
		}
		for _, x := range all {
			if len(x.MountPoints()) > 0 && x.UUID() != "" {
				mountedUUIDs[strings.ToLower(x.UUID())] = true
			}
		}
	}
	own := []system.BlockDevice{found}
	if found.Partition == nil {
		for i := range found.Disk.Partitions {
			own = append(own, system.BlockDevice{Disk: found.Disk, Partition: &found.Disk.Partitions[i]})
		}
	}
	for _, x := range own {
		switch {
		case len(x.MountPoints()) > 0:
			return fmt.Errorf("%s is mounted at %s: %w", x.Path(), strings.Join(x.MountPoints(), ", "), system.ErrExists)
		case len(x.Holders()) > 0:
			return fmt.Errorf("%s is in use by %s: %w", x.Path(), strings.Join(x.Holders(), ", "), system.ErrExists)
		case x.UUID() != "" && mountedUUIDs[strings.ToLower(x.UUID())]:
			return fmt.Errorf("%s belongs to a mounted filesystem: %w", x.Path(), system.ErrExists)
		}
	}
	return nil
}

// DeviceInput names a block device.
type DeviceInput struct {
	Device string `json:"device" doc:"Block device, such as /dev/sdb"`
}

// Validate implements Input.
func (in DeviceInput) Validate() error { return checkDevicePath(in.Device) }

// WipeDevice removes every filesystem and partition signature from a spare
// device.
var WipeDevice = Register(Def[DeviceInput, Result]{
	Name:    "WipeDevice",
	Summary: "Wipe a disk",
	Effects: func(in DeviceInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "wipe", Target: in.Device, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in DeviceInput) (Result, error) {
		if err := deviceUnused(ctx, env.System, in.Device); err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "wipe", Target: in.Device, Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.Disks.Wipe(ctx, in.Device)
	},
})

// PartitionInput is a partition table to write.
type PartitionInput struct {
	Disk       string                 `json:"disk" doc:"Kernel name of the disk"`
	Partitions []system.PartitionSpec `json:"partitions"`
}

// Validate implements Input.
func (in PartitionInput) Validate() error {
	if err := (DiskInput{Name: in.Disk}).Validate(); err != nil {
		return err
	}
	if len(in.Partitions) == 0 || len(in.Partitions) > 16 {
		return fmt.Errorf("give between 1 and 16 partitions")
	}
	return nil
}

// PartitionDisk writes a new GPT partition table to a spare disk.
var PartitionDisk = Register(Def[PartitionInput, Result]{
	Name:    "PartitionDisk",
	Summary: "Partition a disk",
	Effects: func(in PartitionInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "partition", Target: in.Disk, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in PartitionInput) (Result, error) {
		if err := deviceUnused(ctx, env.System, "/dev/"+in.Disk); err != nil {
			return Result{}, err
		}
		// Debian 13 installs gdisk, which provides sgdisk, only on demand.
		pkg, err := ensurePackage(ctx, env, "gdisk")
		if err != nil {
			return Result{}, err
		}
		effects := append(pkg, system.Effect{Type: system.EffectStorage, Action: "partition", Target: in.Disk, Destructive: true})
		if env.Check {
			return Changed(effects...), nil
		}
		return Changed(effects...), env.System.Disks.Partition(ctx, in.Disk, in.Partitions)
	},
})

// formatPackages are the packages that provide the mkfs tools Debian 13
// doesn't install by default: btrfs-progs only comes with a system installed
// on Btrfs, and is no more than a recommendation of Racksail's own package.
// e2fsprogs is always there, and mkswap comes with util-linux.
var formatPackages = map[string]string{"btrfs": "btrfs-progs", "xfs": "xfsprogs", "vfat": "dosfstools"}

// FormatInput is a filesystem to create.
type FormatInput struct {
	Spec system.FormatSpec `json:"spec"`
}

// Validate implements Input.
func (in FormatInput) Validate() error {
	if len(in.Spec.Devices) == 0 {
		return fmt.Errorf("no devices given")
	}
	for _, d := range in.Spec.Devices {
		if err := checkDevicePath(d); err != nil {
			return err
		}
	}
	switch in.Spec.Type {
	case "btrfs", "ext4", "xfs", "vfat", "swap":
	default:
		return fmt.Errorf("filesystem type %q", in.Spec.Type)
	}
	return nil
}

// FormatDevice creates a filesystem on spare devices.
var FormatDevice = Register(Def[FormatInput, Result]{
	Name:    "FormatDevice",
	Summary: "Create a filesystem",
	Effects: func(in FormatInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "format", Target: strings.Join(in.Spec.Devices, ","), Detail: in.Spec.Type, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in FormatInput) (Result, error) {
		for _, d := range in.Spec.Devices {
			if err := deviceUnused(ctx, env.System, d); err != nil {
				return Result{}, err
			}
		}
		var effects []system.Effect
		if pkgName, ok := formatPackages[in.Spec.Type]; ok {
			pkg, err := ensurePackage(ctx, env, pkgName)
			if err != nil {
				return Result{}, err
			}
			effects = append(effects, pkg...)
		}
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "format", Target: strings.Join(in.Spec.Devices, ","), Detail: in.Spec.Type, Destructive: true})
		if env.Check {
			return Changed(effects...), nil
		}
		return Changed(effects...), env.System.Disks.Format(ctx, in.Spec)
	},
})

// findArray finds the running software RAID array a device path names: its
// link under /dev/disk by UUID, its name under /dev/md, or its kernel path.
func findArray(ctx context.Context, sys *system.Backend, dev string) (system.MDArray, bool, error) {
	if !strings.HasPrefix(dev, system.DiskByIDDir+"/md-uuid-") && !strings.HasPrefix(dev, "/dev/md") {
		return system.MDArray{}, false, nil
	}
	arrays, err := sys.RAID.Arrays(ctx)
	if err != nil {
		return system.MDArray{}, false, err
	}
	for _, a := range arrays {
		if dev == system.MDByID(a.UUID) || dev == "/dev/md/"+a.Name || dev == a.Device {
			return a, true, nil
		}
	}
	return system.MDArray{}, false, nil
}

// checkArrayDevice holds an array to what a data disk is held to: none of
// its members on the system disk, and the array mounted nowhere but at
// target, when one is given. It returns the array's kernel path.
func checkArrayDevice(ctx context.Context, sys *system.Backend, disks []system.Disk, a system.MDArray, target string) ([]string, error) {
	for _, m := range a.Members {
		if d, ok := system.FindDevice(disks, m.Device); ok && d.Disk.System {
			return nil, fmt.Errorf("the array %s is on %s, the disk the system runs from: %w", a.Name, d.Disk.Path, system.ErrInvalid)
		}
	}
	mounts, err := sys.Mounts.List(ctx)
	if err != nil {
		return nil, err
	}
	if at := mountedElsewhere(mountedAt(mounts, a.Device), target); at != "" {
		return nil, fmt.Errorf("the array %s is mounted at %s: %w", a.Name, at, system.ErrExists)
	}
	return []string{a.Device}, nil
}

// zpoolHolding names the imported ZFS pool a device belongs to, if any.
func zpoolHolding(ctx context.Context, sys *system.Backend, disks []system.Disk, kernel string) (string, error) {
	st, err := sys.ZFS.Status(ctx)
	if err != nil || !st.Installed || !st.Loaded {
		return "", err
	}
	pools, err := sys.ZFS.Pools(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range pools {
		for _, v := range p.Vdevs {
			for _, d := range v.Devices {
				if d.Path == kernel {
					return p.Name, nil
				}
				if found, ok := system.FindDevice(disks, d.Path); ok && found.Path() == kernel {
					return p.Name, nil
				}
			}
		}
	}
	return "", nil
}
