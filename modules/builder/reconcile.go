package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Errors of switching builds.
var (
	ErrSwitchFailed = i18n.Define("builder.switch_failed", 503, "The new build of {what} didn't pass its checks, so the build in use before is back: {reason}.")
	// ErrStartFailed is a switch whose services didn't start on the new
	// build, which went back to the build before.
	ErrStartFailed = i18n.Define("builder.start_failed", 503, "A service didn't start on the new build of {what}, so the build in use before is back: {reason}.")
	// ErrNoBuildBefore is a recipe's first build that didn't work, which
	// stays in place with nothing to go back to.
	ErrNoBuildBefore = i18n.Define("builder.no_build_before", 503, "The new build of {what} didn't work, and there is no build before it to go back to: {reason}.")
	// ErrSwitchBackFailed is a new build that didn't work, whose recipe
	// couldn't go back to the build before either.
	ErrSwitchBackFailed = i18n.Define("builder.switch_back_failed", 503, "The new build of {what} didn't work ({reason}), and going back to the build in use before failed too: {back}.")
	ErrNothingBefore    = i18n.Define("builder.nothing_before", 409, "There is no build before this one to go back to.")
	ErrNotBuildable     = i18n.Define("builder.not_buildable", 409, "This version of Racksail has no {runtime} {version} in its tables, so the build in use stays, and nothing builds it again.")
	ErrBuildStopped     = i18n.Define("builder.build_stopped", 409, "The build of {what} failed, so the recipe stays as it is. Rebuild it to try again, or change the recipe.")
)

// recipeReconciler installs a recipe's build, from the cache or the
// registry, or has it compiled by a build job, and switches the recipe's
// link to it once it is there.
type recipeReconciler struct{ m *Module }

// archOf is the architecture the server's facts give, amd64 when they
// say nothing, as in plans made before the facts are known.
func archOf(f system.MachineFacts) string {
	if f.Arch == ARM64 {
		return ARM64
	}
	return AMD64
}

func recipeTitle(c RecipeContent) string { return runtimeTitles[c.Runtime] + " " + c.Version }

// sliceOf is the slice what runs on a recipe of the scope runs in: an
// account's own, whose services alone the agent restarts for it, and none
// for the server's recipes, which only admins make.
func sliceOf(ctx context.Context, rd store.Reader, scope store.Scope) (string, error) {
	if scope.Level != store.ScopeAccount {
		return "", nil
	}
	acct, err := account.Kind.Get(ctx, rd, scope.ID)
	if err != nil {
		return "", fmt.Errorf("builder: finding the account %s a recipe belongs to: %w", scope.ID, err)
	}
	return system.AccountSlice(acct.Spec.Slug), nil
}

// recipeSteps are the steps that put a recipe's build in place: install it
// and point the link at it, restarting what runs on it, which for a recipe
// of an account must run in slice. A switch whose checks failed isn't tried
// again for the same settings. replaced restarts what runs on the recipe
// although the link stays, as after a rebuild.
func (m *Module) recipeSteps(obj *store.Object[RecipeSpec, RecipeStatus], arch string, cache CacheSpec, slice string, replaced bool) []agent.Step {
	c := obj.Spec.Content()
	hash := c.Hash()
	if _, ok := LookupRelease(c.Runtime, c.Version); !ok {
		// The tables don't have the version, as after going back to an
		// older Racksail: the build in use stays where it is.
		if a := obj.Status.Active; a != nil {
			return []agent.Step{SwitchBuild.Titled("Keep "+recipeTitle(a.Recipe)+" in use", SwitchBuildInput{
				Link: LinkPath(obj.ID), Runtime: a.Recipe.Runtime, Version: a.Recipe.Version, Hash: a.Hash,
			})}
		}
		return nil
	}
	steps := []agent.Step{InstallBundle.Titled("Install the build of "+recipeTitle(c), InstallBundleInput{Recipe: c, Arch: arch, Registry: cache.registry(), TrustedRoot: m.trustedRoot})}
	if f := obj.Status.Failed; f != nil && f.Hash == hash && f.Generation == obj.Generation {
		return steps
	}
	if a := obj.Status.Active; a == nil || a.Hash != hash {
		replaced = true
	}
	return append(steps, SwitchBuild.Titled("Switch "+recipeTitle(c)+" to its build", SwitchBuildInput{
		Link: LinkPath(obj.ID), Runtime: c.Runtime, Version: c.Version, Hash: hash, Restart: obj.Spec.Restart, Slice: slice, Replaced: replaced,
	}))
}

func (r recipeReconciler) Plan(ctx context.Context, obj *store.Object[RecipeSpec, RecipeStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		// The link goes with the recipe; its builds stay in the cache for
		// their days, in case they are asked for again.
		return reconcile.Plan{Steps: []agent.Step{agent.RemovePath.Titled("Remove the link of "+recipeTitle(obj.Spec.Content()), agent.RemovePathInput{Path: LinkPath(obj.ID)})}}, nil
	}
	cache, _, err := cacheSettings(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	slice, err := sliceOf(ctx, req.Read, obj.Scope)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan := reconcile.Plan{Steps: r.m.recipeSteps(obj, archOf(req.Facts), cache, slice, false)}
	if a := obj.Status.Active; a == nil || a.Hash != obj.Spec.Hash() {
		for _, u := range obj.Spec.Restart {
			plan.Effects = append(plan.Effects, system.Effect{Type: system.EffectService, Action: "restart", Target: u, Detail: "on the new build, once it is ready"})
		}
	}
	return plan, nil
}

func (r recipeReconciler) Apply(ctx context.Context, obj *store.Object[RecipeSpec, RecipeStatus], plan reconcile.Plan, ex reconcile.Executor) (RecipeStatus, error) {
	if obj.Deleted() {
		st := obj.Status
		err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
		return st, err
	}
	// A build job switching the recipe works under the same lock, and
	// what it recorded meanwhile is the status to go on from.
	unlock, err := r.m.recipeLocks.lock(ctx, string(obj.ID))
	if err != nil {
		return obj.Status, err
	}
	defer unlock()
	if svc := r.m.services(); svc != nil {
		if cur, err := Recipe.Get(ctx, svc.Store, obj.ID); err == nil && cur.Generation == obj.Generation {
			obj.Status = cur.Status
		}
	}
	st, err := r.m.applyRecipe(ctx, obj, plan.Steps, ex.Run, true)
	// The runner records the status only after the lock is released, so
	// it is recorded here as well: a build job that takes the lock next
	// goes on from it, and MergeStatus keeps what the job records then.
	if werr := r.m.writeStatus(context.WithoutCancel(ctx), Recipe.Name(), obj.ID, st); werr != nil {
		err = errors.Join(err, werr)
	}
	if linkMoved(obj.Status, st) {
		r.m.ownerMoved(obj)
	}
	return st, err
}

// MergeStatus implements reconcile.StatusMerger. Apply records the status
// it works out before it releases the recipe's lock, and the runner stores
// it again afterwards, by when a build job may have switched the recipe or
// recorded how its build went, going on from that status: what the job
// recorded stays. Otherwise the status stored differs from the one Apply
// returned only in what the runner adds to the fields every status has,
// such as that drift was put right, which is kept. Build jobs leave
// recipes being deleted alone, so theirs is stored as Apply returned it.
func (r recipeReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	if stored.Deleted() {
		return applied, false, nil
	}
	var got RecipeStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := Recipe.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	before, err := recipeFields(got)
	if err != nil {
		return nil, false, err
	}
	now, err := recipeFields(cur.Status)
	if err != nil {
		return nil, false, err
	}
	if bytes.Equal(before, now) {
		return applied, false, nil
	}
	out, err := json.Marshal(cur.Status)
	return out, false, err
}

// recipeFields is a recipe's status without the fields every status has.
func recipeFields(st RecipeStatus) ([]byte, error) {
	st.Status = store.Status{}
	return json.Marshal(st)
}

// merging is the recipes' reconciler as the runner sees it, with its
// actions and its limit, whose status is merged into the one stored (see
// MergeStatus).
type merging struct {
	reconcile.Reconciler
	r recipeReconciler
}

func (w merging) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return w.r.PlanAction(ctx, req)
}

func (w merging) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	return w.r.ApplyAction(ctx, req)
}

func (w merging) Concurrency() int { return w.r.Concurrency() }

func (w merging) MergeStatus(ctx context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	return w.r.MergeStatus(ctx, stored, applied)
}

// Concurrency lets a few recipes install at once; builds themselves run as
// jobs.
func (r recipeReconciler) Concurrency() int { return 2 }

// stepRunner runs steps for a recipe: a reconcile's executor, or the agent
// directly for a build job.
type stepRunner func(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error)

// jobPending reports whether a job is queued or running.
func (m *Module) jobPending(ctx context.Context, id store.ID) bool {
	svc := m.services()
	if svc == nil || svc.Jobs == nil || id == "" {
		return false
	}
	job, err := svc.Jobs.Get(ctx, id)
	return err == nil && (job.State == jobs.StateQueued || job.State == jobs.StateRunning)
}

// building reports whether the recipe's build of hash is still to come:
// waiting for a slot, or a job that is queued or running.
func (m *Module) building(ctx context.Context, b *BuildRun, hash string) bool {
	if b == nil || b.Hash != hash || !b.pending() {
		return false
	}
	return b.State == BuildWaiting || m.jobPending(ctx, b.Job)
}

// applyRecipe runs a recipe's steps and works out its status: when the
// build has to be compiled it starts a build job, joins the one of its
// hash or waits for a slot; when the link switched it runs the recipe's
// checks and switches back when one fails. queue says a build may be
// started from here. A build that failed isn't started again by itself
// for the same settings: rebuilding the recipe or changing it does.
func (m *Module) applyRecipe(ctx context.Context, obj *store.Object[RecipeSpec, RecipeStatus], steps []agent.Step, run stepRunner, queue bool) (RecipeStatus, error) {
	st := obj.Status
	now := time.Now().UTC()
	c := obj.Spec.Content()
	hash := c.Hash()
	rel, known := LookupRelease(c.Runtime, c.Version)
	st.ObservedGeneration = obj.Generation
	st.Hash, st.Version, st.Path, st.Link, st.EOL = hash, c.Version, BundlePath(hash), LinkPath(obj.ID), rel.EndOfLife
	if len(steps) > 0 && steps[0].Op == InstallBundle.Name() {
		var in InstallBundleInput
		if raw, err := json.Marshal(steps[0].Input); err == nil {
			_ = json.Unmarshal(raw, &in)
		}
		st.Arch = in.Arch
	}
	fail := func(err error, reason string) (RecipeStatus, error) {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: reason, Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
		return st, err
	}
	results, err := run(ctx, steps)
	var install InstallBundleOutput
	var sw *SwitchBuildOutput
	for _, res := range results {
		switch res.Step.Op {
		case InstallBundle.Name():
			_ = json.Unmarshal(res.Output, &install)
		case SwitchBuild.Name():
			var out SwitchBuildOutput
			if json.Unmarshal(res.Output, &out) == nil {
				sw = &out
			}
		}
	}
	if i := len(results); err != nil && i < len(steps) && steps[i].Op == SwitchBuild.Name() && ErrRestartFailed.Is(err) && ctx.Err() == nil {
		// A service didn't start on the new build, the usual sign that it
		// can't run on it: the link has moved, so the build in use before
		// is put back, as when a check fails, and the switch isn't tried
		// again for these settings. Anything else the switch reports comes
		// before the link moves, and the next reconcile tries again.
		to := &BuildRef{Hash: hash, Path: st.Path, Source: install.Source, Size: install.Size, Since: now, Recipe: c}
		return fail(m.switchBack(ctx, obj, &st, steps, run, switchAttempt{to: to, before: st.Active, previous: st.Previous}, err, now), "SwitchFailed")
	}
	if err != nil {
		return fail(err, "ApplyFailed")
	}
	if !known {
		e := i18n.From(ErrNotBuildable.New("runtime", runtimeTitles[c.Runtime], "version", c.Version))
		st.Phase, st.Message, st.Code, st.Params = store.PhaseDegraded, e.Message, e.Code, e.Params
		if st.Active == nil {
			st.Phase = store.PhaseFailed
		}
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "NotBuildable", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
		return st, nil
	}
	if install.State == BundleBuild {
		switch b := st.Build; {
		case m.building(ctx, b, hash):
		case b != nil && b.Hash == hash && b.State == BuildFailed && b.Generation == obj.Generation:
			e := ErrBuildStopped.New("what", recipeTitle(c))
			if b.Message != "" {
				e = &i18n.Error{Code: b.Code, Message: b.Message, Params: b.Params}
			}
			st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
			st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "BuildFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
			return st, nil
		case !queue:
			return fail(fmt.Errorf("builder: the build of %s isn't installed", shortHash(hash)), "ApplyFailed")
		default:
			b, err := m.startBuild(ctx, obj, hash, false)
			if err != nil {
				return fail(err, "ApplyFailed")
			}
			st.Build = b
		}
		msg := fmt.Sprintf("Compiling %s on this server; it switches to the new build when it's done.", recipeTitle(c))
		if st.Build != nil && st.Build.State == BuildWaiting {
			msg = fmt.Sprintf("%s waits for the builds ahead of it to finish; it compiles on this server after them.", recipeTitle(c))
		} else if st.Active == nil {
			msg = fmt.Sprintf("Compiling %s on this server.", recipeTitle(c))
		}
		st.Phase, st.Message, st.Code, st.Params = store.PhasePending, msg, "", nil
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "Building", Message: msg, ObservedGeneration: obj.Generation}, now)
		return st, nil
	}
	switch b := st.Build; {
	case install.State == BundleInstalled:
		st.Build = &BuildRun{Hash: hash, State: BuildSucceeded, Source: install.Source, Generation: obj.Generation, Started: now, Finished: now}
	case b != nil && b.Hash == hash && b.pending() && !m.building(ctx, b, hash):
		// The bundle is there, so a build the status still waits for was
		// done by another recipe's job.
		b.State, b.Finished = BuildSucceeded, now
	}
	if sw != nil && !sw.Pending && (st.Active == nil || st.Active.Hash != hash) {
		// The link leads to the new build, whose services restarted on it:
		// its checks say whether it stays.
		attempt := switchAttempt{
			to:     &BuildRef{Hash: hash, Path: st.Path, Source: install.Source, Size: install.Size, Since: now, Recipe: c},
			before: st.Active, previous: st.Previous, started: true,
		}
		if err := m.check(ctx, obj); err != nil {
			return fail(m.switchBack(ctx, obj, &st, steps, run, attempt, err, now), "SwitchFailed")
		}
		st.Active, st.Failed = attempt.to, nil
		if b := attempt.before; b != nil && b.Hash != hash {
			st.Previous = b
		}
		if sw.Changed {
			m.publish(ctx, events.Event{
				Type: "builder.recipe.switched", Severity: events.SeverityInfo, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
				Message: fmt.Sprintf("%s switched to a new build.", recipeTitle(c)),
			}, SwitchEvent{Hash: hash, Previous: hashOf(st.Previous)})
		}
	}
	if f := st.Failed; f != nil && f.Hash == hash && f.Generation == obj.Generation {
		// Back on the build before, what runs on the recipe works; on a
		// build that didn't work, with nothing to go back to, it doesn't.
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, f.Message, f.Code, f.Params
		if f.SwitchedBack {
			st.Phase = store.PhaseDegraded
		}
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "SwitchFailed", Message: f.Message, Code: f.Code, Params: f.Params, ObservedGeneration: obj.Generation}, now)
		return st, nil
	}
	if st.Active != nil && install.Size > 0 && st.Active.Hash == hash {
		st.Active.Size = install.Size
	}
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, now)
	return st, nil
}

// switchAttempt is a switch of a recipe's link to a new build that didn't
// work.
type switchAttempt struct {
	// to is the new build, before the one in use before it and previous
	// the one before that.
	to, before, previous *BuildRef
	// started says the services started on the new build, so one of its
	// checks failed; otherwise one of them didn't start.
	started bool
}

// switchBack records that the switch of a recipe to its new build failed,
// so it isn't tried again for the same settings, and puts the build in use
// before back when there is one. The status's builds end as the link
// leads: back on the build before, still on the new one when there is
// none or going back failed before the link moved, or back with a service
// that didn't start on the build before either. It returns the error the
// switch fails with, which says which of these happened.
func (m *Module) switchBack(ctx context.Context, obj *store.Object[RecipeSpec, RecipeStatus], st *RecipeStatus, steps []agent.Step, run stepRunner, a switchAttempt, cause error, now time.Time) error {
	c := obj.Spec.Content()
	title := recipeTitle(c)
	reason := i18n.From(cause).Message
	var failed *i18n.Error
	back := false
	if a.before == nil || a.before.Hash == a.to.Hash {
		st.Active, st.Previous = a.to, a.previous
		failed = ErrNoBuildBefore.Wrap(cause, "what", title, "reason", reason)
	} else {
		slice, _ := switchSlice(steps)
		step := SwitchBuild.Titled("Switch "+title+" back", SwitchBuildInput{
			Link: LinkPath(obj.ID), Runtime: a.before.Recipe.Runtime, Version: a.before.Recipe.Version, Hash: a.before.Hash, Restart: obj.Spec.Restart, Slice: slice,
		})
		_, err := run(context.WithoutCancel(ctx), []agent.Step{step})
		switch {
		case err == nil:
			back = true
			st.Active, st.Previous = a.before, a.previous
			failed = ErrSwitchFailed.Wrap(cause, "what", title, "reason", reason)
			if !a.started {
				failed = ErrStartFailed.Wrap(cause, "what", title, "reason", reason)
			}
		case ErrRestartFailed.Is(err):
			// The link is back, and a service didn't start on that build
			// either.
			st.Active, st.Previous = a.before, a.previous
			failed = ErrSwitchBackFailed.Wrap(cause, "what", title, "reason", reason, "back", i18n.From(err).Message)
		default:
			st.Active, st.Previous = a.to, a.before
			failed = ErrSwitchBackFailed.Wrap(cause, "what", title, "reason", reason, "back", i18n.From(err).Message)
		}
	}
	st.Failed = &SwitchFailure{Hash: a.to.Hash, Generation: obj.Generation, Message: failed.Message, Code: failed.Code, Params: failed.Params, SwitchedBack: back, Time: now}
	if back {
		m.publish(ctx, events.Event{
			Type: "builder.recipe.switched_back", Severity: events.SeverityWarning, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
			Message: failed.Message,
		}, SwitchEvent{Hash: a.to.Hash, Previous: hashOf(st.Active), Reason: reason})
	} else {
		m.publish(ctx, events.Event{
			Type: "builder.recipe.switch_failed", Severity: events.SeverityError, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
			Message: failed.Message,
		}, SwitchEvent{Hash: a.to.Hash, Previous: hashOf(a.before), Reason: reason})
	}
	return failed
}

// switchSlice is the slice the steps' switch restarts services in, which
// switching back keeps.
func switchSlice(steps []agent.Step) (string, bool) {
	for _, s := range steps {
		if s.Op != SwitchBuild.Name() {
			continue
		}
		var in SwitchBuildInput
		if raw, err := json.Marshal(s.Input); err == nil && json.Unmarshal(raw, &in) == nil {
			return in.Slice, true
		}
	}
	return "", false
}

func hashOf(r *BuildRef) string {
	if r == nil {
		return ""
	}
	return r.Hash
}

// linkMoved reports whether applying a recipe changed the build its link
// leads to, or failed to switch it to a new one, from the status before to
// the one after.
func linkMoved(before, after RecipeStatus) bool {
	if hashOf(before.Active) != hashOf(after.Active) {
		return true
	}
	return after.Failed != nil && (before.Failed == nil || !after.Failed.Time.Equal(before.Failed.Time))
}

// SwitchEvent is the data of the events of switching builds.
type SwitchEvent struct {
	Hash     string `json:"hash" doc:"The build switched to, or back from"`
	Previous string `json:"previous,omitempty" doc:"The build in use before, or again"`
	Reason   string `json:"reason,omitempty" doc:"Why a switch was undone"`
}

// ErrChecksTooLong fails a switch whose checks together ran past their
// time.
var ErrChecksTooLong = i18n.Define("builder.checks_too_long", 503, "The checks of the new build took longer than {max} seconds together.")

// check runs a recipe's checks after its link switched, each within its
// own time, which validation bounds, and all of them within maxChecksTime.
func (m *Module) check(ctx context.Context, obj *store.Object[RecipeSpec, RecipeStatus]) error {
	if len(obj.Spec.Checks) == 0 {
		return nil
	}
	svc := m.services()
	if svc == nil {
		return nil
	}
	checker := m.checker
	if checker == nil {
		checker = reconcile.AgentChecker{Agent: svc.Agent}
	}
	ctx, cancel := context.WithTimeout(ctx, maxChecksTime)
	defer cancel()
	for _, c := range obj.Spec.Checks {
		if c.Timeout <= 0 || c.Timeout > maxCheckTimeout {
			c.Timeout = min(reconcile.DefaultCheckTimeout, maxCheckTimeout)
		}
		if err := checker.Check(ctx, obj.Server, c); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ErrChecksTooLong.Wrap(err, "max", int(maxChecksTime.Seconds()))
			}
			return err
		}
	}
	return nil
}

func (r recipeReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Recipe.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	switch req.Action {
	case "rebuild":
		c := obj.Spec.Content()
		p, err := planBuild(c, archOf(req.Facts))
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		cache, _, err := cacheSettings(ctx, req.Read)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		_, memory, _ := cache.buildLimits(1)
		effects := []system.Effect{
			{Type: system.EffectProcess, Action: "compile", Target: buildUnit(p.Hash), MemoryBytes: int64(memory) << 20,
				Detail: recipeTitle(c) + " again, at low priority, in a sandbox without network"},
			{Type: system.EffectFile, Action: "write", Target: p.Prefix, Detail: "replaced by the new build"},
		}
		for _, u := range obj.Spec.Restart {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: u, Detail: "on the new build, once it is ready"})
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: effects}}, nil
	case "rollback":
		prev := obj.Status.Previous
		if prev == nil {
			return reconcile.ActionPlan{}, ErrNothingBefore.New()
		}
		spec := prev.Recipe.Spec()
		spec.Restart, spec.Checks = obj.Spec.Restart, obj.Spec.Checks
		raw, err := json.Marshal(spec)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		return reconcile.ActionPlan{Spec: raw}, nil
	}
	return reconcile.ActionPlan{}, fmt.Errorf("builder: there is no action called %q", req.Action)
}

// RebuildOutput names the build job a rebuild started.
type RebuildOutput struct {
	Job store.ID `json:"job,omitempty" doc:"The build job, whose log is the build's log; empty while the rebuild waits for the builds ahead of it"`
}

// ApplyAction starts the build of a rebuild, or has it wait for a slot; a
// rollback is done by the reconcile its new settings cause.
func (r recipeReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "rebuild" {
		return nil, nil
	}
	obj, err := Recipe.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	b, err := r.m.startBuild(ctx, obj, obj.Spec.Hash(), true)
	if err != nil {
		return nil, err
	}
	err = r.m.updateRecipeStatus(ctx, obj.ID, func(st *RecipeStatus) { st.Build = b })
	return RebuildOutput{Job: b.Job}, err
}
