package builder

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// settleBuilds waits until no build runs or waits, starting the waiting
// ones as a build that ends does, and until no recipe's status says it
// builds, which the end of a job records after the job is done.
func settleBuilds(t *testing.T, e *modulestest.Env, m *Module) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		e.Settle(t)
		m.kick(ctx)
		waiting, err := m.waitingRecipes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pending, _, err := m.pendingBuilds(ctx)
		if err != nil {
			t.Fatal(err)
		}
		building := 0
		err = eachRecipe(ctx, e.Store, func(o *store.Object[RecipeSpec, RecipeStatus]) {
			if o.Status.Build.pending() {
				building++
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(waiting) == 0 && len(pending) == 0 && building == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("builds still wait")
}

func buildJobs(t *testing.T, e *modulestest.Env) []*jobs.Job {
	t.Helper()
	list, _, err := e.Queue.List(context.Background(), jobs.Filter{Type: BuildJob, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// createRecipes makes recipes in one change set, and returns once it is
// applied, while their builds may still run.
func createRecipes(t *testing.T, e *modulestest.Env, scope store.Scope, specs ...RecipeSpec) []store.ID {
	t.Helper()
	var ids []store.ID
	var changes []changeset.Change
	for _, s := range specs {
		id := store.NewID(Recipe.Info().Prefix)
		ids = append(ids, id)
		changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Recipe.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, s)})
	}
	cs, err := e.Submit(t, changeset.Request{Title: "Build", Changes: changes})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("making the recipes: %v, %+v", err, cs)
	}
	return ids
}

func setSlots(t *testing.T, e *modulestest.Env, n int) {
	t.Helper()
	spec := DefaultCacheSpec()
	spec.BuildsAtOnce = n
	e.MustApply(t, changeset.Request{Title: "Builds at once", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Cache.Name(), ID: store.NewID(Cache.Info().Prefix), Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}})
	e.Settle(t)
}

// Recipes with one hash share one build: one job compiles it and every
// recipe of the hash switches to it.
func TestRecipesWithOneHashShareABuild(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	spec := RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "intl"}}}
	ids := createRecipes(t, e, store.ServerScope(), spec, spec)
	ids = append(ids, createRecipes(t, e, e.Account(t), spec)...)
	settleBuilds(t, e, m)
	if n := len(buildJobs(t, e)); n != 1 {
		t.Fatalf("%d builds of one hash", n)
	}
	for _, id := range ids {
		obj := getRecipe(t, e, id)
		// The last recipe found the build installed already.
		if obj.Status.Phase != store.PhaseReady || obj.Status.Active == nil || (obj.Status.Build != nil && obj.Status.Build.State != BuildSucceeded) {
			t.Errorf("%s: %+v", id, obj.Status)
		}
		if linkTarget(t, e, id) != obj.Status.Path {
			t.Errorf("%s links to %q", id, linkTarget(t, e, id))
		}
	}
}

// startingQueue has one build job, which it lists as queued until it has
// listed jobs once, and as running after, as when the job starts between
// two lists.
type startingQueue struct {
	jobs.Queue
	mu     sync.Mutex
	job    jobs.Job
	listed bool
}

func (q *startingQueue) List(_ context.Context, f jobs.Filter) ([]*jobs.Job, string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := q.job
	j.State = jobs.StateQueued
	if q.listed {
		j.State = jobs.StateRunning
	}
	q.listed = true
	if f.State != j.State {
		return nil, "", nil
	}
	return []*jobs.Job{&j}, "", nil
}

// A build job that starts while the build jobs are listed is found all the
// same, and counted once, so a recipe of its hash shares it rather than
// start another.
func TestBuildsThatStartWhileListedAreFound(t *testing.T) {
	m := newModule()
	hash := RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "intl"}}}.Hash()
	m.svc = &modules.Services{Jobs: &startingQueue{job: jobs.Job{
		ID: store.NewID(store.PrefixJob), Type: BuildJob, Args: modulestest.JSON(t, buildArgs{Hash: hash}),
	}}}
	byHash, n, err := m.pendingBuilds(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if j := byHash[hash]; n != 1 || j == nil || j.State != jobs.StateRunning {
		t.Errorf("%d builds pending, the one of the hash %+v", n, j)
	}
}

// heldChecker holds every check until its gate opens, telling when one
// starts.
type heldChecker struct {
	started chan<- struct{}
	gate    <-chan struct{}
}

func (c heldChecker) Check(ctx context.Context, _ store.ID, _ reconcile.HealthCheck) error {
	select {
	case c.started <- struct{}{}:
	default:
	}
	select {
	case <-c.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// holdChecks makes recipes' checks wait until released, telling when one
// starts.
func holdChecks(m *Module) (started chan struct{}, release func()) {
	started = make(chan struct{}, 1)
	gate := make(chan struct{})
	var once sync.Once
	m.checker = heldChecker{started: started, gate: gate}
	return started, func() { once.Do(func() { close(gate) }) }
}

// A recipe may record that it shares a build only once the job recorded
// that the build succeeded, as when its reconcile found the build running
// a moment before. The job switching the recipes of the hash records it
// for that recipe too, rather than leave its build running once the job
// is done.
func TestRecipesThatShareABuildLateHearItSucceeded(t *testing.T) {
	ctx := context.Background()
	m := newModule()
	checking, releaseChecks := holdChecks(m)
	defer releaseChecks()
	e := newEnv(t, m)
	building, releaseBuilds := holdBuilds(e)
	defer releaseBuilds()
	spec := RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "intl"}}}
	// The checks of the recipe the build was started for hold the job as
	// it switches that recipe, before the one that shares the build.
	checked := spec
	checked.Checks = []reconcile.HealthCheck{{Name: "site", Type: reconcile.CheckHTTP, Target: "http://127.0.0.1:1/"}}
	createRecipes(t, e, store.ServerScope(), checked)
	select {
	case <-building:
	case <-time.After(20 * time.Second):
		t.Fatal("the build didn't start")
	}
	id := createRecipes(t, e, store.ServerScope(), spec)[0]
	releaseBuilds()
	select {
	case <-checking:
	case <-time.After(20 * time.Second):
		t.Fatal("the build didn't switch the recipe it was started for")
	}
	// The recipe that shares the build records it only now.
	err := m.updateRecipeStatus(ctx, id, func(st *RecipeStatus) {
		if st.Build != nil {
			st.Build.State, st.Build.Finished = BuildRunning, time.Time{}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	releaseChecks()
	settleBuilds(t, e, m)
	if n := len(buildJobs(t, e)); n != 1 {
		t.Fatalf("%d builds of one hash", n)
	}
	obj := getRecipe(t, e, id)
	if obj.Status.Phase != store.PhaseReady || obj.Status.Active == nil || obj.Status.Build == nil || obj.Status.Build.State != BuildSucceeded {
		t.Errorf("status: %+v, build %+v", obj.Status, obj.Status.Build)
	}
}

// A recipe that joins a build after the job recorded it done, so the job
// switched it without saying the build ended, or whose join was recorded
// after the job switched it, is switched once the job ends. A recipe that
// waits for another job is left to it.
func TestLateJoinersSwitchWhenTheirBuildEnds(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	ctx := context.Background()
	spec := RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "intl"}}}
	hash := spec.Hash()
	createRecipes(t, e, store.ServerScope(), spec)
	settleBuilds(t, e, m)
	list := buildJobs(t, e)
	if len(list) != 1 || list[0].State != jobs.StateSucceeded {
		t.Fatalf("builds: %+v", list)
	}
	job := list[0]
	ids := createRecipes(t, e, store.ServerScope(), spec, spec, spec)
	settleBuilds(t, e, m)
	switched, unswitched, other := ids[0], ids[1], ids[2]
	joined := func(st *RecipeStatus, job store.ID) {
		st.Build = &BuildRun{Hash: hash, Job: job, State: BuildRunning, Source: "local", Generation: 1, Asked: time.Now().UTC(), Started: time.Now().UTC()}
	}
	forge := func(id store.ID, change func(*RecipeStatus)) {
		t.Helper()
		if err := m.updateRecipeStatus(ctx, id, change); err != nil {
			t.Fatal(err)
		}
	}
	forge(switched, func(st *RecipeStatus) { joined(st, job.ID) })
	forge(unswitched, func(st *RecipeStatus) {
		joined(st, job.ID)
		st.Active, st.Phase, st.Message = nil, store.PhasePending, "Compiling PHP 8.3 on this server."
	})
	forge(other, func(st *RecipeStatus) { joined(st, "job_01aaaaaaaaaaaaaaaaaaaaaaaa") })

	m.buildEnded(ctx, job)
	for _, id := range []store.ID{switched, unswitched} {
		obj := getRecipe(t, e, id)
		if b := obj.Status.Build; b == nil || b.State != BuildSucceeded || b.Finished.IsZero() {
			t.Errorf("%s still builds: %+v", id, obj.Status.Build)
		}
		if obj.Status.Phase != store.PhaseReady || obj.Status.Active == nil || obj.Status.Active.Hash != hash {
			t.Errorf("%s: %+v", id, obj.Status)
		}
		if got := linkTarget(t, e, id); got != BundlePath(hash) {
			t.Errorf("%s links to %q", id, got)
		}
	}
	if b := getRecipe(t, e, other).Status.Build; b == nil || b.State != BuildRunning || b.Job != "job_01aaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Errorf("a recipe waiting for another job: %+v", b)
	}
	if n := len(buildJobs(t, e)); n != 1 {
		t.Errorf("%d builds of one hash", n)
	}
}

// A job that found no recipe asking for its hash built nothing, so a
// recipe that joined it meanwhile goes on to a build of its hash rather
// than failing for a build that isn't there.
func TestJoinersOfABuildThatBuiltNothing(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	ctx := context.Background()
	started, release := holdBuilds(e)
	defer release()
	spec := RecipeSpec{Runtime: Ruby, Version: "3.4"}
	id := createRecipes(t, e, store.ServerScope(), spec)[0]
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("the build didn't start")
	}
	running := getRecipe(t, e, id).Status.Build
	if running == nil || running.Job == "" {
		t.Fatalf("the build has no job: %+v", running)
	}
	gone := &jobs.Job{
		ID: "job_01bbbbbbbbbbbbbbbbbbbbbbbb", Type: BuildJob, State: jobs.StateSucceeded,
		Args:   modulestest.JSON(t, buildArgs{Recipe: id, Hash: spec.Hash()}),
		Result: modulestest.JSON(t, BuildResult{Hash: spec.Hash(), Superseded: true}),
	}
	if err := m.updateRecipeStatus(ctx, id, func(st *RecipeStatus) { st.Build.Job = gone.ID }); err != nil {
		t.Fatal(err)
	}

	m.buildEnded(ctx, gone)
	obj := getRecipe(t, e, id)
	if obj.Status.Phase == store.PhaseFailed || obj.Status.Build == nil || obj.Status.Build.Job != running.Job || !obj.Status.Build.pending() {
		t.Fatalf("a recipe whose build built nothing: %+v, %+v", obj.Status, obj.Status.Build)
	}
	release()
	settleBuilds(t, e, m)
	if obj := getRecipe(t, e, id); obj.Status.Phase != store.PhaseReady || obj.Status.Active == nil || obj.Status.Active.Hash != spec.Hash() {
		t.Errorf("after the build: %+v", obj.Status)
	}
	if n := len(buildJobs(t, e)); n != 1 {
		t.Errorf("%d builds of one hash", n)
	}
}

// Builds compile one at a time: the others wait for a slot, and every one
// is done in the end, none at the same time as another.
func TestBuildsWaitForASlot(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	started, release := holdBuilds(e)
	defer release()
	ids := createRecipes(t, e, store.ServerScope(),
		RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}}},
		RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "gd"}}},
		RecipeSpec{Runtime: Python, Version: "3.13"})
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("no build started")
	}
	waiting := 0
	for _, id := range ids {
		if b := getRecipe(t, e, id).Status.Build; b != nil && b.State == BuildWaiting {
			waiting++
		}
	}
	if waiting != 2 {
		t.Errorf("%d builds wait while one compiles", waiting)
	}
	release()
	settleBuilds(t, e, m)
	for _, id := range ids {
		if obj := getRecipe(t, e, id); obj.Status.Phase != store.PhaseReady || obj.Status.Active == nil {
			t.Errorf("%s: %+v", id, obj.Status)
		}
	}
	list := buildJobs(t, e)
	if len(list) != 3 {
		t.Fatalf("%d builds", len(list))
	}
	for i, a := range list {
		for _, b := range list[i+1:] {
			if a.StartedAt.Before(*b.FinishedAt) && b.StartedAt.Before(*a.FinishedAt) {
				t.Errorf("%s and %s ran at the same time", a.Title, b.Title)
			}
		}
	}
}

// When a slot frees, the next build is the oldest of the first owner after
// the one served last, so the owners with builds waiting take turns.
func TestBuildsTakeTurns(t *testing.T) {
	m := newModule()
	a, b := store.AccountScope("acct_aaaaaaaaaaaaaaaaaaaaaaaaaa"), store.AccountScope("acct_bbbbbbbbbbbbbbbbbbbbbbbbbb")
	now := time.Now()
	w := func(name string, scope store.Scope, age time.Duration) waiter {
		obj := &store.Object[RecipeSpec, RecipeStatus]{}
		obj.ID, obj.Scope = store.ID(name), scope
		obj.Status.Build = &BuildRun{State: BuildWaiting, Asked: now.Add(-age)}
		return waiter{obj: obj}
	}
	waiting := []waiter{w("a1", a, 3*time.Hour), w("a2", a, 2*time.Hour), w("a3", a, time.Hour), w("b1", b, time.Minute), w("s1", store.ServerScope(), 30*time.Minute)}
	var order []string
	for len(waiting) > 0 {
		i := m.nextWaiting(waiting)
		order = append(order, string(waiting[i].obj.ID))
		waiting = append(waiting[:i], waiting[i+1:]...)
	}
	if got := strings.Join(order, " "); got != "a1 b1 s1 a2 a3" {
		t.Errorf("order %s", got)
	}
}

// buildUnitOf reads the transient unit a build's systemd-run asks for.
func buildUnitOf(cmd system.Command) sim.TransientUnit {
	u := sim.TransientUnit{Wait: true, Properties: map[string][]string{}}
	for i, a := range cmd.Args {
		switch {
		case strings.HasPrefix(a, "--unit="):
			u.Unit = strings.TrimPrefix(a, "--unit=")
		case strings.HasPrefix(a, "--property="):
			k, v, _ := strings.Cut(strings.TrimPrefix(a, "--property="), "=")
			u.Properties[k] = append(u.Properties[k], v)
		case a == "--":
			u.Command = cmd.Args[i+1:]
		}
	}
	return u
}

// holdBuilds makes builds wait until released, telling when each starts.
func holdBuilds(e *modulestest.Env) (started chan string, release func()) {
	started = make(chan string, 16)
	gate := make(chan struct{})
	var once sync.Once
	e.Machine.SetProgram(programSystemdRun, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		u := buildUnitOf(cmd)
		started <- u.Unit
		select {
		case <-gate:
		case <-ctx.Done():
			return system.Output{}, ctx.Err()
		}
		return simBuild(ctx, m, u)
	})
	return started, func() { once.Do(func() { close(gate) }) }
}

// Builds that run at once each make what they need once: the user builds
// run as, and a build root they share.
func TestBuildsAtOnceShareTheirRoot(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	setSlots(t, e, 2)
	started, release := holdBuilds(e)
	defer release()
	ids := createRecipes(t, e, store.ServerScope(),
		RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}}},
		RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "gd"}}})
	for range 2 {
		select {
		case <-started:
		case <-time.After(20 * time.Second):
			t.Fatal("the builds didn't start together")
		}
	}
	release()
	settleBuilds(t, e, m)
	for _, id := range ids {
		if obj := getRecipe(t, e, id); obj.Status.Phase != store.PhaseReady {
			t.Errorf("%s: %+v", id, obj.Status)
		}
	}
	roots := 0
	for _, c := range e.Machine.Calls() {
		if c.Area == "exec" && c.Op == "run" && c.Target == programMmdebstrap {
			roots++
		}
	}
	if roots != 1 {
		t.Errorf("the shared root was made %d times", roots)
	}
}

// A rebuild can't start while a build of the recipe runs; it is refused
// rather than stopping the build.
func TestRebuildWhileBuilding(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	started, release := holdBuilds(e)
	defer release()
	id := createRecipes(t, e, store.ServerScope(), RecipeSpec{Runtime: Ruby, Version: "3.4"})[0]
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("the build didn't start")
	}
	cs, err := e.Submit(t, changeset.Request{Title: "Rebuild", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Recipe.Name(), ID: id, Action: "rebuild"}}})
	if err == nil && cs.State != changeset.StateFailed {
		t.Errorf("a rebuild while building: %s", cs.State)
	}
	release()
	settleBuilds(t, e, m)
	if n := len(buildJobs(t, e)); n != 1 {
		t.Errorf("%d builds", n)
	}
	if obj := getRecipe(t, e, id); obj.Status.Phase != store.PhaseReady {
		t.Errorf("status: %+v", obj.Status)
	}
}

// A build that failed isn't started again for the same settings by the
// recipe's next reconcile: rebuilding it does.
func TestFailedBuildsWaitForARebuild(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	var failing atomic.Bool
	failing.Store(true)
	e.Machine.SetProgram(programSystemdRun, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if failing.Load() {
			return system.Output{ExitCode: 2}, nil
		}
		return simBuild(ctx, m, buildUnitOf(cmd))
	})
	id := createRecipes(t, e, store.ServerScope(), RecipeSpec{Runtime: Ruby, Version: "3.3"})[0]
	settleBuilds(t, e, m)
	obj := getRecipe(t, e, id)
	if obj.Status.Phase != store.PhaseFailed || obj.Status.Build == nil || obj.Status.Build.State != BuildFailed {
		t.Fatalf("status: %+v", obj.Status)
	}
	if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	settleBuilds(t, e, m)
	if n := len(buildJobs(t, e)); n != 1 {
		t.Errorf("a resync built again: %d builds", n)
	}
	failing.Store(false)
	e.MustApply(t, changeset.Request{Title: "Rebuild", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Recipe.Name(), ID: id, Action: "rebuild"}}})
	settleBuilds(t, e, m)
	if obj := getRecipe(t, e, id); obj.Status.Phase != store.PhaseReady || len(buildJobs(t, e)) != 2 {
		t.Errorf("after the rebuild: %+v", obj.Status)
	}
}

// A build the builder stops as it is turned off isn't a failure of the
// recipe's: it is queued again and the recipe's next reconcile, once the
// builder runs again, builds it. One someone cancels says so and waits for
// a rebuild.
func TestStoppedBuildsStartAgainAndCanceledOnesSaySo(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	started, release := holdBuilds(e)
	defer release()
	id := createRecipes(t, e, store.ServerScope(), RecipeSpec{Runtime: Ruby, Version: "3.4"})[0]
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("the build didn't start")
	}
	if err := m.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		jobs := buildJobs(t, e)
		if len(jobs) == 1 && jobs[0].State.Done() {
			// The builder hears how the job ended once its end is stored,
			// and records then that the build is queued again.
			if _, err := e.Queue.Wait(context.Background(), jobs[0].ID); err != nil {
				t.Fatal(err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the build didn't stop: %+v", jobs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	obj := getRecipe(t, e, id)
	if obj.Status.Phase == store.PhaseFailed || obj.Status.Build == nil || obj.Status.Build.State != BuildQueued {
		t.Fatalf("a build stopped with the builder: %+v", obj.Status)
	}
	release()
	if err := m.Start(context.Background(), e.Services); err != nil {
		t.Fatal(err)
	}
	if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	settleBuilds(t, e, m)
	if obj := getRecipe(t, e, id); obj.Status.Phase != store.PhaseReady || len(buildJobs(t, e)) != 2 {
		t.Fatalf("after the builder started again: %+v, %d builds", obj.Status, len(buildJobs(t, e)))
	}

	started, release = holdBuilds(e)
	defer release()
	cs, err := e.Submit(t, changeset.Request{Title: "Rebuild", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Recipe.Name(), ID: id, Action: "rebuild"}}})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the rebuild: %v, %+v", err, cs)
	}
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("the rebuild didn't start")
	}
	obj = getRecipe(t, e, id)
	if obj.Status.Build == nil || obj.Status.Build.Job == "" {
		t.Fatalf("the rebuild has no job: %+v", obj.Status)
	}
	if _, err := e.Queue.Cancel(context.Background(), obj.Status.Build.Job); err != nil {
		t.Fatal(err)
	}
	settleBuilds(t, e, m)
	obj = getRecipe(t, e, id)
	if obj.Status.Build == nil || obj.Status.Build.State != BuildFailed || obj.Status.Build.Code != ErrBuildCanceled.Code {
		t.Fatalf("a canceled build: %+v", obj.Status.Build)
	}
	if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	settleBuilds(t, e, m)
	if n := len(buildJobs(t, e)); n != 3 {
		t.Errorf("a canceled build started again by itself: %d builds", n)
	}
}
