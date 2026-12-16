package unraid

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/usb"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// Each place of the old disks mounted here is listed on its own. One that
// can't be opened or read, or has nothing at its top where no filesystem
// is mounted, as where its disk didn't mount, says nothing of the shares:
// it is left out with why, rather than failing the scan or having every
// share on it come over without its files, and the others are listed as
// they are. A filesystem mounted there that is empty, as a data disk newly
// added is, is listed with no share, and the folder with this server's own
// data isn't listed at all.
func TestListPlacesLeavesOutWhatSaysNothing(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	files := m.Backend().Files
	client := agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler))
	for _, d := range []string{"/mnt/racksail/array", "/mnt/racksail/array/media", "/mnt/racksail/array/isos", "/mnt/racksail/array/" + usb.DataFolder,
		"/mnt/racksail/cache", "/mnt/racksail/disk1", "/mnt/racksail/disk3", "/mnt/racksail/disk3/backups", "/mnt/racksail/disk4"} {
		if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"/mnt/racksail/array/.DS_Store", "/mnt/racksail/disk1/notes.txt"} {
		if err := files.WriteFile(ctx, p, []byte("x"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	// disk4 is a disk newly added to the array, mounted and empty.
	if err := m.Backend().Mounts.Mount(ctx, system.Mount{Source: "disk4", Target: "/mnt/racksail/disk4", FSType: "xfs"}); err != nil {
		t.Fatal(err)
	}
	owner := store.NewID("mig")
	places := map[string]*remote.Mounted{}
	for place, dir := range map[string]string{"array": "/mnt/racksail/array", "cache": "/mnt/racksail/cache", "disk1": "/mnt/racksail/disk1", "disk3": "/mnt/racksail/disk3", "disk4": "/mnt/racksail/disk4"} {
		mnt, err := remote.OpenMounted(ctx, client, owner, dir)
		if err != nil {
			t.Fatal(err)
		}
		places[place] = mnt
	}
	// disk3 drops out once it is open, as a failing disk does.
	if err := files.RemoveAll(ctx, "/mnt/racksail/disk3"); err != nil {
		t.Fatal(err)
	}
	folders, loose, unlisted := listPlaces(ctx, func(context.Context) (map[string]*remote.Mounted, map[string]error) {
		return places, map[string]error{"disk2": errors.New("reading /mnt/racksail/disk2: no such file or directory")}
	})
	if !maps.EqualFunc(folders, map[string][]string{"array": {"isos", "media"}, "disk4": nil}, slices.Equal) ||
		!maps.EqualFunc(loose, map[string][]string{"array": {".DS_Store"}, "disk4": nil}, slices.Equal) {
		t.Errorf("listed %q and %q", folders, loose)
	}
	if _, ok := folders["disk4"]; !ok {
		t.Error("the empty disk mounted here wasn't listed")
	}
	for place, why := range map[string]string{"cache": "didn't mount", "disk1": "didn't mount", "disk2": "couldn't be read", "disk3": "couldn't be read"} {
		if !strings.Contains(unlisted[place], why) {
			t.Errorf("%s was left out as %q, want it to say %q", place, unlisted[place], why)
		}
	}
	if len(unlisted) != 4 {
		t.Errorf("left out %q", unlisted)
	}

	// Nothing mounted lists nothing, and a place listed with no folder lists
	// nothing either, so the plan doesn't take its shares as having none.
	if f, l, u := listPlaces(ctx, func(context.Context) (map[string]*remote.Mounted, map[string]error) { return nil, nil }); f != nil || l != nil || u != nil {
		t.Errorf("with nothing mounted: %q, %q, %q", f, l, u)
	}
	f, l, u := listPlaces(ctx, func(context.Context) (map[string]*remote.Mounted, map[string]error) {
		return map[string]*remote.Mounted{"cache": places["cache"]}, nil
	})
	if f != nil || l != nil || !strings.Contains(u["cache"], "didn't mount") {
		t.Errorf("with a pool that didn't mount alone: %q, %q, %q", f, l, u)
	}
	f, _, u = listPlaces(ctx, func(context.Context) (map[string]*remote.Mounted, map[string]error) {
		return map[string]*remote.Mounted{"disk4": places["disk4"]}, nil
	})
	if _, ok := f["disk4"]; !ok || len(f["disk4"]) != 0 || len(u) != 0 {
		t.Errorf("with an empty disk alone: %q, %q", f, u)
	}
}

// A place mounted here that wasn't listed is named in the plan with why,
// and its shares come over where their settings keep them, as they did
// before the disks were mounted, rather than without their files.
func TestPlanSaysWhichPlacesWerentListed(t *testing.T) {
	base := fixtureFiles(t)
	f := withShares(base, "", map[string][]string{"array": {"backups", "isos", "media"}, "disk1": {"media"}, "disk2": {"isos", "media"}}, nil)
	f.Unlisted = map[string]string{"cache": "no filesystem is mounted there, as when its disk didn't mount", "disk3": "it couldn't be read: an I/O error"}
	for _, opts := range []Options{{}, {Copy: true}} {
		p := planOf(t, f, opts)
		// Shares whose settings were never saved are found in the folders
		// of the places that were listed, and only there.
		if !hasWarning(p, "The pool cache mounted here wasn't listed: no filesystem is mounted there", "shares come over where their settings keep them",
			"never saved are found only in the places that were listed") ||
			!hasWarning(p, "The array's disk3 mounted here wasn't listed: it couldn't be read: an I/O error.") {
			t.Errorf("%+v: warnings %+v", opts, p.inv.Warnings)
		}
		if hasWarning(p, "aren't found until the old disks are mounted here") || hasWarning(p, "comes over empty") {
			t.Errorf("%+v: warnings %+v", opts, p.inv.Warnings)
		}
		for key, want := range map[string]string{"share:appdata": "cache/appdata", "share:domains": "cache/domains", "share:media": "array/media"} {
			if got := placeOfData(p, key, "files"); got != want {
				t.Errorf("%+v: %s is read from %q, want %q", opts, key, got, want)
			}
		}
	}
	// With no place listed at all, those shares aren't found.
	none := withShares(base, "", nil, nil)
	none.Unlisted = f.Unlisted
	if p := planOf(t, none, Options{}); !hasWarning(p, "The pool cache mounted here wasn't listed", "never saved aren't found") {
		t.Errorf("with no place listed: %+v", p.inv.Warnings)
	}
	// With emhttp's list of the shares, only the place is named, since no
	// share goes unfound.
	f.Shares = []byte(sharesIni)
	if p := planOf(t, f, Options{}); !hasWarning(p, "The pool cache mounted here wasn't listed", "where their settings keep them.") || hasWarning(p, "never saved") {
		t.Errorf("with shares.ini: %+v", p.inv.Warnings)
	}
}

// A pool or data disk mounted here that is empty, as a disk newly added
// to the array is, has no share: the scan lists it, the plan places the
// shares by where their folders are, and nothing warns that it wasn't
// listed, scan after scan.
func TestPlanTakesAnEmptyPlaceAsListed(t *testing.T) {
	base := fixtureFiles(t)
	f := withShares(base, "", map[string][]string{"array": {"backups", "isos", "media"}, "disk1": {"media"}, "disk2": {"isos", "media"}, "disk3": {"backups"}, "cache": nil}, nil)
	for _, opts := range []Options{{}, {Copy: true}} {
		p := planOf(t, f, opts)
		if hasWarning(p, "wasn't listed") {
			t.Errorf("%+v: warnings %+v", opts, p.inv.Warnings)
		}
		// The shares are placed by their folders: those the empty pool keeps
		// have none, which is so, rather than where their settings keep
		// them, as they would be were it not listed.
		if got := placeOfData(p, "share:media", "files"); got != "array/media" {
			t.Errorf("%+v: share:media is read from %q", opts, got)
		}
		if got := placeOfData(p, "share:appdata", "files"); got != "" || !hasWarning(p, "The share appdata has no folder on the old disks") {
			t.Errorf("%+v: share:appdata is read from %q, warnings %+v", opts, got, p.inv.Warnings)
		}
	}
}
