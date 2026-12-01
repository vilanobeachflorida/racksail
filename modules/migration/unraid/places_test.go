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
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// Each place of the old disks mounted here is listed on its own. One that
// can't be opened or read, or has no folder at its top, as a mount point
// whose disk didn't mount, says nothing of the shares: it is left out with
// why, rather than failing the scan or having every share on it come over
// without its files, and the others are listed as they are.
func TestListPlacesLeavesOutWhatSaysNothing(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	files := m.Backend().Files
	client := agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler))
	for _, d := range []string{"/mnt/racksail/array", "/mnt/racksail/array/media", "/mnt/racksail/array/isos",
		"/mnt/racksail/cache", "/mnt/racksail/disk1", "/mnt/racksail/disk3", "/mnt/racksail/disk3/backups"} {
		if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"/mnt/racksail/array/.DS_Store", "/mnt/racksail/disk1/notes.txt"} {
		if err := files.WriteFile(ctx, p, []byte("x"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	owner := store.NewID("mig")
	places := map[string]*remote.Mounted{}
	for place, dir := range map[string]string{"array": "/mnt/racksail/array", "cache": "/mnt/racksail/cache", "disk1": "/mnt/racksail/disk1", "disk3": "/mnt/racksail/disk3"} {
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
	if !maps.EqualFunc(folders, map[string][]string{"array": {"isos", "media"}}, slices.Equal) ||
		!maps.EqualFunc(loose, map[string][]string{"array": {".DS_Store"}}, slices.Equal) {
		t.Errorf("listed %q and %q", folders, loose)
	}
	for place, why := range map[string]string{"cache": "no folder", "disk1": "no folder", "disk2": "couldn't be read", "disk3": "couldn't be read"} {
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
		t.Errorf("with an empty pool alone: %q, %q, %q", f, l, u)
	}
}

// A place mounted here that wasn't listed is named in the plan with why,
// and its shares come over where their settings keep them, as they did
// before the disks were mounted, rather than without their files.
func TestPlanSaysWhichPlacesWerentListed(t *testing.T) {
	base := fixtureFiles(t)
	f := withShares(base, "", map[string][]string{"array": {"backups", "isos", "media"}, "disk1": {"media"}, "disk2": {"isos", "media"}}, nil)
	f.Unlisted = map[string]string{"cache": "there is no folder at its top, as when it is empty or its disk didn't mount", "disk3": "it couldn't be read: an I/O error"}
	for _, opts := range []Options{{}, {Copy: true}} {
		p := planOf(t, f, opts)
		if !hasWarning(p, "The pool cache mounted here wasn't listed: there is no folder at its top", "shares come over where their settings keep them", "never saved aren't found") ||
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
	// With emhttp's list of the shares, only the place is named, since no
	// share goes unfound.
	f.Shares = []byte(sharesIni)
	if p := planOf(t, f, Options{}); !hasWarning(p, "The pool cache mounted here wasn't listed", "where their settings keep them.") || hasWarning(p, "never saved aren't found") {
		t.Errorf("with shares.ini: %+v", p.inv.Warnings)
	}
}
