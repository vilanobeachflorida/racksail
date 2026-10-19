package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// BuildJob is the job type that compiles a recipe on this server. Its log
// is the build's log, followed live from the journal of the build's unit.
const BuildJob = "builder.build"

// buildArgs are a build job's arguments.
type buildArgs struct {
	Recipe store.ID `json:"recipe"`
	Hash   string   `json:"hash"`
	// Replace builds a bundle that is installed again, for a rebuild.
	Replace bool `json:"replace,omitempty"`
}

// BuildResult is what a build job returns.
type BuildResult struct {
	Hash    string `json:"hash" doc:"The recipe hash built"`
	Size    int64  `json:"size,omitempty" doc:"The bundle's size on disk, in bytes"`
	Seconds int64  `json:"seconds,omitempty" doc:"How long the compile took, in seconds"`
	// Superseded says the recipe changed or went before the build began.
	Superseded bool `json:"superseded,omitempty" doc:"Whether the recipe changed or went before the build began, so nothing was built"`
}

// BuildEvent is the data of the events of builds.
type BuildEvent struct {
	Hash    string   `json:"hash" doc:"The recipe hash"`
	Job     store.ID `json:"job,omitempty" doc:"The build job"`
	Seconds int64    `json:"seconds,omitempty" doc:"How long the build took"`
	Reason  string   `json:"reason,omitempty" doc:"Why it failed"`
}

// BuildUser is the step that adds the user builds run as.
func BuildUser() agent.Step {
	return agent.EnsureUser.Titled("Add the user builds run as", agent.EnsureUserInput{
		Name: builderUser, System: true, Locked: true, Home: "/nonexistent", Comment: "Racksail builds",
	})
}

// queueBuild starts a build job for a recipe, as whoever the recipe's
// last change was made by, so they can follow it.
func (m *Module) queueBuild(ctx context.Context, obj *store.Object[RecipeSpec, RecipeStatus], hash string, replace bool) (*jobs.Job, error) {
	svc := m.services()
	if svc == nil {
		return nil, i18n.ErrUnavailable.New("what", "The builder")
	}
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		actor = auth.System("builder")
	}
	title := "Build " + recipeTitle(obj.Spec.Content())
	return svc.Jobs.Enqueue(ctx, BuildJob, buildArgs{Recipe: obj.ID, Hash: hash, Replace: replace},
		jobs.Options{Title: title, Actor: actor, Scope: obj.Scope, Resource: obj.ID})
}

// runBuildJob compiles a recipe: it installs mmdebstrap and makes the build
// root when they aren't there, runs the build while following its journal
// into the job's log, and then switches the recipe to the new build, with
// its checks, as its reconcile would.
func (m *Module) runBuildJob(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	svc := m.services()
	if svc == nil {
		return nil, i18n.ErrUnavailable.New("what", "The builder")
	}
	var args buildArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	obj, err := Recipe.Get(ctx, svc.Store, args.Recipe)
	if store.ErrNotFound.Is(err) || (err == nil && (obj.Deleted() || obj.Spec.Hash() != args.Hash)) {
		r.Log(slog.LevelInfo, "the recipe changed or went before the build began, so there is nothing to build")
		return BuildResult{Hash: args.Hash, Superseded: true}, nil
	}
	if err != nil {
		return nil, err
	}
	m.waitForQueued(ctx, args.Recipe, job.ID)
	c := obj.Spec.Content()
	opts := agent.CallOptions{Owner: obj.ID}
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, opts)
	if err != nil {
		return nil, err
	}
	arch := archOf(facts)
	p, err := planBuild(c, arch)
	if err != nil {
		return nil, err
	}
	cache, _, err := cacheSettings(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	jobsN, memoryMB, minutes := cache.buildLimits(max(facts.CPU.Threads, facts.CPU.Cores))
	deb, _ := Debian(p.Debian)
	started := time.Now().UTC()
	_ = m.updateRecipeStatus(ctx, obj.ID, func(st *RecipeStatus) {
		st.Build = &BuildRun{Hash: args.Hash, Job: job.ID, State: "running", Source: "local", Root: deb.Codename, Started: started}
	})
	m.publish(ctx, events.Event{
		Type: "builder.recipe.build_started", Severity: events.SeverityInfo, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
		Message: "Started building " + recipeTitle(c) + " on this server.",
	}, BuildEvent{Hash: args.Hash, Job: job.ID})
	m.counters.started.Add(1)
	fail := func(err error) (any, error) {
		e := i18n.From(err)
		m.counters.failed.Add(1)
		_ = m.updateRecipeStatus(context.WithoutCancel(ctx), obj.ID, func(st *RecipeStatus) {
			st.Build = &BuildRun{Hash: args.Hash, Job: job.ID, State: "failed", Source: "local", Root: deb.Codename, Started: started,
				Finished: time.Now().UTC(), Message: e.Message, Code: e.Code}
			st.Phase, st.Message, st.Code = store.PhaseFailed, e.Message, e.Code
		})
		m.publish(context.WithoutCancel(ctx), events.Event{
			Type: "builder.recipe.build_failed", Severity: events.SeverityError, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
			Message: "Building " + recipeTitle(c) + " failed: " + e.Message,
		}, BuildEvent{Hash: args.Hash, Job: job.ID, Reason: e.Message})
		return nil, err
	}

	r.Progress(0, 4, "Getting ready to build")
	steps, err := modules.InstallSteps(ctx, svc.Store, m.Manifest(), "mmdebstrap", modules.Install{})
	if err != nil {
		return fail(err)
	}
	steps = append(steps, BuildUser())
	if _, err := agent.Execute(ctx, svc.Agent, steps, opts, func(_ int, s agent.Step) { r.Log(slog.LevelInfo, s.Title) }); err != nil {
		return fail(err)
	}
	r.Progress(1, 4, "Making the Debian "+deb.Version+" build root")
	r.Log(slog.LevelInfo, "making the build root, from snapshot.debian.org as it was on "+snapshotDay(deb.Snapshot)+", unless it is there already")
	root, err := EnsureRoot.Call(ctx, svc.Agent, EnsureRootInput{Debian: deb.Codename, Arch: arch}, opts)
	if err != nil {
		return fail(err)
	}
	if root.Changed {
		r.Log(slog.LevelInfo, "the Debian "+deb.Version+" build root is ready", "root", root.Name)
	}

	r.Progress(2, 4, "Building "+recipeTitle(c))
	in := BuildInput{Recipe: c, Arch: arch, Jobs: jobsN, MemoryMB: memoryMB, Minutes: minutes, Replace: args.Replace}
	result, err := FollowBuild(ctx, svc.Agent, in, opts, m.followEvery(), func(level slog.Level, msg string) { r.Log(level, msg) })
	if err != nil {
		return fail(err)
	}
	m.counters.succeeded.Add(1)
	_ = m.updateRecipeStatus(ctx, obj.ID, func(st *RecipeStatus) {
		st.Build = &BuildRun{Hash: args.Hash, Job: job.ID, State: "succeeded", Source: "local", Root: deb.Codename, Started: started, Finished: time.Now().UTC()}
	})
	m.publish(ctx, events.Event{
		Type: "builder.recipe.built", Severity: events.SeverityInfo, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
		Message: "Built " + recipeTitle(c) + " on this server.",
	}, BuildEvent{Hash: args.Hash, Job: job.ID, Seconds: result.Seconds})

	r.Progress(3, 4, "Switching to the new build")
	if err := m.activate(ctx, obj.ID, args.Hash, args.Replace, r); err != nil {
		return nil, err
	}
	r.Progress(4, 4, "Done")
	return BuildResult{Hash: args.Hash, Size: result.Size, Seconds: result.Seconds}, nil
}

// FollowBuild runs a build and hands each line its unit writes to the
// journal to log while it runs: a build job's log, or the output of
// Racksail's builds workflow.
func FollowBuild(ctx context.Context, client agent.Client, in BuildInput, opts agent.CallOptions, every time.Duration, log func(slog.Level, string)) (BuildOutput, error) {
	p, _ := planBuild(in.Recipe, in.Arch)
	unit := buildUnit(p.Hash)
	type outcome struct {
		out BuildOutput
		err error
	}
	done := make(chan outcome, 1)
	since := time.Now().Add(-time.Second)
	go func() {
		out, err := Build.Call(ctx, client, in, opts)
		done <- outcome{out, err}
	}()
	cursor := ""
	follow := func(ctx context.Context) {
		for {
			q := system.JournalQuery{Units: []string{unit}, Limit: 500}
			if cursor != "" {
				q.After = cursor
			} else {
				q.Since = since
			}
			page, err := agent.ReadJournal.Call(ctx, client, agent.ReadJournalInput{Query: q}, agent.CallOptions{})
			if err != nil || len(page.Entries) == 0 {
				return
			}
			for _, e := range page.Entries {
				level := slog.LevelInfo
				if e.Priority <= 3 {
					level = slog.LevelError
				} else if e.Priority == 4 {
					level = slog.LevelWarn
				}
				log(level, e.Message)
			}
			if page.Cursor == "" || page.Cursor == cursor {
				return
			}
			cursor = page.Cursor
			if len(page.Entries) < q.Limit {
				return
			}
		}
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case o := <-done:
			follow(context.WithoutCancel(ctx))
			return o.out, o.err
		case <-tick.C:
			follow(ctx)
		}
	}
}

func (m *Module) followEvery() time.Duration {
	if m.follow > 0 {
		return m.follow
	}
	return time.Second
}

// activate switches a recipe to the build of hash once it is installed:
// the reconcile its build job stands in for. A rebuild restarts what runs
// on the recipe, since its bundle was replaced in place.
func (m *Module) activate(ctx context.Context, id store.ID, hash string, replaced bool, r jobs.Reporter) error {
	svc := m.services()
	obj, err := Recipe.Get(ctx, svc.Store, id)
	if store.ErrNotFound.Is(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if obj.Deleted() || obj.Spec.Hash() != hash {
		r.Log(slog.LevelInfo, "the recipe changed while it was built; its next reconcile switches to what it asks for now")
		return nil
	}
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{Owner: id})
	if err != nil {
		return err
	}
	cache, _, err := cacheSettings(ctx, svc.Store)
	if err != nil {
		return err
	}
	run := func(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error) {
		return agent.Execute(ctx, svc.Agent, steps, agent.CallOptions{Owner: id}, func(_ int, s agent.Step) { r.Log(slog.LevelInfo, s.Title) })
	}
	st, applyErr := m.applyRecipe(ctx, obj, m.recipeSteps(obj, archOf(facts), cache), run, false)
	if replaced && applyErr == nil && st.Active != nil && st.Active.Hash == hash {
		for _, u := range obj.Spec.Restart {
			if _, err := agent.RestartUnit.Call(ctx, svc.Agent, agent.UnitInput{Name: u}, agent.CallOptions{Owner: id}); err != nil && !errors.Is(err, system.ErrNotFound) {
				r.Log(slog.LevelWarn, "restarting "+u+" on the rebuilt bundle", "error", err.Error())
			}
		}
	}
	if err := m.writeStatus(ctx, Recipe.Name(), id, st); err != nil {
		return err
	}
	if applyErr != nil {
		return applyErr
	}
	r.Log(slog.LevelInfo, fmt.Sprintf("%s runs on the new build", recipeTitle(obj.Spec.Content())))
	return nil
}

// waitForQueued waits until the recipe's status names the build job, as
// the reconcile or the action that queued it writes once it returns, so
// what the job records always comes after. It gives up after a while, as
// when the status was written by something else meanwhile.
func (m *Module) waitForQueued(ctx context.Context, id, job store.ID) {
	svc := m.services()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		obj, err := Recipe.Get(ctx, svc.Store, id)
		if err != nil || (obj.Status.Build != nil && obj.Status.Build.Job == job) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// buildEnded marks a build job that ended without its handler saying how,
// as one canceled before it ran or that the panel stopped under, as
// failed in its recipe's status.
func (m *Module) buildEnded(ctx context.Context, job *jobs.Job) {
	if job.State != jobs.StateCanceled && job.State != jobs.StateFailed {
		return
	}
	var args buildArgs
	if json.Unmarshal(job.Args, &args) != nil || args.Recipe == "" {
		return
	}
	msg := "The build stopped before it finished."
	if job.Error != nil && job.Error.Message != "" {
		msg = job.Error.Message
	}
	_ = m.updateRecipeStatus(context.WithoutCancel(ctx), args.Recipe, func(st *RecipeStatus) {
		if st.Build == nil || st.Build.Job != job.ID || st.Build.State == "failed" {
			return
		}
		st.Build.State, st.Build.Message, st.Build.Finished = "failed", msg, time.Now().UTC()
		st.Phase, st.Message = store.PhaseFailed, msg
	})
}
