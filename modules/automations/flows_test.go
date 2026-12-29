package automations

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

var ctx = context.Background()

// fakeClock is a clock tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// people are the panel's users as the identity service describes them.
type people struct {
	mu    sync.Mutex
	users map[store.ID]auth.DirectoryUser
}

func (p *people) add(u auth.DirectoryUser) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.users[u.ID] = u
}

func (p *people) User(ctx context.Context, id store.ID) (auth.DirectoryUser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	u, ok := p.users[id]
	if !ok {
		return auth.DirectoryUser{}, store.ErrNotFound.New("what", string(id))
	}
	return u, nil
}

// Members are the users with a grant on the account itself.
func (p *people) Members(ctx context.Context, account store.ID) ([]auth.DirectoryUser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []auth.DirectoryUser
	for _, u := range p.users {
		for _, g := range u.Grants {
			if g.Scope == store.AccountScope(account) {
				out = append(out, u)
				break
			}
		}
	}
	return out, nil
}

func (p *people) SSHKeys(ctx context.Context, user store.ID) ([]auth.SSHKey, error) { return nil, nil }

// harness is a panel with the module on and a clock the test moves, with
// the panel's users and the notifications it queues.
type harness struct {
	*modulestest.Env
	m      *Module
	clock  *fakeClock
	people *people
	notify *notify.Service
}

func newEnv(t *testing.T, more ...func(*modulestest.Options)) *harness {
	t.Helper()
	m := New()
	clock := &fakeClock{now: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	m.now = clock.Now
	opts := modulestest.Options{Machine: sim.New(sim.Options{Clock: clock.Now}), Kinds: []store.Kind{notify.ChannelKind, notify.PreferencesKind}}
	for _, f := range more {
		f(&opts)
	}
	e := modulestest.New(t, opts, modulestest.StandIn("ai"), modulestest.StandIn("marketplace"), m)
	dir := &people{users: map[store.ID]auth.DirectoryUser{}}
	dir.add(auth.DirectoryUser{ID: e.Admin.ID, Username: "admin", Email: "admin@example.com", Grants: e.Admin.Grants})
	e.Services.Identity = dir
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "notify.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	n, err := notify.NewSQL(ctx, db, notify.Options{Store: e.Store, Log: e.Events, Authorizer: e.Services.Authorizer,
		Directory: notify.Users(func() auth.Directory { return dir })})
	if err != nil {
		t.Fatal(err)
	}
	e.Services.Notify = n
	e.TurnOn(t, ID)
	return &harness{Env: e, m: m, clock: clock, people: dir, notify: n}
}

// sent lists the notifications queued, oldest first, as "to: title".
func (e *harness) sent(t *testing.T) []string {
	t.Helper()
	list, _, err := e.notify.Deliveries(ctx, notify.DeliveryFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := len(list) - 1; i >= 0; i-- {
		d := list[i]
		to := d.Address
		switch {
		case d.Channel != "":
			to = string(d.Channel)
		case d.Person != "":
			to = string(d.Person)
		}
		out = append(out, to+": "+d.Title)
	}
	return out
}

// channel puts a notification channel in the store, as adding one would.
func (e *harness) channel(t *testing.T) store.ID {
	t.Helper()
	id := store.NewID(notify.ChannelKind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: notify.ChannelKind.Name(), Scope: store.ServerScope()}, Spec: json.RawMessage(`{"name":"ops"}`)})
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// create makes a workflow as the admin and returns it once applied.
func (e *harness) create(t *testing.T, scope store.Scope, spec WorkflowSpec) *store.Object[WorkflowSpec, WorkflowStatus] {
	t.Helper()
	id := store.NewID(Workflow.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Create " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Workflow.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	wf, err := Workflow.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return wf
}

// action takes one of a workflow's actions as actor.
func (e *harness) action(t *testing.T, actor *auth.Actor, wf store.ID, action string, input any) (*changeset.ChangeSet, error) {
	t.Helper()
	return e.Submit(t, changeset.Request{Actor: actor, Title: action, Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Workflow.Name(), ID: wf, Action: action, Input: modulestest.JSON(t, input),
	}}})
}

// runNow starts a run by hand and returns it.
func (e *harness) runNow(t *testing.T, wf store.ID, in RunInput) *Run {
	t.Helper()
	cs, err := e.action(t, e.Admin, wf, "run", in)
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("running: %v %+v", err, cs)
	}
	runs, _, err := e.m.records().Runs(ctx, runQuery{Workflows: []store.ID{wf}, Limit: 1})
	if err != nil || len(runs) == 0 {
		t.Fatalf("no run: %v", err)
	}
	return runs[0]
}

// settle lets runs go on: change sets' jobs end and the clock moves past
// the engine's polls, until the run ends or waits for something the test
// has to do.
func (e *harness) settle(t *testing.T, id store.ID) *Run {
	t.Helper()
	var run *Run
	for range 40 {
		e.Settle(t)
		e.m.drain(ctx)
		e.Settle(t)
		// The engine's own loop records a run's end before it tells anyone
		// of it, all in one pass, so the run is read between passes.
		e.m.work.Lock()
		got, err := e.m.records().Run(ctx, id)
		e.m.work.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		run = got
		if finished(run.State) || (run.State == RunWaiting && run.Waiting != nil && run.Waiting.Reason != "change") {
			return run
		}
		e.clock.Add(3 * time.Second)
	}
	t.Fatalf("the run didn't settle: %+v", run)
	return nil
}

// address makes a webhook's address as actor and returns its signature.
func (e *harness) address(t *testing.T, actor *auth.Actor, wf store.ID, trigger string) (string, error) {
	t.Helper()
	out, err := e.m.makeAddress(auth.WithActor(ctx, actor), e.Services, &addressInput{ID: wf, Trigger: trigger})
	if err != nil {
		return "", err
	}
	e.Settle(t)
	if out.Body.ChangeSet == nil || out.Body.ChangeSet.DryRun || out.Body.ChangeSet.State == changeset.StateFailed || out.Body.URL != out.Body.Path {
		t.Fatalf("making an address = %+v", out.Body)
	}
	want := "/automations/webhooks/" + string(wf) + "/" + trigger + "?signature="
	at := strings.Index(out.Body.Path, want)
	if at < 0 {
		t.Fatalf("the address = %s", out.Body.Path)
	}
	return out.Body.Path[at+len(want):], nil
}

func steps(run *Run) string {
	var parts []string
	for _, s := range run.Steps {
		parts = append(parts, s.ID+"="+s.State)
	}
	return strings.Join(parts, " ")
}

// A run reads, checks, changes a resource through the pipeline as the
// workflow, waits for approval, waits a while, and ends; every change it
// makes is the workflow's in the change set and the audit log.
func TestRunFlow(t *testing.T) {
	e := newEnv(t)
	server := store.ServerScope()
	target := e.create(t, server, WorkflowSpec{Name: "target", Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}})
	wf := e.create(t, server, WorkflowSpec{
		Name:      "flow",
		Inputs:    []Input{{Name: "note", Required: true}},
		Variables: map[string]string{"greeting": "hello {{ inputs.note }}"},
		Steps: []Step{
			{ID: "list", Type: StepRead, Read: &ReadStep{Kind: Workflow.Name()}, Set: map[string]string{"count": "result.count"}},
			{ID: "enough", Type: StepCondition, Condition: &ConditionStep{Expression: "vars.count >= 2", Else: ElseFail}},
			{ID: "change", Type: StepAction, Action: &ActionStep{Kind: Workflow.Name(), Op: "update", Resource: string(target.ID),
				Spec: map[string]any{"description": "{{ vars.greeting }}"}}},
			{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{Message: "Go on with {{ inputs.note }}?"}},
			{ID: "pause", Type: StepWait, Wait: &WaitStep{Duration: "10m"}},
			{ID: "skipped", Type: StepCondition, If: "false", Condition: &ConditionStep{Expression: "true"}},
			{ID: "tell", Type: StepNotify, Notify: &NotifyStep{To: []Recipient{{Email: "ops@example.com"}}, Title: "Done"}, ContinueOnError: true},
		},
		Identity: Identity{Permissions: []string{"automations.workflow.update"}},
	})
	if _, err := e.action(t, e.Admin, wf.ID, "run", RunInput{}); !ErrMissing.Is(err) {
		t.Fatalf("a run without its required input = %v", err)
	}
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{Inputs: map[string]any{"note": "now"}}).ID)
	if run.State != RunWaiting || run.Waiting.Reason != "approval" || run.Waiting.Message != "Go on with now?" {
		t.Fatalf("the run = %s %+v (%s)", run.State, run.Waiting, steps(run))
	}
	got, err := Workflow.Get(ctx, e.Store, target.ID)
	if err != nil || got.Spec.Description != "hello now" {
		t.Fatalf("the target = %+v, %v", got.Spec, err)
	}
	cs, err := e.Pipeline.Get(ctx, run.Steps[2].ChangeSet)
	if err != nil || cs.Actor.Type != auth.ActorAutomation || cs.Actor.ID != wf.ID {
		t.Fatalf("the change set's actor = %+v, %v", cs.Actor, err)
	}
	if run.Vars["count"] != 2.0 {
		t.Errorf("vars = %v", run.Vars)
	}

	// Someone without the approve permission can't decide.
	reader := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "reader", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleReadOnly, Scope: server}}}
	if _, err := e.action(t, reader, wf.ID, "approve", DecisionInput{Run: run.ID}); err == nil {
		t.Fatal("a read-only user approved the run")
	}
	if _, err := e.action(t, e.Admin, wf.ID, "approve", DecisionInput{Run: run.ID, Comment: "fine"}); err != nil {
		t.Fatal(err)
	}
	run = e.settle(t, run.ID)
	if run.State != RunWaiting || run.Waiting.Reason != "wait" {
		t.Fatalf("after the approval the run = %s %+v (%s)", run.State, run.Waiting, steps(run))
	}
	if d := run.Steps[3].Decision; d == nil || !d.Approved || d.Comment != "fine" {
		t.Errorf("the decision = %+v", d)
	}
	e.clock.Add(11 * time.Minute)
	run = e.settle(t, run.ID)
	if run.State != RunSucceeded {
		t.Fatalf("the run = %s %s (%s)", run.State, run.Error, steps(run))
	}
	if want := "list=succeeded enough=succeeded change=succeeded ask=succeeded pause=succeeded skipped=skipped tell=succeeded"; steps(run) != want {
		t.Errorf("steps = %s, want %s", steps(run), want)
	}
	if got := strings.Join(e.sent(t), "; "); got != "ops@example.com: Done" {
		t.Errorf("notifications = %s", got)
	}

	records, _, err := e.Events.QueryAudit(ctx, events.Query{Actor: wf.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, r := range records {
		actions = append(actions, r.Action)
	}
	joined := strings.Join(actions, " ")
	if !strings.Contains(joined, "automations.workflow.update") || !strings.Contains(joined, "automations.workflow.run") {
		t.Errorf("the workflow's audit records = %v", actions)
	}
	evts, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{"automations.run.*"}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, ev := range evts {
		seen[ev.Type] = true
	}
	if !seen[EventRunStarted] || !seen[EventRunSucceeded] {
		t.Errorf("events = %v", seen)
	}
}

// A dry run previews its changes and passes waits and approvals, and a
// workflow can't change what its identity doesn't name.
func TestDryRunAndIdentity(t *testing.T) {
	e := newEnv(t)
	server := store.ServerScope()
	target := e.create(t, server, WorkflowSpec{Name: "target", Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}})
	spec := WorkflowSpec{
		Name: "changer",
		Steps: []Step{
			{ID: "change", Type: StepAction, Action: &ActionStep{Kind: Workflow.Name(), Op: "update", Resource: string(target.ID), Spec: map[string]any{"description": "changed"}}},
			{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{}},
			{ID: "pause", Type: StepWait, Wait: &WaitStep{Duration: "1h"}},
		},
		Identity: Identity{Permissions: []string{"automations.workflow.update"}},
	}
	wf := e.create(t, server, spec)
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{DryRun: true}).ID)
	if run.State != RunSucceeded || !run.DryRun {
		t.Fatalf("the dry run = %s %s (%s)", run.State, run.Error, steps(run))
	}
	if got, _ := Workflow.Get(ctx, e.Store, target.ID); got.Spec.Description != "" {
		t.Errorf("a dry run changed the target: %q", got.Spec.Description)
	}
	cs, err := e.Pipeline.Get(ctx, run.Steps[0].ChangeSet)
	if err != nil || !cs.DryRun {
		t.Errorf("the step's change set = %+v, %v", cs, err)
	}

	// Without the permission, the change is refused and the run fails.
	spec.Name, spec.Identity = "reader", Identity{}
	weak := e.create(t, server, spec)
	run = e.settle(t, e.runNow(t, weak.ID, RunInput{}).ID)
	if run.State != RunFailed || run.Steps[0].State != StepFailed {
		t.Fatalf("a run beyond its identity = %s (%s)", run.State, steps(run))
	}

	// Nobody hands a workflow more than they may do.
	acct := e.Account(t)
	helper := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "helper", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: acct, Permissions: []auth.Permission{"automations.workflow.*", "*.read"}}}}
	spec.Name, spec.Identity = "escalate", Identity{Permissions: []string{"core.account.update"}}
	_, err = e.Submit(t, changeset.Request{Actor: helper, Title: "escalate", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Workflow.Name(), ID: store.NewID("auwf"), Scope: acct, Spec: modulestest.JSON(t, spec),
	}}})
	if !auth.ErrGrantNotAllowed.Is(err) {
		t.Errorf("handing a workflow more than one may do = %v", err)
	}
}

// Rejecting ends a run; canceling stops one; a paused workflow doesn't run;
// a busy workflow that skips doesn't start a second run.
func TestRejectCancelPauseSkip(t *testing.T) {
	e := newEnv(t)
	server := store.ServerScope()
	wf := e.create(t, server, WorkflowSpec{
		Name:        "gate",
		Steps:       []Step{{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{TimeoutMinutes: 30}}, {ID: "after", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}},
		Concurrency: Concurrency{Limit: 1, WhenBusy: BusySkip},
	})
	first := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if first.State != RunWaiting {
		t.Fatalf("the run = %s", first.State)
	}
	second := e.runNow(t, wf.ID, RunInput{})
	if second.State != RunSkipped {
		t.Errorf("a run past the limit = %s", second.State)
	}
	if _, err := e.action(t, e.Admin, wf.ID, "reject", DecisionInput{Run: first.ID, Comment: "not tonight"}); err != nil {
		t.Fatal(err)
	}
	first = e.settle(t, first.ID)
	if first.State != RunRejected || first.Steps[1].State != StepSkipped {
		t.Errorf("the rejected run = %s (%s)", first.State, steps(first))
	}
	if _, err := e.action(t, e.Admin, wf.ID, "approve", DecisionInput{Run: first.ID}); !ErrNotWaiting.Is(err) {
		t.Errorf("approving an ended run = %v", err)
	}

	third := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if _, err := e.action(t, e.Admin, wf.ID, "cancel", CancelInput{Run: third.ID}); err != nil {
		t.Fatal(err)
	}
	if third = e.settle(t, third.ID); third.State != RunCanceled {
		t.Errorf("the canceled run = %s", third.State)
	}

	// An approval nobody decides on times out.
	fourth := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	e.clock.Add(31 * time.Minute)
	if fourth = e.settle(t, fourth.ID); fourth.State != RunFailed || !strings.Contains(fourth.Error, "in time") {
		t.Errorf("the unanswered run = %s %s", fourth.State, fourth.Error)
	}

	spec := wf.Spec
	spec.Disabled = true
	e.MustApply(t, changeset.Request{Title: "Pause", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Workflow.Name(), ID: wf.ID, Spec: modulestest.JSON(t, spec)}}})
	if _, err := e.action(t, e.Admin, wf.ID, "run", RunInput{}); !ErrPaused.Is(err) {
		t.Errorf("running a paused workflow = %v", err)
	}
}

// The events of an approval name the run, the step and who may decide,
// and leave out what the step asks, which anyone who reads events would
// read; the run keeps it for those who may decide.
func TestApprovalEventsLeaveOutTheMessage(t *testing.T) {
	e := newEnv(t)
	asked := "Ship release 4f9c to the customers of ACME?"
	wf := e.create(t, store.ServerScope(), WorkflowSpec{
		Name:  "release",
		Steps: []Step{{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{Message: asked, Approvers: []store.ID{e.Admin.Person()}, TimeoutMinutes: 5}}},
	})
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if run.State != RunWaiting || run.Waiting == nil || run.Waiting.Message != asked {
		t.Fatalf("the run = %s %+v", run.State, run.Waiting)
	}
	e.clock.Add(6 * time.Minute)
	if run = e.settle(t, run.ID); run.State != RunFailed {
		t.Fatalf("the unanswered run = %s %s", run.State, run.Error)
	}
	evts, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{"automations.approval.*"}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, ev := range evts {
		seen[ev.Type] = true
		if strings.Contains(string(ev.Data), "4f9c") || strings.Contains(ev.Message, "4f9c") {
			t.Errorf("the %s event carries what the step asks: %s %s", ev.Type, ev.Message, ev.Data)
		}
		var data ApprovalEvent
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data.Run != run.ID || data.Step != "ask" || data.Workflow != "release" || !slices.Equal(data.Approvers, []store.ID{e.Admin.Person()}) {
			t.Errorf("the %s event's data = %+v", ev.Type, data)
		}
	}
	if !seen[EventApprovalRequested] || !seen[EventApprovalExpired] {
		t.Errorf("events = %v", seen)
	}
}

// Retries try a failing step again after a delay, and a step that may
// fail lets the run go on.
func TestRetries(t *testing.T) {
	e := newEnv(t)
	wf := e.create(t, store.ServerScope(), WorkflowSpec{
		Name: "flaky",
		Steps: []Step{
			{ID: "read", Type: StepRead, Read: &ReadStep{Kind: Workflow.Name(), Resource: "auwf_missing00000000000000"}, Retry: &Retry{Attempts: 3, DelaySeconds: 10}},
		},
	})
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if run.State != RunWaiting || run.Waiting.Reason != "retry" {
		t.Fatalf("the run = %s %+v", run.State, run.Waiting)
	}
	e.clock.Add(11 * time.Second)
	run = e.settle(t, run.ID)
	e.clock.Add(21 * time.Second)
	run = e.settle(t, run.ID)
	if run.State != RunFailed || run.Steps[0].Attempts != 3 {
		t.Errorf("after three tries the run = %s, attempts %d", run.State, run.Steps[0].Attempts)
	}
}

// Schedules, events and webhooks start runs.
func TestTriggers(t *testing.T) {
	e := newEnv(t)
	server := store.ServerScope()
	wf := e.create(t, server, WorkflowSpec{
		Name: "triggered",
		Triggers: []Trigger{
			{ID: "often", Type: TriggerSchedule, Schedule: "@every 15m"},
			{ID: "down", Type: TriggerEvent, Events: []string{"web.site.*"}, Filter: "event.data.status >= 500"},
			{ID: "hook", Type: TriggerWebhook},
		},
		Steps: []Step{{ID: "look", Type: StepCondition, Condition: &ConditionStep{Expression: "trigger.type != ''"}}},
	})
	count := func(typ string) int {
		runs, _, _ := e.m.records().Runs(ctx, runQuery{Workflows: []store.ID{wf.ID}})
		n := 0
		for _, r := range runs {
			if r.Trigger.Type == typ {
				n++
			}
		}
		return n
	}

	// The first pass takes its place; the schedule fires once it is due.
	e.m.tick(ctx)
	e.clock.Add(16 * time.Minute)
	e.m.tick(ctx)
	if count(TriggerSchedule) != 1 {
		t.Errorf("scheduled runs = %d", count(TriggerSchedule))
	}

	publish := func(status float64) {
		data, _ := json.Marshal(map[string]any{"status": status})
		if err := e.Events.Publish(ctx, events.Event{Type: "web.site.unreachable", Severity: events.SeverityWarning, Scope: server, Message: "down", Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	publish(503)
	publish(404)
	e.m.tick(ctx)
	if count(TriggerEvent) != 1 {
		t.Errorf("runs for events = %d", count(TriggerEvent))
	}

	// A webhook has no address until someone who may change the workflow
	// makes one, which the workflow's readers never see.
	key, err := e.m.webhookKey(ctx, e.Services)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.receive(ctx, e.Services, wf.ID, "hook", signature(key, wf.ID, "hook", ""), []byte(`{}`), nil); !ErrBadSignal.Is(err) {
		t.Errorf("a webhook without an address = %v", err)
	}
	reader := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "reader", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleReadOnly, Scope: server}}}
	if _, err := e.address(t, reader, wf.ID, "hook"); !i18n.ErrForbidden.Is(err) {
		t.Errorf("a reader making an address = %v", err)
	}
	if _, err := e.address(t, e.Admin, wf.ID, "look"); !ErrNoTrigger.Is(err) {
		t.Errorf("an address for a step = %v", err)
	}
	dry, err := e.m.makeAddress(auth.WithActor(ctx, e.Admin), e.Services, &addressInput{ID: wf.ID, Trigger: "hook", DryRun: true})
	if err != nil || dry.Body.URL != "" || dry.Body.ChangeSet == nil || !dry.Body.ChangeSet.DryRun {
		t.Fatalf("a dry run of making an address = %+v, %v", dry, err)
	}
	sig, err := e.address(t, e.Admin, wf.ID, "hook")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := Workflow.Get(ctx, e.Store, wf.ID)
	if raw := string(mustJSON(got.Status)); strings.Contains(raw, sig) {
		t.Errorf("the workflow's status holds the address: %s", raw)
	}
	if _, err := e.m.receive(ctx, e.Services, wf.ID, "hook", "0000", []byte(`{}`), nil); !ErrBadSignal.Is(err) {
		t.Errorf("a wrong signature = %v", err)
	}
	run, err := e.m.receive(ctx, e.Services, wf.ID, "hook", sig, []byte(`{"ref":"main"}`), map[string]string{"event": "push"})
	if err != nil {
		t.Fatal(err)
	}
	run = e.settle(t, run.ID)
	if run.State != RunSucceeded {
		t.Errorf("the webhook's run = %s %s", run.State, run.Error)
	}
	if data, _ := run.Trigger.Data.(map[string]any); data == nil || data["body"].(map[string]any)["ref"] != "main" {
		t.Errorf("the webhook's data = %+v", run.Trigger.Data)
	}

	// A new address stops the old one working.
	again, err := e.address(t, e.Admin, wf.ID, "hook")
	if err != nil {
		t.Fatal(err)
	}
	if again == sig {
		t.Error("the new address is the old one")
	}
	if _, err := e.m.receive(ctx, e.Services, wf.ID, "hook", sig, nil, nil); !ErrBadSignal.Is(err) {
		t.Errorf("the old address = %v", err)
	}
	if _, err := e.m.receive(ctx, e.Services, wf.ID, "hook", again, nil, nil); err != nil {
		t.Errorf("the new address = %v", err)
	}
}

// Exported workflows import back as a change set, and their run history
// goes with them when they're deleted.
func TestImportAndDelete(t *testing.T) {
	e := newEnv(t)
	server := store.ServerScope()
	wf := e.create(t, server, sample())
	text, err := exportYAML(wf.Spec)
	if err != nil {
		t.Fatal(err)
	}
	req, err := e.m.importRequest(ctx, e.Services, ImportInput{YAML: text, Scope: server})
	if err != nil || len(req.Changes) != 1 || req.Changes[0].Op != changeset.OpUpdate || req.Changes[0].ID != wf.ID {
		t.Fatalf("importing over the workflow = %+v, %v", req.Changes, err)
	}
	// A workflow imported over another keeps the person responsible.
	var over WorkflowSpec
	if err := json.Unmarshal(req.Changes[0].Spec, &over); err != nil || over.Identity.Owner != e.Admin.ID {
		t.Errorf("the person responsible after importing over the workflow = %q, %v", over.Identity.Owner, err)
	}
	acct := e.Account(t)
	req, err = e.m.importRequest(ctx, e.Services, ImportInput{YAML: text, Scope: acct})
	if err != nil || req.Changes[0].Op != changeset.OpCreate {
		t.Fatalf("importing into an account = %+v, %v", req.Changes, err)
	}
	// An account's workflow emails only the account's own people.
	if _, err := e.Submit(t, req); !i18n.ErrInvalid.Is(err) {
		t.Fatalf("an account's workflow emailing a stranger = %v", err)
	}
	e.people.add(auth.DirectoryUser{ID: store.NewID("user"), Username: "ops", Email: "Ops@Example.com",
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: acct}}})
	e.MustApply(t, req)
	// Whoever imports a new one is responsible for it.
	if made, err := Workflow.Get(ctx, e.Store, req.Changes[0].ID); err != nil || made.Spec.Identity.Owner != e.Admin.ID {
		t.Errorf("the person responsible for an imported workflow = %+v, %v", made, err)
	}
}

// Deleting a workflow ends its runs that haven't ended and keeps its run
// history, which lists of runs leave out while it is gone; undoing the
// deletion brings it back with its runs, and its schedules count afresh.
func TestDeleteKeepsHistory(t *testing.T) {
	e := newEnv(t)
	wf := e.create(t, store.ServerScope(), WorkflowSpec{
		Name:     "Napper",
		Triggers: []Trigger{{ID: "hourly", Type: TriggerSchedule, Schedule: "0 * * * *"}},
		Steps:    []Step{{ID: "nap", Type: StepWait, Wait: &WaitStep{Duration: "10m"}}},
	})
	done := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	e.clock.Add(11 * time.Minute)
	if done = e.settle(t, done.ID); done.State != RunSucceeded {
		t.Fatalf("the first run = %s %s", done.State, done.Error)
	}
	napping := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if napping.State != RunWaiting {
		t.Fatalf("the second run = %s", napping.State)
	}
	mark := markSchedule + string(wf.ID) + "/hourly"
	e.m.tick(ctx)
	if got, err := e.m.records().Mark(ctx, mark); err != nil || got == "" {
		t.Fatalf("the schedule's mark = %q, %v", got, err)
	}
	listed := func() int {
		t.Helper()
		ids, err := readableWorkflows(auth.WithActor(ctx, e.Admin), e.Services, "")
		if err != nil {
			t.Fatal(err)
		}
		n, err := e.m.records().Count(ctx, runQuery{Workflows: ids})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := listed(); n != 2 {
		t.Fatalf("runs listed = %d", n)
	}

	cs := e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Workflow.Name(), ID: wf.ID}}})
	got, err := e.m.records().Run(ctx, napping.ID)
	if err != nil || got.State != RunCanceled || got.Error != "the workflow was deleted" || got.Steps[0].State != StepCanceled {
		t.Fatalf("the deleted workflow's open run = %+v, %v", got, err)
	}
	if kept, err := e.m.records().Count(ctx, runQuery{Workflows: []store.ID{wf.ID}}); err != nil || kept != 2 {
		t.Errorf("the deleted workflow's runs kept = %d, %v", kept, err)
	}
	if got, err := e.m.records().Mark(ctx, mark); err != nil || got != "" {
		t.Errorf("the deleted workflow's schedule mark = %q, %v", got, err)
	}
	if n := listed(); n != 0 {
		t.Errorf("runs listed while the workflow is gone = %d", n)
	}

	// Three hours later the deletion is undone: the workflow is back with
	// its runs, and its schedule starts counting again rather than making
	// up for the hours it was gone.
	e.clock.Add(3 * time.Hour)
	if _, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: cs.ID}); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if back, err := Workflow.Get(ctx, e.Store, wf.ID); err != nil || back.Deleted() {
		t.Fatalf("the workflow after undoing its deletion = %+v, %v", back, err)
	}
	e.m.tick(ctx)
	if n := listed(); n != 2 {
		t.Errorf("runs listed once the workflow is back = %d, want its 2 runs and none for the hours it was gone", n)
	}
}

// The monitoring capability counts workflows and runs.
func TestMetrics(t *testing.T) {
	e := newEnv(t)
	wf := e.create(t, store.ServerScope(), WorkflowSpec{Name: "counted", Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}})
	e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	samples, err := e.m.collect(ctx, e.Services)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range samples {
		if s.Name == "racksail_automations_runs_last_day" && s.Labels["state"] == RunSucceeded && s.Value == 1 {
			found = true
		}
	}
	if !found {
		t.Errorf("metrics = %+v", samples)
	}
	for _, check := range e.m.HealthChecks() {
		if err := check.Check(ctx, e.Services); err != nil {
			t.Errorf("%s: %v", check.Name, err)
		}
	}
}

// A run names who started it and who approved it, and an approval step
// that names its approvers takes their decision, though the pipeline
// applies actions without the actor in the context.
func TestNamedApprovers(t *testing.T) {
	e := newEnv(t)
	wf := e.create(t, store.ServerScope(), WorkflowSpec{
		Name: "Ship it",
		Steps: []Step{
			{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{Approvers: []store.ID{e.Admin.ID}}},
			{ID: "after", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}},
		},
	})
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if run.State != RunWaiting || run.Trigger.By != "admin" {
		t.Fatalf("the run = %s, started by %q", run.State, run.Trigger.By)
	}
	someone := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "someone else", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	if _, err := e.action(t, someone, wf.ID, "approve", DecisionInput{Run: run.ID}); !ErrNotApprover.Is(err) {
		t.Fatalf("someone not named approved: %v", err)
	}
	cs, err := e.action(t, e.Admin, wf.ID, "approve", DecisionInput{Run: run.ID, Comment: "Go"})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("approving: %v %+v", err, cs)
	}
	run = e.settle(t, run.ID)
	if run.State != RunSucceeded {
		t.Fatalf("the run = %s %s: %s", run.State, run.Error, steps(run))
	}
	if d := run.Steps[0].Decision; d == nil || !d.Approved || d.By != "admin" || d.Comment != "Go" {
		t.Errorf("the decision = %+v", d)
	}
}

func TestActionOutput(t *testing.T) {
	e := newEnv(t)
	server := store.ServerScope()
	target := e.create(t, server, WorkflowSpec{Name: "target", Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}})
	wf := e.create(t, server, WorkflowSpec{
		Name:     "starter",
		Identity: Identity{Permissions: []string{"automations.workflow.run"}},
		Steps: []Step{
			{ID: "start", Type: StepAction, Action: &ActionStep{Kind: Workflow.Name(), Op: "action", Resource: string(target.ID), Action: "run"}},
			{ID: "check", Type: StepCondition, Condition: &ConditionStep{Expression: "steps.start.result.output.run.startsWith('aurun_')", Else: ElseFail}},
		},
	})
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if run.State != RunSucceeded {
		t.Fatalf("the run = %s %s: %s", run.State, run.Error, steps(run))
	}
	out, _ := run.Steps[0].Result.(map[string]any)["output"].(map[string]any)
	if id, _ := out["run"].(string); id == "" {
		t.Errorf("the action step's result = %+v", run.Steps[0].Result)
	}
}

// Webhooks take as many deliveries a minute as the settings allow, and
// answer as if there were none while the module is off.
func TestWebhookLimits(t *testing.T) {
	e := newEnv(t)
	wf := e.create(t, store.ServerScope(), WorkflowSpec{
		Name:     "hooked",
		Triggers: []Trigger{{ID: "hook", Type: TriggerWebhook}},
		Steps:    []Step{{ID: "look", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}},
	})
	sig, err := e.address(t, e.Admin, wf.ID, "hook")
	if err != nil {
		t.Fatal(err)
	}
	limit := defaultSettings().WebhooksPerMinute
	for i := range limit {
		if _, err := e.m.receive(ctx, e.Services, wf.ID, "hook", sig, []byte(`{}`), nil); err != nil {
			t.Fatalf("delivery %d: %v", i+1, err)
		}
	}
	if _, err := e.m.receive(ctx, e.Services, wf.ID, "hook", sig, []byte(`{}`), nil); !i18n.ErrRateLimited.Is(err) {
		t.Errorf("a delivery past the limit = %v", err)
	}
	e.clock.Add(time.Minute)
	if _, err := e.m.receive(ctx, e.Services, wf.ID, "hook", sig, []byte(`{}`), nil); err != nil {
		t.Errorf("a delivery the next minute = %v", err)
	}
	e.TurnOff(t, ID)
	if _, err := e.m.receive(ctx, e.Services, wf.ID, "hook", sig, []byte(`{}`), nil); !ErrBadSignal.Is(err) {
		t.Errorf("a delivery while the module is off = %v", err)
	}
	if _, err := e.m.start(ctx, e.Services, wf, startRequest{Trigger: RunTrigger{Type: TriggerManual}}); !ErrOff.Is(err) {
		t.Errorf("starting a run while the module is off = %v", err)
	}
}

// A workflow tells only those who may see it: the server's notification
// channels from the server's own workflows, people who may read it, and
// from an account's workflow only its own people's addresses. Someone who
// may no longer see it by the time a run gets to them isn't told, and who
// hears of failures hears why.
func TestRecipients(t *testing.T) {
	e := newEnv(t)
	server := store.ServerScope()
	acct, other := e.Account(t), e.Account(t)
	owner := auth.DirectoryUser{ID: store.NewID("user"), Username: "owner", Email: "owner@example.com",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: acct}}}
	member := auth.DirectoryUser{ID: store.NewID("user"), Username: "member", Email: "member@example.com",
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: acct}}}
	stranger := auth.DirectoryUser{ID: store.NewID("user"), Username: "stranger", Email: "stranger@example.com",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: other}}}
	for _, u := range []auth.DirectoryUser{owner, member, stranger} {
		e.people.add(u)
	}
	tell := func(to ...Recipient) WorkflowSpec {
		return WorkflowSpec{Name: "Tell", Steps: []Step{{ID: "tell", Type: StepNotify, Notify: &NotifyStep{To: to, Title: "Hello"}}}}
	}
	ch := e.channel(t)
	for name, c := range map[string]struct {
		scope store.Scope
		spec  WorkflowSpec
	}{
		"a channel from an account":   {acct, tell(Recipient{Channel: ch})},
		"a channel that isn't there":  {server, tell(Recipient{Channel: store.NewID(notify.ChannelKind.Info().Prefix)})},
		"someone of another account":  {acct, tell(Recipient{Person: stranger.ID})},
		"a stranger's address":        {acct, tell(Recipient{Email: stranger.Email})},
		"no such user":                {server, tell(Recipient{Person: store.NewID("user")})},
		"an account owner, by server": {server, tell(Recipient{Person: owner.ID})},
		"an approver who may not":     {acct, WorkflowSpec{Name: "Ask", Steps: []Step{{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{Approvers: []store.ID{stranger.ID}}}}}},
		"failures to a stranger":      {acct, WorkflowSpec{Name: "Fail", OnFailure: []Recipient{{Email: stranger.Email}}, Steps: tell(Recipient{Person: member.ID}).Steps}},
	} {
		_, err := e.Submit(t, changeset.Request{Title: name, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Workflow.Name(), Scope: c.scope, Spec: modulestest.JSON(t, c.spec)}}})
		if !i18n.ErrInvalid.Is(err) {
			t.Errorf("%s = %v", name, err)
		}
	}

	srv := e.create(t, server, tell(Recipient{Channel: ch}, Recipient{Person: e.Admin.ID}, Recipient{Email: "anyone@example.org"}))
	if run := e.settle(t, e.runNow(t, srv.ID, RunInput{}).ID); run.State != RunSucceeded {
		t.Fatalf("the server's run = %s %s", run.State, run.Error)
	}
	want := string(ch) + ": Hello; " + string(e.Admin.ID) + ": Hello; anyone@example.org: Hello"
	if got := strings.Join(e.sent(t), "; "); got != want {
		t.Fatalf("notifications = %s, want %s", got, want)
	}

	spec := tell(Recipient{Person: member.ID}, Recipient{Email: "Member@Example.com"})
	spec.OnFailure = []Recipient{{Person: owner.ID}}
	wf := e.create(t, acct, spec)
	if run := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID); run.State != RunSucceeded {
		t.Fatalf("the account's run = %s %s", run.State, run.Error)
	}
	want += "; " + string(member.ID) + ": Hello; Member@Example.com: Hello"
	if got := strings.Join(e.sent(t), "; "); got != want {
		t.Fatalf("notifications = %s, want %s", got, want)
	}

	// The member leaves the account: the next run tells no one, fails and
	// tells the owner so.
	member.Grants = nil
	e.people.add(member)
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if run.State != RunFailed {
		t.Fatalf("the run telling no one = %s", run.State)
	}
	var logs []string
	for _, l := range run.Steps[0].Logs {
		logs = append(logs, l.Message)
	}
	if text := strings.Join(logs, " | "); !strings.Contains(text, "Didn't tell "+string(member.ID)) || !strings.Contains(text, "Didn't tell Member@Example.com") {
		t.Errorf("the step's log = %s", text)
	}
	want += "; " + string(owner.ID) + ": The run of Tell failed"
	if got := strings.Join(e.sent(t), "; "); got != want {
		t.Errorf("notifications = %s, want %s", got, want)
	}
}

// A change is checked for what it adds to the workflow saved before:
// someone who may change workflows but couldn't give the workflow's
// identity pauses, resumes and renames it, but can't change its steps or
// widen its identity, and nobody whose access changed since it named them
// holds a change up, while anyone a change adds, or asks to approve, is
// checked.
func TestChangesCheckWhatTheyAdd(t *testing.T) {
	e := newEnv(t)
	acct, other := e.Account(t), e.Account(t)
	member := auth.DirectoryUser{ID: store.NewID("user"), Username: "member", Email: "member@example.com",
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: acct}}}
	lead := auth.DirectoryUser{ID: store.NewID("user"), Username: "lead", Email: "lead@example.com",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: acct}}}
	stranger := auth.DirectoryUser{ID: store.NewID("user"), Username: "stranger", Email: "stranger@example.com",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: other}}}
	for _, u := range []auth.DirectoryUser{member, lead, stranger} {
		e.people.add(u)
	}
	wf := e.create(t, acct, WorkflowSpec{
		Name: "Deploy",
		Steps: []Step{
			{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{Approvers: []store.ID{lead.ID}}},
			{ID: "tell", Type: StepNotify, Notify: &NotifyStep{To: []Recipient{{Person: member.ID}}, Title: "Deployed"}},
		},
		Identity:  Identity{Permissions: []string{"web.site.deploy"}},
		OnFailure: []Recipient{{Email: member.Email}},
	})
	editor := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "editor", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: acct, Permissions: []auth.Permission{"automations.workflow.*", "*.read"}}}}
	save := func(by *auth.Actor, spec WorkflowSpec) error {
		t.Helper()
		_, err := e.Submit(t, changeset.Request{Actor: by, Title: "Change " + spec.Name, Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Workflow.Name(), ID: wf.ID, Spec: modulestest.JSON(t, spec)}}})
		e.Settle(t)
		return err
	}
	stored := func() WorkflowSpec {
		t.Helper()
		got, err := Workflow.Get(ctx, e.Store, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Spec
	}

	// The member leaves the account, and the editor pauses, renames and
	// resumes the workflow all the same.
	member.Grants = nil
	e.people.add(member)
	paused := stored()
	paused.Disabled, paused.Name, paused.Description = true, "Deploy, paused", "Paused while the site moves"
	if err := save(editor, paused); err != nil {
		t.Fatalf("pausing and renaming a workflow one couldn't give the identity of = %v", err)
	}
	resumed := stored()
	resumed.Disabled, resumed.OnFailure = false, nil
	if err := save(editor, resumed); err != nil {
		t.Fatalf("resuming it = %v", err)
	}
	if got := stored(); got.Disabled || got.Name != "Deploy, paused" || len(got.OnFailure) > 0 {
		t.Errorf("after resuming, the workflow = %+v", got)
	}

	// Changing what its runs do, or widening its identity, is for someone
	// who could give the identity.
	changed := stored()
	changed.Steps[1].Notify.Title = "Deployed at last"
	if err := save(editor, changed); !auth.ErrGrantNotAllowed.Is(err) {
		t.Errorf("changing a step of a workflow one couldn't give the identity of = %v", err)
	}
	wider := stored()
	wider.Identity.Permissions = []string{"web.site.deploy", "web.site.update"}
	if err := save(editor, wider); !auth.ErrGrantNotAllowed.Is(err) {
		t.Errorf("widening the identity = %v", err)
	}
	if err := save(e.Admin, changed); err != nil {
		t.Errorf("the admin changing a step = %v", err)
	}

	// Whom a change adds is checked: a stranger told of failures, and the
	// member, told before, asked to approve now.
	failures := stored()
	failures.OnFailure = []Recipient{{Email: stranger.Email}}
	if err := save(editor, failures); !i18n.ErrInvalid.Is(err) || fieldPaths(err) != "onFailure[0]" {
		t.Errorf("telling a stranger of failures = %v (%s)", err, fieldPaths(err))
	}
	asked := stored()
	asked.Steps[0].Approval.Approvers = []store.ID{lead.ID, member.ID}
	if err := save(e.Admin, asked); !i18n.ErrInvalid.Is(err) || fieldPaths(err) != "steps[0].approval.approvers[1]" {
		t.Errorf("asking someone told before to approve = %v (%s)", err, fieldPaths(err))
	}
	told := stored()
	told.Steps[1].Notify.To = append(told.Steps[1].Notify.To, Recipient{Person: stranger.ID})
	if err := save(e.Admin, told); !i18n.ErrInvalid.Is(err) || fieldPaths(err) != "steps[1].notify.to[1]" {
		t.Errorf("telling a stranger = %v (%s)", err, fieldPaths(err))
	}
}

// A run's record shows its steps' results, variables, trigger data and
// what its expressions gave its log only to those who may read all that
// the workflow's identity may; others who may see the workflow see how the
// run went without them, and an approval's message if they may decide.
func TestRunRecordRedaction(t *testing.T) {
	e := newEnv(t)
	server := store.ServerScope()
	wf := e.create(t, server, WorkflowSpec{
		Name: "Reader",
		Steps: []Step{
			{ID: "look", Type: StepRead, Read: &ReadStep{Kind: Workflow.Name()}, Set: map[string]string{"names": "result.items.map(i, i.spec.name)"}},
			{ID: "tell", Type: StepNotify, Notify: &NotifyStep{To: []Recipient{{Email: "ops@example.com"}}, Title: "Found {{ vars.names[0] }}"}},
			{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{Message: "Go on with {{ vars.names[0] }}?"}},
		},
	})
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if run.State != RunWaiting {
		t.Fatalf("the run = %s %s", run.State, run.Error)
	}
	as := func(a *auth.Actor) (*Run, error) {
		return e.m.runRecord(auth.WithActor(ctx, a), e.Services, run.ID)
	}
	detail := func(r *Run, step int) string {
		var out []string
		for _, l := range r.Steps[step].Logs {
			out = append(out, l.Message+"|"+l.Detail)
		}
		return strings.Join(out, " ")
	}
	full, err := as(e.Admin)
	if err != nil || full.Redacted || full.Steps[0].Result == nil || len(full.Vars) == 0 || full.Waiting.Message != "Go on with Reader?" {
		t.Fatalf("the admin's view = %+v, %v", full, err)
	}
	if got := detail(full, 1); got != "Sent the notification to 1 of 1 recipient.|Found Reader" {
		t.Errorf("the admin's log = %s", got)
	}
	reader := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "reader", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleReadOnly, Scope: server}}}
	if got, err := as(reader); err != nil || got.Redacted {
		t.Errorf("a read-only admin's view = %+v, %v", got, err)
	}
	narrow := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "narrow", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: server, Limit: []string{"automations.workflow.read"}}}}
	got, err := as(narrow)
	if err != nil || !got.Redacted || got.Steps[0].Result != nil || got.Vars != nil || got.Steps[0].State != StepSucceeded {
		t.Errorf("a view limited to workflows = %+v, %v", got, err)
	}
	if got.Waiting == nil || got.Waiting.Message != "" || got.Waiting.Reason != "approval" {
		t.Errorf("the approval as someone who can't decide sees it = %+v", got.Waiting)
	}
	if text := detail(got, 1) + " " + detail(got, 2); strings.Contains(text, "Reader") || !strings.Contains(text, "Waiting for approval.") {
		t.Errorf("the log as a view limited to workflows has it = %s", text)
	}
	approver := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "approver", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: server, Limit: []string{"automations.workflow.read", "automations.workflow.approve"}}}}
	if got, err := as(approver); err != nil || !got.Redacted || got.Waiting.Message != "Go on with Reader?" || strings.Contains(detail(got, 2), "Reader") {
		t.Errorf("an approver's view = %+v, %v", got, err)
	}
	if again, _ := as(e.Admin); again.Redacted || again.Steps[0].Result == nil || again.Waiting.Message == "" || detail(again, 1) != detail(full, 1) {
		t.Error("redacting a view changed the record")
	}
	if s := summarize(full); s.Waiting == nil || s.Waiting.Message != "" {
		t.Errorf("a run's summary has the approval's message: %+v", s.Waiting)
	}
	stranger := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "stranger", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: e.Account(t)}}}
	// Nobody learns of runs they may not see.
	if _, err := as(stranger); !store.ErrNotFound.Is(err) {
		t.Errorf("a stranger's view = %v", err)
	}
}

// A condition's message that holds expressions, and an error that would
// show what they gave, keep that in their log lines' details: why the run
// failed says it in plain words.
func TestPlainErrors(t *testing.T) {
	e := newEnv(t)
	wf := e.create(t, store.ServerScope(), WorkflowSpec{
		Name:   "Strict",
		Inputs: []Input{{Name: "site"}},
		Steps: []Step{
			{ID: "check", Type: StepCondition, Condition: &ConditionStep{Expression: "inputs.site == 'shop'", Message: "{{ inputs.site }} isn't the shop", Else: ElseContinue}},
			{ID: "bad", Type: StepCondition, Condition: &ConditionStep{Expression: "inputs.site"}},
		},
	})
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{Inputs: map[string]any{"site": "blog"}}).ID)
	if run.State != RunFailed || run.Error != "step bad: inputs.site has to give true or false" || strings.Contains(run.Error, "blog") {
		t.Fatalf("the run = %s %q", run.State, run.Error)
	}
	if l := run.Steps[0].Logs[0]; l.Message != "inputs.site == 'shop' doesn't hold." || l.Detail != "blog isn't the shop" {
		t.Errorf("the condition's line = %+v", l)
	}
	if l := run.Steps[1].Logs[0]; l.Level != "error" || l.Detail != "it gave blog" {
		t.Errorf("the error's line = %+v", l)
	}
}

// customers says which reseller each account belongs to, as the module
// that keeps resellers tells the authorizer.
type customers map[store.ID]store.ID

func (c customers) ResellerOf(ctx context.Context, account store.ID) (store.ID, error) {
	return c[account], nil
}

func (c customers) AccountsOf(ctx context.Context, reseller store.ID) ([]store.ID, error) {
	var out []store.ID
	for account, r := range c {
		if r == reseller {
			out = append(out, account)
		}
	}
	slices.Sort(out)
	return out, nil
}

// put stores workflows as they are, without the pipeline, which keeps no
// resellers in these tests, and returns their IDs in order.
func (e *harness) put(t *testing.T, scope store.Scope, specs ...WorkflowSpec) []store.ID {
	t.Helper()
	ids := make([]store.ID, len(specs))
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		for i, spec := range specs {
			ids[i] = store.NewID(Workflow.Info().Prefix)
			r := &store.Resource{Meta: store.Meta{ID: ids[i], Kind: Workflow.Name(), Scope: scope}, Spec: modulestest.JSON(t, spec)}
			if err := tx.Create(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

// A reseller's workflow reads its customers' resources and its own, however
// many other owners' the server holds and however long before they came.
func TestResellerRead(t *testing.T) {
	e := newEnv(t)
	reseller := store.NewID("rsl")
	first, second, stranger := e.Account(t), e.Account(t), e.Account(t)
	e.Services.Authorizer.(*auth.RoleAuthorizer).SetOwnership(customers{first.ID: reseller, second.ID: reseller})
	named := func(name string) WorkflowSpec {
		return WorkflowSpec{Name: name, Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}}
	}
	var others []WorkflowSpec
	for i := range 150 {
		others = append(others, named(fmt.Sprintf("Other %d", i)))
	}
	e.put(t, stranger, others...)
	for i := range 10 {
		e.put(t, []store.Scope{first, second}[i%2], named(fmt.Sprintf("Customer %d", i)))
	}
	read := func(limit int) WorkflowSpec {
		return WorkflowSpec{Name: fmt.Sprintf("Reader %d", limit), Steps: []Step{{ID: "look", Type: StepRead, Read: &ReadStep{Kind: Workflow.Name(), Limit: limit},
			Set: map[string]string{"count": "result.count", "scopes": "result.items.map(i, i.scope)"}}}}
	}
	ids := e.put(t, store.ResellerScope(reseller), read(0), read(4))

	run := e.settle(t, e.runNow(t, ids[0], RunInput{}).ID)
	if run.State != RunSucceeded {
		t.Fatalf("the run = %s %s", run.State, run.Error)
	}
	// Ten customers' workflows and the reseller's own two.
	if run.Vars["count"] != 12.0 {
		t.Errorf("the reseller's workflow read %v workflows", run.Vars["count"])
	}
	allowed := []string{store.ResellerScope(reseller).String(), first.String(), second.String()}
	for _, sc := range run.Vars["scopes"].([]any) {
		if !slices.Contains(allowed, sc.(string)) {
			t.Errorf("the reseller's workflow read one of %s", sc)
		}
	}
	if run = e.settle(t, e.runNow(t, ids[1], RunInput{}).ID); run.State != RunSucceeded || run.Vars["count"] != 4.0 {
		t.Errorf("a read of 4 = %s %v %s", run.State, run.Vars["count"], run.Error)
	}

	// An account's workflow reads its own account's, and a kind it may not
	// read fails the step rather than reading nothing.
	own := e.create(t, first, WorkflowSpec{Name: "Own", Steps: []Step{
		{ID: "look", Type: StepRead, Read: &ReadStep{Kind: Workflow.Name()}, Set: map[string]string{"count": "result.count"}},
		{ID: "modules", Type: StepRead, Read: &ReadStep{Kind: "core.module"}},
	}})
	run = e.settle(t, e.runNow(t, own.ID, RunInput{}).ID)
	if run.Vars["count"] != 6.0 {
		t.Errorf("the account's workflow read %v workflows", run.Vars["count"])
	}
	if run.State != RunFailed || !strings.Contains(run.Steps[1].Error, "may not read core.module") {
		t.Errorf("reading modules from an account = %s: %s", run.State, run.Steps[1].Error)
	}
}

// A paused workflow's schedules pass while it is paused: resuming it runs
// nothing at once for the times it missed, and its schedule goes on from
// the next time.
func TestPausedSchedules(t *testing.T) {
	e := newEnv(t)
	spec := WorkflowSpec{Name: "Hourly", Triggers: []Trigger{{ID: "hourly", Type: TriggerSchedule, Schedule: "0 * * * *"}},
		Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}}
	wf := e.create(t, store.ServerScope(), spec)
	// Pausing keeps everything else as saved, the person responsible too.
	spec = wf.Spec
	runs := func() int {
		list, _, err := e.m.records().Runs(ctx, runQuery{Workflows: []store.ID{wf.ID}})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	pause := func(paused bool) {
		spec.Disabled = paused
		e.MustApply(t, changeset.Request{Title: "Pause or resume", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Workflow.Name(), ID: wf.ID, Spec: modulestest.JSON(t, spec)}}})
	}
	e.m.tick(ctx)
	pause(true)
	e.clock.Add(3*time.Hour + 30*time.Minute)
	e.m.tick(ctx)
	pause(false)
	e.m.tick(ctx)
	if n := runs(); n != 0 {
		t.Fatalf("resuming ran %d times for the hours missed while paused", n)
	}
	got, err := Workflow.Get(ctx, e.Store, wf.ID)
	if want := time.Date(2026, 11, 9, 16, 0, 0, 0, time.UTC); err != nil || len(got.Status.Next) != 1 || !got.Status.Next[0].At.Equal(want) {
		t.Errorf("after resuming, the next run = %+v, %v; want %s", got.Status.Next, err, want)
	}
	e.clock.Add(31 * time.Minute)
	e.m.tick(ctx)
	if n := runs(); n != 1 {
		t.Errorf("the next hour ran %d times", n)
	}
}

// fieldPaths lists the paths of the fields a refusal names.
func fieldPaths(err error) string {
	var paths []string
	if e := i18n.From(err); e != nil {
		for _, f := range e.Fields {
			paths = append(paths, f.Path)
		}
	}
	return strings.Join(paths, " ")
}

// Whoever adds a workflow is responsible for its runs unless they name
// someone they may manage who may see it. Someone named stays responsible
// through changes that keep them, the audit log names them beside the
// workflow, and a run reads no more of their user than its own grants
// reach.
func TestOwner(t *testing.T) {
	e := newEnv(t)
	acct, other := e.Account(t), e.Account(t)
	simple := func(name string) WorkflowSpec {
		return WorkflowSpec{Name: name, Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}}
	}
	if wf := e.create(t, store.ServerScope(), simple("Admin's")); wf.Spec.Identity.Owner != e.Admin.ID {
		t.Errorf("the person responsible for the admin's workflow = %q", wf.Spec.Identity.Owner)
	}

	user := func(name string, grants ...auth.Grant) auth.DirectoryUser {
		u := auth.DirectoryUser{ID: store.NewID("user"), Username: name, Grants: grants}
		e.people.add(u)
		return u
	}
	owner := user("owner", auth.Grant{Role: auth.RoleOwner, Scope: acct})
	helper := user("helper", auth.Grant{Role: auth.RoleCollaborator, Scope: acct, Permissions: []auth.Permission{"automations.workflow.read"}})
	designer := user("designer", auth.Grant{Role: auth.RoleCollaborator, Scope: acct, Permissions: []auth.Permission{"web.site.read"}})
	stranger := user("stranger", auth.Grant{Role: auth.RoleOwner, Scope: other})
	retired := user("retired", auth.Grant{Role: auth.RoleCollaborator, Scope: acct, Permissions: []auth.Permission{"automations.workflow.read"}})
	retired.Disabled = true
	e.people.add(retired)
	as := func(u auth.DirectoryUser) *auth.Actor {
		return &auth.Actor{Type: auth.ActorUser, ID: u.ID, Name: u.Username, Source: auth.SourceUI, Grants: u.Grants}
	}
	save := func(by *auth.Actor, op changeset.Op, id store.ID, spec WorkflowSpec) error {
		t.Helper()
		_, err := e.Submit(t, changeset.Request{Actor: by, Title: spec.Name, Changes: []changeset.Change{{
			Op: op, Kind: Workflow.Name(), ID: id, Scope: acct, Spec: modulestest.JSON(t, spec),
		}}})
		e.Settle(t)
		return err
	}
	named := func(name string, who store.ID) WorkflowSpec {
		spec := simple(name)
		spec.Identity.Owner = who
		return spec
	}

	for what, who := range map[string]store.ID{
		"the server's admin":                e.Admin.ID,
		"another account's owner":           stranger.ID,
		"nobody the panel knows":            store.NewID("user"),
		"someone turned off":                retired.ID,
		"someone who may not see workflows": designer.ID,
	} {
		err := save(as(owner), changeset.OpCreate, store.NewID("auwf"), named("Naming "+what, who))
		if !i18n.ErrInvalid.Is(err) || fieldPaths(err) != "identity.owner" {
			t.Errorf("the account's owner naming %s = %v (%s)", what, err, fieldPaths(err))
		}
		if strings.Contains(i18n.From(err).Error(), "stranger") || strings.Contains(i18n.From(err).Error(), "admin") {
			t.Errorf("naming %s told who they are: %v", what, err)
		}
	}

	mine, theirs := store.NewID("auwf"), store.NewID("auwf")
	if err := save(as(owner), changeset.OpCreate, mine, simple("Mine")); err != nil {
		t.Fatal(err)
	}
	if err := save(as(owner), changeset.OpCreate, theirs, named("Helper's", helper.ID)); err != nil {
		t.Fatalf("naming a collaborator of the account = %v", err)
	}
	if wf, _ := Workflow.Get(ctx, e.Store, mine); wf.Spec.Identity.Owner != owner.ID {
		t.Errorf("the person responsible for the owner's workflow = %q", wf.Spec.Identity.Owner)
	}

	// Someone who may change workflows but not manage the person named
	// keeps them through other changes, and can't name anyone else.
	editor := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "editor", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: acct, Permissions: []auth.Permission{"automations.workflow.*", "*.read"}}}}
	paused := named("Helper's", helper.ID)
	paused.Disabled = true
	if err := save(editor, changeset.OpUpdate, theirs, paused); err != nil {
		t.Fatalf("pausing a workflow someone else is responsible for = %v", err)
	}
	if err := save(editor, changeset.OpUpdate, theirs, named("Helper's", owner.ID)); !i18n.ErrInvalid.Is(err) || fieldPaths(err) != "identity.owner" {
		t.Errorf("handing a workflow to someone one may not manage = %v", err)
	}
	if err := save(editor, changeset.OpUpdate, theirs, named("Helper's", editor.ID)); err != nil {
		t.Errorf("taking a workflow on = %v", err)
	}

	// Nobody leaves a workflow without someone responsible, not even
	// someone who may manage everyone; one saved without anyone named can
	// be changed without naming anyone.
	if err := save(editor, changeset.OpUpdate, theirs, simple("Helper's")); !i18n.ErrInvalid.Is(err) || fieldPaths(err) != "identity.owner" {
		t.Errorf("leaving a workflow without anyone responsible = %v", err)
	}
	if wf, _ := Workflow.Get(ctx, e.Store, theirs); wf.Spec.Identity.Owner != editor.ID {
		t.Errorf("after a refused change, the person responsible = %q", wf.Spec.Identity.Owner)
	}
	if err := save(as(owner), changeset.OpUpdate, mine, simple("Mine")); !i18n.ErrInvalid.Is(err) || fieldPaths(err) != "identity.owner" {
		t.Errorf("the account's owner leaving their workflow without anyone responsible = %v", err)
	}
	nobody := store.NewID("auwf")
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: nobody, Kind: Workflow.Name(), Scope: acct}, Spec: modulestest.JSON(t, simple("Nobody's"))})
	}); err != nil {
		t.Fatal(err)
	}
	unnamed := simple("Nobody's")
	unnamed.Description = "still nobody's"
	if err := save(editor, changeset.OpUpdate, nobody, unnamed); err != nil {
		t.Errorf("changing a workflow nobody is responsible for = %v", err)
	}

	// The audit log names the person responsible beside the workflow.
	run := e.settle(t, e.runNow(t, mine, RunInput{}).ID)
	records, _, err := e.Events.QueryAudit(ctx, events.Query{Actor: mine, Limit: 50})
	if err != nil || len(records) == 0 {
		t.Fatalf("the workflow's audit records = %v, %v", records, err)
	}
	for _, r := range records {
		if r.Actor.Type != auth.ActorAutomation || r.Actor.User != owner.ID {
			t.Errorf("an audit record of run %s names %s", run.ID, r.Actor.String())
		}
	}

	// The admin's user is the server's, out of reach of an account's
	// workflow the admin is responsible for.
	wf := e.create(t, acct, simple("Admin's, for the account"))
	identity := runIdentity(&Run{Workflow: wf.ID, WorkflowName: wf.Spec.Name, Scope: wf.Scope, Spec: wf.Spec}, wf)
	if identity.Person() != e.Admin.ID {
		t.Fatalf("the run acts for %q", identity.Person())
	}
	if err := e.Services.Authorizer.Authorize(ctx, identity, auth.PermUserRead, auth.Target{Scope: store.ServerScope(), Object: e.Admin.ID}); !i18n.ErrForbidden.Is(err) {
		t.Errorf("a run reading the user of the person responsible = %v", err)
	}
}

// A run acts with the identity it started with, kept to what the
// workflow's identity allows now: widening it since doesn't reach steps
// that someone who couldn't give it wrote, while narrowing it holds at once.
func TestRunIdentity(t *testing.T) {
	e := newEnv(t)
	acct := e.Account(t)
	target := e.create(t, acct, WorkflowSpec{Name: "Target", Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}})
	gated := func(name string, permissions ...string) WorkflowSpec {
		return WorkflowSpec{
			Name: name,
			Steps: []Step{
				{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{}},
				{ID: "change", Type: StepAction, Action: &ActionStep{Kind: Workflow.Name(), Op: "update", Resource: string(target.ID), Spec: map[string]any{"description": name}}},
			},
			Identity: Identity{Permissions: permissions},
		}
	}
	// A collaborator who may run and add workflows, but not change them.
	helper := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "helper", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: acct, Permissions: []auth.Permission{
			"automations.workflow.create", "automations.workflow.run", "*.read",
		}}}}
	id := store.NewID("auwf")
	if _, err := e.Submit(t, changeset.Request{Actor: helper, Title: "Add", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Workflow.Name(), ID: id, Scope: acct, Spec: modulestest.JSON(t, gated("Helper's")),
	}}}); err != nil {
		t.Fatal(err)
	}
	cs, err := e.action(t, helper, id, "run", RunInput{})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("starting a run: %v", err)
	}
	runs, _, _ := e.m.records().Runs(ctx, runQuery{Workflows: []store.ID{id}, Limit: 1})
	early := e.settle(t, runs[0].ID)
	if early.State != RunWaiting {
		t.Fatalf("the helper's run = %s", early.State)
	}

	// The admin widens the identity while the run waits.
	wf, _ := Workflow.Get(ctx, e.Store, id)
	wider := wf.Spec
	wider.Identity.Permissions = []string{"automations.workflow.update"}
	e.MustApply(t, changeset.Request{Title: "Widen", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Workflow.Name(), ID: id, Spec: modulestest.JSON(t, wider)}}})
	if _, err := e.action(t, e.Admin, id, "approve", DecisionInput{Run: early.ID}); err != nil {
		t.Fatal(err)
	}
	early = e.settle(t, early.ID)
	if early.State != RunFailed || early.Steps[1].State != StepFailed {
		t.Errorf("the run that started before the identity was widened = %s (%s)", early.State, steps(early))
	}
	if got, _ := Workflow.Get(ctx, e.Store, target.ID); got.Spec.Description != "" {
		t.Errorf("the target was changed by a run that may not: %q", got.Spec.Description)
	}
	// A run that starts now has the wider identity.
	later := e.settle(t, e.runNow(t, id, RunInput{}).ID)
	if _, err := e.action(t, e.Admin, id, "approve", DecisionInput{Run: later.ID}); err != nil {
		t.Fatal(err)
	}
	if later = e.settle(t, later.ID); later.State != RunSucceeded {
		t.Errorf("a run that started after the identity was widened = %s %s (%s)", later.State, later.Error, steps(later))
	}

	// Narrowing it stops a run that started with more.
	broad := e.create(t, acct, gated("Broad", "automations.workflow.update"))
	run := e.settle(t, e.runNow(t, broad.ID, RunInput{}).ID)
	narrow := broad.Spec
	narrow.Identity.Permissions = nil
	e.MustApply(t, changeset.Request{Title: "Narrow", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Workflow.Name(), ID: broad.ID, Spec: modulestest.JSON(t, narrow)}}})
	if _, err := e.action(t, e.Admin, broad.ID, "approve", DecisionInput{Run: run.ID}); err != nil {
		t.Fatal(err)
	}
	if run = e.settle(t, run.ID); run.State != RunFailed || run.Steps[1].State != StepFailed {
		t.Errorf("a run after its identity was narrowed = %s (%s)", run.State, steps(run))
	}
	if got, _ := Workflow.Get(ctx, e.Store, target.ID); got.Spec.Description != "Helper's" {
		t.Errorf("the target = %q", got.Spec.Description)
	}
}

// A run acts for the person responsible for its workflow but never
// decides an approval in their place, even one that names that person.
func TestAutomationsDontDecide(t *testing.T) {
	e := newEnv(t)
	gate := e.create(t, store.ServerScope(), WorkflowSpec{
		Name:  "Gate",
		Steps: []Step{{ID: "ask", Type: StepApproval, Approval: &ApprovalStep{Approvers: []store.ID{e.Admin.ID}}}},
	})
	waiting := e.settle(t, e.runNow(t, gate.ID, RunInput{}).ID)
	automation := &auth.Actor{Type: auth.ActorAutomation, ID: store.NewID("auwf"), Name: "Approver", User: e.Admin.ID,
		Source: auth.SourceAutomation, Grants: e.Admin.Grants}
	for _, action := range []string{"approve", "reject"} {
		if _, err := e.action(t, automation, gate.ID, action, DecisionInput{Run: waiting.ID}); !ErrNotApprover.Is(err) {
			t.Errorf("an automation acting for the approver taking %s = %v", action, err)
		}
	}
	if err := e.m.decide(ctx, e.Services, gate, DecisionInput{Run: waiting.ID}, true, automation); !ErrNotApprover.Is(err) {
		t.Errorf("an automation's decision = %v", err)
	}
	if waiting = e.settle(t, waiting.ID); waiting.State != RunWaiting {
		t.Errorf("the run = %s", waiting.State)
	}
	if mayDecide(automation, nil) {
		t.Error("an automation decides an approval that names nobody")
	}
	if !mayDecide(e.Admin, nil) || !mayDecide(e.Admin, []store.ID{e.Admin.ID}) || mayDecide(e.Admin, []store.ID{store.NewID("user")}) {
		t.Error("people decide approvals other than those that name them or nobody")
	}
}
