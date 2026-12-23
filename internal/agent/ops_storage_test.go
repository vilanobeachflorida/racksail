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
