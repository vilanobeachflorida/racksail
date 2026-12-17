package migration

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// stopImport copies a source and imports its accounts with a file where
// the last one's directory goes, which stops the import's changes part
// way. It answers the change set and where the file is.
func stopImport(t *testing.T, f *flow) (store.ID, *changeset.ChangeSet, string) {
	t.Helper()
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	plan, err := f.m.buildImport(ctx, f.get(t, id), nil)
	if err != nil {
		t.Fatal(err)
	}
	accounts := f.get(t, id).Status.Plan.Accounts
	if len(accounts) < 2 {
		t.Fatalf("the source has the accounts %+v", accounts)
	}
	inTheWay := system.AccountDir(accounts[len(accounts)-1].Slug)
	putFile(t, f, inTheWay, []byte("in the way"))
	plan.req.Actor = f.Admin
	if err := f.m.addPending(ctx, id, plan.record); err != nil {
		t.Fatal(err)
	}
	cs, err := f.Submit(t, plan.req)
	if err != nil || cs.State != changeset.StateFailed {
		t.Fatalf("an import with a file in its way = %+v, %v", cs, err)
	}
	if err := f.m.promote(ctx, id, cs.ID, f.Admin, madeBy(plan.record)); err != nil {
		t.Fatal(err)
	}
	f.Settle(t)
	mig := waitFor(t, f, id, func(st MigrationStatus) bool { return st.Job == "" && st.Failed != "" })
	if rec := importRecord(&mig.Status, cs.ID); rec == nil || rec.State != "failed" || !strings.Contains(rec.Error, "stopped part way: "+cs.Error) || rec.Error != mig.Status.Failed {
		t.Fatalf("the import that stopped is %+v: %s", rec, mig.Status.Failed)
	}
	if mig.Status.Stage != StageSynced {
		t.Errorf("after an import that stopped, the stage is %s", mig.Status.Stage)
	}
	// Its accounts' names are taken by what it made, so a new import of
	// them would only fail.
	if _, err := f.m.buildImport(ctx, mig, nil); !ErrImportFailed.Is(err) {
		t.Errorf("another import of the same accounts: %v", err)
	}
	return id, cs, inTheWay
}

func (f *flow) clear(t *testing.T, p string) {
	t.Helper()
	if err := f.Machine.Backend().Files.Remove(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

// An import whose changes stopped part way says why and goes on from there
// when it is tried again, and then puts its data in place. It can stop
// more than once.
func TestImportTriedAgain(t *testing.T) {
	f := newFlow(t, "192.0.2.154")
	ctx := context.Background()
	id, cs, inTheWay := stopImport(t, f)
	first := importRecord(&f.get(t, id).Status, cs.ID).Job
	again := func(job store.ID, state string) *ImportRecord {
		t.Helper()
		j, err := f.Services.Jobs.Retry(ctx, job, jobs.RetryOptions{Actor: f.Admin})
		if err != nil {
			t.Fatal(err)
		}
		f.Settle(t)
		mig := waitFor(t, f, id, func(st MigrationStatus) bool {
			rec := importRecord(&st, cs.ID)
			return st.Job == "" && rec.Job == j.ID && rec.State != "loading"
		})
		rec := importRecord(&mig.Status, cs.ID)
		if rec.State != state {
			t.Fatalf("tried again, the import is %+v: %s", rec, mig.Status.Failed)
		}
		return rec
	}
	second := again(first, "failed")
	if !strings.Contains(second.Error, "stopped part way") {
		t.Errorf("stopped again, the import says %q", second.Error)
	}
	f.clear(t, inTheWay)
	if rec := again(second.Job, "loaded"); rec.Error != "" {
		t.Errorf("the import that went on says %q", rec.Error)
	}
	mig := f.get(t, id)
	if mig.Status.Stage != StageImported || mig.Status.Failed != "" || len(mig.Status.Imports) != 1 {
		t.Errorf("the migration is %s: %s, %+v", mig.Status.Stage, mig.Status.Failed, mig.Status.Imports)
	}
	if site := stagedPath(t, mig, "site:example.com", "files"); !f.exists(t, site+".loaded") {
		t.Error("the site's files weren't put in place")
	}
}

// The same goes for one whose changes are retried from the changes screen,
// which doesn't know of the migration.
func TestImportRetriedAsChange(t *testing.T) {
	f := newFlow(t, "192.0.2.155")
	id, cs, inTheWay := stopImport(t, f)
	f.clear(t, inTheWay)
	if _, err := f.Services.Jobs.Retry(context.Background(), cs.Job, jobs.RetryOptions{Actor: f.Admin}); err != nil {
		t.Fatal(err)
	}
	f.Settle(t)
	mig := waitFor(t, f, id, func(st MigrationStatus) bool { return st.Job == "" && importRecord(&st, cs.ID).State == "loaded" })
	if mig.Status.Stage != StageImported || mig.Status.Failed != "" {
		t.Errorf("the migration is %s: %s", mig.Status.Stage, mig.Status.Failed)
	}
}

// One undone from there is rolled back, and what it brought can be
// imported again.
func TestImportUndoneAsChange(t *testing.T) {
	f := newFlow(t, "192.0.2.156")
	ctx := context.Background()
	id, cs, inTheWay := stopImport(t, f)
	f.clear(t, inTheWay)
	if _, err := f.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: f.Admin, ChangeSet: cs.ID}); err != nil {
		t.Fatal(err)
	}
	f.Settle(t)
	mig := waitFor(t, f, id, func(st MigrationStatus) bool { return importRecord(&st, cs.ID).State == "rolled_back" })
	if plan, err := f.m.buildImport(ctx, mig, nil); err != nil || len(plan.record.Accounts) != len(mig.Status.Plan.Accounts) {
		t.Errorf("importing again: %+v, %v", plan, err)
	}
	// Its own retry has nothing to go on with.
	f.importAll(t, id)
	if got := len(f.get(t, id).Status.Imports); got != 2 {
		t.Errorf("the migration has %d imports", got)
	}
}

// A load canceled, or cut short as the panel stopped, leaves its import to
// be tried again rather than at work for good.
func TestImportCutShort(t *testing.T) {
	f := newFlow(t, "192.0.2.157")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	cs := f.importAll(t, id)
	mig := waitFor(t, f, id, func(st MigrationStatus) bool { return importRecord(&st, cs.ID).State == "loaded" })
	job := importRecord(&mig.Status, cs.ID).Job
	args := []byte(`{"migration":"` + string(id) + `","changeSet":"` + string(cs.ID) + `"}`)
	end := func() string {
		t.Helper()
		if _, _, err := f.m.recordEnd(ctx, &jobs.Job{ID: job, Type: JobLoad, State: jobs.StateCanceled, Resource: id, Args: args}); err != nil {
			t.Fatal(err)
		}
		return importRecord(&f.get(t, id).Status, cs.ID).State
	}
	if state := end(); state != "loaded" {
		t.Errorf("an import that is done became %s", state)
	}
	if err := f.m.setStatus(ctx, id, func(st *MigrationStatus) { setImport(st, cs.ID, "loading", "") }); err != nil {
		t.Fatal(err)
	}
	if state := end(); state != "failed" {
		t.Errorf("an import cut short is %s", state)
	}
}
