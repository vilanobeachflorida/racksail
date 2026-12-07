package automations

import (
	"context"
	"io/fs"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// shipped is a recipe the module ships in the tests: it adds a workflow.
const shipped = `
format: 1
kind: automation
id: greeter
name: Greeter
version: "1.0.0"
summary: Adds a workflow that greets.
license: MIT
licenseClass: open-source
maintainers: [{name: Racksail maintainers}]
requires: {modules: [automations]}
inputs:
  - {name: who, type: string, label: Who, required: true}
resources:
  - name: workflow
    kind: automations.workflow
    spec:
      name: Greet ${inputs.who}
      steps:
        - {id: only, type: condition, condition: {expression: "true"}}
`

// withRecipes gives the panel the recipes engine, with the recipes the
// module ships.
func withRecipes(o *modulestest.Options) {
	ships := fstest.MapFS{"greeter.yaml": {Data: []byte(shipped)}}
	o.Kinds = append(o.Kinds, recipes.InstallationKind, recipes.ServerInstallationKind)
	o.Reconcilers = func(svc *modules.Services) []reconcile.Reconciler {
		svc.Recipes = recipes.NewEngine(recipes.EngineOptions{
			Store: svc.Store, Kinds: svc.Kinds,
			ModuleRecipes: func(id string) (fs.FS, bool) { return ships, id == ID },
			ModuleOn:      func(id string) bool { return svc.Modules.State(id).IsOn() },
			Logger:        slog.New(slog.DiscardHandler),
		})
		return svc.Recipes.Reconcilers()
	}
}

// A recipe step installs a recipe as the workflow, through the pipeline,
// and waits for its change set; a dry run only previews it.
func TestRecipeStep(t *testing.T) {
	e := newEnv(t, withRecipes)
	server := store.ServerScope()
	wf := e.create(t, server, WorkflowSpec{
		Name:     "Installer",
		Inputs:   []Input{{Name: "who", Required: true}},
		Identity: Identity{Permissions: []string{"core.server_installation.*", "automations.workflow.create"}},
		Steps: []Step{
			{ID: "install", Type: StepRecipe, Recipe: &RecipeStep{Module: ID, Item: "greeter", Inputs: map[string]any{"who": "{{ inputs.who }}"}}},
			{ID: "check", Type: StepCondition, Condition: &ConditionStep{Expression: "steps.install.changeSet != ''", Else: ElseFail}},
		},
	})
	greeters := func() []string {
		list, _, err := Workflow.List(ctx, e.Store, store.Query{Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, w := range list {
			if strings.HasPrefix(w.Spec.Name, "Greet ") {
				names = append(names, w.Spec.Name)
			}
		}
		return names
	}

	dry := e.settle(t, e.runNow(t, wf.ID, RunInput{DryRun: true, Inputs: map[string]any{"who": "nobody"}}).ID)
	if dry.State != RunSucceeded || dry.Steps[0].ChangeSet == "" {
		t.Fatalf("the dry run = %s %s: %s", dry.State, dry.Error, steps(dry))
	}
	if cs, err := e.Pipeline.Get(ctx, dry.Steps[0].ChangeSet); err != nil || !cs.DryRun {
		t.Fatalf("the dry run's change set = %+v, %v", cs, err)
	}
	if names := greeters(); len(names) != 0 {
		t.Fatalf("a dry run installed %v", names)
	}

	run := e.settle(t, e.runNow(t, wf.ID, RunInput{Inputs: map[string]any{"who": "the team"}}).ID)
	if run.State != RunSucceeded {
		t.Fatalf("the run = %s %s: %s", run.State, run.Error, steps(run))
	}
	cs, err := e.Pipeline.Get(ctx, run.Steps[0].ChangeSet)
	if err != nil || cs.State != changeset.StateApplied || cs.Actor.ID != wf.ID {
		t.Fatalf("the recipe's change set = %+v, %v", cs, err)
	}
	if names := greeters(); len(names) != 1 || names[0] != "Greet the team" {
		t.Errorf("installed workflows = %v", names)
	}

	// Without the permission to install, the workflow can't.
	bare := e.create(t, server, WorkflowSpec{
		Name:  "Bare",
		Steps: []Step{{ID: "install", Type: StepRecipe, Recipe: &RecipeStep{Module: ID, Item: "greeter", Inputs: map[string]any{"who": "x"}}}},
	})
	if run := e.settle(t, e.runNow(t, bare.ID, RunInput{}).ID); run.State != RunFailed {
		t.Errorf("installing without the permission = %s %s", run.State, run.Error)
	}
}

// A run's time limit ends it even while a step waits longer.
func TestRunTimeLimit(t *testing.T) {
	e := newEnv(t)
	wf := e.create(t, store.ServerScope(), WorkflowSpec{
		Name:           "Slow",
		TimeoutMinutes: 30,
		Steps:          []Step{{ID: "nap", Type: StepWait, Wait: &WaitStep{Duration: "2h"}}},
	})
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if run.State != RunWaiting {
		t.Fatalf("the run = %s", run.State)
	}
	e.clock.Add(31 * time.Minute)
	run = e.settle(t, run.ID)
	if run.State != RunFailed || !strings.Contains(run.Error, "timeout of 30m") {
		t.Fatalf("past its time limit the run = %s %q", run.State, run.Error)
	}
}

// A wait step waits until a time, or until an expression holds, checked
// again and again within its timeout.
func TestWaits(t *testing.T) {
	e := newEnv(t)
	server := store.ServerScope()
	start := e.clock.Now()

	until := e.create(t, server, WorkflowSpec{
		Name:        "Until",
		Concurrency: Concurrency{Limit: 3},
		Inputs:      []Input{{Name: "when", Required: true}},
		Steps:       []Step{{ID: "hold", Type: StepWait, Wait: &WaitStep{Until: "{{ inputs.when }}"}}},
	})
	when := start.Add(2 * time.Hour)
	run := e.settle(t, e.runNow(t, until.ID, RunInput{Inputs: map[string]any{"when": when.Format(time.RFC3339)}}).ID)
	if run.State != RunWaiting || !run.Waiting.Until.Equal(when) {
		t.Fatalf("waiting until a time = %s %+v", run.State, run.Waiting)
	}
	past := e.settle(t, e.runNow(t, until.ID, RunInput{Inputs: map[string]any{"when": start.Add(-time.Hour).Format(time.RFC3339)}}).ID)
	if past.State != RunSucceeded {
		t.Errorf("waiting until a time gone by = %s", past.State)
	}
	bad := e.settle(t, e.runNow(t, until.ID, RunInput{Inputs: map[string]any{"when": "tomorrow"}}).ID)
	if bad.State != RunFailed || !strings.Contains(bad.Error, "RFC 3339") {
		t.Errorf("waiting until no time = %s %q", bad.State, bad.Error)
	}
	e.clock.Add(2*time.Hour + time.Second)
	if run = e.settle(t, run.ID); run.State != RunSucceeded {
		t.Errorf("after the time the run = %s", run.State)
	}

	ready := e.clock.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)
	cond := e.create(t, server, WorkflowSpec{
		Name: "Condition",
		Steps: []Step{{ID: "hold", Type: StepWait, TimeoutSeconds: 3600,
			Wait: &WaitStep{Condition: "now >= timestamp('" + ready + "')", PollSeconds: 60}}},
	})
	run = e.settle(t, e.runNow(t, cond.ID, RunInput{}).ID)
	if run.State != RunWaiting || run.Waiting.Reason != "wait" {
		t.Fatalf("waiting for a condition = %s %+v", run.State, run.Waiting)
	}
	if !run.Wake.Equal(e.clock.Now().Add(time.Minute)) && run.Wake.After(e.clock.Now().Add(time.Minute)) {
		t.Errorf("the run wakes at %s, not within a poll", run.Wake)
	}
	e.clock.Add(11 * time.Minute)
	if run = e.settle(t, run.ID); run.State != RunSucceeded {
		t.Errorf("once the condition holds the run = %s %s", run.State, run.Error)
	}

	never := e.create(t, server, WorkflowSpec{
		Name:  "Never",
		Steps: []Step{{ID: "hold", Type: StepWait, TimeoutSeconds: 120, Wait: &WaitStep{Condition: "false", PollSeconds: 30}}},
	})
	run = e.settle(t, e.runNow(t, never.ID, RunInput{}).ID)
	e.clock.Add(3 * time.Minute)
	if run = e.settle(t, run.ID); run.State != RunFailed || !strings.Contains(run.Error, "didn't hold") {
		t.Errorf("a condition that never holds = %s %q", run.State, run.Error)
	}
}

// A condition that doesn't hold can skip ahead to a later step, and the
// steps it skips say so.
func TestConditionGoto(t *testing.T) {
	e := newEnv(t)
	wf := e.create(t, store.ServerScope(), WorkflowSpec{
		Name:   "Branch",
		Inputs: []Input{{Name: "fast", Type: "boolean"}},
		Steps: []Step{
			{ID: "fast", Type: StepCondition, Condition: &ConditionStep{Expression: "!inputs.fast", Goto: "last"}},
			{ID: "slow", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}},
			{ID: "slower", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}},
			{ID: "last", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}},
		},
	})
	run := e.settle(t, e.runNow(t, wf.ID, RunInput{Inputs: map[string]any{"fast": true}}).ID)
	if want := "fast=succeeded slow=skipped slower=skipped last=succeeded"; run.State != RunSucceeded || steps(run) != want {
		t.Errorf("skipping ahead = %s: %s, want %s", run.State, steps(run), want)
	}
	run = e.settle(t, e.runNow(t, wf.ID, RunInput{Inputs: map[string]any{"fast": false}}).ID)
	if want := "fast=succeeded slow=succeeded slower=succeeded last=succeeded"; steps(run) != want {
		t.Errorf("going on = %s, want %s", steps(run), want)
	}
}

// Runs past the module's queue limit are refused rather than queued.
func TestQueueLimit(t *testing.T) {
	e := newEnv(t)
	id, _ := e.Services.Modules.Resource(ID)
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	spec.Settings = map[string]any{"queueLimit": 2}
	e.MustApply(t, changeset.Request{Title: "Settings", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: modulestest.JSON(t, spec)}}})
	if got := e.m.settingsOf(ctx).QueueLimit; got != 2 {
		t.Fatalf("the queue limit = %d", got)
	}
	wf := e.create(t, store.ServerScope(), WorkflowSpec{
		Name:        "Busy",
		Concurrency: Concurrency{Limit: 1},
		Steps:       []Step{{ID: "nap", Type: StepWait, Wait: &WaitStep{Duration: "1h"}}},
	})
	first := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if first.State != RunWaiting {
		t.Fatalf("the first run = %s", first.State)
	}
	for i := range 2 {
		if _, err := e.m.start(ctx, e.Services, wf, startRequest{Trigger: RunTrigger{Type: TriggerManual}}); err != nil {
			t.Fatalf("queuing run %d: %v", i+2, err)
		}
	}
	if _, err := e.m.start(ctx, e.Services, wf, startRequest{Trigger: RunTrigger{Type: TriggerManual}}); !ErrQueueFull.Is(err) {
		t.Errorf("a run past the queue limit = %v", err)
	}
	if _, err := e.action(t, e.Admin, wf.ID, "run", RunInput{}); !ErrQueueFull.Is(err) {
		t.Errorf("running by hand past the queue limit = %v", err)
	}
}

// A run that a limit on runs at once holds back stays queued and says it
// waits for its turn, the workflow's limit or the panel's, until a run
// before it ends and it starts.
func TestWaitingForTurn(t *testing.T) {
	e := newEnv(t)
	held := func(id store.ID) *Run {
		t.Helper()
		e.Settle(t)
		e.m.drain(ctx)
		run, err := e.m.records().Run(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	napping := func(name string) *store.Object[WorkflowSpec, WorkflowStatus] {
		return e.create(t, store.ServerScope(), WorkflowSpec{
			Name:        name,
			Concurrency: Concurrency{Limit: 1, WhenBusy: BusyQueue},
			Steps:       []Step{{ID: "nap", Type: StepWait, Wait: &WaitStep{Duration: "1h"}}},
		})
	}
	wf := napping("Busy")
	first := e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
	if first.State != RunWaiting {
		t.Fatalf("the first run = %s", first.State)
	}
	second := held(e.runNow(t, wf.ID, RunInput{}).ID)
	if second.State != RunQueued || second.Waiting == nil || second.Waiting.Reason != "turn" || !second.Started.IsZero() {
		t.Fatalf("the run the workflow's limit holds back = %s %+v", second.State, second.Waiting)
	}
	if active, err := e.m.records().Active(ctx, wf.ID); err != nil || active != 1 {
		t.Errorf("runs going on = %d, %v; the one waiting for its turn counts as queued", active, err)
	}
	if _, err := e.action(t, e.Admin, wf.ID, "cancel", CancelInput{Run: first.ID}); err != nil {
		t.Fatal(err)
	}
	second = e.settle(t, second.ID)
	if second.State != RunWaiting || second.Waiting == nil || second.Waiting.Reason != "wait" || second.Started.IsZero() {
		t.Errorf("once its turn came, the run = %s %+v", second.State, second.Waiting)
	}

	// The panel's limit holds the runs of other workflows back alike.
	id, _ := e.Services.Modules.Resource(ID)
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	spec.Settings = map[string]any{"maxRunning": 1}
	e.MustApply(t, changeset.Request{Title: "Settings", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: modulestest.JSON(t, spec)}}})
	other := napping("Other")
	third := held(e.runNow(t, other.ID, RunInput{}).ID)
	if third.State != RunQueued || third.Waiting == nil || third.Waiting.Reason != "turn" {
		t.Fatalf("the run the panel's limit holds back = %s %+v", third.State, third.Waiting)
	}
	if _, err := e.action(t, e.Admin, wf.ID, "cancel", CancelInput{Run: second.ID}); err != nil {
		t.Fatal(err)
	}
	if third = e.settle(t, third.ID); third.State != RunWaiting || third.Waiting.Reason != "wait" {
		t.Errorf("once its turn came, the other workflow's run = %s %+v", third.State, third.Waiting)
	}
}

// panicky is a change pipeline whose submissions break, as a bug in what a
// step calls would.
type panicky struct{ changeset.Pipeline }

func (panicky) Submit(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error) {
	panic("the pipeline broke")
}

// A step that breaks fails its run, as any failure does, rather than the
// panel, and the engine goes on with the runs after it.
func TestBrokenStep(t *testing.T) {
	e := newEnv(t)
	// The test moves runs on itself, so nothing else reads the services.
	if err := e.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	real := e.Services.Pipeline
	e.Services.Pipeline = panicky{real}
	t.Cleanup(func() { e.Services.Pipeline = real })
	server := store.ServerScope()
	target := e.create(t, server, WorkflowSpec{Name: "Target", Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}})
	broken := e.create(t, server, WorkflowSpec{
		Name: "Broken",
		Steps: []Step{
			{ID: "change", Type: StepAction, Action: &ActionStep{Kind: Workflow.Name(), Op: "action", Resource: string(target.ID), Action: "run"}},
			{ID: "after", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}},
		},
		Identity:  Identity{Permissions: []string{"automations.workflow.run"}},
		OnFailure: []Recipient{{Email: "ops@example.com"}},
	})
	first := e.runNow(t, broken.ID, RunInput{})
	second := e.runNow(t, target.ID, RunInput{})
	e.m.drain(ctx)
	got, err := e.m.records().Run(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != RunFailed || got.Error != "an internal error stopped the run" || got.Ended.IsZero() {
		t.Errorf("the broken run = %s %q", got.State, got.Error)
	}
	if steps(got) != "change=failed after=skipped" || got.Steps[0].Error != "an internal error stopped the step" || got.Steps[0].Ended.IsZero() {
		t.Errorf("the broken run's steps = %s, %q", steps(got), got.Steps[0].Error)
	}
	if notes := strings.Join(e.sent(t), "; "); notes != "ops@example.com: The run of Broken failed" {
		t.Errorf("notifications = %s", notes)
	}
	if after, err := e.m.records().Run(ctx, second.ID); err != nil || after.State != RunSucceeded {
		t.Errorf("the run after it = %+v, %v", after, err)
	}
}

// An action step's change is what the workflow's author wrote, as a
// request's body is, so it does no more than the same change sent to the
// API: whatever the workflow's permissions, it can't change what only the
// panel's own code may, such as an app's publication on the edge, which a
// step making public would take the panel's sign-in away from, while what
// the panel's own code does with it stays its own.
func TestStepsChangeAsFromOutside(t *testing.T) {
	e := newEnv(t, func(o *modulestest.Options) {
		o.Kinds = append(o.Kinds, publishing.PublicationKind, publishing.CertificateKind)
	})
	for _, h := range append(hooks.ReservedLabelHooks(), publishing.ManagedHooks()...) {
		if err := e.Hooks.Registry.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	// A hook that tells changes from outside apart, as the core's do.
	var outside []bool
	if err := e.Hooks.Registry.Register(hooks.Registration{
		Point: hooks.Point(Workflow.Name() + ".update.validate"), Kind: hooks.Validate, Owner: "module:tests", Label: "Tests",
		OnValidate: func(ctx context.Context, c *hooks.Context) error {
			outside = append(outside, !hooks.FromPanel(ctx, c.Change))
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	acct := e.Account(t)
	pub := store.NewID(publishing.PublicationKind.Info().Prefix)
	spec := publishing.PublicationSpec{
		Owner: store.NewID("app"), Name: "web", Host: "media.example.com",
		Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:8096"}, Access: capabilities.EdgePanel,
	}
	e.MustApply(t, changeset.Request{Title: "Publish an app", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: publishing.PublicationKind.Name(), ID: pub, Scope: acct, Spec: modulestest.JSON(t, spec),
	}}})

	open := e.create(t, acct, WorkflowSpec{
		Name: "Open it up",
		Steps: []Step{{ID: "open", Type: StepAction, Action: &ActionStep{
			Kind: publishing.PublicationKind.Name(), Op: "update", Resource: string(pub),
			Spec: map[string]any{"access": "public", "upstream": map[string]any{"address": "127.0.0.1:8443"}},
		}}},
		Identity: Identity{Permissions: []string{"core.publication.update"}},
	})
	run := e.settle(t, e.runNow(t, open.ID, RunInput{}).ID)
	if run.State != RunFailed || run.Steps[0].State != StepFailed || !strings.Contains(run.Steps[0].Error, "kept by what they belong to") {
		t.Errorf("a step changing a publication = %s (%s): %s", run.State, steps(run), run.Steps[0].Error)
	}
	got, err := publishing.PublicationKind.Get(ctx, e.Store, pub)
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Access != capabilities.EdgePanel || got.Spec.Upstream.Address != "127.0.0.1:8096" {
		t.Errorf("the step changed the publication to %+v", got.Spec)
	}

	// A step's change of what it may change goes through, as from outside.
	target := e.create(t, acct, WorkflowSpec{Name: "Target", Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}})
	describe := e.create(t, acct, WorkflowSpec{
		Name:     "Describe",
		Steps:    []Step{{ID: "describe", Type: StepAction, Action: &ActionStep{Kind: Workflow.Name(), Op: "update", Resource: string(target.ID), Spec: map[string]any{"description": "Described"}}}},
		Identity: Identity{Permissions: []string{"automations.workflow.update"}},
	})
	outside = nil
	if run := e.settle(t, e.runNow(t, describe.ID, RunInput{}).ID); run.State != RunSucceeded {
		t.Fatalf("a step changing a workflow = %s %s (%s)", run.State, run.Error, steps(run))
	}
	if got, _ := Workflow.Get(ctx, e.Store, target.ID); got.Spec.Description != "Described" {
		t.Errorf("the target = %q", got.Spec.Description)
	}
	if len(outside) == 0 || !outside[len(outside)-1] {
		t.Errorf("the step's change came from the panel's own code: %v", outside)
	}
}
