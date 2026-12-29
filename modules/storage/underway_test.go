package storage

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Who restarts the server hears what goes on in its pools, and what becomes
// of it.
func TestPoolWork(t *testing.T) {
	building := PoolStatus{Parity: &agent.ParityReport{Sync: "running", Building: true}}
	syncing := PoolStatus{Parity: &agent.ParityReport{Sync: "running"}, ParityBuilt: true}
	rebuild := func(action string) PoolStatus { return PoolStatus{Rebuild: &RebuildState{Action: action}} }
	cases := map[string]struct {
		typ      string
		status   PoolStatus
		followed bool
		want     []string
	}{
		"nothing": {TypeParity, PoolStatus{Parity: &agent.ParityReport{Sync: "idle"}, ParityBuilt: true, Mover: "idle"}, false, nil},
		"the parity's first build": {TypeParity, building, false,
			[]string{"Build the parity of the pool media: " + capabilities.WorkGoesOn}},
		"a sync, with the mover": {TypeParity, PoolStatus{Parity: syncing.Parity, ParityBuilt: true, Mover: "running"}, false,
			[]string{"Bring the parity of the pool media up to date: " + capabilities.WorkWaits, "Move the new files of the pool media off its cache: " + capabilities.WorkWaits}},
		"a sync that ends a disk's rebuild":            {TypeParity, building, true, nil},
		"a disk's rebuild, which its job follows":      {TypeMD, rebuild("recover"), true, nil},
		"a disk's rebuild that no job follows":         {TypeMD, rebuild("recover"), false, []string{"Rebuild the pool media: " + capabilities.WorkGoesOn}},
		"a disk's rebuild from parity, before its job": {TypeParity, rebuild("fix"), false, []string{"Rebuild the pool media: " + capabilities.WorkGoesOn}},
		"a mirror brought in line":                     {TypeMD, rebuild("resync"), false, []string{"Rebuild the pool media: " + capabilities.WorkGoesOn}},
		"a ZFS disk's rebuild":                         {TypeZFS, rebuild("resilver"), false, []string{"Rebuild the pool media: " + capabilities.WorkGoesOn}},
		"an array that grows":                          {TypeMD, rebuild("reshape"), false, []string{"Change the layout of the pool media: " + capabilities.WorkGoesOn}},
		"a balance":                                    {TypeBtrfs, rebuild("balance"), false, []string{"Change the layout of the pool media: " + capabilities.WorkEnds}},
		"a scrub, which its schedule starts again":     {TypeBtrfs, PoolStatus{Scrub: ScrubState{Running: true}}, false, []string{"Scrub the pool media: " + capabilities.WorkWaits}},
		"a scrub, which ZFS goes on with":              {TypeZFS, PoolStatus{Scrub: ScrubState{Running: true}}, false, []string{"Scrub the pool media: " + capabilities.WorkGoesOn}},
	}
	for name, c := range cases {
		var got []string
		for _, w := range poolWork(PoolSpec{Name: "media", Type: c.typ}, c.status, c.followed) {
			got = append(got, w.Title+": "+w.After)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, not %q", name, got, c.want)
		}
	}
}

// The storage module answers for its pools and for burn-in tests, whose job
// goes on after a restart of the panel but not of the server.
func TestUnderWay(t *testing.T) {
	ctx := context.Background()
	e, m := newModule(t)
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "W0001", 8))
	media := builtParityPool(t, e)
	resync(t, e, media)
	work, err := underWay{m}.UnderWay(ctx, e.Store)
	if err != nil || len(work) != 0 {
		t.Fatalf("with nothing under way: %+v (%v)", work, err)
	}
	st := getPool(t, e, media).Status
	st.Parity.Sync, st.ParityBuilt = "running", false
	if err := store.SetStatus(ctx, e.Store, media, st); err != nil {
		t.Fatal(err)
	}
	disk := createDisk(t, DiskSpec{Serial: "W0001"})
	e.MustApply(t, changeset.Request{Title: "Watch", Changes: []changeset.Change{disk}})
	if _, err := e.Submit(t, changeset.Request{Title: "Burn in", Changes: []changeset.Change{action(disk.ID, Disk.Name(), "burn_in", BurnInInput{Confirm: "W0001"})}}); err != nil {
		t.Fatal(err)
	}
	// The test's job takes a moment to start.
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if work, err = (underWay{m}).UnderWay(ctx, e.Store); err != nil {
			t.Fatal(err)
		}
		if len(work) == 2 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("under way: %+v", work)
		}
	}
	if w := work[0]; w.Title != "Build the parity of the pool media" || w.After != capabilities.WorkGoesOn || w.Job != "" {
		t.Errorf("the parity's build: %+v", w)
	}
	if w := work[1]; w.After != capabilities.WorkEnds || w.Job == "" {
		t.Errorf("the burn-in: %+v", w)
	}
	// Another server's pool goes on while this one restarts.
	pool, err := e.Store.Get(ctx, media)
	if err != nil {
		t.Fatal(err)
	}
	pool.Server = store.NewID("srv")
	if work, err = (underWay{m}).UnderWay(ctx, oneResource{e.Store, pool}); err != nil || len(work) != 1 || work[0].After != capabilities.WorkEnds {
		t.Errorf("with the pool on another server: %+v (%v)", work, err)
	}
}

// oneResource is a reader whose lists have one resource alone.
type oneResource struct {
	store.Reader
	only *store.Resource
}

func (o oneResource) List(context.Context, store.Query) (*store.Page, error) {
	return &store.Page{Items: []*store.Resource{o.only}}, nil
}
