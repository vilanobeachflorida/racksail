package migration

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// waits are the resources that wait for their data, sorted.
func (f *flow) waits(t *testing.T) []store.ID {
	t.Helper()
	got, err := capabilities.AllAwaiting(context.Background(), f.Capabilities, f.Store)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(got))
}

// made are what an import makes of the source's items, sorted.
func made(rec *ImportRecord) []store.ID { return slices.Sorted(maps.Values(rec.Resources)) }

// What an import makes waits from the moment it may be made until its data is
// in place. A preview that isn't applied holds nothing for longer than it is
// remembered.
func TestWhatAnImportMakesWaitsForItsData(t *testing.T) {
	f := newFlow(t, "192.0.2.158")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	if got := f.waits(t); len(got) != 0 {
		t.Errorf("before the import %v wait", got)
	}
	plan, err := f.m.buildImport(ctx, f.get(t, id), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.addPending(ctx, id, plan.record); err != nil {
		t.Fatal(err)
	}
	if got, want := f.waits(t), made(&plan.record); len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("once the import's changes may be applied %v wait, not %v", got, want)
	}
	f.m.dropPending(ctx, id, plan.record)
	if got := f.waits(t); len(got) != 0 {
		t.Errorf("without the import %v wait", got)
	}
	cs := f.importAll(t, id)
	mig := waitFor(t, f, id, func(st MigrationStatus) bool { return importRecord(&st, cs.ID).State == "loaded" })
	if rec := importRecord(&mig.Status, cs.ID); rec.Waiting || len(f.waits(t)) != 0 {
		t.Errorf("with the data in place %v wait: %+v", f.waits(t), rec)
	}
}

// After an import that failed, what it made waits on, so that it finds its
// data once the import is tried again. A person who does without that finishes
// the migration, rolls it back or deletes it. One that failed before imports
// held anything holds nothing now.
func TestWhatAFailedImportMadeWaitsOn(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		addr string
		end  func(t *testing.T, f *flow, id store.ID, cs *changeset.ChangeSet)
	}{
		"tried again": {"192.0.2.159", func(t *testing.T, f *flow, id store.ID, cs *changeset.ChangeSet) {
			if _, err := f.Services.Jobs.Retry(ctx, importRecord(&f.get(t, id).Status, cs.ID).Job, jobs.RetryOptions{Actor: f.Admin}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, f, id, func(st MigrationStatus) bool { return importRecord(&st, cs.ID).State == "loaded" })
		}},
		"finished": {"192.0.2.160", func(t *testing.T, f *flow, id store.ID, _ *changeset.ChangeSet) {
			f.act(t, id, ActionFinish, nil)
			waitFor(t, f, id, func(st MigrationStatus) bool { return st.Stage == StageFinished })
		}},
		"undone": {"192.0.2.161", func(t *testing.T, f *flow, id store.ID, cs *changeset.ChangeSet) {
			if _, err := f.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: f.Admin, ChangeSet: cs.ID}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, f, id, func(st MigrationStatus) bool { return importRecord(&st, cs.ID).State == "rolled_back" })
		}},
		"deleted": {"192.0.2.162", func(t *testing.T, f *flow, id store.ID, _ *changeset.ChangeSet) {
			f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: KindMigration, ID: id}}})
		}},
		"from before": {"192.0.2.163", func(t *testing.T, f *flow, id store.ID, cs *changeset.ChangeSet) {
			if err := f.m.setStatus(ctx, id, func(st *MigrationStatus) { importRecord(st, cs.ID).Waiting = false }); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlow(t, tc.addr)
			id, cs, inTheWay := stopImport(t, f)
			rec := importRecord(&f.get(t, id).Status, cs.ID)
			if got, want := f.waits(t), made(rec); len(want) == 0 || !slices.Equal(got, want) {
				t.Fatalf("after the import failed %v wait, not %v", got, want)
			}
			f.clear(t, inTheWay)
			tc.end(t, f, id, cs)
			f.Settle(t)
			if got := f.waits(t); len(got) != 0 {
				t.Errorf("%v still wait", got)
			}
		})
	}
}
