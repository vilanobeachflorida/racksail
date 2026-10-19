package builder

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Errors of switching builds.
var (
	ErrSwitchFailed  = i18n.Define("builder.switch_failed", 503, "The new build of {what} didn't pass its checks, so the build in use before is back: {reason}.")
	ErrNothingBefore = i18n.Define("builder.nothing_before", 409, "There is no build before this one to go back to.")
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

// recipeSteps are the steps that put a recipe's build in place: install it
// and point the link at it. A switch whose checks failed isn't tried again
// for the same settings.
func (m *Module) recipeSteps(obj *store.Object[RecipeSpec, RecipeStatus], arch string, cache CacheSpec) []agent.Step {
	c := obj.Spec.Content()
	hash := c.Hash()
	steps := []agent.Step{InstallBundle.Titled("Install the build of "+recipeTitle(c), InstallBundleInput{Recipe: c, Arch: arch, Registry: cache.registry(), TrustedRoot: m.trustedRoot})}
	if f := obj.Status.Failed; f != nil && f.Hash == hash && f.Generation == obj.Generation {
		return steps
	}
	return append(steps, SwitchBuild.Titled("Switch "+recipeTitle(c)+" to its build", SwitchBuildInput{
		Link: LinkPath(obj.ID), Runtime: c.Runtime, Version: c.Version, Hash: hash, Restart: obj.Spec.Restart,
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
	plan := reconcile.Plan{Steps: r.m.recipeSteps(obj, archOf(req.Facts), cache)}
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
	return r.m.applyRecipe(ctx, obj, plan.Steps, ex.Run, true)
}

// Concurrency lets a few recipes install at once; builds themselves run as
// jobs.
func (r recipeReconciler) Concurrency() int { return 2 }

// stepRunner runs steps for a recipe: a reconcile's executor, or the agent
// directly for a build job.
type stepRunner func(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error)

// applyRecipe runs a recipe's steps and works out its status: when the
// build has to be compiled it starts a build job, unless one is running;
// when the link switched it runs the recipe's checks and switches back
// when one fails. queue says a build may be queued from here.
func (m *Module) applyRecipe(ctx context.Context, obj *store.Object[RecipeSpec, RecipeStatus], steps []agent.Step, run stepRunner, queue bool) (RecipeStatus, error) {
	st := obj.Status
	now := time.Now().UTC()
	c := obj.Spec.Content()
	hash := c.Hash()
	rel, _ := LookupRelease(c.Runtime, c.Version)
	st.ObservedGeneration = obj.Generation
	st.Hash, st.Path, st.Link, st.EOL = hash, BundlePath(c.Runtime, c.Version, hash), LinkPath(obj.ID), rel.EndOfLife
	if len(steps) > 0 {
		var in InstallBundleInput
		if raw, err := json.Marshal(steps[0].Input); err == nil {
			_ = json.Unmarshal(raw, &in)
		}
		st.Arch = in.Arch
	}
	fail := func(err error, reason string) (RecipeStatus, error) {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code = store.PhaseFailed, e.Message, e.Code
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: reason, Message: e.Message, Code: e.Code, ObservedGeneration: obj.Generation}, now)
		return st, err
	}
	results, err := run(ctx, steps)
	if err != nil {
		return fail(err, "ApplyFailed")
	}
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
	if install.State == BundleBuild {
		if !m.buildRunning(ctx, st.Build, hash) {
			if !queue {
				return fail(fmt.Errorf("builder: the build of %s isn't installed", shortHash(hash)), "ApplyFailed")
			}
			job, err := m.queueBuild(ctx, obj, hash, false)
			if err != nil {
				return fail(err, "ApplyFailed")
			}
			deb, _ := Debian(rel.Debian)
			st.Build = &BuildRun{Hash: hash, Job: job.ID, State: "queued", Source: "local", Root: deb.Codename}
		}
		msg := fmt.Sprintf("Compiling %s on this server; it switches to the new build when it's done.", recipeTitle(c))
		if st.Active == nil {
			msg = fmt.Sprintf("Compiling %s on this server.", recipeTitle(c))
		}
		st.Phase, st.Message, st.Code = store.PhasePending, msg, ""
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "Building", Message: msg, ObservedGeneration: obj.Generation}, now)
		return st, nil
	}
	if install.State == BundleInstalled {
		st.Build = &BuildRun{Hash: hash, State: "succeeded", Source: install.Source, Started: now, Finished: now}
	}
	if sw != nil && sw.Changed {
		before := st.Active
		st.Active = &BuildRef{Hash: hash, Path: st.Path, Source: install.Source, Size: install.Size, Since: now, Recipe: c}
		if before != nil && before.Hash != hash {
			st.Previous = before
		}
		if err := m.check(ctx, obj); err != nil {
			e := i18n.From(err)
			st.Failed = &SwitchFailure{Hash: hash, Generation: obj.Generation, Message: e.Message, Code: e.Code, Time: now}
			if before != nil && before.Hash != hash {
				back := SwitchBuild.Titled("Switch "+recipeTitle(c)+" back", SwitchBuildInput{
					Link: LinkPath(obj.ID), Runtime: before.Recipe.Runtime, Version: before.Recipe.Version, Hash: before.Hash, Restart: obj.Spec.Restart,
				})
				if _, berr := run(context.WithoutCancel(ctx), []agent.Step{back}); berr == nil {
					st.Active, st.Previous = before, nil
				}
			}
			m.publish(ctx, events.Event{
				Type: "builder.recipe.switched_back", Severity: events.SeverityWarning, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
				Message: fmt.Sprintf("The new build of %s didn't pass its checks, so the build in use before is back.", recipeTitle(c)),
			}, SwitchEvent{Hash: hash, Previous: hashOf(st.Active), Reason: e.Message})
			return fail(ErrSwitchFailed.Wrap(err, "what", recipeTitle(c), "reason", e.Message), "SwitchFailed")
		}
		st.Failed = nil
		m.publish(ctx, events.Event{
			Type: "builder.recipe.switched", Severity: events.SeverityInfo, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
			Message: fmt.Sprintf("%s switched to a new build.", recipeTitle(c)),
		}, SwitchEvent{Hash: hash, Previous: hashOf(st.Previous)})
	} else if sw != nil && !sw.Pending && (st.Active == nil || st.Active.Hash != hash) {
		st.Active = &BuildRef{Hash: hash, Path: st.Path, Source: install.Source, Size: install.Size, Since: now, Recipe: c}
	}
	if f := st.Failed; f != nil && f.Hash == hash && f.Generation == obj.Generation {
		st.Phase, st.Message, st.Code = store.PhaseDegraded, f.Message, f.Code
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "SwitchFailed", Message: f.Message, Code: f.Code, ObservedGeneration: obj.Generation}, now)
		return st, nil
	}
	if st.Active != nil && install.Size > 0 && st.Active.Hash == hash {
		st.Active.Size = install.Size
	}
	st.Phase, st.Message, st.Code = store.PhaseReady, "", ""
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, now)
	return st, nil
}

func hashOf(r *BuildRef) string {
	if r == nil {
		return ""
	}
	return r.Hash
}

// SwitchEvent is the data of the events of switching builds.
type SwitchEvent struct {
	Hash     string `json:"hash" doc:"The build switched to, or back from"`
	Previous string `json:"previous,omitempty" doc:"The build in use before, or again"`
	Reason   string `json:"reason,omitempty" doc:"Why a switch was undone"`
}

// check runs a recipe's checks after its link switched.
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
	for _, c := range obj.Spec.Checks {
		if err := checker.Check(ctx, obj.Server, c); err != nil {
			return err
		}
	}
	return nil
}

// buildRunning reports whether a build job of the hash is queued or
// running.
func (m *Module) buildRunning(ctx context.Context, b *BuildRun, hash string) bool {
	if b == nil || b.Hash != hash || b.Job == "" || (b.State != "queued" && b.State != "running") {
		return false
	}
	svc := m.services()
	if svc == nil {
		return false
	}
	job, err := svc.Jobs.Get(ctx, b.Job)
	if err != nil {
		return false
	}
	return job.State == jobs.StateQueued || job.State == jobs.StateRunning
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
		return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{
			{Type: system.EffectProcess, Action: "compile", Target: buildUnit(p.Hash), MemoryBytes: int64(memory) << 20,
				Detail: recipeTitle(c) + " again, at low priority, in a sandbox without network"},
			{Type: system.EffectFile, Action: "write", Target: p.Prefix, Detail: "replaced by the new build"},
		}}}, nil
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
	Job store.ID `json:"job" doc:"The build job, whose log is the build's log"`
}

// ApplyAction starts the build job of a rebuild; a rollback is done by the
// reconcile its new settings cause.
func (r recipeReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "rebuild" {
		return nil, nil
	}
	obj, err := Recipe.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	hash := obj.Spec.Hash()
	job, err := r.m.queueBuild(ctx, obj, hash, true)
	if err != nil {
		return nil, err
	}
	rel, _ := LookupRelease(obj.Spec.Runtime, obj.Spec.Content().Version)
	deb, _ := Debian(rel.Debian)
	err = r.m.updateRecipeStatus(ctx, obj.ID, func(st *RecipeStatus) {
		st.Build = &BuildRun{Hash: hash, Job: job.ID, State: "queued", Source: "local", Root: deb.Codename}
	})
	return RebuildOutput{Job: job.ID}, err
}
