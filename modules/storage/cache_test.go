package storage

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A cache the pool no longer uses that can't be read in full stays in the
// pool, since what it holds isn't known, and the pool needs attention and
// says why, rather than showing it as draining, healthy, for as long as
// the disk under it fails. Once it can be read and holds nothing, it goes.
func TestAnUnreadableOldCacheNeedsAttention(t *testing.T) {
	onFast := "/mnt/racksail/fast/.cache/media"
	st := PoolStatus{Cache: onFast}
	observeCaches(&st, "media", reconcile.Plan{}, agent.PoolState{Cached: []string{onFast}, Unread: []string{onFast}}, true)
	if !slices.Equal(st.Draining, []string{onFast}) || !slices.Equal(st.Unread, []string{onFast}) {
		t.Fatalf("draining %v, unread %v", st.Draining, st.Unread)
	}
	// Steps that stopped before the pool was read leave what was known.
	observeCaches(&st, "media", reconcile.Plan{}, agent.PoolState{}, false)
	if !slices.Equal(st.Draining, []string{onFast}) || !slices.Equal(st.Unread, []string{onFast}) {
		t.Fatalf("without a read: draining %v, unread %v", st.Draining, st.Unread)
	}
	spec := PoolSpec{Name: "media", Type: TypeParity}
	observePool(&st, spec, agent.PoolState{Mounted: true}, nil, time.Now(), defaultSettingsSpec)
	if !slices.Contains(st.Problems, "cache_unreadable") || st.Health != HealthDegraded || poolProblemMessage(st) != poolProblems["cache_unreadable"] {
		t.Fatalf("problems %v, health %s, message %q", st.Problems, st.Health, poolProblemMessage(st))
	}
	// One that can be read again but still holds files only drains.
	observeCaches(&st, "media", reconcile.Plan{}, agent.PoolState{Cached: []string{onFast}}, true)
	observePool(&st, spec, agent.PoolState{Mounted: true}, nil, time.Now(), defaultSettingsSpec)
	if !slices.Equal(st.Draining, []string{onFast}) || len(st.Unread) > 0 || slices.Contains(st.Problems, "cache_unreadable") || st.Health != HealthHealthy {
		t.Fatalf("once it can be read: draining %v, unread %v, problems %v, health %s", st.Draining, st.Unread, st.Problems, st.Health)
	}
	observeCaches(&st, "media", reconcile.Plan{}, agent.PoolState{}, true)
	if len(st.Draining) > 0 || len(st.Unread) > 0 {
		t.Fatalf("once it is empty: draining %v, unread %v", st.Draining, st.Unread)
	}
}

// The pool an old cache that can't be read is on can't go, and the
// refusal says why: not that it holds files, which isn't known, but that
// it couldn't be read.
func TestAnUnreadableOldCacheKeepsItsPool(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, modulestest.Options{})
	fast := createPool(t, PoolSpec{Name: "fast", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "S0002"}}})
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Pools", Changes: []changeset.Change{fast, media}})
	onFast := "/mnt/racksail/fast/.cache/media"
	obj := getPool(t, e, media.ID)
	obj.Status.Draining, obj.Status.Unread = []string{onFast}, []string{onFast}
	if err := store.SetStatus(ctx, e.Store, media.ID, obj.Status); err != nil {
		t.Fatal(err)
	}
	remove := changeset.Request{Title: "Remove fast", DryRun: true, Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Pool.Name(), ID: fast.ID}}}
	if _, err := e.Submit(t, remove); err == nil || !strings.Contains(err.Error(), "couldn't be read in full") {
		t.Fatalf("removing the pool of an old cache that can't be read: %v", err)
	}
	obj.Status.Unread = nil
	if err := store.SetStatus(ctx, e.Store, media.ID, obj.Status); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(t, remove); err == nil || !strings.Contains(err.Error(), "still holds files of the pool media") {
		t.Fatalf("removing the pool of an old cache that holds files: %v", err)
	}
}
