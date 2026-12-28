package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Runner reconciles resources: it plans, applies through the agent, runs the
// plan's health checks, writes status and purges deleted resources once their
// system state is gone. It runs one reconcile per resource at a time, so an
// apply job and the queue never work on the same resource at once, while
// different resources reconcile side by side, within limits on how many, in
// all and of each kind, it works on at once.
//
// While Run is going, failed reconciles are retried with a growing wait,
// resources reported as drifted are put back, and every resource is
// reconciled again at each resync.
type Runner struct {
	Store    store.Store
	Agent    agent.Client
	Registry *Registry
	// Agents reaches the agent of the cluster server a resource is placed
	// on, for resources placed on another server than the panel's own.
	// When nil, every resource reconciles through Agent.
	Agents func(ctx context.Context, server store.ID) (agent.Client, error)
	// Facts returns the facts of the machine a resource is placed on.
	Facts func(ctx context.Context, server store.ID) (system.MachineFacts, error)
	// Secrets resolves secret references for reconcilers.
	Secrets secrets.Reader
	// Checker runs plans' health checks; nil means an AgentChecker on Agent.
	Checker Checker
	// Events receives what reconciles find outside change sets: resources
	// that drifted, and resources that failed when the queue retried or
	// resynced them. It may be nil.
	Events events.Bus
	// Workers bounds the reconciles running at once, of every kind; the
	// default is 8.
	Workers int
	// PerKind bounds the reconciles of one kind running at once, unless
	// its reconciler sets its own limit (Limiter); the default is 2.
	PerKind int
	// Backoff is the wait before the first retry of a failed reconcile. It
	// doubles with each failure in a row, up to MaxBackoff. The defaults are
	// five seconds and ten minutes.
	Backoff    time.Duration
	MaxBackoff time.Duration
	// MaxRetries is how many failures in a row the queue retries on its
	// own; after that the resource waits for the next change, drift report
	// or resync. The default is 8.
	MaxRetries int
	// Rebuilt is set on a server that started with nothing of what the
	// panel set up (see Turn), for as long as that isn't all back. Run then
	// carries every resource out once, the modules first, before it looks
	// for drift for the first time, and calls Rebuilt when it is through.
	// The pools' turns are the caller's, with SetUp, before it starts
	// anything that may use them, unless they take too long.
	Rebuilt func()
	// Rebuilding, when it is set, comes before all of that, and before the
	// first resync: it waits for the pools' turns where they aren't over,
	// and gets ready what the modules' packages need.
	Rebuilding func(ctx context.Context)
	// Updated is set where another version of Racksail was the last to go
	// through every resource. What this one sets up differently is no drift,
	// so the first resync looks for none. Run calls Updated when the next
	// one comes.
	Updated func()
	// OnlyPools keeps the queue from carrying out anything but pools; what
	// someone changes is still carried out. It is set on a server whose
	// settings are back while what they set up has no place to go yet.
	OnlyPools bool
	Log       *slog.Logger
	Now       func() time.Time

	locks  keyLocks
	limits limits
	queue  workQueue
	stats  counters
}

// counters count what the runner did since the panel started, and running
// how many reconciles change sets' jobs run now; the queue counts its own.
type counters struct {
	running                              atomic.Int64
	reconciles, failures, drift, resyncs atomic.Int64
}

// Stats describe the reconcile queue for the panel's metrics.
type Stats struct {
	// Queued resources wait to be reconciled, now or after a wait;
	// Waiting is how many of them wait for a later time, as a retry does,
	// and Retrying is how many resources failed their last reconciles.
	Queued, Waiting, Retrying int
	// Running is how many reconciles run now, for change sets' jobs and for
	// the queue, which counts each from the moment it takes the resource up,
	// while it waits its turn too, until any retry it calls for is queued,
	// so a resource it has is always queued or running.
	Running int
	// Reconciles, Failures and Drift count, since the panel started, the
	// reconciles that ran, those that failed, and the times the machine was
	// found to differ from a resource.
	Reconciles, Failures, Drift int64
	// Resyncs counts the passes that queued every resource, the first of
	// them as the queue started.
	Resyncs int64
}

// Stats describes the queue for the panel's metrics.
func (r *Runner) Stats() Stats {
	queued, waiting, retrying, taken := r.queue.counts(r.now())
	return Stats{
		Queued: queued, Waiting: waiting, Retrying: retrying, Running: taken + int(r.stats.running.Load()),
		Reconciles: r.stats.reconciles.Load(), Failures: r.stats.failures.Load(), Drift: r.stats.drift.Load(),
		Resyncs: r.stats.resyncs.Load(),
	}
}

// Check is the reconcile queue's health check: it fails while the queue
// isn't running, as when nothing started it or it stopped.
func (r *Runner) Check(ctx context.Context) error {
	if !r.queue.isRunning() {
		return i18n.ErrUnavailable.New("what", "The reconcile queue")
	}
	return nil
}

// Progress receives the steps of a reconcile as they run.
type Progress func(resource store.ID, step int, s agent.Step)

// executor runs the steps of one reconcile and remembers what they changed.
type executor struct {
	client   agent.Client
	owner    store.ID
	progress Progress
	changed  []string
	// agents reaches the other servers of a cluster, for OnServer.
	agents func(ctx context.Context, server store.ID) (agent.Client, error)
}

// OnServer implements ServerExecutor: the steps it runs go to another
// server's agent, for the same resource and job.
func (e *executor) OnServer(ctx context.Context, server store.ID) (Executor, error) {
	if e.agents == nil {
		return nil, fmt.Errorf("reconcile: the server %s can't be reached from here", server)
	}
	client, err := e.agents(ctx, server)
	if err != nil {
		return nil, err
	}
	return &executor{client: client, owner: e.owner, progress: e.progress, agents: e.agents}, nil
}

func (e *executor) Run(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error) {
	results, err := agent.Execute(ctx, e.client, steps, agent.CallOptions{Owner: e.owner}, func(i int, s agent.Step) {
		if e.progress != nil {
			e.progress(e.owner, i, s)
		}
	})
	if err != nil && ctx.Err() != nil {
		// The status says why the steps stopped, not how the call broke off.
		err = stopped(ctx)
	}
	for _, res := range results {
		if res.Result == nil || !res.Result.Changed {
			continue
		}
		if len(res.Result.Effects) == 0 {
			e.changed = append(e.changed, res.Step.Op)
		}
		for _, eff := range res.Result.Effects {
			e.changed = append(e.changed, strings.TrimSpace(eff.Action+" "+eff.Target))
		}
	}
	return results, err
}

// ErrNoReconciler is returned for kinds without a reconciler.
var ErrNoReconciler = errors.New("reconcile: the kind has no reconciler")

// stopped describes why ctx ended, for a status: what ended it when that
// was said, as the job queue says why it stops a job, or that it was
// canceled or ran out of time.
func stopped(ctx context.Context) error {
	cause := context.Cause(ctx)
	switch {
	case i18n.CodeOf(cause) != "":
		return cause
	case errors.Is(cause, context.DeadlineExceeded):
		return i18n.ErrTimeout.Wrap(cause, "what", "The reconcile")
	}
	return i18n.ErrCanceled.Wrap(cause)
}

// Reconcile brings one resource in line with its desired state and verifies
// the result with the plan's health checks.
func (r *Runner) Reconcile(ctx context.Context, id store.ID, progress Progress) error {
	return r.reconcile(ctx, id, progress, false, false)
}

// Resync reconciles one resource as the periodic resync does: what its
// plan changes on a resource that was ready had drifted, so the resource
// is marked and <kind>.drifted is published.
func (r *Runner) Resync(ctx context.Context, id store.ID) error {
	return r.reconcile(ctx, id, nil, false, true)
}

// Idle waits until no reconcile of a resource runs. One that starts after
// it returns goes by what the store says then, so whoever wrote something
// there that keeps the resource from starting can stop it now.
func (r *Runner) Idle(ctx context.Context, id store.ID) error {
	unlock, err := r.locks.lock(ctx, id)
	if err != nil {
		return stopped(ctx)
	}
	unlock()
	return nil
}

// reconcile does the work of Reconcile. background says the queue started
// it, rather than a change set's apply job, which reports failures itself;
// findDrift says it was queued only to put back what drifted, so what it
// changes on a resource that was ready is reported as drift.
func (r *Runner) reconcile(ctx context.Context, id store.ID, progress Progress, background, findDrift bool) error {
	unlock, err := r.locks.lock(ctx, id)
	if err != nil {
		// Its context ended while another reconcile of the resource ran;
		// nothing was done, so the status stays as it was.
		return stopped(ctx)
	}
	defer unlock()
	quiet := r.queue.hushes()
	res, err := r.Store.Get(ctx, id)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			r.queue.forget(id)
		}
		return err
	}
	rec, ok := r.Registry.For(res.Kind)
	if !ok {
		if res.Deleted() {
			return r.purge(ctx, res)
		}
		return fmt.Errorf("%s: %w", res.Kind, ErrNoReconciler)
	}
	if background && r.OnlyPools && turnOf(rec, res) > TurnUnions {
		return nil
	}
	if wait := r.Registry.held(ctx, r.Store, res); wait != nil {
		// A gate that couldn't tell, such as one that couldn't read what
		// the resource waits for, fails the reconcile, which the queue
		// retries. One that holds it back says why in its status; the
		// queue leaves it be, since what reconciles it is whatever it
		// waits for catching up, as a retry of its change set does.
		if i18n.CodeOf(wait) != "" {
			r.markHeld(context.WithoutCancel(ctx), res, wait)
			if background {
				wait = nil
			}
		}
		r.settle(ctx, res, wait, background, quiet)
		return wait
	}
	release, err := r.limits.acquire(ctx, res.Kind, r.workers(), r.perKind(rec))
	if err != nil {
		return err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !background {
		r.stats.running.Add(1)
	}
	err = r.reconcileResource(ctx, res, rec, progress, findDrift, nil, false)
	var broken *brokenBy
	if errors.As(err, &broken) {
		err = r.withoutContributions(ctx, res.ID, rec, progress, broken)
	}
	if !background {
		r.stats.running.Add(-1)
	}
	r.stats.reconciles.Add(1)
	if err != nil {
		r.stats.failures.Add(1)
	}
	r.settle(ctx, res, err, background, quiet)
	return err
}

// withoutContributions reconciles a resource again without what others
// contributed to the plan that failed to apply or whose checks failed:
// without each contribution on its own, the last first, and then without
// any. The first plan whose
// checks pass names what broke the resource, which is withdrawn: the one
// left out, or every contribution the plans took when only leaving them
// all out helped, since one may change nothing until another is left out.
// When the checks fail without any too, the contributions weren't to
// blame, and the next plan takes them again.
func (r *Runner) withoutContributions(ctx context.Context, id store.ID, rec Reconciler, progress Progress, broken *brokenBy) error {
	first := broken.contributions
	var tries []map[string]bool
	if len(first) > 1 {
		for i := len(first) - 1; i >= 0; i-- {
			tries = append(tries, map[string]bool{first[i].Key(): true})
		}
	}
	tries = append(tries, map[string]bool{anyContribution: true})
	seen := map[string]Contribution{}
	var order []string
	took := func(cs []Contribution) {
		for _, c := range cs {
			if _, ok := seen[c.Key()]; !ok {
				seen[c.Key()] = c
				order = append(order, c.Key())
			}
		}
	}
	took(first)
	r.log().Warn("a resource's plan failed with what others added to it; trying it without", "resource", id, "error", broken.err)
	var err error
	for n, without := range tries {
		res, getErr := r.Store.Get(ctx, id)
		if getErr != nil {
			return errors.Join(broken.err, getErr)
		}
		err = r.reconcileResource(ctx, res, rec, progress, false, without, n == len(tries)-1)
		if err == nil {
			blamed := order
			if !without[anyContribution] {
				blamed = nil
				for key := range without {
					blamed = append(blamed, key)
				}
			}
			for _, key := range blamed {
				seen[key].Withdraw(context.WithoutCancel(ctx), broken.err)
			}
			return nil
		}
		var again *brokenBy
		if !errors.As(err, &again) {
			return err
		}
		took(again.contributions)
	}
	return err
}

// reconcileResource plans and applies a resource and checks the result.
// The plan leaves out the contributions without names. Unless final, a
// plan that fails to apply or whose checks fail returns brokenBy, for the
// caller to try again without some contributions, when it leaves some out
// or has some in it.
func (r *Runner) reconcileResource(ctx context.Context, res *store.Resource, rec Reconciler, progress Progress, findDrift bool, without map[string]bool, final bool) error {
	st, err := res.CommonStatus()
	if err != nil {
		st = store.Status{}
	}
	pending := res.Deleted() || st.ObservedGeneration < res.Generation
	// A resource whose generation was applied before and is still ready
	// should need nothing when the resync or a drift report asks; whatever
	// its plan changes then had drifted. What something it depends on
	// asked for, or a change set's job carries out, is no drift.
	inSync := !pending && st.Phase == store.PhaseReady
	wasDrifted := st.IsTrue(ConditionDrifted)
	// What a reconcile found is recorded even when its context ends, as
	// when its job is canceled, so the status never claims work that
	// stopped is still going on.
	record := context.WithoutCancel(ctx)
	if pending {
		r.markPending(record, res, st)
	}
	facts, err := r.facts(ctx, res.Server)
	if err != nil {
		return r.fail(ctx, res, fmt.Errorf("reading the facts of the machine: %w", err), "ReconcileFailed")
	}
	ctx, contributed := withContributions(ctx, without)
	req := Request{Resource: res, Read: r.Store, Facts: facts, Secrets: r.Secrets}
	plan, err := rec.Plan(ctx, req)
	if err != nil {
		return r.fail(ctx, res, fmt.Errorf("planning %s: %w", res.ID, err), "ReconcileFailed")
	}
	client, err := r.AgentFor(ctx, res.Server)
	if err != nil {
		return r.fail(ctx, res, fmt.Errorf("reaching the server %s: %w", res.Server, err), "ReconcileFailed")
	}
	ex := &executor{client: client, owner: res.ID, progress: progress, agents: r.AgentFor}
	status, applyErr := rec.Apply(ctx, req, plan, ex)
	drifted := findDrift && inSync && applyErr == nil && len(ex.changed) > 0
	if status != nil {
		raw, err := json.Marshal(status)
		if err != nil {
			return err
		}
		if applyErr == nil && (drifted || wasDrifted) {
			raw, err = WithCommonStatus(raw, func(s *store.Status) {
				s.Conditions = removeCondition(s.Conditions, ConditionDrifted)
				s.SetCondition(store.Condition{
					Type: ConditionDrifted, Status: store.ConditionFalse, Reason: "Corrected",
					Message: describeChanges(ex.changed), ObservedGeneration: res.Generation,
				}, r.now())
			})
			if err != nil {
				return err
			}
		}
		if err := r.writeApplied(record, rec, res.ID, raw); err != nil {
			return err
		}
		r.notify(record, rec, res, raw)
	}
	if applyErr != nil {
		// A plan with what others added to it that fails to apply, as a
		// service that won't reload with a patched configuration does, is
		// tried again without it, as one whose checks fail is; an agent out
		// of reach or a reconcile that was stopped says nothing about the
		// plan.
		if taken := contributed.list(); !final && (without != nil || len(taken) > 0) && ctx.Err() == nil && !agent.ErrUnreachable.Is(applyErr) {
			return &brokenBy{err: applyErr, contributions: taken}
		}
		if status == nil {
			return r.fail(ctx, res, applyErr, "ReconcileFailed")
		}
		return applyErr
	}
	if drifted {
		r.stats.drift.Add(1)
		r.log().Warn("the machine had drifted from a resource; its settings were put back", "resource", res.ID, "kind", res.Kind, "changes", ex.changed)
		r.publish(ctx, res, events.Event{
			Type: res.Kind + ".drifted", Severity: events.SeverityWarning,
			Message: "The server no longer matched these settings; Racksail put them back.",
		}, events.Drift{Source: reasonResync, Corrected: true, Changes: ex.changed})
	}
	if res.Deleted() {
		return r.purge(ctx, res)
	}
	if err := r.Verify(ctx, res.Server, plan.Checks); err != nil {
		if taken := contributed.list(); !final && (without != nil || len(taken) > 0) {
			return &brokenBy{err: err, contributions: taken}
		}
		// The status Apply wrote says Ready; the failed check overrides it.
		current, getErr := r.Store.Get(ctx, res.ID)
		if getErr != nil {
			return errors.Join(err, getErr)
		}
		return r.fail(ctx, current, err, "VerifyFailed")
	}
	return nil
}

// describeChanges summarizes what a reconcile changed, for a condition's
// message.
func describeChanges(changes []string) string {
	switch n := len(changes); {
	case n == 0:
		return ""
	case n > 5:
		return "Put back: " + strings.Join(changes[:5], ", ") + fmt.Sprintf(" and %d more.", n-5)
	}
	return "Put back: " + strings.Join(changes, ", ") + "."
}

func removeCondition(conditions []store.Condition, typ string) []store.Condition {
	out := conditions[:0:0]
	for _, c := range conditions {
		if c.Type != typ {
			out = append(out, c)
		}
	}
	return out
}

// markPending says in the status that the resource's latest generation, or
// its removal, is being carried out, so lists show it while a job works.
func (r *Runner) markPending(ctx context.Context, res *store.Resource, st store.Status) {
	phase := store.PhaseApplying
	if res.Deleted() {
		phase = store.PhaseDeleting
	}
	if st.Phase == phase {
		return
	}
	if err := r.writeCommon(ctx, res, func(s *store.Status) { s.Phase = phase }); err != nil {
		r.log().Warn("marking a resource as being applied", "resource", res.ID, "error", err)
	}
}

// markHeld says in the status what a gate holds the resource back for, as
// pending. A resource that failed keeps its status, which says what went
// wrong, such as an installation's that refused its upstream files.
func (r *Runner) markHeld(ctx context.Context, res *store.Resource, wait error) {
	st, err := res.CommonStatus()
	if err != nil {
		st = store.Status{}
	}
	e := i18n.From(wait)
	if st.Phase == store.PhaseFailed || (st.Phase == store.PhasePending && st.Code == e.Code && st.Message == e.Message) {
		return
	}
	err = r.writeCommon(ctx, res, func(s *store.Status) {
		s.Phase, s.Message, s.Code, s.Params = store.PhasePending, e.Message, e.Code, e.Params
	})
	if err != nil {
		r.log().Warn("saying what a resource waits for", "resource", res.ID, "error", err)
	}
}

// WithCommonStatus changes the fields every kind's status shares and keeps
// the kind's own fields as they are.
func WithCommonStatus(raw json.RawMessage, fn func(s *store.Status)) (json.RawMessage, error) {
	merged := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &merged); err != nil || merged == nil {
			merged = map[string]any{}
		}
	}
	var st store.Status
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &st); err != nil {
			st = store.Status{}
		}
	}
	fn(&st)
	shared, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	var sharedMap map[string]any
	if err := json.Unmarshal(shared, &sharedMap); err != nil {
		return nil, err
	}
	for _, key := range []string{"phase", "message", "code", "observedGeneration", "conditions"} {
		if v, ok := sharedMap[key]; ok {
			merged[key] = v
		} else {
			delete(merged, key)
		}
	}
	return json.Marshal(merged)
}

func (r *Runner) writeStatus(ctx context.Context, id store.ID, raw json.RawMessage) error {
	return r.Store.Write(ctx, store.WriteMeta{Actor: "system:reconciler"}, func(tx store.Tx) error {
		return tx.UpdateStatus(ctx, id, raw)
	})
}

// writeApplied stores the status Apply returned: as it is, or, for a
// reconciler that merges, through the status stored by then, read in the
// same transaction. A merge that says what Apply worked from has changed
// since has the resource reconciled again.
func (r *Runner) writeApplied(ctx context.Context, rec Reconciler, id store.ID, raw json.RawMessage) error {
	m, ok := rec.(StatusMerger)
	if !ok {
		return r.writeStatus(ctx, id, raw)
	}
	again := false
	err := r.Store.Write(ctx, store.WriteMeta{Actor: "system:reconciler"}, func(tx store.Tx) error {
		cur, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		merged, more, err := m.MergeStatus(ctx, cur, raw)
		if err != nil {
			return err
		}
		again = more
		return tx.UpdateStatus(ctx, id, merged)
	})
	if err == nil && again {
		r.Enqueue(id, "its status changed while it was reconciled")
	}
	return err
}

// notify queues the resources that depend on the status a reconcile of res
// stored, as its reconciler names them (Notifier). They are queued only
// once the status is stored, so their plans read it.
func (r *Runner) notify(ctx context.Context, rec Reconciler, res *store.Resource, applied json.RawMessage) {
	n, ok := rec.(Notifier)
	if !ok {
		return
	}
	for _, d := range n.Notify(ctx, res, applied) {
		if d.ID != "" {
			r.Enqueue(d.ID, d.Reason)
		}
	}
}

// writeCommon changes the fields every kind's status shares. For a
// reconciler that merges, it changes them in the status stored when it
// writes, read in the same transaction, so what others wrote since the
// reconcile read the resource stays; otherwise in the status the
// reconcile read.
func (r *Runner) writeCommon(ctx context.Context, res *store.Resource, fn func(s *store.Status)) error {
	if !r.merges(res.Kind) {
		raw, err := WithCommonStatus(res.Status, fn)
		if err != nil {
			return err
		}
		return r.writeStatus(ctx, res.ID, raw)
	}
	return r.Store.Write(ctx, store.WriteMeta{Actor: "system:reconciler"}, func(tx store.Tx) error {
		cur, err := tx.Get(ctx, res.ID)
		if err != nil {
			return err
		}
		raw, err := WithCommonStatus(cur.Status, fn)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, res.ID, raw)
	})
}

// merges reports whether the reconciler of a kind merges its resources'
// status into the one stored.
func (r *Runner) merges(kind string) bool {
	if r.Registry == nil {
		return false
	}
	rec, ok := r.Registry.For(kind)
	if !ok {
		return false
	}
	_, merges := rec.(StatusMerger)
	return merges
}

// Verify runs health checks in order and returns the first that doesn't
// pass. It is the verify stage of the change pipeline: Reconcile runs a
// plan's checks once the plan is applied, and the pipeline runs an action's
// checks after its steps.
func (r *Runner) Verify(ctx context.Context, server store.ID, checks []HealthCheck) error {
	checker := r.Checker
	if checker == nil {
		client, err := r.AgentFor(ctx, server)
		if err != nil {
			return err
		}
		checker = AgentChecker{Agent: client}
	}
	for _, c := range checks {
		if err := checker.Check(ctx, server, c); err != nil {
			return err
		}
	}
	return nil
}

// AgentFor returns the client of the agent of the server a resource is
// placed on: Agent for the panel's own server, and what Agents answers for
// the others.
func (r *Runner) AgentFor(ctx context.Context, server store.ID) (agent.Client, error) {
	if server == "" || r.Agents == nil {
		return r.Agent, nil
	}
	return r.Agents(ctx, server)
}

// Unplace undoes on a server what a resource set up there, as once its
// module or the cluster moved it to another server: the steps its plan
// takes to remove it, run on that server's agent. Only the machine is
// touched; the resource, its secrets and what it keeps elsewhere stay, since
// it lives on where it went.
func (r *Runner) Unplace(ctx context.Context, id, from store.ID) error {
	res, err := r.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	rec, ok := r.Registry.For(res.Kind)
	if !ok {
		return nil
	}
	gone := res.Clone()
	now := r.now()
	gone.DeletedAt, gone.Server = &now, from
	facts, err := r.facts(ctx, from)
	if err != nil {
		return fmt.Errorf("reading the facts of the machine: %w", err)
	}
	plan, err := rec.Plan(ctx, Request{Resource: gone, Read: r.Store, Facts: facts, Secrets: r.Secrets})
	if err != nil {
		return fmt.Errorf("planning the removal of %s: %w", id, err)
	}
	client, err := r.AgentFor(ctx, from)
	if err != nil {
		return err
	}
	ex := &executor{client: client, owner: id}
	_, err = ex.Run(ctx, plan.Steps)
	return err
}

func (r *Runner) facts(ctx context.Context, server store.ID) (system.MachineFacts, error) {
	if r.Facts == nil {
		return system.MachineFacts{}, nil
	}
	return r.Facts(ctx, server)
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) workers() int {
	if r.Workers > 0 {
		return r.Workers
	}
	return 8
}

func (r *Runner) perKind(rec Reconciler) int {
	if l, ok := rec.(Limiter); ok && l.Concurrency() > 0 {
		return l.Concurrency()
	}
	if r.PerKind > 0 {
		return r.PerKind
	}
	return 2
}

// fail records a failure the reconciler couldn't express in its own status,
// with reason as the Ready condition's reason. A reconcile whose context
// ended failed because of that, which is what the status says.
func (r *Runner) fail(ctx context.Context, res *store.Resource, err error, reason string) error {
	if ctx.Err() != nil {
		err, reason = stopped(ctx), "Stopped"
	}
	e := i18n.From(err)
	setErr := r.writeCommon(context.WithoutCancel(ctx), res, func(st *store.Status) {
		st.Phase = store.PhaseFailed
		st.Message, st.Code, st.Params = e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: ConditionReady, Status: store.ConditionFalse, Reason: reason, Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: res.Generation}, r.now())
	})
	if setErr != nil {
		return errors.Join(err, setErr)
	}
	level := slog.LevelWarn
	if ctx.Err() != nil {
		level = slog.LevelInfo
	}
	r.log().Log(ctx, level, "reconcile failed", "resource", res.ID, "kind", res.Kind, "reason", reason, "error", err)
	return err
}

func (r *Runner) log() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}

// purge removes a deleted resource for good once its removal worked. One
// that came back meanwhile, as when its delete was undone while it was
// being removed, stays, and is reconciled again to set up what the
// removal took away.
func (r *Runner) purge(ctx context.Context, res *store.Resource) error {
	back := false
	err := r.Store.Write(ctx, store.WriteMeta{Actor: "system:reconciler"}, func(tx store.Tx) error {
		cur, err := tx.Get(ctx, res.ID)
		if err != nil {
			return err
		}
		if !cur.Deleted() || cur.Generation != res.Generation {
			back = true
			return nil
		}
		return tx.Purge(ctx, res.ID)
	})
	switch {
	case err != nil:
		return err
	case back:
		r.Enqueue(res.ID, "it came back while it was being removed")
	default:
		r.queue.forget(res.ID)
	}
	return nil
}

// publish sends an event about a resource, from the reconciler.
func (r *Runner) publish(ctx context.Context, res *store.Resource, e events.Event, data any) {
	if r.Events == nil {
		return
	}
	e.Subject, e.Kind, e.Scope, e.Actor = res.ID, res.Kind, res.Scope, auth.System("reconciler")
	if data != nil {
		raw, err := json.Marshal(data)
		if err == nil {
			e.Data = raw
		}
	}
	if err := r.Events.Publish(ctx, e); err != nil {
		r.log().Warn("publishing an event", "type", e.Type, "error", err)
	}
}

// ReconcileAll reconciles every live and deleted resource of the kinds that
// have reconcilers, one after the other. It keeps going after failures and
// returns them all.
func (r *Runner) ReconcileAll(ctx context.Context) error {
	var errs []error
	err := r.eachResource(ctx, store.Query{IncludeDeleted: true}, func(id store.ID) {
		if err := r.Reconcile(ctx, id, nil); err != nil {
			errs = append(errs, err)
		}
	})
	if err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// eachResource calls fn for every resource of the kinds with reconcilers
// that q selects.
func (r *Runner) eachResource(ctx context.Context, q store.Query, fn func(id store.ID)) error {
	var errs []error
	for _, kind := range r.Registry.Kinds() {
		q.Kind, q.Cursor, q.Limit = kind, "", store.MaxLimit
		for {
			page, err := r.Store.List(ctx, q)
			if err != nil {
				errs = append(errs, err)
				break
			}
			for _, res := range page.Items {
				fn(res.ID)
			}
			if page.Next == "" {
				break
			}
			q.Cursor = page.Next
		}
	}
	return errors.Join(errs...)
}

// keyLocks serializes work on one resource, such as an apply job and the
// queue reconciling it at the same moment.
type keyLocks struct {
	mu    sync.Mutex
	locks map[store.ID]*keyLock
}

type keyLock struct {
	// held has room for one: whoever put a token in holds the lock.
	held chan struct{}
	// refs counts those holding the lock or waiting for it; the last one
	// removes it.
	refs int
}

// lock waits until nobody else works on the resource, or until ctx is done,
// as when the job waiting for it is canceled.
func (k *keyLocks) lock(ctx context.Context, id store.ID) (unlock func(), err error) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[store.ID]*keyLock{}
	}
	l := k.locks[id]
	if l == nil {
		l = &keyLock{held: make(chan struct{}, 1)}
		k.locks[id] = l
	}
	l.refs++
	k.mu.Unlock()
	leave := func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if l.refs--; l.refs == 0 {
			delete(k.locks, id)
		}
	}
	unlock = func() {
		<-l.held
		leave()
	}
	// A free lock is taken whatever ctx says; only waiting ends with it.
	select {
	case l.held <- struct{}{}:
		return unlock, nil
	default:
	}
	select {
	case l.held <- struct{}{}:
		return unlock, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// limits are the semaphores that bound reconciles running at once.
type limits struct {
	mu     sync.Mutex
	global chan struct{}
	kinds  map[string]chan struct{}
}

// acquire waits for room to reconcile a resource of kind, and returns what
// gives the room back.
func (l *limits) acquire(ctx context.Context, kind string, global, perKind int) (func(), error) {
	l.mu.Lock()
	if l.global == nil {
		l.global = make(chan struct{}, global)
		l.kinds = map[string]chan struct{}{}
	}
	k := l.kinds[kind]
	if k == nil {
		k = make(chan struct{}, perKind)
		l.kinds[kind] = k
	}
	g := l.global
	l.mu.Unlock()
	select {
	case g <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case k <- struct{}{}:
	case <-ctx.Done():
		<-g
		return nil, ctx.Err()
	}
	return func() { <-k; <-g }, nil
}
