package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// pointOf finds a restore point: one the module keeps, or one a change set
// took before it was applied.
func (m *Module) pointOf(ctx context.Context, svc *modules.Services, rd store.Reader, id string) (Point, error) {
	if after, ok := strings.CutPrefix(id, SourceChange+":"); ok {
		return changePoint(ctx, svc, rd, store.ID(after))
	}
	if strings.HasPrefix(id, SourceRequest+":") {
		if err := m.syncRequests(ctx, svc); err != nil && svc.Log != nil {
			svc.Log.Warn("reading the snapshots taken on request", "error", err)
		}
	}
	return m.records().Point(ctx, id)
}

// changePoint is the restore point of the snapshots a change set took
// before it was applied: the data of what it changed, as it was.
func changePoint(ctx context.Context, svc *modules.Services, rd store.Reader, id store.ID) (Point, error) {
	pointID := SourceChange + ":" + string(id)
	if svc.Pipeline == nil {
		return Point{}, ErrNoPoint.New("point", pointID)
	}
	cs, err := svc.Pipeline.Get(ctx, id)
	if err != nil || len(cs.Snapshots) == 0 {
		return Point{}, ErrNoPoint.New("point", pointID)
	}
	p := Point{ID: pointID, Source: SourceChange, Time: cs.CreatedAt, Scope: cs.Owner(), Origin: id, Reason: "Before " + cs.Title, Mounts: cs.Snapshots}
	if cs.AppliedAt != nil {
		p.Time = *cs.AppliedAt
	}
	data, _ := capabilities.Data.Get(svc.Capabilities)
	for _, c := range cs.Changes {
		pr := PointResource{ID: c.ID, Kind: c.Kind}
		if data != nil {
			if b, ok := data.Backup(c.Kind); ok && b.Paths != nil {
				// A resource the change set deleted is read as it was
				// before, which is where its data was.
				res, err := rd.Get(ctx, c.ID)
				if err != nil || len(c.Before) > 0 {
					spec := c.Before
					if len(spec) == 0 {
						spec = c.After
					}
					res = &store.Resource{Meta: store.Meta{ID: c.ID, Kind: c.Kind, Scope: c.Scope, Server: c.Server}, Spec: spec}
				}
				pr.Title = titleOf(svc.Kinds, res)
				pr.Paths, _ = b.Paths(ctx, res)
			}
		}
		if len(pr.Paths) > 0 {
			p.Resources = append(p.Resources, pr)
		}
	}
	return p, nil
}

// restoreReconciler starts a restore once, as its own job, and leaves it
// alone after: a restore is a record of what was put back.
type restoreReconciler struct{ m *Module }

func (r *restoreReconciler) Plan(ctx context.Context, obj *store.Object[RestoreSpec, RestoreStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() && !ended(obj.Status.State) {
		return reconcile.Plan{Effects: []system.Effect{{Type: system.EffectProcess, Action: "stop", Target: "the restore from " + obj.Spec.Point, Detail: "what it put back until then stays"}}}, nil
	}
	if obj.Deleted() || obj.Status.State != "" && obj.Status.State != StatePending {
		return reconcile.Plan{}, nil
	}
	return reconcile.Plan{Effects: restoreEffects(obj, nil)}, nil
}

// restoreEffects are what a restore does, but for the pieces that are back.
func restoreEffects(obj *store.Object[RestoreSpec, RestoreStatus], back []string) []system.Effect {
	var effects []system.Effect
	for _, p := range obj.Spec.Paths {
		if slices.Contains(back, p) {
			continue
		}
		target := p
		if obj.Spec.To != "" {
			target = restoreTarget(obj, p, "")
		}
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "restore", Target: target, Detail: "from " + obj.Spec.Point, Destructive: obj.Spec.Replace})
	}
	for _, res := range obj.Spec.Resources {
		if slices.Contains(back, nameOf(res)) {
			continue
		}
		into := res.Into
		if into == "" {
			into = res.ID
		}
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "restore", Target: string(into), Detail: "data from " + obj.Spec.Point, Destructive: true})
	}
	if !obj.Spec.NoSnapshot {
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "snapshot", Target: "what the restore replaces", Detail: "kept as a restore point"})
	}
	return effects
}

// Apply starts the restore's job the first time, and shows where the
// restore is from what its job recorded. A restore is given another job only
// when it is tried again: one that ended before it started the restore fails
// it.
func (r *restoreReconciler) Apply(ctx context.Context, obj *store.Object[RestoreSpec, RestoreStatus], plan reconcile.Plan, ex reconcile.Executor) (RestoreStatus, error) {
	st := obj.Status
	if obj.Deleted() {
		if err := r.m.stopRestore(ctx, obj.ID); err != nil {
			return st, err
		}
		if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock()); err != nil {
			return st, err
		}
		rec := r.m.records()
		f, _, err := factsOf[restoreFacts](ctx, rec, obj.ID)
		if err != nil {
			return st, err
		}
		if err := rec.DeleteFacts(ctx, obj.ID); err != nil {
			return st, err
		}
		// What still waits for it goes on without it.
		if f.State != StateDone {
			r.m.refreshAll(awaitedBy(obj, f))
		}
		return st, nil
	}
	svc := r.m.services()
	if svc == nil || svc.Jobs == nil {
		return st, errors.New("the backups module isn't started")
	}
	rec := r.m.records()
	f, err := currentFacts(ctx, rec, obj.ID, restoreFactsOf(st))
	if err != nil {
		return st, err
	}
	switch {
	case f.Job == "":
		if _, err := r.m.startRestore(ctx, svc, obj); err != nil {
			return st, err
		}
	case !ended(f.State):
		over, gone, err := jobOver(ctx, svc.Jobs, f.Job)
		if err != nil {
			return st, err
		}
		if over != nil {
			// The panel may have stopped before the queue could say it.
			r.m.restoreEnded(ctx, over)
		}
		if over != nil || gone {
			msg := "The restore's job ended before it started the restore."
			if f.State == StateRunning {
				msg = "The restore's job ended without saying how the restore went."
			}
			job := f.Job
			if err := updateFacts(ctx, rec, obj.ID, func(f *restoreFacts) {
				// It may be over, or have been tried again since.
				if !ended(f.State) && f.Job == job {
					f.State, f.Error, f.Finished = StateFailed, msg, r.m.clock()
				}
			}); err != nil {
				return st, err
			}
			r.m.letGo(ctx, obj.ID)
		}
	}
	if f, _, err = factsOf[restoreFacts](ctx, rec, obj.ID); err != nil {
		return st, err
	}
	f.apply(&st)
	st.ObservedGeneration, st.Phase, st.Message, st.Code, st.Params = obj.Generation, store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Started", ObservedGeneration: obj.Generation}, r.m.clock())
	return st, nil
}

// startRestore starts the job of a restore that has none. Whoever tries one
// again and a reconcile of it may both be about to: the first to get here does,
// and both hear of the same job.
func (m *Module) startRestore(ctx context.Context, svc *modules.Services, obj *store.Object[RestoreSpec, RestoreStatus]) (*jobs.Job, error) {
	m.starting.Lock()
	defer m.starting.Unlock()
	f, _, err := factsOf[restoreFacts](ctx, m.records(), obj.ID)
	if err != nil {
		return nil, err
	}
	if f.Job != "" {
		return svc.Jobs.Get(ctx, f.Job)
	}
	typ := jobRestore
	if f.Long {
		typ = jobRestoreLong
	}
	job, err := svc.Jobs.Enqueue(ctx, typ, restoreArgs{Restore: obj.ID}, jobs.Options{
		Title: "Restore from " + obj.Spec.Point, Actor: actorOf(ctx), Scope: obj.Scope, Resource: obj.ID,
	})
	if err != nil {
		return nil, err
	}
	// The job may have started and claimed the restore already.
	return job, updateFacts(ctx, m.records(), obj.ID, func(f *restoreFacts) {
		if f.Job == "" {
			f.State, f.Job = StatePending, job.ID
		}
	})
}

// PlanAction implements reconcile.ActionPlanner. A restore that failed is
// tried again for what isn't back.
func (r *restoreReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Restore.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	f := factsOr(ctx, r.m.records(), obj.ID, restoreFactsOf(obj.Status))
	if f.State != StateFailed {
		return reconcile.ActionPlan{}, ErrNotFailed.New()
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: restoreEffects(obj, f.Back)}}, nil
}

// ApplyAction implements reconcile.ActionApplier: it starts the job that
// tries the restore again.
func (r *restoreReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Restore.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil {
		return nil, i18n.ErrUnavailable.New("what", "Backups")
	}
	job, err := r.m.restoreAgain(ctx, svc, obj)
	if err != nil {
		return nil, err
	}
	return RunOutput{Job: job.ID}, nil
}

// restoreAgain starts the job that tries a restore that failed again.
func (m *Module) restoreAgain(ctx context.Context, svc *modules.Services, obj *store.Object[RestoreSpec, RestoreStatus]) (*jobs.Job, error) {
	if _, err := currentFacts(ctx, m.records(), obj.ID, restoreFactsOf(obj.Status)); err != nil {
		return nil, err
	}
	failed := false
	if err := updateFacts(ctx, m.records(), obj.ID, func(f *restoreFacts) {
		if failed = f.State == StateFailed; failed {
			// What it stopped the last time was started again.
			f.State, f.Job, f.LastJob, f.Error, f.Finished, f.Stopped = StatePending, "", f.Job, "", time.Time{}, nil
		}
	}); err != nil {
		return nil, err
	}
	if !failed {
		return nil, ErrNotFailed.New()
	}
	job, err := m.startRestore(ctx, svc, obj)
	if err != nil {
		return nil, err
	}
	m.refresh(obj.ID, "it is tried again")
	return job, nil
}

// stopRestore has a restore that is deleted stop, if it runs or waits to,
// and waits until it has.
func (m *Module) stopRestore(ctx context.Context, id store.ID) error {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return nil
	}
	f, ok, err := factsOf[restoreFacts](ctx, m.records(), id)
	if err != nil || !ok || f.Job == "" || ended(f.State) {
		return err
	}
	if _, err := svc.Jobs.Get(ctx, f.Job); i18n.ErrNotFound.Is(err) {
		return nil
	}
	if _, err := svc.Jobs.Cancel(ctx, f.Job); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, err = svc.Jobs.Wait(ctx, f.Job)
	return err
}

// restoreArgs are what a restore job restores.
type restoreArgs struct {
	Restore store.ID `json:"restore"`
}

// claimRestore makes a job the one that restores: the restore's own job,
// or the first that starts when the restore has none yet, as when the
// panel stopped between queuing it and recording it. Any other finds the
// restore claimed and does nothing. The one that had it when the panel stopped
// goes on, which again says.
func (m *Module) claimRestore(ctx context.Context, id, job store.ID, now time.Time) (claimed restoreFacts, ok, again bool, err error) {
	err = updateFacts(ctx, m.records(), id, func(f *restoreFacts) {
		if f.Job != "" && f.Job != job {
			return
		}
		switch f.State {
		case "", StatePending:
			f.State, f.Job, f.Started, f.Error = StateRunning, job, now, ""
			f.Tries++
		case StateRunning:
			again = true
		default:
			return
		}
		claimed, ok = *f, true
	})
	return claimed, ok, again, err
}

// restoreTarget is where a restored path goes: its own place, or below the
// restore's directory at the path it had below its account's.
func restoreTarget(obj *store.Object[RestoreSpec, RestoreStatus], p, home string) string {
	if obj.Spec.To == "" {
		return p
	}
	rel := p
	if home != "" && (p == home || strings.HasPrefix(p, home+"/")) {
		rel = strings.TrimPrefix(p, home)
	}
	return path.Join(obj.Spec.To, rel)
}

// runRestore puts back what a restore asks for.
func (m *Module) runRestore(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args restoreArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	obj, err := Restore.Get(ctx, svc.Store, args.Restore)
	if err != nil {
		return nil, err
	}
	// Someone waits for a restore, so it doesn't wait for the slots backups
	// and checks share, and a prune of the repository it reads makes way for
	// it.
	uses := []use{alone("restore", obj.ID)}
	if p, err := m.records().Point(ctx, obj.Spec.Point); err == nil && p.Destination != "" {
		uses = append(uses, shared("destination", p.Destination))
	}
	release, err := m.hold(ctx, r, uses...)
	if err != nil {
		return nil, err
	}
	defer release()
	before, claimed, again, err := m.claimRestore(ctx, obj.ID, job.ID, m.clock())
	if err != nil {
		return nil, err
	}
	if !claimed {
		r.Log(slog.LevelInfo, "Nothing is left to do: another job restores this, or it is over")
		return nil, nil
	}
	if again {
		r.Log(slog.LevelInfo, "Going on with the restore from where it was when the panel stopped", "back", len(before.Back))
	}
	m.refresh(obj.ID, "its restore started")
	// Whatever comes of the restore, what waited for it goes on, unless the
	// restore itself does once the panel is back.
	over := true
	defer func() {
		if over {
			m.letGo(ctx, obj.ID)
		}
	}()
	res, err := m.restore(ctx, svc, obj, before, r)
	over = err == nil || !m.stopping(ctx)
	if stopped := jobs.Stopped(ctx); err != nil && stopped != nil {
		err = stopped
	}
	finished := m.clock()
	// What it put back before counts too when it was tried again.
	res.Files, res.Bytes = res.Files+before.Files, res.Bytes+before.Bytes
	res.Snapshot = firstNonEmpty(before.Snapshot, res.Snapshot)
	lacking, kept := someAtMost(slices.Concat(before.Lacking, res.lacking())), someAtMost(slices.Concat(before.Kept, res.Kept))
	ev := RestoreEvent{Restore: obj.ID, Point: obj.Spec.Point, Files: res.Files, Bytes: res.Bytes, Lacking: lacking, Kept: kept}
	if !over {
		found(ctx, m, obj.ID, func(f *restoreFacts) {
			f.Files, f.Bytes, f.Snapshot, f.Lacking, f.Kept = res.Files, res.Bytes, res.Snapshot, lacking, kept
			f.Back = dedupe(append(f.Back, res.Back...))
		})
		return nil, err
	}
	if err != nil {
		msg := i18n.From(err).Message
		ev.Message = msg
		found(ctx, m, obj.ID, func(f *restoreFacts) {
			f.State, f.Finished, f.Error, f.Files, f.Bytes = StateFailed, finished, msg, res.Files, res.Bytes
			f.Snapshot, f.Lacking, f.Kept = res.Snapshot, lacking, kept
			f.Back = dedupe(append(f.Back, res.Back...))
		})
		publish(context.WithoutCancel(ctx), svc, events.Event{Type: EventRestoreFailed, Severity: events.SeverityError, Subject: obj.ID, Kind: Restore.Name(),
			Scope: obj.Scope, Actor: job.Actor, Message: "A restore from " + obj.Spec.Point + " stopped: " + msg}, ev)
		return nil, err
	}
	found(ctx, m, obj.ID, func(f *restoreFacts) {
		f.State, f.Finished, f.Files, f.Bytes = StateDone, finished, res.Files, res.Bytes
		f.Snapshot, f.Lacking, f.Kept = res.Snapshot, lacking, kept
		f.Back, f.Begun = nil, nil
	})
	msg := "A restore from " + obj.Spec.Point + " put its data back."
	if len(lacking) > 0 {
		msg = "A restore from " + obj.Spec.Point + " put back what that holds, which is nothing of " + someOf(lacking) + "."
	}
	if len(kept) > 0 {
		msg += " What is still on the server's storage pools stayed as it is: " + someOf(kept) + "."
	}
	publish(ctx, svc, events.Event{Type: EventRestoreCompleted, Severity: events.SeverityNotice, Subject: obj.ID, Kind: Restore.Name(),
		Scope: obj.Scope, Actor: job.Actor, Message: msg}, ev)
	return ev, nil
}

// restoreEnded records a restore whose job ended without recording how
// the restore went: one that never ran, that failed before it started the
// restore, or that didn't get to go on after the panel stopped under it. What a
// job that ran the restore recorded stays.
//
// What it had brought back goes before that: a restore that failed can be tried
// again, which brings its data back to the same place.
func (m *Module) restoreEnded(ctx context.Context, job *jobs.Job) {
	if job.State == jobs.StateSucceeded {
		return
	}
	var args restoreArgs
	if json.Unmarshal(job.Args, &args) != nil {
		return
	}
	svc := m.services()
	if svc == nil {
		return
	}
	msg := "The restore was canceled."
	if job.Error != nil {
		msg = job.Error.Message
	}
	its := func(f restoreFacts) bool {
		return !ended(f.State) && (f.Job == "" || f.Job == job.ID) && f.LastJob != job.ID
	}
	if f := factsOr(ctx, m.records(), args.Restore, restoreFacts{}); its(f) && f.State == StateRunning && svc.Agent != nil {
		// On the cluster's other servers it goes with what else is left behind.
		forgetBrought(ctx, svc.Agent, restoreStaging(args.Restore))
	}
	found(ctx, m, args.Restore, func(f *restoreFacts) {
		if its(*f) {
			f.State, f.Job, f.Error, f.Finished = StateFailed, job.ID, msg, m.clock()
		}
	})
	m.letGo(ctx, args.Restore)
}

// forgetBrought deletes what a restore brought back and didn't put in place.
func forgetBrought(ctx context.Context, client agent.Client, staging string) {
	ctx = context.WithoutCancel(ctx)
	// What it brought back elsewhere is found by its staging, so that goes
	// last.
	_, _ = ForgetRestored.Call(ctx, client, RestoredInput{Target: staging}, agent.CallOptions{})
	_, _ = agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: staging, Recursive: true}, agent.CallOptions{})
}

// restored is what a restore put back. Held counts what the restore point
// has of what was asked for. Missing are the paths it holds nothing at, and
// Empty the folders asked for that it holds without a file in them. Kept are
// the paths that were left as they were, since their files are still there.
type restored struct {
	Files    int64
	Bytes    int64
	Snapshot string
	Held     int
	Missing  []string
	Empty    []string
	Kept     []string
	// Back are the pieces that are all back, and Failed those that couldn't
	// be put back, which kept no other from coming back.
	Back   []string
	Failed []notBack
}

// notBack is a piece a restore couldn't put back, and why.
type notBack struct {
	piece
	err error
}

// failure says what a restore of so many pieces couldn't put back, if there
// is something. When none of them came back for the same reason, as one that is
// the only one, that says it all.
func (r restored) failure(asked int) error {
	if len(r.Failed) == 0 {
		return nil
	}
	first := r.Failed[0].err
	reason := i18n.From(first).Message
	var names []string
	same := len(r.Failed) == asked
	for _, f := range r.Failed {
		names = append(names, f.what)
		same = same && i18n.From(f.err).Message == reason
	}
	if same {
		return first
	}
	return ErrNotAllBack.Wrap(first, "what", someOf(names), "reason", strings.TrimRight(reason, "."))
}

// maxLacking is how many paths a restore lists that its restore point holds
// nothing of, or that it kept. The job's log has all of them.
const maxLacking = 100

// lacking lists what a restore was asked for that its restore point holds
// nothing of.
func (r restored) lacking() []string {
	return someAtMost(slices.Concat(r.Empty, r.Missing))
}

// someAtMost are as many of some paths as a restore lists.
func someAtMost(paths []string) []string {
	out := dedupe(paths)
	return out[:min(len(out), maxLacking)]
}

// someOf names the first of some paths, and how many more there are.
func someOf(paths []string) string {
	const named = 3
	if len(paths) <= named {
		return strings.Join(paths, ", ")
	}
	return strings.Join(paths[:named], ", ") + " and " + strconv.Itoa(len(paths)-named) + " more"
}

// piece is one of the things a restore was asked for: a resource's data, or a
// file or folder. name is how the restore's spec has it, and what how people
// call it.
type piece struct{ name, what string }

// nameOf is how a restore's spec has a resource whose data it puts back.
func nameOf(rr RestoreResource) string {
	if rr.Into == "" {
		return string(rr.ID)
	}
	return string(rr.ID) + ">" + string(rr.Into)
}

// placement is one path a restore puts back: from where in the point to
// where on the server, and as whom. of names the piece it is part of.
type placement struct {
	DataPlace
	of string
}

// restore does the work of a restore. Data goes back on the server each
// resource runs on now, the files of an account's on the account's: from
// a backup through restic on that server, and from a snapshot only on the
// server the snapshot is on. before is how far it came until it was tried
// again: what is back stays as it is.
func (m *Module) restore(ctx context.Context, svc *modules.Services, obj *store.Object[RestoreSpec, RestoreStatus], before restoreFacts, r jobs.Reporter) (restored, error) {
	var out restored
	point, err := m.pointOf(ctx, svc, svc.Store, obj.Spec.Point)
	if err != nil {
		return out, err
	}
	if obj.Scope.Level == store.ScopeAccount && point.Scope != obj.Scope {
		return out, ErrPointOf.New("point", point.ID)
	}
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return out, err
	}
	home := ""
	var owner system.Owner
	var acct *store.Object[account.AccountSpec, account.AccountStatus]
	if obj.Scope.Level == store.ScopeAccount {
		if acct, err = account.Kind.Get(ctx, svc.Store, obj.Scope.ID); err != nil {
			return out, err
		}
		home = accountHome(acct.Spec.Slug)
		if obj.Spec.To != "" {
			owner = system.Owner{User: acct.Spec.Slug, Group: acct.Spec.Slug}
		}
	}
	work := map[store.ID]*serverRestore{}
	on := func(server store.ID) *serverRestore {
		if w, ok := work[server]; ok {
			return w
		}
		w := &serverRestore{}
		work[server] = w
		return w
	}
	asked := len(obj.Spec.Paths) + len(obj.Spec.Resources)
	for _, p := range obj.Spec.Paths {
		if slices.Contains(before.Back, p) {
			continue
		}
		if !pointHoldsPath(point, p) {
			return out, ErrNotInPoint.New("point", point.ID, "what", p)
		}
		if home != "" && !underAny(p, []string{home}) {
			return out, ErrNotInPoint.New("point", point.ID, "what", p)
		}
		server, what := m.pathServer(ctx, svc, point, acct, p)
		w := on(server)
		w.pieces = append(w.pieces, piece{p, p})
		w.asked = append(w.asked, p)
		w.places = append(w.places, placement{DataPlace{From: p, To: restoreTarget(obj, p, home), Owner: owner}, p})
		w.what = firstNonEmpty(w.what, what)
	}
	for _, rr := range obj.Spec.Resources {
		name := nameOf(rr)
		if slices.Contains(before.Back, name) {
			continue
		}
		pr, ok := point.Holds(rr.ID)
		if !ok {
			return out, ErrNotInPoint.New("point", point.ID, "what", string(rr.ID))
		}
		into := rr.Into
		if into == "" {
			into = rr.ID
		}
		// One that is gone, or whose pool is, keeps nothing else from coming
		// back.
		what := kindTitle(svc.Kinds, pr.Kind) + " " + firstNonEmpty(pr.Title, string(into))
		target, err := svc.Store.Get(ctx, into)
		if err != nil {
			r.Log(slog.LevelError, "Couldn't put it back", "what", what, "error", m.said(err))
			out.Failed = append(out.Failed, notBack{piece{name, what}, err})
			continue
		}
		b, ok := data.Backup(target.Kind)
		if !ok {
			return out, ErrRestoreTo.New("reason", target.Kind+" holds no data of its own")
		}
		what = resourceWhat(svc, target)
		var targetPaths []string
		if b.Paths != nil {
			if targetPaths, err = b.Paths(ctx, target); err != nil {
				r.Log(slog.LevelError, "Couldn't put it back", "what", what, "error", m.said(err))
				out.Failed = append(out.Failed, notBack{piece{name, what}, err})
				continue
			}
		}
		// What goes into another one has the folders that one has, which may
		// be fewer.
		froms, tos := pr.Paths, pr.Paths
		if into != rr.ID {
			tos = targetPaths[:min(len(targetPaths), len(froms))]
			froms = froms[:len(tos)]
		}
		loads := pr.Dumps != "" && b.Restore != nil
		if left := pr.Paths[len(tos):]; len(left) > 0 {
			r.Log(slog.LevelWarn, "It has no folder for what the restore point holds, which isn't put back", "what", what, "paths", someOf(left))
			if len(tos) == 0 && !loads {
				out.Failed = append(out.Failed, notBack{piece{name, what}, ErrRestoreTo.New("reason", what+" has no folder for it")})
				continue
			}
		}
		w := on(target.Server)
		w.pieces = append(w.pieces, piece{name, what})
		w.what = firstNonEmpty(w.what, what)
		for i, from := range froms {
			w.places = append(w.places, placement{DataPlace{From: from, To: tos[i]}, name})
		}
		if loads {
			w.loads = append(w.loads, load{Resource: target, Backup: b, Dumps: pr.Dumps, of: name})
		}
	}
	if len(work) == 0 {
		return out, out.failure(asked)
	}
	// Where the data comes from is checked on every server before any of
	// them changes.
	from := restoreFrom{point: point}
	if point.Source == SourceBackup {
		if from.dest, err = Destination.Get(ctx, svc.Store, point.Destination); err != nil {
			return out, err
		}
		if from.repo, err = m.repoOf(ctx, svc, point.Destination, r); err != nil {
			return out, err
		}
	}
	servers := sortedServers(work)
	for _, server := range servers {
		w := work[server]
		switch {
		case point.Source == SourceBackup:
			if from.dest.Spec.Type == TypeLocal && server != "" {
				return out, localElsewhere(ctx, svc, w.what, server, from.repo.Name)
			}
		default:
			for _, pl := range w.places {
				if _, ok := inSnapshot(point, server, pl.From); ok {
					continue
				}
				if at, ok := snapshotServer(point, pl.From); ok && at != server {
					return out, ErrSnapshotAway.New("server", serverName(ctx, svc, at), "what", w.what, "target", serverName(ctx, svc, server))
				}
				return out, ErrNotInPoint.New("point", point.ID, "what", pl.From)
			}
			if len(w.loads) > 0 && point.Server != server {
				return out, ErrSnapshotAway.New("server", serverName(ctx, svc, point.Server), "what", w.what, "target", serverName(ctx, svc, server))
			}
		}
	}
	for i, server := range servers {
		client, err := m.reach(ctx, svc, server)
		if err == nil && point.Source == SourceBackup {
			err = m.withRestic(ctx, svc, server, client)
		}
		var got restored
		if err == nil {
			got, err = m.restoreOn(ctx, svc, client, server, obj, before, from, work[server], r, i, len(servers))
		}
		out.Files += got.Files
		out.Bytes += got.Bytes
		out.Snapshot = firstNonEmpty(out.Snapshot, got.Snapshot)
		out.Held += got.Held
		out.Missing = append(out.Missing, got.Missing...)
		out.Empty = append(out.Empty, got.Empty...)
		out.Kept = append(out.Kept, got.Kept...)
		out.Back = append(out.Back, got.Back...)
		out.Failed = append(out.Failed, got.Failed...)
		if err != nil {
			if ctx.Err() != nil || len(servers) == 1 {
				return out, err
			}
			// The cluster's other servers get what is theirs.
			r.Log(slog.LevelError, "Couldn't restore on a server; the rest goes on", "server", serverName(ctx, svc, server), "error", m.said(err))
			for _, t := range work[server].pieces {
				if !slices.Contains(got.Back, t.name) && !slices.ContainsFunc(got.Failed, func(f notBack) bool { return f.piece == t }) {
					out.Failed = append(out.Failed, notBack{t, err})
				}
			}
		}
	}
	if err := out.failure(asked); err != nil {
		return out, err
	}
	// Whoever asks for a file that isn't in the backup, or for a folder that
	// has none there, isn't told that it was restored.
	was := slices.ContainsFunc(before.Back, func(name string) bool { return !slices.Contains(before.Lacking, name) })
	switch {
	case out.Held > 0 || was:
	case len(out.Empty) > 0:
		return out, ErrNoFilesIn.New("point", point.ID, "what", out.Empty[0])
	case len(out.Missing) > 0:
		return out, ErrNotInPoint.New("point", point.ID, "what", out.Missing[0])
	}
	r.Progress(3, 3, "Restored")
	return out, nil
}

// restoreFrom is where a restore gets its data: a restore point, and for a
// backup the destination it is at.
type restoreFrom struct {
	point Point
	dest  *store.Object[DestinationSpec, DestinationStatus]
	repo  Repo
}

// serverRestore is what a restore puts back on one server: files, and
// dumps to load. pieces are what it was asked for there, and asked the paths
// among them. what names the first of it, for messages.
type serverRestore struct {
	pieces []piece
	places []placement
	asked  []string
	loads  []load
	what   string
}

// load is a resource's dumps a restore loads back. of names the piece they
// are part of.
type load struct {
	Resource *store.Resource
	Backup   capabilities.Backup
	Dumps    string
	of       string
}

// without has the rest of what a restore puts back on a server go on without
// some pieces.
func (w *serverRestore) without(names ...string) {
	gone := func(name string) bool { return slices.Contains(names, name) }
	w.pieces = slices.DeleteFunc(w.pieces, func(t piece) bool { return gone(t.name) })
	w.places = slices.DeleteFunc(w.places, func(pl placement) bool { return gone(pl.of) })
	w.asked = slices.DeleteFunc(w.asked, gone)
	w.loads = slices.DeleteFunc(w.loads, func(l load) bool { return gone(l.of) })
}

// apart splits what a restore puts back on a server into what can come back
// on its own: each piece, together with those whose folders lie in one
// another, which nothing may put back side by side. What goes to private
// directories stays together too, since the agent keeps that aside for one
// run of the restore at a time.
func (w *serverRestore) apart() []*serverRestore {
	group := map[string]string{}
	var of func(name string) string
	of = func(name string) string {
		if up, ok := group[name]; ok && up != name {
			group[name] = of(up)
			return group[name]
		}
		return name
	}
	private := ""
	for _, pl := range w.places {
		if agent.ReachesPrivate(pl.To) {
			private = firstNonEmpty(private, pl.of)
			group[of(pl.of)] = of(private)
		}
	}
	for _, at := range []func(placement) string{func(pl placement) string { return pl.From }, func(pl placement) string { return pl.To }} {
		sorted := slices.Clone(w.places)
		slices.SortStableFunc(sorted, func(a, b placement) int { return byPath(at(a), at(b)) })
		var above []placement
		for _, pl := range sorted {
			for len(above) > 0 && !underAny(at(pl), []string{at(above[len(above)-1])}) {
				above = above[:len(above)-1]
			}
			if len(above) > 0 {
				group[of(pl.of)] = of(above[len(above)-1].of)
			}
			above = append(above, pl)
		}
	}
	var out []*serverRestore
	at := map[string]int{}
	for _, t := range w.pieces {
		i, ok := at[of(t.name)]
		if !ok {
			i = len(out)
			at[of(t.name)] = i
			out = append(out, &serverRestore{what: t.what})
		}
		out[i].pieces = append(out[i].pieces, t)
	}
	for _, pl := range w.places {
		p := out[at[of(pl.of)]]
		p.places = append(p.places, pl)
	}
	for _, p := range w.asked {
		part := out[at[of(p)]]
		part.asked = append(part.asked, p)
	}
	for _, l := range w.loads {
		p := out[at[of(l.of)]]
		p.loads = append(p.loads, l)
	}
	return out
}

// together is what several parts of a restore put back on a server.
func together(parts []*serverRestore) *serverRestore {
	out := &serverRestore{}
	for _, p := range parts {
		out.pieces = append(out.pieces, p.pieces...)
		out.places = append(out.places, p.places...)
		out.asked = append(out.asked, p.asked...)
		out.loads = append(out.loads, p.loads...)
		out.what = firstNonEmpty(out.what, p.what)
	}
	return out
}

// pathServer is the server a restored path goes back on, with what it
// belongs to, for messages: that of the resource whose data it is, where
// the resource runs now, or the account's when the resource is gone, and
// the server the point was taken on for the server's further paths.
func (m *Module) pathServer(ctx context.Context, svc *modules.Services, point Point, acct *store.Object[account.AccountSpec, account.AccountStatus], p string) (store.ID, string) {
	best, holder := "", store.ID("")
	for _, pr := range point.Resources {
		for _, have := range pr.Paths {
			if (p == have || strings.HasPrefix(p, strings.TrimSuffix(have, "/")+"/")) && len(have) > len(best) {
				best, holder = have, pr.ID
			}
		}
	}
	if holder != "" {
		if res, err := svc.Store.Get(ctx, holder); err == nil && !res.Deleted() {
			return res.Server, resourceWhat(svc, res)
		}
	}
	if acct != nil {
		return acct.Server, "Account " + acct.Spec.Slug
	}
	return point.Server, p
}

// restoreOn puts back what a restore restores on one server, step of
// steps, through its agent. What can't be put back keeps nothing else from
// coming back.
func (m *Module) restoreOn(ctx context.Context, svc *modules.Services, client agent.Client, server store.ID, obj *store.Object[RestoreSpec, RestoreStatus], before restoreFacts, from restoreFrom, w *serverRestore, r jobs.Reporter, step, steps int) (out restored, err error) {
	point, repo := from.point, from.repo
	// goesOn is whether the panel stops and goes on with the restore once it is
	// back, which is asked when the restore ends without all it had to do.
	goesOn := sync.OnceValue(func() bool { return (err != nil || len(out.Failed) > 0) && m.stopping(ctx) })
	leave := func(pieces []piece, err error) {
		var names []string
		for _, t := range pieces {
			r.Log(slog.LevelError, "Couldn't put it back", "what", t.what, "error", m.said(err))
			out.Failed = append(out.Failed, notBack{t, err})
			names = append(names, t.name)
		}
		w.without(names...)
	}
	where := ""
	if server != "" {
		where = " on " + serverName(ctx, svc, server)
	}
	var into []string
	for _, pl := range w.places {
		into = append(into, pl.To)
	}
	p, err := m.poolsFor(ctx, svc, server, client, into, r)
	if err != nil {
		return out, err
	}
	for _, t := range slices.Clone(w.pieces) {
		var to []string
		for _, pl := range w.places {
			if pl.of == t.name {
				to = append(to, pl.To)
			}
		}
		if err := p.missing(to...); err != nil {
			leave([]piece{t}, err)
		}
	}
	if len(w.pieces) == 0 {
		return out, nil
	}
	if obj.Spec.KeepPools {
		if out.Kept, err = keepPools(ctx, client, p, w, before.Begun); err != nil {
			return out, err
		}
		out.Held += len(out.Kept)
		for _, dir := range out.Kept {
			r.Log(slog.LevelInfo, "What is there on the storage pool stays as it is", "path", dir)
		}
	}
	// What is there now is kept as a restore point first, so the restore
	// can be put back the same way.
	keep := func() error {
		if obj.Spec.NoSnapshot {
			return nil
		}
		var targets []string
		for _, pl := range w.places {
			targets = append(targets, pl.To)
		}
		if len(targets) > 0 {
			reason := "before restore" + string(server)
			if before.Tries > 1 {
				reason += " " + strconv.Itoa(before.Tries)
			}
			label := requestLabel(obj.ID, obj.Generation, reason)
			res, err := TakeSnapshot.Call(ctx, client, TakeSnapshotInput{Label: label, Point: PointFile{
				Scope: obj.Scope, Reason: "Before restoring from " + pointReason(point), Paths: existingParents(targets),
				Keep: int64(m.settingsOf(ctx).SnapshotKeepDays) * 24 * 3600,
			}}, agent.CallOptions{Owner: obj.ID})
			if err != nil {
				return fmt.Errorf("taking a snapshot of what the restore replaces: %w", err)
			}
			if len(res.Point.Mounts) > 0 {
				out.Snapshot = SourceRequest + ":" + label
			}
		}
		return nil
	}
	missing := func(p string) {
		r.Log(slog.LevelWarn, "The restore point holds nothing at a path", "path", p)
		out.Missing = append(out.Missing, p)
	}
	staging := restoreStaging(obj.ID)
	defer func() {
		if !goesOn() {
			forgetBrought(ctx, client, staging)
		}
	}()
	// What has files open where the restore puts its own is stopped only
	// once the restore has everything it needs, and starts again when all of
	// it is in place.
	var held []holder
	defer func() {
		if !goesOn() {
			m.startHolders(ctx, svc, client, obj.ID, held, r)
		}
	}()
	stop := func() (err error) {
		held, err = m.stopHolders(ctx, svc, client, server, obj.ID, w, obj.Spec.Replace, r)
		return err
	}
	sources := map[string]string{}
	var data []DataPlace
	switch point.Source {
	case SourceBackup:
		// Bringing the data back can take hours. What changes until then is
		// kept too when the restore replaces it. When it replaces nothing,
		// what it brings back and doesn't need would only take room in the
		// snapshot, so that is taken before.
		if !obj.Spec.Replace {
			if err := keep(); err != nil {
				return out, err
			}
		}
		// What is asked for comes back at once, unless something keeps that from
		// working: then it comes back in halves, down to the one piece that can't
		// be read in the backup or doesn't fit. When the backup can't be reached
		// any more, nothing else is tried.
		var sum RestoreSummary
		var lost error
		var bring func(parts []*serverRestore) error
		bring = func(parts []*serverRestore) error {
			err := lost
			if err == nil {
				var brought []DataPlace
				var some RestoreSummary
				if brought, some, err = bringBack(ctx, client, obj.ID, repo, point.Snapshot, staging, together(parts)); err == nil {
					data = append(data, brought...)
					sum.add(some)
					return nil
				}
				if ctx.Err() != nil {
					return err
				}
				if len(parts) > 1 {
					if lost = m.opens(ctx, client, from.dest, repo, r); lost == nil {
						r.Log(slog.LevelWarn, "Couldn't bring it back all at once, so less is tried at a time", "error", m.said(err))
						half := len(parts) / 2
						if err := bring(parts[:half]); err != nil {
							return err
						}
						return bring(parts[half:])
					}
				}
			}
			for _, part := range parts {
				leave(part.pieces, err)
			}
			return nil
		}
		r.Progress(int64(3*step), int64(3*steps), "Bringing the data back from "+repo.Name+where)
		if err := bring(w.apart()); err != nil {
			return out, err
		}
		if len(w.pieces) == 0 {
			return out, nil
		}
		r.Log(slog.LevelInfo, "Brought the data back", "files", sum.FilesRestored, "bytes", sum.BytesRestored)
		for _, pl := range w.places {
			sources[pl.From] = staging + pl.From
		}
		for _, l := range w.loads {
			sources[l.Dumps] = staging + l.Dumps
		}
		if err := stop(); err != nil {
			return out, err
		}
		if obj.Spec.Replace {
			if err := keep(); err != nil {
				return out, err
			}
		}
	default:
		if err := stop(); err != nil {
			return out, err
		}
		if err := keep(); err != nil {
			return out, err
		}
		for _, pl := range slices.Clone(w.places) {
			from, ok := inSnapshot(point, server, pl.From)
			if !ok {
				return out, ErrNotInPoint.New("point", point.ID, "what", pl.From)
			}
			sources[pl.From] = from
			for _, p := range point.Unprotected {
				if point.Server == server && strings.HasPrefix(p, pl.From+"/") {
					missing(p)
				}
			}
			// What was in subvolumes of its own below the path is in their
			// snapshots, and comes after what was around it.
			for _, mt := range snapshotsBelow(point, server, pl.From) {
				sources[mt.Source] = mt.Path
				if inner := (placement{DataPlace{From: mt.Source, To: pl.To + strings.TrimPrefix(mt.Source, pl.From), Owner: pl.Owner}, pl.of}); !slices.Contains(w.places, inner) {
					w.places = append(w.places, inner)
				}
			}
		}
		for _, l := range w.loads {
			sources[l.Dumps] = l.Dumps
		}
	}
	// What the restore point was taken of is as it was, empty or not. A folder
	// inside that without a file in it may be all it has of a subvolume, whose
	// files the snapshots and backups of earlier releases went without.
	var asked []string
	for _, p := range w.asked {
		if !slices.Contains(point.AllPaths(), p) {
			asked = append(asked, p)
		}
	}
	// filled are the paths the restore point holds files at.
	var filled []string
	placed := func(from, to string, p PlacedData) {
		// A path the restore point holds nothing at, such as a directory
		// made after it was taken, is left as it is.
		if !p.Held {
			missing(from)
			return
		}
		switch {
		case p.Files+p.Kept+p.Skipped > 0:
			filled = append(filled, from)
			out.Held++
		case !underAny(from, asked):
			out.Held++
		}
		out.Files += p.Files
		out.Bytes += p.Bytes
		if p.Kept > 0 {
			r.Log(slog.LevelInfo, "Files that were there stayed as they are", "path", to, "files", p.Kept)
		}
		switch {
		case p.Logs > 0 && obj.Spec.Replace:
			r.Log(slog.LevelInfo, "Removed the logs of databases that were replaced, which they would have played back into what the backup holds", "path", to, "files", p.Logs)
		case p.Logs > 0:
			r.Log(slog.LevelInfo, "Set the logs aside that were there without their databases, which would have played them back into what the backup holds", "path", to, "files", p.Logs)
		}
		if p.Skipped > 0 {
			r.Log(slog.LevelWarn, "Left out links that lead elsewhere, and what is neither a file, a folder nor a link", "path", to, "count", p.Skipped)
		}
	}
	place := func(part *serverRestore) error {
		var some []DataPlace
		for _, pl := range part.places {
			if slices.Contains(data, pl.DataPlace) {
				some = append(some, pl.DataPlace)
			}
		}
		if len(some) > 0 {
			res, err := PlaceData.Call(ctx, client, PlaceDataInput{Target: staging, Places: some, Replace: obj.Spec.Replace}, agent.CallOptions{Owner: obj.ID})
			if err != nil {
				return err
			}
			for i, p := range res.Places {
				placed(some[i].From, some[i].To, p)
			}
		}
		for _, pl := range part.places {
			if slices.Contains(data, pl.DataPlace) {
				continue
			}
			st, err := agent.StatPath.Call(ctx, client, agent.PathInput{Path: sources[pl.From]}, agent.CallOptions{})
			if err != nil && !isGone(err) {
				return err
			}
			if err != nil || !st.Exists {
				placed(pl.From, pl.To, PlacedData{})
				continue
			}
			res, err := PlaceFiles.Call(ctx, client, PlaceInput{From: sources[pl.From], To: pl.To, Replace: obj.Spec.Replace, Owner: pl.Owner}, agent.CallOptions{Owner: obj.ID})
			if err != nil {
				return err
			}
			placed(pl.From, pl.To, PlacedData{Held: true, Files: res.Files, Bytes: res.Bytes, Kept: res.Kept, Skipped: res.Skipped, Logs: res.Logs})
		}
		return nil
	}
	if obj.Spec.KeepPools {
		// What is on a pool from here on may be the restore's own.
		if err := updateFacts(ctx, m.records(), obj.ID, func(f *restoreFacts) {
			for _, pl := range w.places {
				if p.holds(pl.To) {
					f.Begun = append(f.Begun, pl.To)
				}
			}
			f.Begun = dedupe(f.Begun)
		}); err != nil {
			return out, err
		}
	}
	// What only a dump holds, such as a database, comes back before any file is
	// put in place, so a site or an app whose files are back finds its data
	// there. What has files of its own too is loaded once they are.
	loadAll := func(withFiles bool) error {
		for _, l := range slices.Clone(w.loads) {
			if slices.ContainsFunc(w.places, func(pl placement) bool { return pl.of == l.of }) != withFiles {
				continue
			}
			if err := loadDumps(ctx, client, l, sources[l.Dumps], r); err != nil {
				if ctx.Err() != nil {
					return err
				}
				leave([]piece{{l.of, resourceWhat(svc, l.Resource)}}, err)
				continue
			}
			out.Back = append(out.Back, l.of)
		}
		return nil
	}
	out.Held += len(w.loads)
	r.Progress(int64(3*step+1), int64(3*steps), "Loading the dumps"+where)
	if err := loadAll(false); err != nil {
		return out, err
	}
	r.Progress(int64(3*step+2), int64(3*steps), "Putting the data in place"+where)
	for _, part := range w.apart() {
		if err := place(part); err != nil {
			if ctx.Err() != nil {
				return out, err
			}
			leave(part.pieces, err)
			continue
		}
		for _, t := range part.pieces {
			if !slices.ContainsFunc(w.loads, func(l load) bool { return l.of == t.name }) {
				out.Back = append(out.Back, t.name)
			}
		}
	}
	for _, p := range asked {
		if slices.Contains(w.asked, p) && !slices.Contains(out.Missing, p) && !slices.ContainsFunc(filled, func(from string) bool { return underAny(from, []string{p}) }) {
			r.Log(slog.LevelWarn, "The restore point holds a folder without any files in it", "path", p)
			out.Empty = append(out.Empty, p)
		}
	}
	if err := loadAll(true); err != nil {
		return out, err
	}
	m.setRight(ctx, svc, held, r)
	return out, nil
}

// loadDumps loads a resource's dumps back from where they were brought to.
func loadDumps(ctx context.Context, client agent.Client, l load, from string, r jobs.Reporter) error {
	steps, err := l.Backup.Restore(ctx, l.Resource, from)
	if err != nil {
		return err
	}
	_, err = agent.Execute(ctx, client, steps, agent.CallOptions{Owner: l.Resource.ID}, func(i int, s agent.Step) {
		r.Log(slog.LevelInfo, firstNonEmpty(s.Title, s.Op))
	})
	return err
}

// bringBack restores what a restore puts back on one server from a backup:
// data to the disks it goes to, and the rest to the staging. It returns the
// data, which PlaceData puts in place.
func bringBack(ctx context.Context, client agent.Client, restore store.ID, repo Repo, snapshot, staging string, w *serverRestore) ([]DataPlace, RestoreSummary, error) {
	var sum RestoreSummary
	var data []DataPlace
	for _, pl := range w.places {
		if isData(pl.To) {
			data = append(data, pl.DataPlace)
		}
	}
	if len(data) > 0 {
		res, err := RestoreData.Call(ctx, client, DataInput{Repo: repo, Snapshot: snapshot, Target: staging, Places: data}, agent.CallOptions{Owner: restore})
		switch {
		case agent.ErrUnknownOperation.Is(err):
			// The server runs an earlier release, which brings everything
			// back to the staging.
			data = nil
		case err != nil:
			return nil, sum, err
		}
		sum.add(res.Summary)
	}
	var include []string
	// What goes back in a private directory, such as the VPN's keys, is put
	// back from what the restore keeps aside of it where only the agent
	// reaches.
	putBack := false
	for _, pl := range w.places {
		if !slices.Contains(data, pl.DataPlace) {
			include = append(include, pl.From)
			putBack = putBack || agent.ReachesPrivate(pl.To)
		}
	}
	for _, l := range w.loads {
		include = append(include, l.Dumps)
	}
	if len(include) == 0 {
		return data, sum, nil
	}
	res, err := RestoreFiles.Call(ctx, client, RestoreInput{Repo: repo, Snapshot: snapshot, Include: dedupe(include), Target: staging, Verify: true, Foreground: true, PutBack: putBack}, agent.CallOptions{Owner: restore})
	sum.add(res.Summary)
	return data, sum, err
}

// existingParents are what a snapshot before a restore takes: the paths
// the restore writes, whose subvolumes hold what it replaces.
func existingParents(paths []string) []string {
	var out []string
	for _, p := range paths {
		if checkPath(p) == nil {
			out = append(out, p)
		}
	}
	return dedupe(out)
}

// pointHoldsPath reports whether a restore point holds a path: one of its
// resources' or its own, or below them.
func pointHoldsPath(p Point, want string) bool {
	for _, have := range p.AllPaths() {
		if want == have || strings.HasPrefix(want, strings.TrimSuffix(have, "/")+"/") {
			return true
		}
	}
	return false
}

// inSnapshot is where a path is inside one of a point's snapshots on a
// server. What no snapshot covers, such as what was on another disk, isn't in
// the one around it, which has an empty directory there.
func inSnapshot(p Point, server store.ID, want string) (string, bool) {
	best, at := "", ""
	for _, mt := range p.Mounts {
		if store.ID(mt.Server) != server {
			continue
		}
		if loc, ok := snapshotLocation(mt, want); ok && len(mt.Source) >= len(best) {
			best, at = mt.Source, loc
		}
	}
	if p.Server == server && slices.ContainsFunc(p.Unprotected, func(u string) bool {
		return underAny(want, []string{u}) && !underAny(best, []string{u})
	}) {
		return "", false
	}
	return at, at != ""
}

// snapshotsBelow are a point's snapshots of what was below a directory on a
// server, outermost first.
func snapshotsBelow(p Point, server store.ID, dir string) []agent.Snapshot {
	var out []agent.Snapshot
	for _, mt := range p.Mounts {
		if store.ID(mt.Server) == server && strings.HasPrefix(mt.Source, dir+"/") {
			out = append(out, mt)
		}
	}
	slices.SortFunc(out, func(a, b agent.Snapshot) int { return strings.Compare(a.Source, b.Source) })
	return out
}

// snapshotServer is the server one of a point's snapshots of a path is on.
func snapshotServer(p Point, want string) (store.ID, bool) {
	for _, mt := range p.Mounts {
		if _, ok := snapshotLocation(mt, want); ok {
			return store.ID(mt.Server), true
		}
	}
	return "", false
}

// repoOf is how restic reaches a destination, for work outside its
// reconcile. It fails when the destination is on a storage pool that isn't
// mounted, which poolsFor waits for when r is given.
func (m *Module) repoOf(ctx context.Context, svc *modules.Services, dest store.ID, r jobs.Reporter) (Repo, error) {
	d, err := Destination.Get(ctx, svc.Store, dest)
	if err != nil {
		return Repo{}, err
	}
	repo, _, err := access{rd: svc.Store, sec: svc.Secrets, hooks: hooksRegistry(svc), caps: svc.Capabilities}.repo(ctx, d, false)
	if dir := repo.LocalDir(); err == nil && dir != "" {
		var p pools
		if p, err = m.poolsFor(ctx, svc, "", svc.Agent, []string{dir}, r); err == nil {
			err = p.missing(dir)
		}
	}
	return repo, err
}

// AccountRestore is what restoring a whole account brings back.
type AccountRestore struct {
	// Point is the backup of the account to restore from.
	Point string `json:"point" doc:"The account's backup to restore from, as listBackupsPoints names it"`
	// Replace overwrites what is there; otherwise only what is missing
	// comes back.
	Replace bool `json:"replace,omitempty" doc:"Whether what is there is replaced; otherwise only what is missing comes back"`
}

// accountRestoreRequest builds the change set that restores an account
// from one of its backups: the resources deleted since are made again
// from the settings the backup kept, by the modules that keep them, those
// still there get their settings back where their modules put them back,
// such as a zone's records, and a restore puts every resource's data
// back.
func (m *Module) accountRestoreRequest(ctx context.Context, svc *modules.Services, scope store.Scope, in AccountRestore) (changeset.Request, error) {
	point, err := m.pointOf(ctx, svc, svc.Store, in.Point)
	if err != nil {
		return changeset.Request{}, err
	}
	if point.Scope != scope || point.Source != SourceBackup {
		return changeset.Request{}, ErrPointOf.New("point", in.Point)
	}
	req := changeset.Request{Title: "Restore the account from " + point.Time.Format("2006-01-02 15:04")}
	var restore []RestoreResource
	var gone []PointResource
	var there []*store.Resource
	for _, pr := range point.Resources {
		res, err := svc.Store.Get(ctx, pr.ID)
		if err == nil && !res.Deleted() {
			restore = append(restore, RestoreResource{ID: pr.ID})
			there = append(there, res)
			continue
		}
		gone = append(gone, pr)
	}
	restorers := settingsRestorers(svc)
	if point.Manifest && (len(gone) > 0 || slices.ContainsFunc(there, func(r *store.Resource) bool { return restorers[r.Kind] != nil })) {
		man, secretList, err := m.manifestOf(ctx, svc, scope, point)
		if err != nil {
			return changeset.Request{}, err
		}
		back, err := settingsBack(ctx, svc.Store, restorers, scope, man, there, in.Replace)
		if err != nil {
			return changeset.Request{}, err
		}
		req.Changes = append(req.Changes, back...)
		changes, mapped, err := m.recreate(ctx, svc, scope, man, secretList, gone)
		if err != nil {
			return changeset.Request{}, err
		}
		req.Changes = append(req.Changes, changes...)
		for _, pr := range gone {
			if into, ok := mapped[pr.ID]; ok {
				restore = append(restore, RestoreResource{ID: pr.ID, Into: into})
			}
		}
	}
	if len(restore) == 0 && len(point.Paths) == 0 {
		return changeset.Request{}, ErrNotInPoint.New("point", in.Point, "what", "data to restore")
	}
	spec, err := json.Marshal(RestoreSpec{Point: in.Point, Resources: restore, Paths: point.Paths, Replace: in.Replace, Description: "The whole account"})
	if err != nil {
		return changeset.Request{}, err
	}
	req.Changes = append(req.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Restore.Name(), ID: store.NewID(Restore.Info().Prefix), Scope: scope, Spec: spec})
	return req, nil
}

// settingsRestorers are the modules that put back the settings of
// resources still there, by the kinds they keep.
func settingsRestorers(svc *modules.Services) map[string]capabilities.ArchiveRestorer {
	out := map[string]capabilities.ArchiveRestorer{}
	for _, p := range capabilities.Archive.All(svc.Capabilities) {
		r, ok := p.Impl.(capabilities.ArchiveRestorer)
		if !ok {
			continue
		}
		for _, k := range p.Impl.Kinds() {
			out[k] = r
		}
	}
	return out
}

// settingsBack asks the modules that keep resources still there for the
// changes that put their settings back as a backup's manifest has them,
// such as a zone's records: restoring their data leaves those as they are
// now. Resources of another scope than the restore's are left alone.
func settingsBack(ctx context.Context, rd store.Reader, restorers map[string]capabilities.ArchiveRestorer, scope store.Scope,
	man capabilities.ArchiveManifest, there []*store.Resource, replace bool) ([]changeset.Change, error) {
	resources := map[store.ID]capabilities.ArchivedResource{}
	for _, r := range man.Resources {
		resources[r.ID] = r
	}
	var changes []changeset.Change
	for _, res := range there {
		r := restorers[res.Kind]
		if r == nil || res.Scope != scope {
			continue
		}
		i := slices.IndexFunc(man.Items, func(it capabilities.ArchiveItem) bool { return it.Resource == res.ID })
		if i < 0 {
			continue
		}
		got, err := r.Restore(ctx, rd, capabilities.ArchiveRestore{Resource: res, Item: man.Items[i], Resources: resources, Replace: replace})
		if err != nil {
			return nil, err
		}
		changes = append(changes, got...)
	}
	return changes, nil
}

// manifestOf reads the manifest a backup of an account kept beside its
// data, with the secrets kept with it that the backup key opens.
func (m *Module) manifestOf(ctx context.Context, svc *modules.Services, scope store.Scope, point Point) (capabilities.ArchiveManifest, []capabilities.ArchiveSecret, error) {
	var man capabilities.ArchiveManifest
	repo, err := m.repoOf(ctx, svc, point.Destination, nil)
	if err != nil {
		return man, nil, err
	}
	dir := stagingOf(scope)
	staging := StagingDir + "/recreate-" + idPart(store.NewID("bkrec"))
	defer func() {
		_, _ = agent.RemovePath.Call(context.WithoutCancel(ctx), svc.Agent, agent.RemovePathInput{Path: staging, Recursive: true}, agent.CallOptions{})
	}()
	if _, err := RestoreFiles.Call(ctx, svc.Agent, RestoreInput{
		Repo: repo, Snapshot: point.Snapshot, Include: []string{dir + "/" + capabilities.ManifestFile, dir + "/" + capabilities.SecretsFileAge}, Target: staging, Foreground: true,
	}, agent.CallOptions{}); err != nil {
		return man, nil, err
	}
	raw, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: staging + dir + "/" + capabilities.ManifestFile, MaxBytes: 64 << 20}, agent.CallOptions{})
	if err != nil {
		return man, nil, ErrNotInPoint.New("point", point.ID, "what", "the settings of the account's resources")
	}
	dec := json.NewDecoder(bytes.NewReader(raw.Content))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&man); err != nil {
		return man, nil, ErrBadArchive.New("reason", err.Error())
	}
	var secretList []capabilities.ArchiveSecret
	if man.Secrets != nil {
		if sealed, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: staging + dir + "/" + capabilities.SecretsFileAge, MaxBytes: 64 << 20}, agent.CallOptions{}); err == nil {
			if key, err := currentKey(ctx, svc.Store, svc.Secrets); err == nil {
				if f, err := decryptSecrets(sealed.Content, key.identities()...); err == nil {
					secretList = f.Secrets
				}
			}
		}
	}
	return man, secretList, nil
}

// recreate asks the modules that keep an account's resources for the
// changes that make those deleted since a backup again, from the settings
// its manifest kept. It answers with the changes and, by each resource in
// the backup, the resource made in its place.
func (m *Module) recreate(ctx context.Context, svc *modules.Services, scope store.Scope, man capabilities.ArchiveManifest, secretList []capabilities.ArchiveSecret,
	gone []PointResource) ([]changeset.Change, map[store.ID]store.ID, error) {
	if len(gone) == 0 {
		return nil, nil, nil
	}
	wanted := map[store.ID]bool{}
	for _, pr := range gone {
		wanted[pr.ID] = true
	}
	resources := map[store.ID]capabilities.ArchivedResource{}
	for _, r := range man.Resources {
		resources[r.ID] = r
	}
	var changes []changeset.Change
	ids := map[string]store.ID{}
	mapped := map[store.ID]store.ID{}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	providers := capabilities.Archive.All(svc.Capabilities)
	for _, t := range capabilities.ItemOrder {
		if !t.At(store.ScopeAccount) {
			continue
		}
		var items []capabilities.ArchiveItem
		for _, it := range man.Items {
			if it.Type == t && wanted[it.Resource] {
				items = append(items, it)
			}
		}
		if len(items) == 0 {
			continue
		}
		for _, p := range providers {
			if !slices.Contains(p.Impl.Types(), t) {
				continue
			}
			plan, err := p.Impl.Import(ctx, rd, capabilities.ArchiveImport{
				Scope: scope, Source: man.Source, Items: items, Resources: resources, Secrets: secretList, IDs: ids,
			})
			if err != nil {
				return nil, nil, err
			}
			changes = append(changes, plan.Changes...)
			for k, v := range plan.IDs {
				ids[k] = v
			}
			for _, it := range items {
				if id, ok := plan.IDs[it.Key]; ok && it.Resource != "" {
					mapped[it.Resource] = id
				}
			}
			break
		}
	}
	return changes, mapped, nil
}
