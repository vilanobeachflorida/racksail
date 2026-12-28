package agent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A snapshot of a subvolume has an empty directory where another one is, so
// the subvolumes below a path are snapshotted with the one around them.
// Other snapshots there are left out, and what no snapshot covers is said.
func TestSnapshotsCoverWhatIsBelowThePaths(t *testing.T) {
	ctx := t.Context()
	m, _ := newLocal(t)
	b := m.Backend()
	const media = "/srv/racksail/media"
	videos, series, tryout := media+"/videos", media+"/videos/tv shows", media+"/tryout"
	earlier := media + "/.snapshots/1/snapshot"
	if err := b.Btrfs.CreateSubvolume(ctx, media); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, b.Files, media+"/.snapshots", media+"/.snapshots/1", media+"/disk", media+"/scratch", "/var/lib/machines")
	for _, sv := range []string{videos, series, "/var/lib/machines/web"} {
		if err := b.Btrfs.CreateSubvolume(ctx, sv); err != nil {
			t.Fatal(err)
		}
		if err := b.Files.WriteFile(ctx, sv+"/name", []byte(sv), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	// What another program snapshotted, once to keep and once to change.
	if err := b.Btrfs.Snapshot(ctx, videos, earlier, true); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.Snapshot(ctx, videos, tryout, false); err != nil {
		t.Fatal(err)
	}
	b.Mounts = moreMounts{b.Mounts, []system.Mount{
		{Source: "/dev/sdz1", Target: media + "/disk", FSType: "ext4"},
		{Source: "tmpfs", Target: media + "/scratch", FSType: "tmpfs"},
	}}
	c := NewLocal(b, nil)

	dir := SnapshotDir + "/chg_01below/"
	taken := func(sources ...string) []Snapshot {
		var out []Snapshot
		for _, s := range sources {
			out = append(out, Snapshot{Source: s, Path: dir + snapshotName(s)})
		}
		return out
	}
	want := taken(media, tryout, videos, series)
	in := SnapshotPathsInput{Label: "chg_01below", Paths: []string{media}}
	check, err := SnapshotPaths.Call(ctx, c, in, CallOptions{Check: true})
	if err != nil || !slices.Equal(check.Snapshots, want) || len(check.Effects) != 4 {
		t.Fatalf("check = %+v, %v", check, err)
	}
	if _, err := b.Files.Stat(ctx, path.Clean(dir)); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a preview took snapshots: %v", err)
	}
	res := must(t, SnapshotPaths, c, in)
	if !slices.Equal(res.Snapshots, want) || !slices.Equal(res.Unprotected, []string{media + "/disk"}) || !slices.Equal(res.Left, []string{earlier}) {
		t.Errorf("snapshots = %+v", res)
	}
	for _, sv := range []string{videos, series} {
		if data, err := b.Files.ReadFile(ctx, dir+snapshotName(sv)+"/name", 0); err != nil || string(data) != sv {
			t.Errorf("the snapshot of %s holds %q, %v", sv, data, err)
		}
	}
	if again := must(t, SnapshotPaths, c, in); again.Changed || !slices.Equal(again.Snapshots, want) {
		t.Errorf("taking them again = %+v", again)
	}

	// A file inside a subvolume takes that one alone, and one that is given
	// isn't taken twice. What is asked for by name isn't left out.
	in = SnapshotPathsInput{Label: "chg_01below", Paths: []string{videos + "/name"}}
	if res := must(t, SnapshotPaths, c, in); !slices.Equal(res.Snapshots, taken(videos)) || res.Unprotected != nil || res.Left != nil {
		t.Errorf("snapshots for one file = %+v", res)
	}
	in.Paths = []string{series, media, videos}
	if res := must(t, SnapshotPaths, c, in); !slices.Equal(res.Snapshots, taken(series, media, videos, tryout)) {
		t.Errorf("snapshots for paths in each other = %+v", res.Snapshots)
	}
	in.Paths = []string{media, earlier + "/name"}
	if res := must(t, SnapshotPaths, c, in); res.Left != nil || !slices.Contains(res.Unprotected, earlier+"/name") {
		t.Errorf("snapshots with a file of an earlier one = %+v", res)
	}

	// What programs keep in subvolumes among the system's directories is no
	// part of a snapshot of the system.
	in = SnapshotPathsInput{Label: "pkg_1", Paths: []string{"/usr", "/var/lib"}}
	if res := must(t, SnapshotPaths, c, in); len(res.Snapshots) != 1 || res.Snapshots[0].Source != "/" || res.Unprotected != nil {
		t.Errorf("snapshots of the system = %+v", res)
	}
}

// moreMounts has filesystems mounted beside a machine's own.
type moreMounts struct {
	system.Mounts
	more []system.Mount
}

func (m moreMounts) List(ctx context.Context) ([]system.Mount, error) {
	list, err := m.Mounts.List(ctx)
	return append(list, m.more...), err
}

// ghosts lists a subvolume that went a moment ago.
type ghosts struct {
	system.Btrfs
	path string
}

func (g ghosts) Subvolumes(ctx context.Context, mount string) ([]system.Subvolume, error) {
	svs, err := g.Btrfs.Subvolumes(ctx, mount)
	return append(svs, system.Subvolume{ID: 9999, Path: g.path}), err
}

// hidden leaves a subvolume out of what is listed.
type hidden struct {
	system.Btrfs
	path string
}

func (h hidden) Subvolumes(ctx context.Context, mount string) ([]system.Subvolume, error) {
	svs, err := h.Btrfs.Subvolumes(ctx, mount)
	return slices.DeleteFunc(svs, func(sv system.Subvolume) bool { return sv.Path == h.path }), err
}

// A snapshot has an empty directory where another subvolume is. When the one
// that holds a path isn't where it was looked for, no snapshot counts as one
// of the path, so that a backup reads the files themselves instead of none.
func TestNoSnapshotStandsInForAnotherSubvolume(t *testing.T) {
	ctx := t.Context()
	m, _ := newLocal(t)
	b := m.Backend()
	const share, films = "/srv/racksail/share", "/srv/racksail/share/films"
	if err := b.Btrfs.CreateSubvolume(ctx, share); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, b.Files, films)
	in := SnapshotPathsInput{Label: "chg_01hidden", Paths: []string{films, "/srv/racksail"}}
	if res := must(t, SnapshotPaths, NewLocal(b, nil), in); len(res.Snapshots) != 2 || res.Snapshots[0].Source != share || res.Unprotected != nil {
		t.Fatalf("snapshots = %+v", res)
	}
	b.Btrfs = hidden{b.Btrfs, share}
	in.Label = "chg_02hidden"
	if res := must(t, SnapshotPaths, NewLocal(b, nil), in); len(res.Snapshots) != 1 || res.Snapshots[0].Source != "/srv/racksail" || !slices.Equal(res.Unprotected, []string{films}) {
		t.Errorf("snapshots without the share's subvolume = %+v", res)
	}
}

// onTop is a system whose files lie directly on its disk, as when it was
// installed without subvolumes.
type onTop struct{ system.Btrfs }

func (o onTop) Subvolumes(ctx context.Context, mount string) ([]system.Subvolume, error) {
	svs, err := o.Btrfs.Subvolumes(ctx, mount)
	return slices.DeleteFunc(svs, func(sv system.Subvolume) bool { return sv.Path == "/" }), err
}

func (onTop) TopLevel(_ context.Context, mount string) (bool, error) { return mount == "/", nil }

// A subvolume below a path that can't be snapshotted holds back none of the
// others, while a given one fails the call, which then leaves nothing
// behind. Where a program keeps hundreds, none of them is taken.
func TestSnapshotsBelowThatFail(t *testing.T) {
	ctx := t.Context()
	m, _ := newLocal(t)
	b := m.Backend()
	b.Btrfs = ghosts{b.Btrfs, "/srv/racksail/media/gone"}
	c := NewLocal(b, nil)
	const media = "/srv/racksail/media"
	mkdirs(t, b.Files, media, "/srv/racksail/layers")
	for _, name := range []string{"music", "swap", "videos"} {
		if err := b.Btrfs.CreateSubvolume(ctx, media+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	sources := func(list []Snapshot) string {
		var out []string
		for _, s := range list {
			out = append(out, strings.TrimPrefix(s.Source, "/srv/racksail"))
		}
		return strings.Join(out, ",")
	}
	swap := media + "/swap"
	busy := func(label, source string) {
		m.FailNext("btrfs.snapshot", source+" "+path.Join(SnapshotDir, label, snapshotName(source)), errors.New("ERROR: cannot snapshot: Text file busy"))
	}
	busy("chg_01a", swap)
	res := must(t, SnapshotPaths, c, SnapshotPathsInput{Label: "chg_01a", Paths: []string{media}})
	if got := sources(res.Snapshots); got != ",/media/music,/media/videos" || !slices.Equal(res.Unprotected, []string{swap}) {
		t.Errorf("snapshots beside one that can't be = %q, not covered %q", got, res.Unprotected)
	}

	busy("chg_01b", swap)
	if _, err := SnapshotPaths.Call(ctx, c, SnapshotPathsInput{Label: "chg_01b", Paths: []string{media + "/music", swap}}, CallOptions{}); err == nil {
		t.Error("a given subvolume that can't be snapshotted was let through")
	}
	svs, err := b.Btrfs.Subvolumes(ctx, "/.snapshots")
	if err != nil {
		t.Fatal(err)
	}
	for _, sv := range svs {
		if strings.HasPrefix(sv.Path, SnapshotDir+"/chg_01b/") {
			t.Errorf("a call that failed left %s", sv.Path)
		}
	}

	for i := range maxBelow + 1 {
		if err := b.Btrfs.CreateSubvolume(ctx, fmt.Sprintf("/srv/racksail/layers/%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	res = must(t, SnapshotPaths, c, SnapshotPathsInput{Label: "chg_01c", Paths: []string{media, "/srv/racksail/layers"}})
	if got := sources(res.Snapshots); got != ",/media/music,/media/swap,/media/videos" || !slices.Equal(res.Unprotected, []string{"/srv/racksail/layers"}) {
		t.Errorf("snapshots beside hundreds = %q, not covered %q", got, res.Unprotected)
	}
}

// A subvolume deep down gets a snapshot whose name a directory can hold, and
// two of them that begin alike get one each.
func TestSnapshotNamesFit(t *testing.T) {
	deep := "/srv/racksail/media/" + strings.Repeat("Grüße aus Köln/", 40)
	a, b := snapshotName(deep+"a"), snapshotName(deep+"b")
	if a == b || len(a) > 255 || !strings.HasPrefix(a, "srv-racksail-media-Grüße aus Köln-") || strings.ToValidUTF8(a, "?") != a {
		t.Errorf("the names are %q and %q", a, b)
	}
}

// Folders that lie directly on a disk are in none of the subvolumes a
// filesystem lists, such as those on a pool taken over from another server.
// One snapshot holds all of them. A mount of a folder, and a disk that is
// mounted read-only, get none.
func TestSnapshotsOfWhatLiesDirectlyOnADisk(t *testing.T) {
	ctx := t.Context()
	m, c := newLocal(t)
	b := m.Backend()
	const tank = "/mnt/racksail/tank"
	photos, music, volume := tank+"/photos", tank+"/music", tank+"/vol_01"
	must(t, EnsureFilesystem, c, FilesystemInput{Devices: []string{diskA}, Type: "btrfs", Label: "rstank", Profiles: system.BtrfsProfiles{Data: "single", Metadata: "dup"}})
	pool := PoolMountInput{Name: "tank", Description: "pool", Source: diskA, FSType: "btrfs"}
	must(t, EnsurePoolMount, c, pool)
	mkdirs(t, b.Files, photos, music)
	if err := b.Btrfs.CreateSubvolume(ctx, volume); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{photos, music, volume} {
		if err := b.Files.WriteFile(ctx, dir+"/name", []byte(dir), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	all := func(label string) Snapshot {
		return Snapshot{Source: tank, Path: tank + "/.snapshots/racksail/" + label + "/" + snapshotName(tank)}
	}
	first := all("chg_01first")
	in := SnapshotPathsInput{Label: "chg_01first", Paths: []string{photos, music + "/name"}}
	check, err := SnapshotPaths.Call(ctx, c, in, CallOptions{Check: true})
	if err != nil || !slices.Equal(check.Snapshots, []Snapshot{first}) || !slices.Equal(check.Disks, []string{first.Path}) || len(check.Effects) != 1 {
		t.Errorf("check = %+v, %v", check, err)
	}
	res := must(t, SnapshotPaths, c, in)
	if !slices.Equal(res.Snapshots, []Snapshot{first}) || !slices.Equal(res.Disks, []string{first.Path}) || res.Unprotected != nil || res.Left != nil {
		t.Errorf("snapshots = %+v", res)
	}
	// Later changes don't reach it, and a volume beside the folders is empty
	// in it.
	if err := b.Files.RemoveAll(ctx, photos); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{photos, music} {
		if data, err := b.Files.ReadFile(ctx, first.Path+strings.TrimPrefix(dir, tank)+"/name", 0); err != nil || string(data) != dir {
			t.Errorf("the snapshot holds %q of %s, %v", data, dir, err)
		}
	}
	if _, err := b.Files.Stat(ctx, first.Path+"/vol_01/name"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the snapshot holds the volume's files: %v", err)
	}
	if again := must(t, SnapshotPaths, c, in); again.Changed || !slices.Equal(again.Snapshots, res.Snapshots) {
		t.Errorf("taking it again = %+v", again)
	}

	// A volume has a snapshot of its own, and all of the disk takes those of
	// the volumes along, without the snapshots there.
	in = SnapshotPathsInput{Label: "chg_01second", Paths: []string{volume}}
	if res := must(t, SnapshotPaths, c, in); len(res.Snapshots) != 1 || res.Snapshots[0].Source != volume || res.Disks != nil {
		t.Errorf("snapshots of a volume = %+v", res)
	}
	ofVolume := tank + "/.snapshots/racksail/chg_01second/" + snapshotName(volume)
	in = SnapshotPathsInput{Label: "chg_01third", Paths: []string{tank}}
	third := all("chg_01third")
	res = must(t, SnapshotPaths, c, in)
	if len(res.Snapshots) != 2 || res.Snapshots[0] != third || res.Snapshots[1].Source != volume || !slices.Equal(res.Disks, []string{third.Path}) ||
		!slices.Equal(res.Left, []string{first.Path, ofVolume}) || res.Unprotected != nil {
		t.Errorf("snapshots of the whole disk = %+v", res)
	}
	must(t, DeleteSubvolume, c, SubvolumeInput{Path: third.Path})
	if err := b.Btrfs.DeleteSubvolume(ctx, first.Path); err != nil {
		t.Fatal(err)
	}

	// Another place shows one folder of the disk alone.
	mkdirs(t, b.Files, "/srv/racksail/shown")
	if err := b.Mounts.Mount(ctx, system.Mount{Source: music, Target: "/srv/racksail/shown", FSType: "none", Options: []string{"bind"}}); err != nil {
		t.Fatal(err)
	}
	in = SnapshotPathsInput{Label: "chg_01fourth", Paths: []string{"/srv/racksail/shown/name"}}
	if res := must(t, SnapshotPaths, c, in); len(res.Snapshots) != 0 || !slices.Equal(res.Unprotected, in.Paths) {
		t.Errorf("snapshots of a mounted folder = %+v", res)
	}

	if err := b.Mounts.Unmount(ctx, "/srv/racksail/shown"); err != nil {
		t.Fatal(err)
	}
	pool.ReadOnly = true
	must(t, EnsurePoolMount, c, pool)
	in = SnapshotPathsInput{Label: "chg_01fifth", Paths: []string{music, volume}}
	if res := must(t, SnapshotPaths, c, in); res.Changed || len(res.Snapshots) != 0 || !slices.Equal(res.Unprotected, in.Paths) {
		t.Errorf("snapshots of a disk that is read-only = %+v", res)
	}

	// The system's own files stay out of what is read.
	b.Btrfs = onTop{b.Btrfs}
	in = SnapshotPathsInput{Label: "chg_01sixth", Paths: []string{"/etc/samba/smb.conf"}}
	if res := must(t, SnapshotPaths, NewLocal(b, nil), in); res.Changed || len(res.Snapshots) != 0 || !slices.Equal(res.Unprotected, in.Paths) {
		t.Errorf("snapshots of a system that lies directly on its disk = %+v", res)
	}
}
