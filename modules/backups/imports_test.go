package backups

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// importOnce asks for an archive's import through the API, applied, with
// an Idempotency-Key, as a client that sends it again when the answer is
// lost does.
func (te *testEnv) importOnce(t *testing.T, acct store.ID, archive, key string) (int, ImportResult) {
	t.Helper()
	srv := te.apiServer(t, te.Admin)
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/backups/imports?owner=account:"+string(acct), strings.NewReader(`{"path":"`+archive+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var out ImportResult
	if resp.StatusCode >= 300 {
		t.Logf("importing %s = %d %s", archive, resp.StatusCode, data)
		return resp.StatusCode, out
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("importing %s: %v: %s", archive, err, data)
	}
	return resp.StatusCode, out
}

// keptImport is the import kept for a change set.
func (te *testEnv) keptImport(t *testing.T, cs store.ID) importRecord {
	t.Helper()
	list, err := te.m.records().Imports(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range list {
		if imp.ChangeSet == cs {
			return imp
		}
	}
	t.Fatalf("no import is kept for %s: %+v", cs, list)
	return importRecord{}
}

// importJobs lists the import jobs of an account.
func (te *testEnv) importJobs(t *testing.T, scope store.Scope) []*jobs.Job {
	t.Helper()
	list, _, err := te.Queue.List(ctx, jobs.Filter{Type: jobImport, Scopes: []store.Scope{scope}})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// importedInto checks that an import's job put its data in place.
func (te *testEnv) importedInto(t *testing.T, slug string, job store.ID) {
	t.Helper()
	if done := te.wait(t, job); done.State != jobs.StateSucceeded {
		t.Fatalf("the import's job = %s %+v", done.State, done.Error)
	}
	if from := te.read(t, importedFrom(slug, "shop")); !strings.HasPrefix(from, ArchivesDir+"/import-") {
		t.Errorf("the site's data was put in place from %q", from)
	}
}

// A retry of an import's request, as when its answer was lost, is answered
// as the first request was: with its change set, its job and what it
// skipped, and it starts nothing again.
func TestImportRetryIsAnsweredAsTheFirstWas(t *testing.T) {
	te := newEnv(t)
	data := te.exportArchive(t, capabilities.ArchiveItem{
		Type: capabilities.ItemMailDomain, Key: "mail_domain:shop.example.com", Title: "shop.example.com",
		MailDomain: &capabilities.MailDomainItem{Domain: "shop.example.com"},
	})
	other, slug := te.account(t)
	upload := accountHome(slug) + "/shop.tar.zst"
	te.put(t, upload, data)

	code, first := te.importOnce(t, other.ID, upload, "import-shop")
	if code != http.StatusAccepted || first.ChangeSet == nil || first.Job == "" || len(first.Skipped) != 1 {
		t.Fatalf("the import = %d %+v", code, first)
	}
	code, again := te.importOnce(t, other.ID, upload, "import-shop")
	if code != http.StatusAccepted || again.ChangeSet == nil || again.ChangeSet.ID != first.ChangeSet.ID {
		t.Fatalf("its retry = %d %+v", code, again)
	}
	if again.Job != first.Job || !reflect.DeepEqual(again.Skipped, first.Skipped) {
		t.Errorf("its retry names the job %q and skipped %+v; the first named %q and %+v", again.Job, again.Skipped, first.Job, first.Skipped)
	}
	te.importedInto(t, slug, first.Job)
	if list := te.importJobs(t, other); len(list) != 1 {
		t.Errorf("the import and its retry started %d jobs", len(list))
	}
}

// When the first request made the import's change set but couldn't queue
// the job that puts its data in place, its retry queues it.
func TestImportRetryStartsTheJobTheFirstRequestCouldnt(t *testing.T) {
	te := newEnv(t)
	data := te.exportArchive(t)
	other, slug := te.account(t)
	upload := accountHome(slug) + "/shop.tar.zst"
	te.put(t, upload, data)
	// Nothing else starts the job meanwhile: neither the module's
	// following of the change sets applied nor its scheduler.
	if err := te.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	plan, err := te.m.planImport(ctx, te.Services, other, ImportRequest{Path: upload})
	if err != nil {
		t.Fatal(err)
	}
	if err := te.m.records().PutImport(ctx, newImportRecord(plan, other, upload, te.Admin, time.Now())); err != nil {
		t.Fatal(err)
	}
	const key = "import-shop"
	cs, err := te.Pipeline.Submit(ctx, changeset.Request{Actor: te.Admin, Title: plan.Request.Title, Changes: plan.Request.Changes, IdempotencyKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if done, err := waitChangeSet(ctx, te.Services, cs.ID); err != nil || done.State != changeset.StateApplied {
		t.Fatalf("the import's change set: %+v, %v", done, err)
	}
	if list := te.importJobs(t, other); len(list) != 0 {
		t.Fatalf("the import has jobs before its retry: %+v", list)
	}

	code, out := te.importOnce(t, other.ID, upload, key)
	if code != http.StatusAccepted || out.ChangeSet == nil || out.ChangeSet.ID != cs.ID || out.Job == "" {
		t.Fatalf("the retry = %d %+v", code, out)
	}
	te.importedInto(t, slug, out.Job)
	if job, err := te.Queue.Get(ctx, out.Job); err != nil || job.Actor == nil || job.Actor.ID != te.Admin.ID || job.Scope != other {
		t.Errorf("the job is %+v, %v", job, err)
	}
	if _, again := te.importOnce(t, other.ID, upload, key); again.Job != out.Job {
		t.Errorf("a further retry names the job %q, not %q", again.Job, out.Job)
	}
}

// A preview applied later by its ID, as the changes screen applies one,
// starts the import's job then, as the one who applied it.
func TestImportPreviewAppliedByItsIDStartsItsJob(t *testing.T) {
	te := newEnv(t)
	data := te.exportArchive(t)
	other, slug := te.account(t)
	upload := accountHome(slug) + "/shop.tar.zst"
	te.put(t, upload, data)

	code, preview, _ := te.importArchive(t, other.ID, upload, true)
	if code != http.StatusOK || preview.ChangeSet == nil || !preview.ChangeSet.DryRun || preview.Job != "" {
		t.Fatalf("previewing the import = %d %+v", code, preview)
	}
	if imp := te.keptImport(t, preview.ChangeSet.ID); imp.Job != "" {
		t.Fatalf("the preview started the job %s", imp.Job)
	}
	if _, err := te.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: te.Admin, ChangeSet: preview.ChangeSet.ID}); err != nil {
		t.Fatal(err)
	}
	var job store.ID
	eventually(t, "the job of the import applied from its preview", func() bool {
		list, err := te.m.records().Imports(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range list {
			if imp.ChangeSet == preview.ChangeSet.ID && imp.Job != "" {
				job = imp.Job
			}
		}
		return job != ""
	})
	te.importedInto(t, slug, job)
	if got, err := te.Queue.Get(ctx, job); err != nil || got.Actor == nil || got.Actor.ID != te.Admin.ID {
		t.Errorf("the job is %+v, %v", got, err)
	}
	if list := te.importJobs(t, other); len(list) != 1 {
		t.Errorf("applying the preview started %d jobs", len(list))
	}
}

// An import applied while the module didn't follow the change sets
// applied, as while the panel was down, gets its job from the scheduler;
// a preview that wasn't applied gets none.
func TestImportAppliedUnseenGetsItsJobFromTheScheduler(t *testing.T) {
	te := newEnv(t)
	data := te.exportArchive(t)
	other, slug := te.account(t)
	upload := accountHome(slug) + "/shop.tar.zst"
	te.put(t, upload, data)
	code, preview, _ := te.importArchive(t, other.ID, upload, true)
	if code != http.StatusOK || preview.ChangeSet == nil {
		t.Fatalf("previewing the import = %d %+v", code, preview)
	}
	if err := te.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := te.m.startAppliedImports(ctx, te.Services); err != nil {
		t.Fatal(err)
	}
	if imp := te.keptImport(t, preview.ChangeSet.ID); imp.Job != "" {
		t.Fatalf("a preview that wasn't applied got the job %s", imp.Job)
	}
	if _, err := te.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: te.Admin, ChangeSet: preview.ChangeSet.ID}); err != nil {
		t.Fatal(err)
	}
	if done, err := waitChangeSet(ctx, te.Services, preview.ChangeSet.ID); err != nil || done.State != changeset.StateApplied {
		t.Fatalf("the import's change set: %+v, %v", done, err)
	}
	if imp := te.keptImport(t, preview.ChangeSet.ID); imp.Job != "" {
		t.Fatalf("the import got the job %s while nothing followed it", imp.Job)
	}
	te.m.tick(ctx, te.Services, te.m.clock())
	imp := te.keptImport(t, preview.ChangeSet.ID)
	if imp.Job == "" {
		t.Fatal("the scheduler didn't start the import's job")
	}
	te.importedInto(t, slug, imp.Job)
	// It starts it once.
	te.m.tick(ctx, te.Services, te.m.clock())
	if list := te.importJobs(t, other); len(list) != 1 {
		t.Errorf("the scheduler started %d jobs", len(list))
	}
}

// What an import makes starts once the import put its data in place, or
// failed to, however long after its changes the import's job starts.
func TestWhatAnImportMakesStartsWithItsData(t *testing.T) {
	for _, tc := range []struct {
		name string
		// preview is whether a preview is applied, and unseen whether nothing
		// starts its job until the scheduler does.
		preview, unseen bool
		// fails is whether the data can't be put in place.
		fails bool
	}{
		{name: "asked for"},
		{name: "applied from its preview", preview: true},
		{name: "applied unseen", preview: true, unseen: true},
		{name: "without its data", fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newEnv(t)
			te.runs.turnOn(nil)
			data := te.exportArchive(t)
			other, slug := te.account(t)
			upload := accountHome(slug) + "/shop.tar.zst"
			te.put(t, upload, data)
			if tc.fails {
				te.write(t, importedFrom(slug, "shop"), map[string]string{"in": "the way"})
			}
			_, out, _ := te.importArchive(t, other.ID, upload, tc.preview)
			if out.ChangeSet == nil {
				t.Fatalf("the import = %+v", out)
			}
			made := te.keptImport(t, out.ChangeSet.ID).Made
			if tc.preview {
				if tc.unseen {
					if err := te.m.Stop(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := te.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: te.Admin, ChangeSet: out.ChangeSet.ID}); err != nil {
					t.Fatal(err)
				}
			}
			if done, err := waitChangeSet(ctx, te.Services, out.ChangeSet.ID); err != nil || done.State != changeset.StateApplied {
				t.Fatalf("the import's change set: %+v, %v", done, err)
			}
			if tc.unseen {
				if waits := te.awaiting(t); len(made) == 0 || !waits[made[0]] || te.running(slug, "shop") {
					t.Fatalf("before the import's job, %v of %v wait; the site runs: %v", waits, made, te.running(slug, "shop"))
				}
				te.m.tick(ctx, te.Services, te.m.clock())
			}
			eventually(t, "the site running", func() bool { return te.running(slug, "shop") })
			started := te.did("files.write", func(p string) bool { return p == runningFile(slug, "shop") })
			placed := te.did("files.write", func(p string) bool { return p == importedFrom(slug, "shop") })
			list := te.importJobs(t, other)
			if len(list) != 1 {
				t.Fatalf("the import has %d jobs", len(list))
			}
			if job := te.wait(t, list[0].ID); (job.State == jobs.StateSucceeded) == tc.fails || !tc.fails && (placed < 0 || started < placed) {
				t.Errorf("the job = %s %+v; the site's data was put in place at %d and the site started at %d", job.State, job.Error, placed, started)
			}
			if waits := te.awaiting(t); len(waits) != 0 {
				t.Errorf("after the import, %v wait", waits)
			}
		})
	}
}

// The panel database keeps imports, and queues an import's job in the
// same transaction as the write that names it, so a job queued by an
// update that fails goes with it.
func TestImportRecordsInThePanelDatabase(t *testing.T) {
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(ctx, "backups", New().Migrations()); err != nil {
		t.Fatal(err)
	}
	queue, err := jobs.NewSQL(ctx, db, jobs.ManagerOptions{Workers: 1, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Stop(context.Background()) })
	if err := queue.Handle(jobs.Type{Name: jobImport, Run: func(context.Context, *jobs.Job, json.RawMessage, jobs.Reporter) (any, error) {
		return nil, nil
	}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	acct := store.AccountScope(store.NewID("acct"))
	imp := importRecord{ID: store.NewID("bkimp"), Created: now, importDetail: importDetail{
		Scope: acct, Made: []store.ID{store.NewID("site")},
		Skipped: []capabilities.SkippedItem{{Key: "mail_domain:shop.example.com", Reason: "no module that is on takes mail_domain items"}},
		Args: importArgs{Source: "/srv/racksail/accounts/acme/shop.tar.zst", Size: 10, Dir: ArchivesDir + "/import-x/unpacked", Steps: []agent.Step{
			agent.EnsureDir.Step(agent.EnsureDirInput{Path: "/srv/racksail/accounts/acme/sites/shop", Mode: 0o755}),
		}},
	}}
	// Steps read back hold their input as JSON does.
	asJSON := func(v any) any {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var out any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	same := func(a, b importRecord) bool {
		return a.ID == b.ID && a.ChangeSet == b.ChangeSet && a.Job == b.Job && a.Created.Equal(b.Created) &&
			reflect.DeepEqual(asJSON(a.importDetail), asJSON(b.importDetail))
	}
	for name, rec := range map[string]records{"database": newSQLRecords(db), "memory": newMemoryRecords()} {
		if err := rec.PutImport(ctx, imp); err != nil {
			t.Fatal(name, err)
		}
		list, err := rec.Imports(ctx)
		if err != nil || len(list) != 1 || !same(list[0], imp) {
			t.Fatalf("%s: the imports kept = %+v, %v; want %+v", name, list, err, imp)
		}
		if _, err := rec.UpdateImport(ctx, store.NewID("bkimp"), func(context.Context, *importRecord) error { return nil }); !store.ErrNotFound.Is(err) {
			t.Errorf("%s: updating an import that isn't kept: %v", name, err)
		}
		got, err := rec.UpdateImport(ctx, imp.ID, func(_ context.Context, imp *importRecord) error {
			imp.ChangeSet, imp.Job = "cs_1", "job_1"
			return nil
		})
		if err != nil || got.ChangeSet != "cs_1" || got.Job != "job_1" {
			t.Fatalf("%s: updating the import = %+v, %v", name, got, err)
		}
		if list, _ := rec.Imports(ctx); len(list) != 1 || list[0].Job != "job_1" || list[0].ChangeSet != "cs_1" || !list[0].Created.Equal(now) {
			t.Errorf("%s: the import kept after the update = %+v", name, list)
		}
		if err := rec.PruneImports(ctx, now); err != nil {
			t.Fatal(name, err)
		}
		if list, _ := rec.Imports(ctx); len(list) != 1 {
			t.Errorf("%s: pruning what was asked for before it took the import", name)
		}
		if err := rec.PruneImports(ctx, now.Add(time.Second)); err != nil {
			t.Fatal(name, err)
		}
		if list, _ := rec.Imports(ctx); len(list) != 0 {
			t.Errorf("%s: pruning kept %+v", name, list)
		}
		if err := rec.PutImport(ctx, imp); err != nil {
			t.Fatal(name, err)
		}
		if err := rec.DropImport(ctx, imp.ID); err != nil {
			t.Fatal(name, err)
		}
		if list, _ := rec.Imports(ctx); len(list) != 0 {
			t.Errorf("%s: dropping kept %+v", name, list)
		}
	}

	rec := newSQLRecords(db)
	if err := rec.PutImport(ctx, imp); err != nil {
		t.Fatal(err)
	}
	enqueue := func(ctx context.Context, imp *importRecord) error {
		job, err := queue.Enqueue(ctx, jobImport, imp.Args, jobs.Options{Scope: imp.Scope})
		if err != nil {
			return err
		}
		imp.Job = job.ID
		return nil
	}
	stop := errors.New("the update stopped")
	if _, err := rec.UpdateImport(ctx, imp.ID, func(ctx context.Context, imp *importRecord) error {
		if err := enqueue(ctx, imp); err != nil {
			return err
		}
		return stop
	}); !errors.Is(err, stop) {
		t.Fatalf("the update that fails: %v", err)
	}
	if list, _, err := queue.List(ctx, jobs.Filter{Type: jobImport}); err != nil || len(list) != 0 {
		t.Fatalf("an update that failed left the jobs %+v, %v", list, err)
	}
	got, err := rec.UpdateImport(ctx, imp.ID, enqueue)
	if err != nil || got.Job == "" {
		t.Fatalf("the update = %+v, %v", got, err)
	}
	if job, err := queue.Get(ctx, got.Job); err != nil || job.Type != jobImport || job.Scope != acct {
		t.Errorf("the import's job is %+v, %v", job, err)
	}
}
