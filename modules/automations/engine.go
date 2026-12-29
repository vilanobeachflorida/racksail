package automations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Runs are kept in the module's records and moved on by the engine, one
// pass at a time: a pass fires the schedules that are due, starts runs for
// new events, and takes every run that can go on as far as it can, until
// it ends or waits. A run that waits, for a time, an approval, a retry or
// a change set's job, says when to look at it again, so waits survive the
// panel restarting.

// Defaults of runs and steps.
const (
	tickEvery         = 5 * time.Second
	defaultRunTimeout = 24 * time.Hour
	defaultApproval   = 24 * time.Hour
	defaultCondition  = 24 * time.Hour
	defaultChange     = time.Hour
	defaultPoll       = time.Minute
	changePoll        = 2 * time.Second
	defaultRetryDelay = 30 * time.Second
	maxLogLines       = 200
	// pruneEvery is how often the history of ended runs is cut back to what
	// the settings keep, which bounds it however fast runs start.
	pruneEvery = 10 * time.Minute
)

// Hook points outside the change pipeline, which the manifest declares.
const (
	pointRunBefore hooks.Point = "automations.run.before"
	pointRunAfter  hooks.Point = "automations.run.after"
)

// loop runs the engine until ctx ends.
func (m *Module) loop(ctx context.Context) {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	m.mu.Lock()
	wake := m.wake
	m.mu.Unlock()
	for {
		m.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
	}
}

// tick is one pass of the engine.
func (m *Module) tick(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	m.work.Lock()
	defer m.work.Unlock()
	now := m.clock()
	m.mu.Lock()
	m.lastTick = now
	m.mu.Unlock()
	workflows, err := allWorkflows(ctx, svc.Store)
	if err != nil {
		m.warn(svc, "listing workflows", err)
		return
	}
	m.fireSchedules(ctx, svc, workflows, now)
	m.followEvents(ctx, svc, workflows)
	m.advanceDue(ctx, svc)
	m.mu.Lock()
	due := now.Sub(m.lastPrune) >= pruneEvery
	if due {
		m.lastPrune = now
	}
	m.mu.Unlock()
	if due {
		s := m.settingsOf(ctx)
		if err := m.records().Prune(ctx, now.AddDate(0, 0, -s.KeepDays), s.KeepRuns); err != nil {
			m.warn(svc, "pruning the run history", err)
		}
	}
}

func (m *Module) warn(svc *modules.Services, what string, err error) {
	if svc != nil && svc.Log != nil {
		svc.Log.Warn(what, "module", ID, "error", err)
	}
}

// allWorkflows lists every workflow.
func allWorkflows(ctx context.Context, rd store.Reader) ([]*store.Object[WorkflowSpec, WorkflowStatus], error) {
	var out []*store.Object[WorkflowSpec, WorkflowStatus]
	cursor := ""
	for {
		page, next, err := Workflow.List(ctx, rd, store.Query{Limit: store.MaxLimit, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, wf := range page {
			if !wf.Deleted() {
				out = append(out, wf)
			}
		}
		if next == "" {
			return out, nil
		}
		cursor = next
	}
}

// startRequest asks for a run.
type startRequest struct {
	Trigger RunTrigger
	Inputs  map[string]any
	DryRun  bool
	// At is when what starts the run happened, which can be a while ago;
	// zero is now.
	At time.Time
}

// start records a new run of a workflow, queued for the engine, unless
// its concurrency limit or a hook holds it back, or it is too late for it,
// which records it as skipped.
func (m *Module) start(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], req startRequest) (*Run, error) {
	if off(svc) {
		return nil, ErrOff.New()
	}
	inputs, err := runInputs(wf.Spec, req.Inputs)
	if err != nil {
		return nil, err
	}
	queued, err := m.records().Queued(ctx, wf.ID)
	if err != nil {
		return nil, err
	}
	if queued >= m.settingsOf(ctx).QueueLimit {
		return nil, ErrQueueFull.New("name", wf.Spec.Name)
	}
	now := m.clock()
	run := &Run{
		ID: store.NewID("aurun"), Workflow: wf.ID, WorkflowName: wf.Spec.Name, Scope: wf.Scope, Generation: wf.Generation,
		Trigger: req.Trigger, State: RunQueued, DryRun: req.DryRun, Inputs: inputs, Vars: map[string]any{}, Queued: now, Spec: wf.Spec,
	}
	for _, st := range wf.Spec.Steps {
		run.Steps = append(run.Steps, StepRecord{ID: st.ID, Name: st.Name, Type: st.Type, State: StepPending})
	}
	identity := runIdentity(run, wf)
	vars := m.scopeOf(run, nil)
	for name, tpl := range wf.Spec.Variables {
		v, err := m.exprs.render(tpl, vars)
		if err != nil {
			return nil, i18n.Invalid(i18n.Field("variables."+name, i18n.ErrBadValue, "reason", err.Error()))
		}
		run.Vars[name] = v
	}
	skip := ""
	if !req.At.IsZero() {
		skip = m.missedStop(ctx, svc, wf.Spec, req.At)
	}
	if skip == "" && svc.Hooks != nil {
		if err := svc.Hooks.Check(ctx, pointRunBefore, identity, hookData(run)); err != nil {
			skip = "a hook held the run back: " + i18n.From(err).Message
		}
	}
	if skip == "" && concurrencyOf(wf.Spec).WhenBusy == BusySkip {
		active, err := m.records().Active(ctx, wf.ID)
		if err != nil {
			return nil, err
		}
		if active >= concurrencyOf(wf.Spec).Limit {
			skip = "another run was going on, and the workflow skips runs past its concurrency limit"
		}
	}
	if skip != "" {
		run.State, run.Error, run.Ended = RunSkipped, skip, now
		for i := range run.Steps {
			run.Steps[i].State = StepSkipped
		}
	}
	if err := m.records().PutRun(ctx, run); err != nil {
		return nil, err
	}
	if skip != "" {
		publish(ctx, svc, m.runEvent(run, EventRunSkipped, events.SeverityNotice), m.runEventData(run))
		return run, nil
	}
	m.kick()
	return run, nil
}

// runInputs checks a run's inputs against the workflow's, with defaults.
func runInputs(spec WorkflowSpec, given map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for _, in := range spec.Inputs {
		v, ok := given[in.Name]
		if !ok || v == nil || v == "" {
			if in.Default != nil {
				out[in.Name] = in.Default
				continue
			}
			if in.Required {
				return nil, ErrMissing.New("input", in.Name)
			}
			continue
		}
		switch in.Type {
		case "number":
			if _, isNum := v.(float64); !isNum {
				return nil, i18n.Invalid(i18n.Field("inputs."+in.Name, i18n.ErrBadValue, "reason", "it has to be a number"))
			}
		case "boolean":
			if _, isBool := v.(bool); !isBool {
				return nil, i18n.Invalid(i18n.Field("inputs."+in.Name, i18n.ErrBadValue, "reason", "it has to be true or false"))
			}
		case "resource":
			if id, isText := v.(string); !isText || !store.ID(id).Valid() {
				return nil, i18n.Invalid(i18n.Field("inputs."+in.Name, i18n.ErrBadValue, "reason", "it has to be a resource's ID"))
			}
		default:
			if _, isText := v.(string); !isText {
				return nil, i18n.Invalid(i18n.Field("inputs."+in.Name, i18n.ErrBadValue, "reason", "it has to be text"))
			}
		}
		out[in.Name] = v
	}
	for name, v := range given {
		if _, known := out[name]; !known && !slices.ContainsFunc(spec.Inputs, func(in Input) bool { return in.Name == name }) {
			out[name] = v
		}
	}
	return out, nil
}

func concurrencyOf(s WorkflowSpec) Concurrency {
	c := s.Concurrency
	if c.Limit <= 0 {
		c.Limit = 1
	}
	if c.WhenBusy == "" {
		c.WhenBusy = BusyQueue
	}
	return c
}

// advanceDue moves on every run that can go on.
func (m *Module) advanceDue(ctx context.Context, svc *modules.Services) {
	due, err := m.records().Due(ctx, m.clock())
	if err != nil {
		m.warn(svc, "listing runs", err)
		return
	}
	running := 0
	if open, err := m.records().Open(ctx); err == nil {
		for _, r := range open {
			if r.State == RunRunning || r.State == RunWaiting {
				running++
			}
		}
	}
	limit := m.settingsOf(ctx).MaxRunning
	for _, run := range due {
		if ctx.Err() != nil {
			return
		}
		if run.State == RunQueued {
			held := running >= limit
			if !held {
				active, err := m.records().Active(ctx, run.Workflow)
				if err != nil {
					m.warn(svc, "counting a workflow's runs", err)
					continue
				}
				held = active >= concurrencyOf(run.Spec).Limit
			}
			if held {
				m.holdTurn(ctx, svc, run)
				continue
			}
			running++
		}
		if err := m.guarded(ctx, svc, run); err != nil {
			m.warn(svc, "moving a run on", err)
		}
	}
}

// holdTurn notes that a queued run waits for runs before it to end, as
// the workflow's or the panel's limit on runs at once holds it, so its
// page says why it hasn't started. Starting it clears the note.
func (m *Module) holdTurn(ctx context.Context, svc *modules.Services, run *Run) {
	if run.Waiting != nil && run.Waiting.Reason == "turn" {
		return
	}
	run.Waiting = &Waiting{Reason: "turn"}
	if err := m.records().PutRun(ctx, run); err != nil {
		m.warn(svc, "noting that a run waits for its turn", err)
	}
}

// guarded moves a run on, failing it rather than the panel should one of
// its steps break.
func (m *Module) guarded(ctx context.Context, svc *modules.Services, run *Run) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("run %s broke: %v", run.ID, p)
			ctx := context.WithoutCancel(ctx)
			if run.Step < len(run.Steps) {
				run.Steps[run.Step].State, run.Steps[run.Step].Error, run.Steps[run.Step].Ended = StepFailed, "an internal error stopped the step", m.clock()
			}
			wf, gerr := Workflow.Get(ctx, svc.Store, run.Workflow)
			if gerr != nil {
				wf = nil
			}
			if ferr := m.finishBroken(ctx, svc, run, wf); ferr != nil {
				err = errors.Join(err, ferr)
			}
		}
	}()
	return m.advance(ctx, svc, run)
}

// finishBroken ends a run a step broke as failed, with its event and the
// people told of failures; should that break too, the run is recorded as
// failed all the same.
func (m *Module) finishBroken(ctx context.Context, svc *modules.Services, run *Run, wf *store.Object[WorkflowSpec, WorkflowStatus]) (err error) {
	defer func() {
		if p := recover(); p != nil {
			run.State, run.Error, run.Ended, run.Waiting, run.Wake = RunFailed, "an internal error stopped the run", m.clock(), nil, time.Time{}
			err = errors.Join(fmt.Errorf("ending run %s broke: %v", run.ID, p), m.records().PutRun(ctx, run))
		}
	}()
	return m.finish(ctx, svc, run, wf, RunFailed, "an internal error stopped the run")
}

// outcome is what a step came to.
type outcome struct {
	result any
	// wait makes the run wait.
	wait *Waiting
	err  error
	// stop ends the run as a success; fail fails it with a message.
	stop bool
	fail string
	// jump goes on from another step; -1 goes on with the next.
	jump int
}

func done(result any) outcome { return outcome{result: result, jump: -1} }

func failed(err error) outcome { return outcome{err: err, jump: -1} }

// detailed is an error that would say what the run's expressions gave,
// which can be what the workflow read. Its plain words go where anyone who
// may see the workflow reads them, such as why the run failed, and the
// detail only into the log line, which a redacted run leaves out.
type detailed struct{ plain, detail string }

func (e *detailed) Error() string { return e.plain + ": " + e.detail }

func withDetail(plain, detail string) error { return &detailed{plain: plain, detail: detail} }

// split is what went wrong in plain words, and what the run's expressions
// gave for it.
func split(err error) (plain, detail string) {
	var d *detailed
	if errors.As(err, &d) {
		return d.plain, d.detail
	}
	return err.Error(), ""
}

// templated reports whether a text holds expressions, whose values can be
// what the workflow read, rather than only the workflow's own words.
func templated(s string) bool { return strings.Contains(s, "{{") }

// advance takes a run as far as it can go now.
func (m *Module) advance(ctx context.Context, svc *modules.Services, run *Run) error {
	wf, err := Workflow.Get(ctx, svc.Store, run.Workflow)
	if err != nil || wf.Deleted() {
		if err != nil && !store.ErrNotFound.Is(err) {
			return err
		}
		return m.finish(ctx, svc, run, nil, RunCanceled, "the workflow was deleted")
	}
	now := m.clock()
	if run.State == RunQueued {
		run.State, run.Started, run.Waiting, run.Wake = RunRunning, now, nil, time.Time{}
		publish(ctx, svc, m.runEvent(run, EventRunStarted, events.SeverityInfo), m.runEventData(run))
		m.audit(ctx, svc, wf, run, "run", events.OutcomeSuccess, "Started a "+dryText(run)+"run of "+wf.Spec.Name+", "+triggerText(run.Trigger))
	}
	timeout := defaultRunTimeout
	if run.Spec.TimeoutMinutes > 0 {
		timeout = time.Duration(run.Spec.TimeoutMinutes) * time.Minute
	}
	for {
		if ctx.Err() != nil {
			return m.records().PutRun(ctx, run)
		}
		now = m.clock()
		if !run.Started.IsZero() && now.Sub(run.Started) > timeout {
			m.logStep(run, "error", fmt.Sprintf("The run took longer than its timeout of %s.", timeout))
			return m.finish(ctx, svc, run, wf, RunFailed, fmt.Sprintf("the run took longer than its timeout of %s", timeout))
		}
		if run.Step >= len(run.Spec.Steps) {
			return m.finish(ctx, svc, run, wf, RunSucceeded, "")
		}
		st := run.Spec.Steps[run.Step]
		rec := &run.Steps[run.Step]
		waiting := run.Waiting
		if waiting != nil && run.Wake.After(now) {
			run.State = RunWaiting
			return m.records().PutRun(ctx, run)
		}
		run.State, run.Waiting, run.Wake = RunRunning, nil, time.Time{}
		vars := m.scopeOf(run, wf)
		if rec.State == StepPending {
			if st.If != "" {
				ok, err := m.exprs.truth(st.If, vars)
				if err != nil {
					plain, detail := split(err)
					m.logDetail(run, "error", "Its condition couldn't be checked: "+plain, detail)
					rec.State, rec.Error, rec.Ended = StepFailed, plain, now
					return m.finish(ctx, svc, run, wf, RunFailed, plain)
				}
				if !ok {
					rec.State, rec.Ended = StepSkipped, now
					m.logStep(run, "info", "Skipped, as "+st.If+" doesn't hold.")
					run.Step++
					continue
				}
			}
			rec.State, rec.Started, rec.Attempts = StepRunning, now, 1
		} else if waiting != nil && waiting.Reason == "retry" {
			rec.Attempts++
			rec.State = StepRunning
			m.logStep(run, "info", fmt.Sprintf("Trying again, attempt %d.", rec.Attempts))
		}
		out := m.execStep(ctx, svc, wf, run, st, rec, waiting, vars)
		now = m.clock()
		switch {
		case out.wait != nil:
			rec.State = StepWaiting
			run.State, run.Waiting = RunWaiting, out.wait
			run.Wake = out.wait.Until
			if out.wait.Reason == "change" || out.wait.Reason == "approval" && out.wait.Until.IsZero() {
				run.Wake = now.Add(changePoll)
			}
			if out.wait.Reason == "wait" && !out.wait.Until.IsZero() && st.Wait != nil && st.Wait.Condition != "" {
				run.Wake = now.Add(pollOf(st.Wait))
			}
			// The run's time limit bounds its waits: it wakes just past the
			// limit to fail, however long the step would have waited.
			if limit := run.Started.Add(timeout + time.Second); run.Wake.After(limit) {
				run.Wake = limit
			}
			return m.records().PutRun(ctx, run)
		case out.err != nil:
			plain, detail := split(out.err)
			rec.Error = plain
			m.logDetail(run, "error", plain, detail)
			if r := st.Retry; r != nil && rec.Attempts < r.Attempts {
				delay := retryDelay(r, rec.Attempts)
				m.logStep(run, "info", fmt.Sprintf("Trying again in %s.", delay))
				rec.State = StepWaiting
				run.State, run.Waiting, run.Wake = RunWaiting, &Waiting{Reason: "retry", Until: now.Add(delay)}, now.Add(delay)
				return m.records().PutRun(ctx, run)
			}
			rec.State, rec.Ended = StepFailed, now
			if st.ContinueOnError {
				m.logStep(run, "warning", "The run goes on, as the step may fail.")
				run.Step++
				continue
			}
			return m.finish(ctx, svc, run, wf, RunFailed, "step "+st.ID+": "+plain)
		}
		rec.State, rec.Ended, rec.Error = StepSucceeded, now, ""
		rec.Result = out.result
		if len(st.Set) > 0 {
			// A run stored without variables reads back without the map.
			if run.Vars == nil {
				run.Vars = map[string]any{}
			}
			vars = m.scopeOf(run, wf)
			vars["result"] = out.result
			for name, expr := range st.Set {
				v, err := m.exprs.evaluate(expr, vars)
				if err != nil {
					plain, detail := split(err)
					rec.State, rec.Error = StepFailed, plain
					m.logDetail(run, "error", "Setting "+name+" failed: "+plain, detail)
					return m.finish(ctx, svc, run, wf, RunFailed, "step "+st.ID+": "+plain)
				}
				run.Vars[name] = v
			}
		}
		switch {
		case out.fail != "":
			rec.State = StepFailed
			rec.Error = out.fail
			return m.finish(ctx, svc, run, wf, RunFailed, out.fail)
		case out.stop:
			return m.finish(ctx, svc, run, wf, RunSucceeded, "")
		case out.jump >= 0:
			for i := run.Step + 1; i < out.jump; i++ {
				run.Steps[i].State = StepSkipped
			}
			run.Step = out.jump
		default:
			run.Step++
		}
	}
}

func pollOf(w *WaitStep) time.Duration {
	if w.PollSeconds > 0 {
		return time.Duration(w.PollSeconds) * time.Second
	}
	return defaultPoll
}

// retryDelay is how long to wait before the attempt after attempt.
func retryDelay(r *Retry, attempt int) time.Duration {
	delay := defaultRetryDelay
	if r.DelaySeconds > 0 {
		delay = time.Duration(r.DelaySeconds) * time.Second
	}
	backoff := r.Backoff
	if backoff < 1 {
		backoff = 2
	}
	d := time.Duration(float64(delay) * math.Pow(backoff, float64(attempt-1)))
	return min(d, 24*time.Hour)
}

// stepTimeout is how long a step may take, waiting included.
func stepTimeout(st Step, fallback time.Duration) time.Duration {
	if st.TimeoutSeconds > 0 {
		return time.Duration(st.TimeoutSeconds) * time.Second
	}
	return fallback
}

// execStep runs one step, or looks again at one that waits.
func (m *Module) execStep(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], run *Run, st Step, rec *StepRecord, waiting *Waiting, vars scope) outcome {
	switch st.Type {
	case StepAction:
		return m.actionStep(ctx, svc, wf, run, st, rec, waiting, vars)
	case StepRecipe:
		return m.recipeStep(ctx, svc, wf, run, st, rec, waiting, vars)
	case StepRead:
		return m.readStep(ctx, svc, wf, run, st, vars)
	case StepCondition:
		return m.conditionStep(run, st, vars)
	case StepWait:
		return m.waitStep(run, st, rec, waiting, vars)
	case StepApproval:
		return m.approvalStep(ctx, svc, wf, run, st, rec, waiting, vars)
	case StepNotify:
		return m.notifyStep(ctx, svc, run, st, vars)
	}
	return failed(fmt.Errorf("a step of type %q can't run", st.Type))
}

// identityContext is ctx acting as the workflow with the identity the run
// acts with, so what a step calls sees it as who acts.
func identityContext(ctx context.Context, svc *modules.Services, run *Run, wf *store.Object[WorkflowSpec, WorkflowStatus]) (context.Context, *auth.Actor) {
	identity := runIdentity(run, wf)
	ctx = auth.WithActor(ctx, identity)
	if svc.Authorizer != nil {
		ctx = auth.WithAuthorizer(ctx, svc.Authorizer)
	}
	return ctx, identity
}

// actionStep makes a change through the change pipeline as the workflow.
func (m *Module) actionStep(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], run *Run, st Step, rec *StepRecord, waiting *Waiting, vars scope) outcome {
	if waiting != nil && waiting.Reason == "change" {
		return m.followChange(ctx, svc, st, rec, waiting)
	}
	if svc.Pipeline == nil {
		return failed(errors.New("the change pipeline isn't there"))
	}
	a := st.Action
	ctx, identity := identityContext(ctx, svc, run, wf)
	change := changeset.Change{Kind: a.Kind, Op: changeset.Op(a.Op)}
	if a.Resource != "" {
		id, err := m.exprs.renderText(a.Resource, vars)
		if err != nil {
			return failed(err)
		}
		change.ID = store.ID(strings.TrimSpace(id))
		if !change.ID.Valid() {
			return failed(withDetail("the step's resource isn't a resource ID", id))
		}
	}
	switch a.Op {
	case "create":
		change.Scope = wf.Scope
		if a.Scope != "" {
			text, err := m.exprs.renderText(a.Scope, vars)
			if err != nil {
				return failed(err)
			}
			sc, err := store.ParseScope(text)
			if err != nil {
				return failed(err)
			}
			change.Scope = sc
		}
		spec, err := m.exprs.renderTree(mapOrEmpty(a.Spec), vars)
		if err != nil {
			return failed(err)
		}
		if change.Spec, err = json.Marshal(spec); err != nil {
			return failed(err)
		}
	case "update":
		// What the target is stays hidden unless the workflow may change
		// it, so a step can't learn what a resource it may not see is.
		current, err := svc.Store.Get(ctx, change.ID)
		mayUpdate := err == nil && svc.Authorizer != nil && current.Kind == a.Kind &&
			svc.Authorizer.Authorize(ctx, identity, auth.KindPermission(a.Kind, "update"), auth.Target{Scope: current.Scope, Object: current.ID}) == nil
		if !mayUpdate {
			return failed(withDetail("the step's resource isn't a "+a.Kind+" the workflow may change", string(change.ID)))
		}
		patch, err := m.exprs.renderTree(mapOrEmpty(a.Spec), vars)
		if err != nil {
			return failed(err)
		}
		var base map[string]any
		if err := json.Unmarshal(current.Spec, &base); err != nil {
			return failed(err)
		}
		merged := merge(base, patch.(map[string]any))
		if change.Spec, err = json.Marshal(merged); err != nil {
			return failed(err)
		}
		change.Revision = current.Revision
	case "action":
		change.Action = a.Action
		input, err := m.exprs.renderTree(mapOrEmpty(a.Input), vars)
		if err != nil {
			return failed(err)
		}
		if change.Input, err = json.Marshal(input); err != nil {
			return failed(err)
		}
	}
	if !run.DryRun && stopsServer(svc, st) && interrupted(ctx, svc, run) {
		return failed(errors.New("the server started again since this run was asked for, so this doesn't stop it once more"))
	}
	title := wf.Spec.Name + ": " + stepTitle(st)
	// The step's kind, resource and settings are what the workflow's author
	// wrote, as a request's body is, so the change can do no more than the
	// same change sent to the API: it can't set what only Racksail does,
	// such as its own labels or an app's publication on the edge.
	cs, err := svc.Pipeline.Submit(store.WithOutsideChanges(ctx), changeset.Request{Actor: identity, Changes: []changeset.Change{change}, Title: title, DryRun: run.DryRun})
	if err != nil {
		return failed(errors.New(i18n.From(err).Message))
	}
	return m.changeOutcome(st, rec, cs, run.DryRun)
}

// changeOutcome is what a change set a step submitted comes to.
func (m *Module) changeOutcome(st Step, rec *StepRecord, cs *changeset.ChangeSet, dry bool) outcome {
	rec.ChangeSet, rec.Job = cs.ID, cs.Job
	result := changeResult(cs)
	switch {
	case dry:
		rec.Logs = appendLog(rec.Logs, m.clock(), "info", fmt.Sprintf("Previewed change set %s: %d changes, %s risk, %d effects on the machine.", cs.ID, len(cs.Changes), cs.Risk, len(cs.Effects)))
		return done(result)
	case cs.State == changeset.StateFailed:
		return failed(fmt.Errorf("change set %s failed: %s", cs.ID, cs.Error))
	case cs.State == changeset.StateApplying:
		rec.Logs = appendLog(rec.Logs, m.clock(), "info", fmt.Sprintf("Applied change set %s; waiting for its job %s.", cs.ID, cs.Job))
		return outcome{wait: &Waiting{Reason: "change", ChangeSet: cs.ID, Until: m.clock().Add(stepTimeout(st, defaultChange))}, jump: -1}
	}
	rec.Logs = appendLog(rec.Logs, m.clock(), "info", fmt.Sprintf("Applied change set %s.", cs.ID))
	return done(result)
}

// followChange looks again at the change set a step waits for.
func (m *Module) followChange(ctx context.Context, svc *modules.Services, st Step, rec *StepRecord, waiting *Waiting) outcome {
	cs, err := svc.Pipeline.Get(ctx, waiting.ChangeSet)
	if err != nil {
		return failed(err)
	}
	switch cs.State {
	case changeset.StateApplying:
		if !waiting.Until.IsZero() && m.clock().After(waiting.Until) {
			return failed(fmt.Errorf("change set %s's job took longer than the step's timeout", cs.ID))
		}
		return outcome{wait: waiting, jump: -1}
	case changeset.StateFailed:
		return failed(fmt.Errorf("change set %s failed: %s", cs.ID, cs.Error))
	}
	rec.Logs = appendLog(rec.Logs, m.clock(), "info", fmt.Sprintf("Change set %s is %s.", cs.ID, cs.State))
	return done(changeResult(cs))
}

func changeResult(cs *changeset.ChangeSet) map[string]any {
	out := map[string]any{"changeSet": string(cs.ID), "state": string(cs.State), "risk": string(cs.Risk), "effects": len(cs.Effects)}
	if cs.Job != "" {
		out["job"] = string(cs.Job)
	}
	if len(cs.Changes) > 0 {
		out["resource"] = string(cs.Changes[0].ID)
		// What an action returned, such as the run a backup started, is for
		// later steps to read.
		var output any
		if raw := cs.Changes[0].Output; len(raw) > 0 && json.Unmarshal(raw, &output) == nil {
			out["output"] = output
		}
	}
	return out
}

func mapOrEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// merge lays patch over base: objects merge field by field, anything else
// replaces what was there.
func merge(base, patch map[string]any) map[string]any {
	if base == nil {
		base = map[string]any{}
	}
	for k, v := range patch {
		if pm, ok := v.(map[string]any); ok {
			if bm, ok := base[k].(map[string]any); ok {
				base[k] = merge(bm, pm)
				continue
			}
		}
		base[k] = v
	}
	return base
}

func stepTitle(st Step) string {
	if st.Name != "" {
		return st.Name
	}
	return st.ID
}

// recipeStep runs a recipe as the workflow, as installing it would.
func (m *Module) recipeStep(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], run *Run, st Step, rec *StepRecord, waiting *Waiting, vars scope) outcome {
	if waiting != nil && waiting.Reason == "change" {
		return m.followChange(ctx, svc, st, rec, waiting)
	}
	if svc.Recipes == nil || svc.Pipeline == nil {
		return failed(errors.New("recipes run through the marketplace, which isn't on"))
	}
	r := st.Recipe
	inputs, err := m.exprs.renderTree(mapOrEmpty(r.Inputs), vars)
	if err != nil {
		return failed(err)
	}
	ctx, identity := identityContext(ctx, svc, run, wf)
	req, err := svc.Recipes.InstallRequest(ctx, recipes.InstallInput{
		Source: recipes.Source{Catalog: store.ID(r.Catalog), Module: r.Module, Item: r.Item},
		Scope:  wf.Scope, Inputs: inputs.(map[string]any),
	})
	if err != nil {
		return failed(errors.New(i18n.From(err).Message))
	}
	req.Actor, req.DryRun = identity, run.DryRun
	if req.Title == "" {
		req.Title = wf.Spec.Name + ": " + stepTitle(st)
	}
	cs, err := svc.Pipeline.Submit(ctx, req)
	if err != nil {
		return failed(errors.New(i18n.From(err).Message))
	}
	return m.changeOutcome(st, rec, cs, run.DryRun)
}

// readStep reads resources the workflow may read. A list reads the store
// as every list operation does, narrowed to what the workflow's identity
// reaches, such as a reseller's customers' accounts, and goes on page after
// page until it has as many resources as it asked for, however many others
// the server holds.
func (m *Module) readStep(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], run *Run, st Step, vars scope) outcome {
	r := st.Read
	ctx, identity := identityContext(ctx, svc, run, wf)
	if r.Resource != "" {
		id, err := m.exprs.renderText(r.Resource, vars)
		if err != nil {
			return failed(err)
		}
		res, err := svc.Store.Get(ctx, store.ID(strings.TrimSpace(id)))
		may := err == nil && svc.Authorizer != nil &&
			svc.Authorizer.Authorize(ctx, identity, auth.KindPermission(r.Kind, "read"), auth.Target{Scope: res.Scope, Object: res.ID}) == nil
		if !may || res.Kind != r.Kind || res.Deleted() {
			return failed(withDetail("the step's resource isn't a "+r.Kind+" the workflow may read", id))
		}
		return done(resourceView(res))
	}
	limit := r.Limit
	if limit <= 0 {
		limit = 100
	}
	q := store.Query{Kind: r.Kind, Labels: r.Labels, Limit: min(limit, store.MaxLimit)}
	if wf.Scope.Level == store.ScopeAccount {
		sc := wf.Scope
		q.Scope = &sc
	}
	items := []any{}
	for len(items) < limit {
		page, err := api.List(ctx, svc.Authorizer, svc.Store, q)
		if err != nil {
			if i18n.ErrForbidden.Is(err) {
				return failed(fmt.Errorf("the workflow may not read %s resources", r.Kind))
			}
			return failed(err)
		}
		for _, res := range page.Items {
			if len(items) < limit {
				items = append(items, resourceView(res))
			}
		}
		if page.Next == "" || page.Next == q.Cursor {
			break
		}
		q.Cursor = page.Next
	}
	return done(map[string]any{"items": items, "count": len(items)})
}

// resourceView is a resource as steps read it.
func resourceView(r *store.Resource) map[string]any {
	var spec, status any
	_ = json.Unmarshal(r.Spec, &spec)
	if len(r.Status) > 0 {
		_ = json.Unmarshal(r.Status, &status)
	}
	return map[string]any{
		"id": string(r.ID), "kind": r.Kind, "scope": r.Scope.String(), "labels": r.Labels, "spec": spec, "status": status,
		"createdAt": r.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// conditionStep checks what has to hold for the run to go on.
func (m *Module) conditionStep(run *Run, st Step, vars scope) outcome {
	c := st.Condition
	ok, err := m.exprs.truth(c.Expression, vars)
	if err != nil {
		return failed(err)
	}
	if ok {
		m.logStep(run, "info", c.Expression+" holds.")
		return done(true)
	}
	// A message that holds expressions goes into the log as the line's
	// detail; its plain words say what didn't hold.
	msg, detail := c.Message, ""
	switch {
	case msg == "":
		msg = c.Expression + " doesn't hold."
	case templated(msg):
		if text, err := m.exprs.renderText(msg, vars); err == nil {
			detail = text
		}
		msg = c.Expression + " doesn't hold."
	}
	m.logDetail(run, "info", msg, detail)
	if c.Goto != "" {
		for i, s := range run.Spec.Steps {
			if s.ID == c.Goto {
				return outcome{result: false, jump: i}
			}
		}
	}
	switch c.Else {
	case ElseFail:
		return outcome{result: false, fail: strings.TrimSuffix(msg, "."), jump: -1}
	case ElseContinue:
		return done(false)
	}
	return outcome{result: false, stop: true, jump: -1}
}

// waitStep waits for a while, until a time, or until something holds.
func (m *Module) waitStep(run *Run, st Step, rec *StepRecord, waiting *Waiting, vars scope) outcome {
	w := st.Wait
	now := m.clock()
	if w.Condition != "" {
		ok, err := m.exprs.truth(w.Condition, vars)
		if err != nil {
			return failed(err)
		}
		if ok || run.DryRun {
			if run.DryRun && !ok {
				m.logStep(run, "info", "A dry run doesn't wait for "+w.Condition+".")
			}
			return done(ok)
		}
		deadline := rec.Started.Add(stepTimeout(st, defaultCondition))
		if now.After(deadline) {
			return failed(fmt.Errorf("%s didn't hold within the step's timeout", w.Condition))
		}
		return outcome{wait: &Waiting{Reason: "wait", Until: deadline}, jump: -1}
	}
	if waiting != nil && waiting.Reason == "wait" {
		return done(nil)
	}
	var until time.Time
	if w.Duration != "" {
		d, err := parseDuration(w.Duration)
		if err != nil {
			return failed(err)
		}
		until = now.Add(d)
	} else {
		text, err := m.exprs.renderText(w.Until, vars)
		if err != nil {
			return failed(err)
		}
		if until, err = time.Parse(time.RFC3339, strings.TrimSpace(text)); err != nil {
			return failed(withDetail("the time to wait until isn't in RFC 3339, such as 2026-11-09T03:00:00Z", text))
		}
	}
	if run.DryRun {
		m.logStep(run, "info", "A dry run doesn't wait; the run would wait until "+until.UTC().Format(time.RFC3339)+".")
		return done(nil)
	}
	if !until.After(now) {
		return done(nil)
	}
	if limit := stepTimeout(st, 0); limit > 0 && until.Sub(now) > limit {
		return failed(fmt.Errorf("the wait is longer than the step's timeout of %s", limit))
	}
	m.logStep(run, "info", "Waiting until "+until.UTC().Format(time.RFC3339)+".")
	return outcome{wait: &Waiting{Reason: "wait", Until: until}, jump: -1}
}

// approvalStep asks people to approve, and waits for their decision,
// which the approve and reject actions record.
func (m *Module) approvalStep(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], run *Run, st Step, rec *StepRecord, waiting *Waiting, vars scope) outcome {
	a := st.Approval
	now := m.clock()
	if waiting != nil && waiting.Reason == "approval" {
		if !waiting.Until.IsZero() && !now.Before(waiting.Until) {
			data := ApprovalEvent{Run: run.ID, Workflow: run.WorkflowName, Step: st.ID, Approvers: waiting.Approvers}
			publish(ctx, svc, events.Event{Type: EventApprovalExpired, Severity: events.SeverityWarning, Subject: wf.ID, Kind: Workflow.Name(), Scope: wf.Scope,
				Message: "Nobody decided on run " + string(run.ID) + " of " + run.WorkflowName + " in time"}, data)
			return outcome{fail: "nobody approved the run in time", jump: -1, result: map[string]any{"approved": false}}
		}
		return outcome{wait: waiting, jump: -1}
	}
	msg := a.Message
	if msg == "" {
		msg = "Approve the run of " + wf.Spec.Name + " to let it go on."
	}
	text, err := m.exprs.renderText(msg, vars)
	if err != nil {
		return failed(err)
	}
	if run.DryRun {
		if templated(msg) {
			m.logDetail(run, "info", "A dry run doesn't ask for approval; it would ask the approvers.", text)
		} else {
			m.logStep(run, "info", "A dry run doesn't ask for approval; it would ask: "+text)
		}
		return done(map[string]any{"approved": true})
	}
	timeout := defaultApproval
	if a.TimeoutMinutes > 0 {
		timeout = time.Duration(a.TimeoutMinutes) * time.Minute
	}
	if st.TimeoutSeconds > 0 {
		timeout = time.Duration(st.TimeoutSeconds) * time.Second
	}
	w := &Waiting{Reason: "approval", Until: now.Add(timeout), Approvers: a.Approvers, Message: text}
	if templated(msg) {
		m.logDetail(run, "info", "Waiting for approval.", text)
	} else {
		m.logStep(run, "info", "Waiting for approval: "+text)
	}
	data := ApprovalEvent{Run: run.ID, Workflow: run.WorkflowName, Step: st.ID, Approvers: a.Approvers}
	publish(ctx, svc, events.Event{Type: EventApprovalRequested, Severity: events.SeverityNotice, Subject: wf.ID, Kind: Workflow.Name(), Scope: wf.Scope,
		Message: "Run " + string(run.ID) + " of " + run.WorkflowName + " waits for approval"}, data)
	if svc.Notify != nil {
		approve := auth.KindPermission(Workflow.Name(), "approve")
		for _, person := range a.Approvers {
			if err := personMay(ctx, svc, person, approve, wf.Meta, "may not approve this workflow's runs"); err != nil {
				m.logStep(run, "warning", "Didn't ask "+string(person)+": "+err.Error())
				continue
			}
			_, err := svc.Notify.Send(ctx, notify.Recipient{Person: person}, notify.Message{
				ID: string(run.ID) + "/" + st.ID, Title: "Approve the run of " + wf.Spec.Name, Body: text, Severity: events.SeverityNotice,
				URL: runLink(run), ActionLabel: "Look at the run",
			})
			if err != nil {
				m.logStep(run, "warning", "Couldn't tell "+string(person)+": "+i18n.From(err).Message)
			}
		}
	}
	return outcome{wait: w, jump: -1}
}

// notifyStep sends a notification. A dry run only says what it would send.
func (m *Module) notifyStep(ctx context.Context, svc *modules.Services, run *Run, st Step, vars scope) outcome {
	n := st.Notify
	title, err := m.exprs.renderText(n.Title, vars)
	if err != nil {
		return failed(err)
	}
	body, err := m.exprs.renderText(n.Body, vars)
	if err != nil {
		return failed(err)
	}
	sev := events.Severity(n.Severity)
	if sev == "" {
		sev = events.SeverityInfo
	}
	if run.DryRun {
		if templated(n.Title) {
			m.logDetail(run, "info", fmt.Sprintf("A dry run doesn't notify anyone; it would tell %s.", recipients(len(n.To))), title)
		} else {
			m.logStep(run, "info", fmt.Sprintf("A dry run doesn't notify anyone; it would tell %s: %s", recipients(len(n.To)), title))
		}
		return done(map[string]any{"title": title, "body": body, "sent": 0})
	}
	if svc.Notify == nil {
		return failed(errors.New("notifications aren't set up on this panel"))
	}
	sent := 0
	var errs []string
	for i, to := range n.To {
		// Whom the workflow may tell can change after it was saved.
		if err := mayTell(ctx, svc, svc.Store, runMeta(run), to); err != nil {
			m.logStep(run, "warning", "Didn't tell "+recipientText(to)+": "+err.Error())
			errs = append(errs, err.Error())
			continue
		}
		_, err := svc.Notify.Send(ctx, notify.Recipient{Channel: to.Channel, Person: to.Person, Email: to.Email}, notify.Message{
			ID: fmt.Sprintf("%s/%s/%d", run.ID, st.ID, i), Title: title, Body: body, Severity: sev, URL: runLink(run), ActionLabel: "Look at the run",
		})
		if err != nil {
			errs = append(errs, i18n.From(err).Message)
			continue
		}
		sent++
	}
	if templated(n.Title) {
		m.logDetail(run, "info", fmt.Sprintf("Sent the notification to %d of %s.", sent, recipients(len(n.To))), title)
	} else {
		m.logStep(run, "info", fmt.Sprintf("Sent %q to %d of %s.", title, sent, recipients(len(n.To))))
	}
	if sent == 0 && len(errs) > 0 {
		return failed(errors.New(strings.Join(errs, "; ")))
	}
	return done(map[string]any{"title": title, "body": body, "sent": sent})
}

// runMeta is the workflow a run belongs to, as it was when the run started.
func runMeta(run *Run) store.Meta {
	return store.Meta{ID: run.Workflow, Kind: Workflow.Name(), Scope: run.Scope}
}

// recipientText names a recipient in a run's log.
func recipientText(r Recipient) string {
	switch {
	case r.Channel != "":
		return "the channel " + string(r.Channel)
	case r.Person != "":
		return string(r.Person)
	}
	return r.Email
}

// runLink is where the panel shows a run.
func runLink(run *Run) string {
	return "/automations/" + string(run.Workflow) + "/runs/" + string(run.ID)
}

// finish ends a run: its last state, its event, the audit record, the
// hook point after runs, and the people told of a failure.
func (m *Module) finish(ctx context.Context, svc *modules.Services, run *Run, wf *store.Object[WorkflowSpec, WorkflowStatus], state, reason string) error {
	now := m.clock()
	run.State, run.Error, run.Ended, run.Waiting, run.Wake = state, reason, now, nil, time.Time{}
	for i := range run.Steps {
		switch run.Steps[i].State {
		case StepPending:
			run.Steps[i].State = StepSkipped
		case StepRunning, StepWaiting:
			if state == RunCanceled {
				run.Steps[i].State = StepCanceled
			} else if state != RunSucceeded {
				run.Steps[i].State = StepFailed
			}
			run.Steps[i].Ended = now
		}
	}
	if err := m.records().PutRun(ctx, run); err != nil {
		return err
	}
	typ, sev := EventRunSucceeded, events.SeverityInfo
	switch state {
	case RunFailed, RunRejected:
		typ, sev = EventRunFailed, events.SeverityError
	case RunCanceled:
		typ, sev = EventRunCanceled, events.SeverityNotice
	}
	if run.DryRun && sev == events.SeverityError {
		sev = events.SeverityWarning
	}
	publish(ctx, svc, m.runEvent(run, typ, sev), m.runEventData(run))
	if wf != nil {
		outcome := events.OutcomeSuccess
		if state != RunSucceeded {
			outcome = events.OutcomeFailed
		}
		summary := "The " + dryText(run) + "run of " + run.WorkflowName + " " + state
		if reason != "" {
			summary += ": " + reason
		}
		m.audit(ctx, svc, wf, run, "run", outcome, summary)
		if svc.Hooks != nil {
			svc.Hooks.Notify(ctx, pointRunAfter, runIdentity(run, wf), hookData(run))
		}
		if (state == RunFailed || state == RunRejected) && !run.DryRun && svc.Notify != nil {
			for _, to := range run.Spec.OnFailure {
				if err := mayTell(ctx, svc, svc.Store, wf.Meta, to); err != nil {
					m.warn(svc, "telling "+recipientText(to)+" of a failed run", err)
					continue
				}
				_, err := svc.Notify.Send(ctx, notify.Recipient{Channel: to.Channel, Person: to.Person, Email: to.Email}, notify.Message{
					ID: string(run.ID) + "/failed", Title: "The run of " + run.WorkflowName + " failed", Body: reason, Severity: events.SeverityError,
					URL: runLink(run), ActionLabel: "Look at the run",
				})
				if err != nil {
					m.warn(svc, "telling of a failed run", err)
				}
			}
		}
	}
	return nil
}

func dryText(run *Run) string {
	if run.DryRun {
		return "dry "
	}
	return ""
}

func triggerText(t RunTrigger) string {
	switch t.Type {
	case TriggerSchedule:
		return "on its schedule " + t.ID
	case TriggerEvent:
		return "for the event " + t.EventType
	case TriggerWebhook:
		return "from its webhook " + t.ID
	}
	if t.By != "" {
		return "by " + t.By
	}
	return "by hand"
}

// audit records what a run did that isn't a change, which the change
// pipeline records itself.
func (m *Module) audit(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], run *Run, action string, outcome events.Outcome, summary string) {
	if svc.Audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]any{"run": run.ID, "trigger": run.Trigger.Type, "dryRun": run.DryRun, "state": run.State})
	rec := events.AuditRecord{
		Actor: *runIdentity(run, wf), Action: string(auth.KindPermission(Workflow.Name(), action)), Kind: Workflow.Name(), Subject: wf.ID, Scope: wf.Scope,
		Outcome: outcome, Summary: summary, Details: details,
	}
	if err := svc.Audit.Record(ctx, rec); err != nil {
		m.warn(svc, "writing an audit record", err)
	}
}

func (m *Module) runEvent(run *Run, typ string, sev events.Severity) events.Event {
	return events.Event{
		Type: typ, Severity: sev, Subject: run.Workflow, Kind: Workflow.Name(), Scope: run.Scope,
		Actor:   &auth.Actor{Type: auth.ActorAutomation, ID: run.Workflow, Name: run.WorkflowName, Source: auth.SourceAutomation},
		Message: "Run " + string(run.ID) + " of " + run.WorkflowName + " " + strings.TrimPrefix(typ, "automations.run."),
	}
}

func (m *Module) runEventData(run *Run) RunEvent {
	data := RunEvent{Run: run.ID, Workflow: run.WorkflowName, Trigger: run.Trigger.Type, State: run.State, DryRun: run.DryRun, Message: run.Error}
	if run.Step < len(run.Steps) {
		data.Step = run.Steps[run.Step].ID
	}
	if !run.Started.IsZero() && !run.Ended.IsZero() {
		data.Duration = run.Ended.Sub(run.Started).Round(time.Second).String()
	}
	return data
}

// hookData is what the hook points around runs see.
func hookData(run *Run) map[string]any {
	return map[string]any{
		"run": run.ID, "workflow": run.Workflow, "name": run.WorkflowName, "scope": run.Scope.String(), "trigger": run.Trigger.Type,
		"dryRun": run.DryRun, "state": run.State, "error": run.Error,
	}
}

// logStep adds a line to the log of the step a run is at.
func (m *Module) logStep(run *Run, level, msg string) {
	m.logDetail(run, level, msg, "")
}

// logDetail adds a line with what the run's expressions gave it, which a
// redacted run leaves out, so msg has to read on its own.
func (m *Module) logDetail(run *Run, level, msg, detail string) {
	if len(run.Steps) == 0 {
		return
	}
	i := min(run.Step, len(run.Steps)-1)
	run.Steps[i].Logs = appendLine(run.Steps[i].Logs, LogLine{At: m.clock(), Level: level, Message: msg, Detail: detail})
}

func appendLog(logs []LogLine, at time.Time, level, msg string) []LogLine {
	return appendLine(logs, LogLine{At: at, Level: level, Message: msg})
}

func appendLine(logs []LogLine, line LogLine) []LogLine {
	logs = append(logs, line)
	if len(logs) > maxLogLines {
		logs = logs[len(logs)-maxLogLines:]
	}
	return logs
}

// scopeOf is what a run's expressions see.
func (m *Module) scopeOf(run *Run, wf *store.Object[WorkflowSpec, WorkflowStatus]) scope {
	steps := map[string]any{}
	for _, s := range run.Steps {
		steps[s.ID] = map[string]any{"state": s.State, "result": s.Result, "error": s.Error, "changeSet": string(s.ChangeSet)}
	}
	trigger := map[string]any{"type": run.Trigger.Type, "id": run.Trigger.ID, "by": run.Trigger.By, "data": run.Trigger.Data}
	if run.Trigger.Event != "" {
		trigger["event"] = string(run.Trigger.Event)
		trigger["eventType"] = run.Trigger.EventType
	}
	workflow := map[string]any{"id": string(run.Workflow), "name": run.WorkflowName, "scope": run.Scope.String()}
	if wf != nil {
		workflow["description"] = wf.Spec.Description
	}
	var event any
	if run.Trigger.Type == TriggerEvent {
		event = run.Trigger.Data
	}
	return scope{
		"inputs": run.Inputs, "vars": run.Vars, "steps": steps, "trigger": trigger, "workflow": workflow, "event": event,
		"run": map[string]any{"id": string(run.ID), "dryRun": run.DryRun, "queued": run.Queued.UTC().Format(time.RFC3339)},
		"now": m.clock(),
	}
}

// decide records a decision on a run waiting for approval, and lets the
// run go on, or ends it as rejected.
func (m *Module) decide(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], in DecisionInput, approved bool, actor *auth.Actor) error {
	m.work.Lock()
	defer m.work.Unlock()
	run, err := m.records().Run(ctx, in.Run)
	if err != nil || run.Workflow != wf.ID {
		return ErrNoRun.New("run", string(in.Run))
	}
	if run.State != RunWaiting || run.Waiting == nil || run.Waiting.Reason != "approval" {
		return ErrNotWaiting.New("run", string(in.Run))
	}
	// Planning the decision checked the approvers for whoever asked; an
	// apply whose asker can't be found again goes by that check.
	if actor != nil && !mayDecide(actor, run.Waiting.Approvers) {
		return ErrNotApprover.New()
	}
	now := m.clock()
	rec := &run.Steps[run.Step]
	who := actorName(actor)
	rec.Decision = &Decision{Approved: approved, By: who, At: now, Comment: in.Comment}
	verdict := "Approved"
	if !approved {
		verdict = "Rejected"
	}
	line := verdict + " by " + who
	if in.Comment != "" {
		line += ": " + in.Comment
	}
	rec.Logs = appendLog(rec.Logs, now, "info", line+".")
	rec.Ended, rec.Result = now, map[string]any{"approved": approved, "by": who, "comment": in.Comment}
	if !approved {
		rec.State = StepFailed
		return m.finish(ctx, svc, run, wf, RunRejected, "rejected by "+who)
	}
	rec.State = StepSucceeded
	run.Step++
	run.State, run.Waiting, run.Wake = RunRunning, nil, time.Time{}
	if err := m.records().PutRun(ctx, run); err != nil {
		return err
	}
	m.kick()
	return nil
}

// cancel ends a run that hasn't ended.
func (m *Module) cancel(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], id store.ID, actor *auth.Actor) error {
	m.work.Lock()
	defer m.work.Unlock()
	run, err := m.records().Run(ctx, id)
	if err != nil || run.Workflow != wf.ID {
		return ErrNoRun.New("run", string(id))
	}
	if finished(run.State) {
		return ErrRunEnded.New("run", string(id))
	}
	m.logStep(run, "warning", "Canceled by "+actorName(actor)+".")
	return m.finish(ctx, svc, run, wf, RunCanceled, "canceled by "+actorName(actor))
}

// recipients counts the recipients a notification has, in words.
func recipients(n int) string {
	if n == 1 {
		return "1 recipient"
	}
	return fmt.Sprintf("%d recipients", n)
}

func actorName(a *auth.Actor) string {
	switch {
	case a == nil:
		return "someone"
	case a.UserName != "":
		return a.UserName
	case a.Name != "":
		return a.Name
	}
	return a.String()
}
