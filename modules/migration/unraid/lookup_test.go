package unraid

import (
	"context"
	"log/slog"
	"maps"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// oldDisks are the disks of the fixture's server mounted here, with what
// is in each, by the place and the path: a folder when it ends in a slash.
func oldDisks(t *testing.T, content ...string) mountedFiles {
	t.Helper()
	ctx := context.Background()
	m := sim.New(sim.Options{})
	files := m.Backend().Files
	client := agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler))
	mkdir := func(dir string) {
		made := "/mnt"
		for _, d := range strings.Split(strings.TrimPrefix(path.Clean(dir), "/mnt/"), "/") {
			made = path.Join(made, d)
			if _, err := files.Stat(ctx, made); err == nil {
				continue
			}
			if err := files.Mkdir(ctx, made, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, place := range []string{"array", "disk1", "disk2", "disk3", "cache"} {
		mkdir("/mnt/racksail/" + place)
		if err := m.Backend().Mounts.Mount(ctx, system.Mount{Source: place, Target: "/mnt/racksail/" + place, FSType: "xfs"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range content {
		at := []string{c}
		// The array has what each of its disks has.
		if place, rest, _ := strings.Cut(c, "/"); strings.HasPrefix(place, "disk") {
			at = append(at, "array/"+rest)
		}
		for _, p := range at {
			full, dir := "/mnt/racksail/"+p, path.Dir("/mnt/racksail/"+p)
			if strings.HasSuffix(p, "/") {
				dir = full
			}
			mkdir(dir)
			if !strings.HasSuffix(p, "/") {
				if err := files.WriteFile(ctx, full, []byte("12345"), 0o644, system.Owner{}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	return mountedFiles{places: func(ctx context.Context) (map[string]*remote.Mounted, map[string]error) {
		out := map[string]*remote.Mounted{}
		for _, place := range []string{"array", "disk1", "disk2", "disk3", "cache"} {
			mnt, err := remote.OpenMounted(ctx, client, store.NewID("mig"), "/mnt/racksail/"+place)
			if err != nil {
				t.Fatal(err)
			}
			out[place] = mnt
		}
		return out, nil
	}}
}

// withDisks is the fixture's server read with its disks here.
func withDisks(t *testing.T, f Files, r mountedFiles) *plan {
	t.Helper()
	ctx := context.Background()
	f.Sizes = nil
	f.Folders, f.Loose, f.Unlisted = listPlaces(ctx, r.places)
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	r.lookUp(ctx, c)
	p, err := buildPlan(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// With the old disks here, the scan finds the VMs' disk images and the
// apps' folders on them, wherever the mover left each, and measures the
// images, which nobody has to do on the old server.
func TestLookingOnTheOldDisks(t *testing.T) {
	p := withDisks(t, fixtureFiles(t), oldDisks(t,
		"disk2/domains/Windows11/vdisk1.img", "cache/domains/haos/haos_ova.qcow2", "disk1/appdata/plex/Preferences.xml",
		"cache/appdata/pihole/etc/pihole.toml", "disk1/media/Movies/film.mkv", "cache/system/docker/docker.img", "disk3/backups/a.bak"))
	for k, want := range map[string]string{
		dataKey("vm:Windows-11", "disk0"):          "disk2/domains/Windows11/vdisk1.img",
		dataKey("vm:HomeAssistant", "disk0"):       "cache/domains/haos/haos_ova.qcow2",
		dataKey("app:plex-media-server", "config"): "array/appdata/plex",
		dataKey("app:pihole", "pihole"):            "cache/appdata/pihole/etc",
		dataKey("share:appdata", "files"):          "cache/appdata",
		dataKey("share:domains", "files"):          "cache/domains",
		dataKey("share:media", "files"):            "array/media",
	} {
		if got := p.places[k]; got != want {
			t.Errorf("%s is at %q, want %q: %v", k, got, want, p.places)
		}
	}
	if vm := itemOf(t, p, "vm:Windows-11"); vm.Data[0].SizeBytes != 5 || vm.VM.Disks[0].SizeBytes != 5 {
		t.Errorf("Windows 11's disk is measured as %+v", vm.Data)
	}
	// The apps' and VMs' shares are in both places, and no app is.
	if !hasWarning(p, "The shares appdata and domains have files on the array as well as on the pool cache, which they come over from", "isn't in the shares here", "run its mover") ||
		hasWarning(p, "in both places") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
}

// An app whose folder the mover moved in part would start with part of its
// data, and the plan says so before anything else.
func TestAppsInTwoPlaces(t *testing.T) {
	p := withDisks(t, fixtureFiles(t), oldDisks(t,
		"cache/domains/Windows11/vdisk1.img", "cache/domains/haos/haos_ova.qcow2", "disk1/appdata/plex/Preferences.xml", "cache/appdata/plex/plex.db",
		"cache/appdata/pihole/etc/pihole.toml", "disk1/media/film.mkv", "disk3/backups/a.bak"))
	if got := p.inv.Warnings[0].Message; !strings.HasPrefix(got, "The share appdata has files on the array as well as on the pool cache") ||
		!strings.Contains(got, "The data of Plex-Media-Server is in both places, so it would start here with part of it.") {
		t.Errorf("the first warning is %q", got)
	}
	if got := p.places[dataKey("app:plex-media-server", "config")]; got != "cache/appdata/plex" {
		t.Errorf("Plex's data is read from %q", got)
	}
}

// What the mover leaves behind of a share it moved, folders without a
// file, doesn't count as its files; a container whose folders are gone was
// removed from the old server; and a VM whose disk is gone stays behind.
func TestFoldersWithoutFiles(t *testing.T) {
	f := fixtureFiles(t)
	f.Containers, f.ContainersKnown = nil, false
	p := withDisks(t, f, oldDisks(t,
		"disk1/appdata/plex/Preferences.xml", "cache/appdata/plex/Library/", "disk2/domains/Windows11/vdisk1.img", "cache/domains/haos/",
		"disk1/media/film.mkv", "disk3/backups/a.bak"))
	for k, want := range map[string]string{dataKey("share:appdata", "files"): "array/appdata", dataKey("share:domains", "files"): "array/domains"} {
		if got := p.places[k]; got != want {
			t.Errorf("%s is read from %q, want %q", k, got, want)
		}
	}
	if hasWarning(p, "files on the pool cache as well") || hasWarning(p, "files on the array as well") {
		t.Errorf("folders without files are taken as a share's: %+v", p.inv.Warnings)
	}
	// jellyfin's template names no folder of its own, so nothing tells.
	if hasItem(p, "app:pihole") || !hasItem(p, "app:jellyfin") || !hasItem(p, "app:plex-media-server") ||
		!hasWarning(p, "The old disks have no data of pihole", "removed from the old server", "it stays behind") || !hasWarning(p, "whether it still had jellyfin, which", "leave out what it no longer ran") {
		t.Errorf("the apps without their folders: %+v", p.inv.Warnings)
	}
	if hasItem(p, "vm:HomeAssistant") || !hasWarning(p, "The VM HomeAssistant stays behind: its disk /mnt/cache/domains/haos/haos_ova.qcow2 isn't on the old disks") {
		t.Errorf("a VM without its disk: %+v", p.inv.Warnings)
	}
}

// Before the old disks are here nothing is looked for on them.
func TestNothingToLookOn(t *testing.T) {
	c, err := Parse(fixtureFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	before := maps.Clone(c.Folders)
	mountedFiles{}.lookUp(context.Background(), c)
	mountedFiles{places: func(context.Context) (map[string]*remote.Mounted, map[string]error) { return nil, nil }}.lookUp(context.Background(), c)
	if c.OnDisks != nil || len(c.Folders) != len(before) {
		t.Errorf("looked on no disks and found %v", c.OnDisks)
	}
	for opts, want := range map[source.Reach][2]bool{source.ReachMounted: {true, true}, source.ReachSSH: {false, true}} {
		im := &Importer{env: source.Env{Reach: opts}}
		if take, keep := im.TakesPools(); take != want[0] || keep != want[1] {
			t.Errorf("read by %s, the pools are taken in: %v, to stay: %v", opts, take, keep)
		}
	}
	im := &Importer{env: source.Env{Reach: source.ReachMounted, Settings: source.Settings{Options: map[string]string{OptionDisks: "copy"}}}}
	if take, keep := im.TakesPools(); !take || keep {
		t.Errorf("copied off, the pools are taken in: %v, to stay: %v", take, keep)
	}
}
