package builder

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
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
	// Recipe is the recipe the build was started for; every recipe with
	// the hash shares it.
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
	// Superseded says no recipe asked for the hash any more when the build
	// began.
	Superseded bool `json:"superseded,omitempty" doc:"Whether no recipe asked for the build any more when it began, so nothing was built"`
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

// queueBuild starts a build job for a recipe's hash as the actor in ctx,
// so whoever asked for it, as by rebuilding, can follow it; a build a
// reconcile starts runs as the builder itself.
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

// wanted returns what a build job builds, from the recipe it was started
// for or, when that one changed or went, from another that asks for the
// hash; ok is false when none does.
func (m *Module) wanted(ctx context.Context, args buildArgs) (*store.Object[RecipeSpec, RecipeStatus], bool, error) {
	svc := m.services()
	obj, err := Recipe.Get(ctx, svc.Store, args.Recipe)
	switch {
	case err == nil && !obj.Deleted() && obj.Spec.Hash() == args.Hash:
		return obj, true, nil
	case err != nil && !store.ErrNotFound.Is(err):
		return nil, false, err
	}
	var found *store.Object[RecipeSpec, RecipeStatus]
	err = eachRecipe(ctx, svc.Store, func(o *store.Object[RecipeSpec, RecipeStatus]) {
		if found == nil && o.Spec.Hash() == args.Hash {
			found = o
		}
	})
	return found, found != nil, err
}

// runBuildJob compiles a recipe's hash for every recipe that asks for it:
// it installs mmdebstrap and adds the build user when they aren't there,
// makes the build root unless it is there, runs the build while following
// its journal into the job's log, and then switches each recipe of the
// hash to the new build, with its checks, as its reconcile would.
func (m *Module) runBuildJob(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	svc := m.services()
	if svc == nil {
		return nil, i18n.ErrUnavailable.New("what", "The builder")
	}
	var args buildArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	obj, ok, err := m.wanted(ctx, args)
	if err != nil {
		return nil, err
	}
	if !ok {
		r.Log(slog.LevelInfo, "no recipe asks for this build any more, so there is nothing to build")
		return BuildResult{Hash: args.Hash, Superseded: true}, nil
	}
	m.waitForQueued(ctx, job.ID)
	c := obj.Spec.Content()
	opts := agent.CallOptions{Owner: args.Recipe}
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
	m.markBuilds(ctx, job.ID, func(st *RecipeStatus) {
		st.Build.State, st.Build.Started, st.Build.Source, st.Build.Root = BuildRunning, started, "local", deb.Codename
	})
	m.publish(ctx, events.Event{
		Type: "builder.recipe.build_started", Severity: events.SeverityInfo, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
		Message: "Started building " + recipeTitle(c) + " on this server.",
	}, BuildEvent{Hash: args.Hash, Job: job.ID})
	m.counters.started.Add(1)
	fail := func(err error) (any, error) {
		if stopped := jobs.Stopped(ctx); stopped != nil && !i18n.ErrTimeout.Is(stopped) {
			// A build canceled or stopped with the panel isn't a failure of
			// the recipe's: buildEnded says what happens to it.
			return nil, stopped
		}
		e := i18n.From(err)
		m.counters.failed.Add(1)
		m.markBuilds(context.WithoutCancel(ctx), job.ID, func(st *RecipeStatus) {
			st.Build.State, st.Build.Finished, st.Build.Message, st.Build.Code, st.Build.Params = BuildFailed, time.Now().UTC(), e.Message, e.Code, e.Params
			st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		})
		m.publish(context.WithoutCancel(ctx), events.Event{
			Type: "builder.recipe.build_failed", Severity: events.SeverityError, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
			Message: "Building " + recipeTitle(c) + " failed: " + e.Message,
		}, BuildEvent{Hash: args.Hash, Job: job.ID, Reason: e.Message})
		return nil, err
	}

	r.Progress(0, 4, "Getting ready to build")
	if err := m.prepare(ctx, svc, opts, r, !p.Binary); err != nil {
		return fail(err)
	}
	if p.Binary {
		// Upstream's own build is unpacked without a build root.
		r.Progress(1, 4, "Unpacking "+recipeTitle(c)+" as its project builds it")
	} else {
		r.Progress(1, 4, "Making the Debian "+deb.Version+" build root")
		r.Log(slog.LevelInfo, "making the build root, from snapshot.debian.org as it was on "+snapshotDay(deb.Snapshot)+", unless it is there already")
		// Builds that need the same root wait for the one that makes it.
		unlock, err := m.rootLocks.lock(ctx, p.Root)
		if err != nil {
			return fail(err)
		}
		root, err := EnsureRoot.Call(ctx, svc.Agent, EnsureRootInput{Debian: deb.Codename, Arch: arch}, opts)
		unlock()
		if err != nil {
			if root.Log != "" {
				r.Log(slog.LevelError, root.Log)
			}
			return fail(err)
		}
		if root.Changed {
			r.Log(slog.LevelInfo, "the Debian "+deb.Version+" build root is ready", "root", root.Name)
		}
	}

	r.Progress(2, 4, "Building "+recipeTitle(c))
	in := BuildInput{Recipe: c, Arch: arch, Jobs: jobsN, MemoryMB: memoryMB, Minutes: minutes, Replace: args.Replace}
	result, err := FollowBuild(ctx, svc.Agent, in, opts, m.followEvery(), func(level slog.Level, msg string) { r.Log(level, msg) })
	if err != nil {
		return fail(err)
	}
	m.counters.succeeded.Add(1)
	finished := time.Now().UTC()
	m.markBuilds(ctx, job.ID, func(st *RecipeStatus) {
		st.Build.State, st.Build.Finished, st.Build.Message, st.Build.Code, st.Build.Params = BuildSucceeded, finished, "", "", nil
	})
	m.publish(ctx, events.Event{
		Type: "builder.recipe.built", Severity: events.SeverityInfo, Subject: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
		Message: "Built " + recipeTitle(c) + " on this server.",
	}, BuildEvent{Hash: args.Hash, Job: job.ID, Seconds: result.Seconds})

	r.Progress(3, 4, "Switching to the new build")
	if err := m.activateHash(ctx, job.ID, obj.ID, args, r); err != nil {
		return nil, err
	}
	r.Progress(4, 4, "Done")
	return BuildResult{Hash: args.Hash, Size: result.Size, Seconds: result.Seconds}, nil
}

// prepare adds the user builds run as and, for builds in a build root,
// installs mmdebstrap, one build at a time, so two builds never make the
// user at once.
func (m *Module) prepare(ctx context.Context, svc *modules.Services, opts agent.CallOptions, r jobs.Reporter, root bool) error {
	m.prepMu.Lock()
	defer m.prepMu.Unlock()
	var steps []agent.Step
	if root {
		install, err := modules.InstallSteps(ctx, svc.Store, m.Manifest(), "mmdebstrap", modules.Install{})
		if err != nil {
			return err
		}
		steps = install
	}
	steps = append(steps, BuildUser())
	log := func(_ int, s agent.Step) { r.Log(slog.LevelInfo, s.Title) }
	_, err := agent.Execute(ctx, svc.Agent, steps, opts, log)
	if agent.ErrConflict.Is(err) {
		// Something else made the user meanwhile; asking again finds it.
		_, err = agent.Execute(ctx, svc.Agent, steps, opts, log)
	}
	return err
}

// markBuilds changes the status of every recipe whose build the job is.
func (m *Module) markBuilds(ctx context.Context, job store.ID, change func(*RecipeStatus)) {
	svc := m.services()
	var ids []store.ID
	err := eachRecipe(ctx, svc.Store, func(o *store.Object[RecipeSpec, RecipeStatus]) {
		if o.Status.Build != nil && o.Status.Build.Job == job {
			ids = append(ids, o.ID)
		}
	})
	if err != nil && svc.Log != nil {
		svc.Log.Warn("listing the recipes of a build", "job", job, "error", err)
	}
	for _, id := range ids {
		err := m.updateRecipeStatus(ctx, id, func(st *RecipeStatus) {
			if st.Build != nil && st.Build.Job == job {
				change(st)
			}
		})
		if err != nil && svc.Log != nil {
			svc.Log.Warn("recording how a build went", "recipe", id, "error", err)
		}
	}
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

// activateHash switches every recipe that asks for the hash to its new
// build. What happens to the recipe the job was started for is the job's
// outcome, in its log; the others are recorded in their own statuses.
func (m *Module) activateHash(ctx context.Context, job, own store.ID, args buildArgs, r jobs.Reporter) error {
	svc := m.services()
	var ids []store.ID
	if err := eachRecipe(ctx, svc.Store, func(o *store.Object[RecipeSpec, RecipeStatus]) {
		if o.ID != own && o.Spec.Hash() == args.Hash {
			ids = append(ids, o.ID)
		}
	}); err != nil {
		return err
	}
	err := m.activate(ctx, job, own, args.Hash, args.Replace, false, func(level slog.Level, msg string) { r.Log(level, msg) })
	bg := auth.WithActor(context.WithoutCancel(ctx), auth.System("builder"))
	for _, id := range ids {
		quiet := func(level slog.Level, msg string) {
			if level >= slog.LevelWarn && svc.Log != nil {
				svc.Log.Warn(msg, "recipe", id)
			}
		}
		if err := m.activate(bg, job, id, args.Hash, args.Replace, false, quiet); err != nil && svc.Log != nil {
			svc.Log.Warn("switching a recipe to the build it shares", "recipe", id, "error", err)
		}
	}
	return err
}

// activate switches a recipe to the build of hash once it is installed:
// the reconcile its build job stands in for. A rebuild restarts what runs
// on the recipe although its link stays, since its bundle was replaced in
// place; the agent restarts only what may run on the recipe. queue lets a
// build of the hash start when it isn't installed, as for a recipe that
// joined a job which then found nothing to build.
func (m *Module) activate(ctx context.Context, job, id store.ID, hash string, replaced, queue bool, log func(slog.Level, string)) error {
	svc := m.services()
	unlock, err := m.recipeLocks.lock(ctx, string(id))
	if err != nil {
		return err
	}
	defer unlock()
	obj, err := Recipe.Get(ctx, svc.Store, id)
	if store.ErrNotFound.Is(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if obj.Deleted() || obj.Spec.Hash() != hash {
		log(slog.LevelInfo, "the recipe changed while it was built; its next reconcile switches to what it asks for now")
		return nil
	}
	if b := obj.Status.Build; b != nil && b.Job == job && b.pending() {
		// The recipe recorded that it shares the build after the job
		// recorded that the build succeeded. The job runs until it has
		// switched every recipe of the hash, so working the status out
		// would take the build to be running still.
		b.State, b.Finished, b.Message, b.Code, b.Params = BuildSucceeded, time.Now().UTC(), "", "", nil
	}
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{Owner: id})
	if err != nil {
		return err
	}
	cache, _, err := cacheSettings(ctx, svc.Store)
	if err != nil {
		return err
	}
	slice, err := sliceOf(ctx, svc.Store, obj.Scope)
	if err != nil {
		return err
	}
	run := func(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error) {
		return agent.Execute(ctx, svc.Agent, steps, agent.CallOptions{Owner: id}, func(_ int, s agent.Step) { log(slog.LevelInfo, s.Title) })
	}
	st, applyErr := m.applyRecipe(ctx, obj, m.recipeSteps(obj, archOf(facts), cache, slice, replaced), run, queue)
	werr := m.writeStatus(ctx, Recipe.Name(), id, st)
	if linkMoved(obj.Status, st) {
		m.ownerMoved(obj)
	}
	if werr != nil {
		return werr
	}
	if applyErr != nil {
		return applyErr
	}
	log(slog.LevelInfo, fmt.Sprintf("%s runs on the new build", recipeTitle(obj.Spec.Content())))
	return nil
}

// waitForQueued waits until a recipe's status names the build job, as the
// reconcile or the action that queued it writes once it returns, so what
// the job records always comes after. It gives up after a while, as when
// the status was written by something else meanwhile.
func (m *Module) waitForQueued(ctx context.Context, job store.ID) {
	svc := m.services()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		named := false
		err := eachRecipe(ctx, svc.Store, func(o *store.Object[RecipeSpec, RecipeStatus]) {
			named = named || (o.Status.Build != nil && o.Status.Build.Job == job)
		})
		if err != nil || named {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// buildEnded records how a build job that ended without its handler
// saying so went in the statuses of its recipes, and starts the builds
// that wait for the slot it frees. A build the panel stopped under, or the
// module as it was turned off, is queued again, which the recipe's next
// reconcile starts; one someone canceled stays canceled until the recipe
// is rebuilt or changed; any other ended failed. A build that succeeded
// switches the recipes that joined it too late for its handler.
func (m *Module) buildEnded(ctx context.Context, job *jobs.Job) {
	if job.State == jobs.StateSucceeded {
		m.switchLateJoiners(context.WithoutCancel(ctx), job)
	}
	if job.State == jobs.StateCanceled || job.State == jobs.StateFailed {
		ctx := context.WithoutCancel(ctx)
		var code i18n.Code
		if job.Error != nil {
			code = job.Error.Code
		}
		restart := m.stopping.Load() || code == jobs.ErrInterrupted.Code
		// Build jobs are titled Build and what they build.
		what := strings.TrimPrefix(job.Title, "Build ")
		e := i18n.From(ErrBuildFailed.New("what", what, "reason", "it stopped before it finished"))
		switch {
		case restart:
		case job.State == jobs.StateCanceled || code == i18n.ErrCanceled.Code:
			e = i18n.From(ErrBuildCanceled.New("what", what))
		case job.Error != nil && job.Error.Message != "":
			e.Message, e.Code, e.Params = job.Error.Message, job.Error.Code, job.Error.Params
		}
		now := time.Now().UTC()
		m.markBuilds(ctx, job.ID, func(st *RecipeStatus) {
			if !st.Build.pending() {
				return
			}
			if restart {
				// No job builds the hash now, so the recipe's next
				// reconcile starts a new one.
				st.Build.State, st.Build.Started = BuildQueued, time.Time{}
				st.Phase, st.Message, st.Code, st.Params = store.PhasePending, "The build stopped with the panel or the builder and starts again.", "", nil
				return
			}
			st.Build.State, st.Build.Message, st.Build.Code, st.Build.Params, st.Build.Finished = BuildFailed, e.Message, e.Code, e.Params, now
			st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		})
	}
	m.kick(context.WithoutCancel(ctx))
}

// switchLateJoiners switches the recipes whose status still says they wait
// for a build job that succeeded: those that joined it after it recorded
// the build as done, or whose reconcile wrote that it joined after the job
// switched them. Their statuses would otherwise say they are building until
// their next reconcile. A job that found no recipe asking for its hash
// built nothing, so the recipes that joined it meanwhile start a build.
func (m *Module) switchLateJoiners(ctx context.Context, job *jobs.Job) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	var args buildArgs
	if err := json.Unmarshal(job.Args, &args); err != nil || !ValidHash(args.Hash) {
		return
	}
	var ids []store.ID
	err := eachRecipe(ctx, svc.Store, func(o *store.Object[RecipeSpec, RecipeStatus]) {
		if b := o.Status.Build; b.pending() && b.Job == job.ID && b.Hash == args.Hash {
			ids = append(ids, o.ID)
		}
	})
	if err != nil && svc.Log != nil {
		svc.Log.Warn("listing the recipes of a build", "job", job.ID, "error", err)
	}
	bg := auth.WithActor(ctx, auth.System("builder"))
	for _, id := range ids {
		quiet := func(level slog.Level, msg string) {
			if level >= slog.LevelWarn && svc.Log != nil {
				svc.Log.Warn(msg, "recipe", id)
			}
		}
		if err := m.activate(bg, job.ID, id, args.Hash, args.Replace, true, quiet); err != nil && svc.Log != nil {
			svc.Log.Warn("switching a recipe to the build it joined", "recipe", id, "error", err)
		}
	}
}
