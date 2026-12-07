package automations

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// openDB opens a panel database of the test's own with the tables of the
// migrations given, or of all of them.
func openDB(t *testing.T, fsys fs.FS) *store.DB {
	t.Helper()
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if fsys == nil {
		fsys = New().Migrations()
	}
	if err := db.Migrate(ctx, ID, fsys); err != nil {
		t.Fatal(err)
	}
	return db
}

// Both kinds of records keep runs alike: they select, count and page the
// same, and pruning keeps the newest runs of each workflow that ended,
// within the days kept, and every run that hasn't ended.
func TestRecords(t *testing.T) {
	for name, open := range map[string]func(t *testing.T) records{
		"memory":   func(t *testing.T) records { return newMemoryRecords() },
		"database": func(t *testing.T) records { return newSQLRecords(openDB(t, nil)) },
	} {
		t.Run(name, func(t *testing.T) {
			rec := open(t)
			base := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
			put := func(id string, wf store.ID, queued time.Duration, state string, waiting string) {
				r := &Run{ID: store.ID(id), Workflow: wf, WorkflowName: string(wf), State: state, Queued: base.Add(queued), Spec: WorkflowSpec{Name: string(wf)}}
				if finished(state) {
					r.Ended = r.Queued.Add(10 * time.Minute)
				}
				if waiting != "" {
					r.Waiting = &Waiting{Reason: waiting}
				}
				if err := rec.PutRun(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			a, b := store.ID("auwf_a"), store.ID("auwf_b")
			for i, state := range []string{RunSucceeded, RunSucceeded, RunFailed, RunSucceeded, RunSucceeded} {
				put("aurun_a"+string(rune('1'+i)), a, time.Duration(i)*time.Hour, state, "")
			}
			put("aurun_a6", a, 5*time.Hour, RunWaiting, "approval")
			put("aurun_a7", a, 6*time.Hour, RunQueued, "")
			put("aurun_b1", b, -48*time.Hour, RunFailed, "")
			put("aurun_b2", b, time.Hour, RunWaiting, "wait")

			count := func(q runQuery) int {
				t.Helper()
				n, err := rec.Count(ctx, q)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			for _, c := range []struct {
				q    runQuery
				want int
			}{
				{runQuery{}, 9},
				{runQuery{Workflows: []store.ID{a}}, 7},
				{runQuery{Workflows: []store.ID{}}, 0},
				{runQuery{State: RunWaiting, Reason: "approval"}, 1},
				{runQuery{State: RunWaiting}, 2},
				// a3 ended at 14:10, b1 two days before.
				{runQuery{State: RunFailed, EndedSince: base}, 1},
				// a4 and a5 ended at 15:10 and 16:10.
				{runQuery{EndedSince: base.Add(3 * time.Hour)}, 2},
				// a7 is a's newest run and b2 b's.
				{runQuery{Latest: true}, 2},
				{runQuery{Latest: true, State: RunWaiting}, 1},
				{runQuery{Latest: true, State: RunFailed}, 0},
				{runQuery{Latest: true, Workflows: []store.ID{b}}, 1},
			} {
				if got := count(c.q); got != c.want {
					t.Errorf("counting %+v = %d, want %d", c.q, got, c.want)
				}
			}
			waiting, _, err := rec.Runs(ctx, runQuery{State: RunWaiting, Reason: "approval"})
			if err != nil || len(waiting) != 1 || waiting[0].ID != "aurun_a6" {
				t.Errorf("runs waiting for approval = %v, %v", waiting, err)
			}
			first, next, err := rec.Runs(ctx, runQuery{Latest: true, Limit: 1})
			if err != nil || len(first) != 1 || first[0].ID != "aurun_a7" || next == "" {
				t.Fatalf("the first page of newest runs = %v, %q, %v", first, next, err)
			}
			second, next, err := rec.Runs(ctx, runQuery{Latest: true, Limit: 1, Cursor: next})
			if err != nil || len(second) != 1 || second[0].ID != "aurun_b2" || next != "" {
				t.Errorf("the second page of newest runs = %v, %q, %v", second, next, err)
			}

			if err := rec.Prune(ctx, base.Add(-24*time.Hour), 2); err != nil {
				t.Fatal(err)
			}
			var ids []string
			cursor := ""
			for {
				page, next, err := rec.Runs(ctx, runQuery{Limit: 2, Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range page {
					ids = append(ids, string(r.ID))
				}
				if next == "" {
					break
				}
				cursor = next
			}
			if got, want := strings.Join(ids, " "), "aurun_a7 aurun_a6 aurun_a5 aurun_a4 aurun_b2"; got != want {
				t.Errorf("after pruning, the runs = %s, want %s", got, want)
			}

			// Clearing drops every run and mark.
			if err := rec.SetMark(ctx, markSchedule+"auwf_a/hourly", "2026-11-09T12:00:00Z"); err != nil {
				t.Fatal(err)
			}
			if err := rec.Clear(ctx); err != nil {
				t.Fatal(err)
			}
			if n := count(runQuery{}); n != 0 {
				t.Errorf("after clearing, %d runs are left", n)
			}
			if v, err := rec.Mark(ctx, markSchedule+"auwf_a/hourly"); err != nil || v != "" {
				t.Errorf("after clearing, the mark = %q, %v", v, err)
			}
		})
	}
}

// The database fills in when runs recorded before it kept end times ended.
func TestRecordedEnds(t *testing.T) {
	first, err := fs.ReadFile(migrations, "migrations/0001_create_automations.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := openDB(t, fstest.MapFS{"0001_create_automations.sql": {Data: first}})
	for _, row := range []struct{ id, state, doc string }{
		{"aurun_1", RunFailed, `{"id":"aurun_1","workflow":"auwf_a","state":"failed","queued":"2026-11-09T12:00:00Z","ended":"2026-11-09T12:00:01.5Z","steps":[]}`},
		{"aurun_2", RunRunning, `{"id":"aurun_2","workflow":"auwf_a","state":"running","queued":"2026-11-09T12:00:00Z","steps":[]}`},
	} {
		if _, err := db.Exec(ctx, `INSERT INTO automations_runs (id, workflow, state, queued, doc) VALUES (?, 'auwf_a', ?, ?, ?)`,
			row.id, row.state, store.FormatTime(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)), row.doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(ctx, ID, New().Migrations()); err != nil {
		t.Fatal(err)
	}
	rec := newSQLRecords(db)
	at := time.Date(2026, 11, 9, 12, 0, 1, 0, time.UTC)
	for since, want := range map[time.Time]int{at: 1, at.Add(time.Second): 0} {
		if n, err := rec.Count(ctx, runQuery{EndedSince: since}); err != nil || n != want {
			t.Errorf("runs that ended since %s = %d, %v; want %d", since.Format(time.RFC3339), n, err, want)
		}
	}
}

// The overview counts every run that waits for approval and every run that
// failed in the last day, however many newer runs there are, among the
// workflows the person may read.
func TestOverview(t *testing.T) {
	e := newEnv(t)
	acct := e.Account(t)
	simple := func(name string) WorkflowSpec {
		return WorkflowSpec{Name: name, Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}}
	}
	server, theirs := e.create(t, store.ServerScope(), simple("Server's")), e.create(t, acct, simple("Account's"))
	// The runs below are records alone, with no steps to take, so the
	// engine's own loop is kept from moving them on.
	e.m.work.Lock()
	defer e.m.work.Unlock()
	now := e.clock.Now()
	n := 0
	put := func(wf *store.Object[WorkflowSpec, WorkflowStatus], age time.Duration, state string, ended time.Duration, waiting string) {
		n++
		r := &Run{ID: store.NewID("aurun"), Workflow: wf.ID, WorkflowName: wf.Spec.Name, Scope: wf.Scope, State: state, Queued: now.Add(-age), Spec: wf.Spec}
		if finished(state) {
			r.Ended = now.Add(-ended)
		}
		if waiting != "" {
			r.Waiting = &Waiting{Reason: waiting, Message: "Sure?"}
		}
		if err := e.m.records().PutRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	put(server, 50*time.Hour, RunWaiting, 0, "approval")
	put(theirs, 49*time.Hour, RunWaiting, 0, "approval")
	put(server, 48*time.Hour, RunWaiting, 0, "wait")
	// Queued two days ago and failed an hour ago, after an approval.
	put(server, 47*time.Hour, RunFailed, time.Hour, "")
	put(theirs, 46*time.Hour, RunFailed, 3*time.Hour, "")
	put(server, 45*time.Hour, RunFailed, 44*time.Hour, "")
	for i := range 150 {
		put(server, time.Duration(150-i)*time.Minute, RunSucceeded, 0, "")
	}

	as := func(a *auth.Actor) Overview {
		t.Helper()
		c := auth.WithActor(ctx, a)
		ids, err := readableWorkflows(c, e.Services, "")
		if err != nil {
			t.Fatal(err)
		}
		out, err := e.m.overview(c, ids)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	all := as(e.Admin)
	if all.Approvals != 2 || len(all.Waiting) != 2 || all.Waiting[0].Workflow != theirs.ID || all.Failed != 2 {
		t.Errorf("the admin's overview = %d approvals %+v, %d failed", all.Approvals, all.Waiting, all.Failed)
	}
	if all.Last == nil || all.Last.Workflow != server.ID || all.Last.State != RunSucceeded {
		t.Errorf("the newest run = %+v", all.Last)
	}
	if all.Waiting[0].Waiting == nil || all.Waiting[0].Waiting.Message != "" {
		t.Errorf("the overview has an approval's message: %+v", all.Waiting[0].Waiting)
	}
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: acct}}}
	if mine := as(owner); mine.Approvals != 1 || mine.Failed != 1 || mine.Last == nil || mine.Last.Workflow != theirs.ID {
		t.Errorf("the account owner's overview = %+v", mine)
	}
}

// Over HTTP, the runs list gives each workflow's newest run when asked for
// those, and the overview counts what waits and what failed.
func TestRunsAPI(t *testing.T) {
	e := newEnv(t)
	simple := func(name string) WorkflowSpec {
		return WorkflowSpec{Name: name, Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}}
	}
	one, two := e.create(t, store.ServerScope(), simple("One")), e.create(t, store.ServerScope(), simple("Two"))
	// As in TestOverview, the engine's loop leaves these records alone.
	e.m.work.Lock()
	defer e.m.work.Unlock()
	now := e.clock.Now()
	put := func(id string, wf *store.Object[WorkflowSpec, WorkflowStatus], age time.Duration, state string) {
		r := &Run{ID: store.ID(id), Workflow: wf.ID, WorkflowName: wf.Spec.Name, Scope: wf.Scope, State: state, Queued: now.Add(-age), Spec: wf.Spec}
		if finished(state) {
			r.Ended = r.Queued.Add(time.Minute)
		}
		if state == RunWaiting {
			r.Waiting = &Waiting{Reason: "approval", Message: "Go on?"}
		}
		if err := e.m.records().PutRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	put("aurun_1", one, 3*time.Hour, RunSucceeded)
	put("aurun_2", one, 2*time.Hour, RunWaiting)
	put("aurun_3", two, 5*time.Hour, RunSucceeded)
	put("aurun_4", two, time.Hour, RunFailed)

	// The panel's own configuration, which names the schemas of other
	// modules' types apart from the module's own.
	a := humatest.Wrap(t, humago.New(http.NewServeMux(), httpapi.Config("test", "1.0.0")))
	a.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), e.Admin)))
	})
	e.m.RegisterAPI(a, e.Services)
	get := func(path string, into any) {
		t.Helper()
		resp := a.Get(path)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, resp.Code, resp.Body)
		}
		if err := json.Unmarshal(resp.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(runs []RunSummary) string {
		out := make([]string, len(runs))
		for i, r := range runs {
			out[i] = string(r.ID)
		}
		return strings.Join(out, " ")
	}
	var list struct{ Runs []RunSummary }
	get("/api/v1/automations/runs", &list)
	if got := ids(list.Runs); got != "aurun_4 aurun_2 aurun_1 aurun_3" {
		t.Errorf("the runs = %s", got)
	}
	get("/api/v1/automations/runs?latest=true", &list)
	if got := ids(list.Runs); got != "aurun_4 aurun_2" {
		t.Errorf("the newest run of each workflow = %s", got)
	}
	get("/api/v1/automations/runs?latest=true&state=failed", &list)
	if got := ids(list.Runs); got != "aurun_4" {
		t.Errorf("the newest runs that failed = %s", got)
	}
	var over Overview
	get("/api/v1/automations/overview", &over)
	if over.Approvals != 1 || over.Failed != 1 || ids(over.Waiting) != "aurun_2" || over.Last == nil || over.Last.ID != "aurun_4" {
		t.Errorf("the overview = %+v", over)
	}
	if over.Waiting[0].Waiting == nil || over.Waiting[0].Waiting.Message != "" {
		t.Errorf("the overview has an approval's message: %+v", over.Waiting[0].Waiting)
	}
}

// Whoever adds a workflow chooses among the places their grants reach: the
// whole server, or the resellers and accounts they hold grants on, a
// reseller's customers' accounts included. Someone who may add workflows
// nowhere is refused.
func TestPlaces(t *testing.T) {
	e := newEnv(t)
	reseller := store.NewID("rsl")
	first, second, own := e.Account(t), e.Account(t), e.Account(t)
	e.Services.Authorizer.(*auth.RoleAuthorizer).SetOwnership(customers{first.ID: reseller, second.ID: reseller})
	person := func(grants ...auth.Grant) *auth.Actor {
		return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "someone", Source: auth.SourceUI, Grants: grants}
	}
	var actor *auth.Actor
	a := humatest.Wrap(t, humago.New(http.NewServeMux(), httpapi.Config("test", "1.0.0")))
	a.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), actor)))
	})
	e.m.RegisterAPI(a, e.Services)
	scopes := func(list []store.Scope) string {
		out := make([]string, len(list))
		for i, sc := range list {
			out[i] = sc.String()
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	for name, tc := range map[string]struct {
		actor  *auth.Actor
		server bool
		scopes []store.Scope
	}{
		"the admin":  {e.Admin, true, nil},
		"a reseller": {person(auth.Grant{Role: auth.RoleReseller, Scope: store.ResellerScope(reseller)}), false, []store.Scope{store.ResellerScope(reseller), first, second}},
		"an owner":   {person(auth.Grant{Role: auth.RoleOwner, Scope: own}), false, []store.Scope{own}},
		"a collaborator who may add them": {person(auth.Grant{Role: auth.RoleCollaborator, Scope: first, Permissions: []auth.Permission{"automations.workflow.create"}},
			auth.Grant{Role: auth.RoleReadOnly, Scope: second}), false, []store.Scope{first}},
	} {
		actor = tc.actor
		resp := a.Get("/api/v1/automations/places")
		var got Places
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &got) != nil {
			t.Errorf("%s: %d %s", name, resp.Code, resp.Body)
			continue
		}
		if got.Server != tc.server || scopes(got.Scopes) != scopes(tc.scopes) {
			t.Errorf("%s may add workflows at server=%v %s, want server=%v %s", name, got.Server, scopes(got.Scopes), tc.server, scopes(tc.scopes))
		}
	}
	actor = person(auth.Grant{Role: auth.RoleReadOnly, Scope: first})
	if resp := a.Get("/api/v1/automations/places"); resp.Code != http.StatusForbidden {
		t.Errorf("someone who may add workflows nowhere: %d %s", resp.Code, resp.Body)
	}
}
