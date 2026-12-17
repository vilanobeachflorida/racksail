package builder

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func newModule() *Module {
	m := New()
	m.follow = 5 * time.Millisecond
	return m
}

func newEnv(t *testing.T, m *Module) *modulestest.Env {
	t.Helper()
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("network"), modulestest.StandIn("web"), m)
	e.TurnOn(t, "builder")
	return e
}

func getRecipe(t *testing.T, e *modulestest.Env, id store.ID) *store.Object[RecipeSpec, RecipeStatus] {
	t.Helper()
	obj, err := Recipe.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func createRecipe(t *testing.T, e *modulestest.Env, spec RecipeSpec) store.ID {
	t.Helper()
	id := store.NewID(Recipe.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Build", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Recipe.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}})
	e.Settle(t)
	return id
}

func updateRecipe(t *testing.T, e *modulestest.Env, id store.ID, spec RecipeSpec) {
	t.Helper()
	e.MustApply(t, changeset.Request{Title: "Change the build", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Recipe.Name(), ID: id, Spec: modulestest.JSON(t, spec),
	}}})
	e.Settle(t)
}

func linkTarget(t *testing.T, e *modulestest.Env, id store.ID) string {
	t.Helper()
	info, err := e.Machine.Backend().Files.Stat(context.Background(), LinkPath(id))
	if err != nil {
		return ""
	}
	return info.Target
}

func buildLog(t *testing.T, e *modulestest.Env, id store.ID) string {
	t.Helper()
	list, _, err := e.Queue.List(context.Background(), jobs.Filter{Type: BuildJob, Resource: id, Limit: 10})
	if err != nil || len(list) == 0 {
		t.Fatalf("no build job: %v", err)
	}
	lines, err := e.Queue.Logs(context.Background(), list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.Message + "\n")
	}
	return b.String()
}

// A recipe Racksail's registry doesn't have is compiled here by a build
// job, whose log is the build's, and its link points at the build once it
// is done; changing the recipe builds the new one and switches to it, and
// rolling back switches back at once.
func TestRecipesAreBuiltAndSwitched(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	first := RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl"}}}
	id := createRecipe(t, e, first)

	obj := getRecipe(t, e, id)
	if obj.Status.Phase != store.PhaseReady || obj.Status.Active == nil || obj.Status.Build == nil || obj.Status.Build.State != "succeeded" {
		t.Fatalf("status: %+v", obj.Status)
	}
	firstHash := obj.Spec.Hash()
	if obj.Status.Hash != firstHash || obj.Status.Active.Hash != firstHash || obj.Status.Active.Source != "local" && obj.Status.Active.Source != "" {
		t.Errorf("active: %+v", obj.Status.Active)
	}
	if got := linkTarget(t, e, id); got != BundlePath(firstHash) {
		t.Errorf("link -> %q", got)
	}
	log := buildLog(t, e, id)
	for _, want := range []string{"==> Configuring PHP 8.4.26", "==> Done", "making the build root"} {
		if !strings.Contains(log, want) {
			t.Errorf("the build's log lacks %q:\n%s", want, log)
		}
	}

	second := first
	second.Extensions = append(second.Extensions, RecipeExtension{Name: "redis", Version: "6.3.0"})
	updateRecipe(t, e, id, second)
	obj = getRecipe(t, e, id)
	secondHash := obj.Spec.Hash()
	if obj.Status.Active == nil || obj.Status.Active.Hash != secondHash || obj.Status.Previous == nil || obj.Status.Previous.Hash != firstHash {
		t.Fatalf("after the change: active %+v previous %+v", obj.Status.Active, obj.Status.Previous)
	}
	if got := linkTarget(t, e, id); got != BundlePath(secondHash) {
		t.Errorf("link -> %q", got)
	}

	cs := e.MustApply(t, changeset.Request{Title: "Roll back", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Recipe.Name(), ID: id, Action: "rollback"}}})
	e.Settle(t)
	obj = getRecipe(t, e, id)
	if obj.Spec.Hash() != firstHash || obj.Status.Active.Hash != firstHash {
		t.Errorf("after the rollback: spec %s active %s", shortHash(obj.Spec.Hash()), shortHash(obj.Status.Active.Hash))
	}
	if got := linkTarget(t, e, id); got != BundlePath(firstHash) {
		t.Errorf("link after the rollback -> %q", got)
	}
	// Going back builds nothing: the build was kept.
	list, _, _ := e.Queue.List(context.Background(), jobs.Filter{Type: BuildJob, Resource: id, Limit: 10})
	if len(list) != 2 {
		t.Errorf("%d build jobs; the rollback built again", len(list))
	}
	// The rollback is undone like any change.
	if _, err := e.Pipeline.Undo(context.Background(), changeset.UndoRequest{Actor: e.Admin, ChangeSet: cs.ID}); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if got := linkTarget(t, e, id); got != BundlePath(secondHash) {
		t.Errorf("link after undoing the rollback -> %q", got)
	}
}

// failingChecker fails every check while fail is set.
type failingChecker struct {
	mu   sync.Mutex
	fail bool
}

func (c *failingChecker) Check(ctx context.Context, server store.ID, hc reconcile.HealthCheck) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fail {
		return reconcile.ErrCheckFailed.New("check", hc.Name, "reason", "the site answered 500")
	}
	return nil
}

// A new build whose checks fail is switched back from, and isn't tried
// again until the recipe changes.
func TestSwitchesWhoseChecksFailAreRolledBack(t *testing.T) {
	m := newModule()
	checker := &failingChecker{}
	m.checker = checker
	e := newEnv(t, m)
	spec := RecipeSpec{Runtime: PHP, Version: "8.3.35", Extensions: []RecipeExtension{{Name: "gd"}},
		Checks: []reconcile.HealthCheck{{Name: "site", Type: reconcile.CheckHTTP, Target: "http://127.0.0.1:1/"}}}
	id := createRecipe(t, e, spec)
	firstHash := getRecipe(t, e, id).Status.Active.Hash

	checker.mu.Lock()
	checker.fail = true
	checker.mu.Unlock()
	spec.Extensions = append(spec.Extensions, RecipeExtension{Name: "intl"})
	updateRecipe(t, e, id, spec)
	obj := getRecipe(t, e, id)
	if obj.Status.Active == nil || obj.Status.Active.Hash != firstHash {
		t.Fatalf("the failed build is in use: %+v", obj.Status.Active)
	}
	if f := obj.Status.Failed; f == nil || f.Hash != obj.Spec.Hash() || !f.SwitchedBack || f.Code != ErrSwitchFailed.Code || obj.Status.Phase != store.PhaseFailed && obj.Status.Phase != store.PhaseDegraded {
		t.Fatalf("status: phase %s failed %+v", obj.Status.Phase, obj.Status.Failed)
	}
	if got := linkTarget(t, e, id); got != BundlePath(firstHash) {
		t.Errorf("link -> %q", got)
	}
	// A resync leaves it there.
	if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	if got := linkTarget(t, e, id); got != BundlePath(firstHash) {
		t.Errorf("a resync tried the failed build again: %q", got)
	}
	if !hasEvent(t, e, "builder.recipe.switched_back") {
		t.Error("no builder.recipe.switched_back event")
	}
}

// A service that doesn't start on a new build, the usual sign that it
// can't run on it, rolls the switch back as a failed check does, and the
// resync after leaves the build before in use.
func TestSwitchesWhoseRestartsFailAreRolledBack(t *testing.T) {
	ctx := context.Background()
	m := newModule()
	e := newEnv(t, m)
	site := "racksail-site-acme-shop-php.service"
	if err := e.Machine.Backend().Units.WriteUnit(ctx, site, []byte("[Service]\nExecStart=/bin/true\n")); err != nil {
		t.Fatal(err)
	}
	spec := RecipeSpec{Runtime: PHP, Version: "8.3.35", Extensions: []RecipeExtension{{Name: "gd"}}, Restart: []string{site},
		Checks: []reconcile.HealthCheck{{Name: "php", Type: reconcile.CheckUnit, Target: site}}}
	id := createRecipe(t, e, spec)
	first := getRecipe(t, e, id).Status.Active
	if first == nil || linkTarget(t, e, id) != BundlePath(first.Hash) {
		t.Fatalf("the first build isn't in use: %+v", first)
	}

	e.Machine.FailNext("units.restart", site, errors.New("php-fpm exited with status 78"))
	spec.Extensions = append(spec.Extensions, RecipeExtension{Name: "intl"})
	e.MustApply(t, changeset.Request{Title: "Add intl", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Recipe.Name(), ID: id, Spec: modulestest.JSON(t, spec),
	}}})
	e.Settle(t)
	obj := getRecipe(t, e, id)
	newHash := obj.Spec.Hash()
	if obj.Status.Active == nil || obj.Status.Active.Hash != first.Hash || linkTarget(t, e, id) != BundlePath(first.Hash) {
		t.Fatalf("after the failed restart, %+v is in use and the link points at %q", obj.Status.Active, linkTarget(t, e, id))
	}
	if f := obj.Status.Failed; f == nil || f.Hash != newHash || !f.SwitchedBack || f.Code != ErrStartFailed.Code || obj.Status.Phase == store.PhaseReady {
		t.Fatalf("status: phase %s failed %+v", obj.Status.Phase, obj.Status.Failed)
	}
	if !strings.Contains(obj.Status.Failed.Message, "didn't start on the new build") || !strings.Contains(obj.Status.Failed.Message, site) {
		t.Errorf("the failure says %q", obj.Status.Failed.Message)
	}
	if !hasEvent(t, e, "builder.recipe.switched_back") || hasEvent(t, e, "builder.recipe.switch_failed") {
		t.Error("the events don't say the build before is back")
	}
	// The resync neither tries the build again nor calls it ready: what
	// runs on the recipe works, on the build before.
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	obj = getRecipe(t, e, id)
	if linkTarget(t, e, id) != BundlePath(first.Hash) || obj.Status.Active.Hash != first.Hash || obj.Status.Phase != store.PhaseDegraded {
		t.Fatalf("after the resync: link %q, active %+v, phase %s", linkTarget(t, e, id), obj.Status.Active, obj.Status.Phase)
	}
	if obj.Status.Message != obj.Status.Failed.Message {
		t.Errorf("after the resync the recipe says %q", obj.Status.Message)
	}
	if st, err := e.Machine.Backend().Units.Status(ctx, site); err != nil || !st.Active() {
		t.Errorf("the site's service on the build before: %+v %v", st, err)
	}
}

// A recipe's first build that a service doesn't start on stays in place,
// with nothing to go back to, and says so rather than that the build
// before is back; it isn't tried again until the recipe changes.
func TestFirstBuildsWhoseServicesDontStart(t *testing.T) {
	ctx := context.Background()
	m := newModule()
	e := newEnv(t, m)
	site := "racksail-site-acme-shop.service"
	startUnit(t, e.Machine, site, "")
	e.Machine.FailNext("units.restart", site, errors.New("php-fpm exited with status 78"))
	id := createRecipe(t, e, RecipeSpec{Runtime: PHP, Version: "8.3.35", Restart: []string{site}})
	obj := getRecipe(t, e, id)
	hash := obj.Spec.Hash()
	if f := obj.Status.Failed; f == nil || f.Hash != hash || f.SwitchedBack || f.Code != ErrNoBuildBefore.Code {
		t.Fatalf("status: %+v", obj.Status.Failed)
	}
	if obj.Status.Active == nil || obj.Status.Active.Hash != hash || linkTarget(t, e, id) != BundlePath(hash) {
		t.Fatalf("the link leads to %q and the status says %+v is in use", linkTarget(t, e, id), obj.Status.Active)
	}
	if !hasEvent(t, e, "builder.recipe.switch_failed") || hasEvent(t, e, "builder.recipe.switched_back") {
		t.Error("the events say the build before is back")
	}
	e.Machine.ResetCalls()
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	obj = getRecipe(t, e, id)
	if obj.Status.Phase != store.PhaseFailed || obj.Status.Code != ErrNoBuildBefore.Code {
		t.Errorf("after the resync: phase %s, %q", obj.Status.Phase, obj.Status.Message)
	}
	if n := restarts(e, site); n != 0 {
		t.Errorf("the resync restarted %s %d times", site, n)
	}
}

// A new build that doesn't work, whose recipe can't go back to the build
// before either, says so, and the status follows the link where going
// back left it: back on the build before, whose service didn't start
// either.
func TestSwitchesThatCantGoBack(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	site := "racksail-site-acme-shop.service"
	startUnit(t, e.Machine, site, "")
	spec := RecipeSpec{Runtime: PHP, Version: "8.3.35", Restart: []string{site}}
	id := createRecipe(t, e, spec)
	first := getRecipe(t, e, id).Status.Active
	for range 2 {
		e.Machine.FailNext("units.restart", site, errors.New("php-fpm exited with status 78"))
	}
	spec.Extensions = []RecipeExtension{{Name: "intl"}}
	updateRecipe(t, e, id, spec)
	obj := getRecipe(t, e, id)
	if f := obj.Status.Failed; f == nil || f.SwitchedBack || f.Code != ErrSwitchBackFailed.Code {
		t.Fatalf("status: %+v", obj.Status.Failed)
	}
	if !strings.Contains(obj.Status.Failed.Message, "going back to the build in use before failed too") {
		t.Errorf("the failure says %q", obj.Status.Failed.Message)
	}
	if linkTarget(t, e, id) != BundlePath(first.Hash) || obj.Status.Active == nil || obj.Status.Active.Hash != first.Hash {
		t.Fatalf("the link leads to %q and the status says %+v is in use", linkTarget(t, e, id), obj.Status.Active)
	}
	if !hasEvent(t, e, "builder.recipe.switch_failed") || hasEvent(t, e, "builder.recipe.switched_back") {
		t.Error("the events say the build before is back")
	}
}

// A switch refused before the link moves, as when a service it would
// restart runs in another account's slice, isn't held against the build:
// nothing is recorded, and once the service is the account's own the next
// reconcile switches.
func TestSwitchesRefusedBeforeTheLinkMoves(t *testing.T) {
	ctx := context.Background()
	m := newModule()
	e := newEnv(t, m)
	acme := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, acme.ID)
	if err != nil {
		t.Fatal(err)
	}
	site := "racksail-site-" + acct.Spec.Slug + "-shop.service"
	startUnit(t, e.Machine, site, "racksail-accounts-zzother.slice")
	id := store.NewID(Recipe.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Build", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Recipe.Name(), ID: id, Scope: acme,
		Spec: modulestest.JSON(t, RecipeSpec{Runtime: PHP, Version: "8.3.35", Restart: []string{site}}),
	}}})
	e.Settle(t)
	obj := getRecipe(t, e, id)
	if obj.Status.Failed != nil || obj.Status.Active != nil || linkTarget(t, e, id) != "" || obj.Status.Code != ErrForeignUnit.Code {
		t.Fatalf("after the refusal: failed %+v, active %+v, link %q, %s %q", obj.Status.Failed, obj.Status.Active, linkTarget(t, e, id), obj.Status.Code, obj.Status.Message)
	}
	startUnit(t, e.Machine, site, system.AccountSlice(acct.Spec.Slug))
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	obj = getRecipe(t, e, id)
	if obj.Status.Active == nil || obj.Status.Phase != store.PhaseReady || linkTarget(t, e, id) != BundlePath(obj.Spec.Hash()) {
		t.Fatalf("once the service is the account's: phase %s %q, link %q", obj.Status.Phase, obj.Status.Message, linkTarget(t, e, id))
	}
}

// countingChecker counts the checks it runs, which pass.
type countingChecker struct {
	mu sync.Mutex
	n  int
}

func (c *countingChecker) Check(context.Context, store.ID, reconcile.HealthCheck) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return nil
}

func (c *countingChecker) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// A switch the status doesn't record as done, as one a restart of the
// panel cut off once the link moved, restarts what runs on the recipe and
// runs its checks again, rather than take the build as working.
func TestSwitchesCutOffAfterTheLinkMoved(t *testing.T) {
	ctx := context.Background()
	m := newModule()
	checker := &countingChecker{}
	m.checker = checker
	e := newEnv(t, m)
	site := "racksail-site-acme-shop.service"
	startUnit(t, e.Machine, site, "")
	spec := RecipeSpec{Runtime: PHP, Version: "8.3.35", Restart: []string{site},
		Checks: []reconcile.HealthCheck{{Name: "php", Type: reconcile.CheckUnit, Target: site}}}
	id := createRecipe(t, e, spec)
	first := getRecipe(t, e, id).Status.Active
	spec.Extensions = []RecipeExtension{{Name: "intl"}}
	updateRecipe(t, e, id, spec)
	obj := getRecipe(t, e, id)
	second := obj.Status.Active
	if second == nil || second.Hash == first.Hash || linkTarget(t, e, id) != BundlePath(second.Hash) {
		t.Fatalf("the change didn't switch: %+v", second)
	}
	// The status as it was before the switch, as when its write never
	// happened.
	st := obj.Status
	st.Active, st.Previous = first, nil
	if err := m.writeStatus(ctx, Recipe.Name(), id, st); err != nil {
		t.Fatal(err)
	}
	checks := checker.count()
	e.Machine.ResetCalls()
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if n := restarts(e, site); n != 1 {
		t.Errorf("the reconcile restarted %s %d times", site, n)
	}
	if checker.count() == checks {
		t.Error("the reconcile took the build as working without its checks")
	}
	obj = getRecipe(t, e, id)
	if obj.Status.Active == nil || obj.Status.Active.Hash != second.Hash || obj.Status.Previous == nil || obj.Status.Previous.Hash != first.Hash {
		t.Errorf("after the reconcile: active %+v, previous %+v", obj.Status.Active, obj.Status.Previous)
	}
	// Once it is recorded, a resync restarts nothing.
	e.Machine.ResetCalls()
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if n := restarts(e, site); n != 0 {
		t.Errorf("the resync restarted %s %d times", site, n)
	}
}

// The runner stores a reconcile's status once the recipe's lock is
// released, after Apply recorded it under the lock: what a build job
// recorded in between stays, and otherwise the status is stored with what
// the runner added to it.
func TestMergeStatusKeepsWhatBuildJobsRecorded(t *testing.T) {
	ctx := context.Background()
	m := newModule()
	var merger reconcile.StatusMerger
	for _, rec := range m.Reconcilers() {
		if rec.Kind() != Recipe.Name() {
			continue
		}
		mg, merges := rec.(reconcile.StatusMerger)
		_, plans := rec.(reconcile.ActionPlanner)
		_, applies := rec.(reconcile.ActionApplier)
		l, limited := rec.(reconcile.Limiter)
		if !merges || !plans || !applies || !limited || l.Concurrency() != (recipeReconciler{}).Concurrency() {
			t.Fatalf("the recipes' reconciler merges %v, plans actions %v, applies them %v, has a limit %v", merges, plans, applies, limited)
		}
		merger = mg
	}
	spec := RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "intl"}}}
	hash := spec.Hash()
	obj := Recipe.New(store.ServerScope(), spec)
	// What the reconcile worked out and recorded: the recipe shares a
	// build that runs.
	obj.Status = RecipeStatus{
		Status: store.Status{Phase: store.PhasePending, ObservedGeneration: 1}, Hash: hash, Path: BundlePath(hash),
		Build: &BuildRun{Hash: hash, Job: "job_01h455vb4pex5vsknk084sn02q", State: BuildRunning},
	}
	applied := obj.Status
	applied.SetCondition(store.Condition{Type: reconcile.ConditionDrifted, Status: store.ConditionFalse, Reason: "Corrected"}, time.Now())
	merge := func() RecipeStatus {
		t.Helper()
		stored, err := Recipe.Encode(obj)
		if err != nil {
			t.Fatal(err)
		}
		raw, again, err := merger.MergeStatus(ctx, stored, modulestest.JSON(t, applied))
		if err != nil || again {
			t.Fatalf("merging: again %v, %v", again, err)
		}
		var got RecipeStatus
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Nothing was recorded since: the runner's condition stays.
	if got := merge(); got.Phase != store.PhasePending || got.Build == nil || got.Build.State != BuildRunning {
		t.Errorf("with nothing recorded since: %+v", got)
	} else if _, ok := got.Condition(reconcile.ConditionDrifted); !ok {
		t.Errorf("the runner's condition was lost: %+v", got.Conditions)
	}

	// The build job switched the recipe meanwhile.
	obj.Status.Phase, obj.Status.Active = store.PhaseReady, &BuildRef{Hash: hash, Path: BundlePath(hash)}
	obj.Status.Build = &BuildRun{Hash: hash, Job: "job_01h455vb4pex5vsknk084sn02q", State: BuildSucceeded}
	if got := merge(); got.Phase != store.PhaseReady || got.Active == nil || got.Build == nil || got.Build.State != BuildSucceeded {
		t.Errorf("what the build job recorded was lost: %+v", got)
	}

	// Build jobs leave a recipe being deleted alone, so what its removal
	// found is stored as it is.
	now := time.Now()
	obj.DeletedAt = &now
	if got := merge(); got.Phase != store.PhasePending || got.Active != nil {
		t.Errorf("a recipe being deleted: %+v", got)
	}
}

// A restart cut off by the panel stopping says nothing about the build:
// the switch isn't recorded as failed or undone, and the next reconcile
// tries it again.
func TestRestartsCutOffByStopping(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	site := "racksail-site-acme-shop.service"
	startUnit(t, e.Machine, site, "")
	spec := RecipeSpec{Runtime: PHP, Version: "8.3.35", Restart: []string{site}}
	id := createRecipe(t, e, spec)
	obj := getRecipe(t, e, id)
	first := obj.Status.Active
	obj.Spec.Extensions = []RecipeExtension{{Name: "intl"}}
	obj.Generation++
	steps := m.recipeSteps(obj, "amd64", CacheSpec{}, "", false)
	if len(steps) != 2 || steps[1].Op != SwitchBuild.Name() {
		t.Fatalf("steps: %+v", steps)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runs := 0
	run := func(_ context.Context, s []agent.Step) ([]agent.StepResult, error) {
		runs++
		cancel()
		out, err := json.Marshal(InstallBundleOutput{State: BundleInstalled})
		if err != nil {
			t.Fatal(err)
		}
		return []agent.StepResult{{Step: s[0], Output: out}}, ErrRestartFailed.Wrap(context.Canceled, "unit", site, "reason", context.Canceled.Error())
	}
	st, err := m.applyRecipe(ctx, obj, steps, run, true)
	if err == nil || st.Failed != nil || st.Active == nil || st.Active.Hash != first.Hash || st.Phase != store.PhaseFailed {
		t.Fatalf("after the cut-off: %v, failed %+v, active %+v, phase %s", err, st.Failed, st.Active, st.Phase)
	}
	if c, ok := st.Condition(reconcile.ConditionReady); !ok || c.Reason != "ApplyFailed" {
		t.Errorf("ready: %+v", c)
	}
	if runs != 1 {
		t.Errorf("%d runs: the cut-off switch was undone", runs)
	}
	if hasEvent(t, e, "builder.recipe.switch_failed") || hasEvent(t, e, "builder.recipe.switched_back") {
		t.Error("the events say the switch failed")
	}
	if steps := m.recipeSteps(&store.Object[RecipeSpec, RecipeStatus]{Meta: obj.Meta, Spec: obj.Spec, Status: st}, "amd64", CacheSpec{}, "", false); len(steps) != 2 {
		t.Errorf("the next reconcile doesn't switch again: %+v", steps)
	}
}

// restarts counts the restarts of a unit the machine saw.
func restarts(e *modulestest.Env, unit string) int {
	n := 0
	for _, c := range e.Machine.Calls() {
		if c.Area == "units" && c.Op == "restart" && c.Target == unit {
			n++
		}
	}
	return n
}

func hasEvent(t *testing.T, e *modulestest.Env, typ string) bool {
	t.Helper()
	list, _, err := e.Events.QueryEvents(context.Background(), events.Query{Types: []string{typ}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	return len(list) > 0
}

// Prebuilt bundles are downloaded rather than compiled, when the registry
// has the recipe.
func TestPrebuiltRecipesAreDownloaded(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	s := newSigstore(t, e.Machine)
	m.trustedRoot = s.root
	spec := RecipeSpec{Runtime: PHP, Version: "8.2", Extensions: []RecipeExtension{{Name: "intl"}}}
	publish(t, e.Machine, s, content(spec), AMD64, BuildsIdentity)
	id := createRecipe(t, e, spec)
	obj := getRecipe(t, e, id)
	if obj.Status.Active == nil || obj.Status.Active.Source != "prebuilt" || obj.Status.Build == nil || obj.Status.Build.Source != "prebuilt" {
		t.Fatalf("status: active %+v build %+v", obj.Status.Active, obj.Status.Build)
	}
	if list, _, _ := e.Queue.List(context.Background(), jobs.Filter{Type: BuildJob, Limit: 10}); len(list) != 0 {
		t.Errorf("%d builds ran for a prebuilt recipe", len(list))
	}
	if linkTarget(t, e, id) == "" {
		t.Error("no link")
	}
}

// The rebuild action compiles a recipe again and swaps the new build in.
func TestRebuild(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	id := createRecipe(t, e, RecipeSpec{Runtime: Ruby, Version: "3.4", Flags: []string{"yjit"}})
	e.MustApply(t, changeset.Request{Title: "Rebuild", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Recipe.Name(), ID: id, Action: "rebuild"}}})
	e.Settle(t)
	list, _, _ := e.Queue.List(context.Background(), jobs.Filter{Type: BuildJob, Resource: id, Limit: 10})
	if len(list) != 2 || list[0].State != jobs.StateSucceeded {
		t.Fatalf("builds: %+v", list)
	}
	var res BuildResult
	if err := json.Unmarshal(list[0].Result, &res); err != nil || res.Hash != getRecipe(t, e, id).Spec.Hash() || res.Superseded {
		t.Errorf("the rebuild's result: %s, %v", list[0].Result, err)
	}
	if getRecipe(t, e, id).Status.Phase != store.PhaseReady {
		t.Errorf("phase %s", getRecipe(t, e, id).Status.Phase)
	}
}

// Other modules ask for builds through builder.runtimes: the changes it
// answers with make a recipe for the owner in its account, whose build
// the owner runs from a path known up front.
func TestRuntimesCapability(t *testing.T) {
	ctx := context.Background()
	m := newModule()
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("network"), fakeWeb{Base: modules.NewBase([]byte(fakeWebManifest))}, m)
	e.TurnOn(t, "builder")
	builds, err := capabilities.Runtimes.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	scope := e.Account(t)
	// The site is in the store, as the owner of what builder.runtimes makes
	// always is: the builder removes the recipes of owners that are gone,
	// which it looks for as it starts, so a recipe made for a site that was
	// never there may go before the test is done with it. The site is
	// written as it is, without the change set that would have its module
	// ask for its build.
	site := capabilities.Owner{ID: store.NewID(siteKind.Info().Prefix), Kind: siteKind.Name(), Scope: scope}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: site.ID, Kind: site.Kind, Scope: scope}, Spec: modulestest.JSON(t, siteSpec{PHP: "8.1"})})
	}); err != nil {
		t.Fatal(err)
	}
	req := capabilities.RuntimeRequest{Owner: site, Name: "php", Recipe: capabilities.RuntimeRecipe{Runtime: PHP, Version: "8.1", Extensions: []capabilities.RuntimeExtension{{Name: "redis"}}}}
	plan, err := builds.Ensure(context.Background(), e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ready || len(plan.Changes) != 1 || plan.Path != LinkPath(plan.Recipe) || plan.Changes[0].Scope != scope {
		t.Fatalf("plan: %+v", plan)
	}
	e.MustApply(t, changeset.Request{Title: "Give the site its PHP", Changes: plan.Changes})
	// However late the builder looks for them, the site's recipe isn't one
	// of an owner that is gone.
	if err := m.releaseOrphans(ctx); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	b, err := builds.Bundle(context.Background(), e.Store, plan.Hash)
	if err != nil || !b.Ready || len(b.Recipes) != 1 || b.Path != plan.BundlePath {
		t.Fatalf("bundle: %+v, %v", b, err)
	}
	again, err := builds.Ensure(context.Background(), e.Store, req)
	if err != nil || len(again.Changes) != 0 || again.Recipe != plan.Recipe || !again.Ready {
		t.Errorf("asking again: %+v, %v", again, err)
	}
	filled, hash, err := builds.Hash(req.Recipe)
	redis, _ := LookupExtension("redis")
	php, _ := LatestRelease(PHP, "8.1")
	build, _ := ExtensionBuildFor(redis, php)
	if err != nil || hash != plan.Hash || filled.Version != php.Version || filled.Extensions[0].Version != build.PECL[0].Version {
		t.Errorf("Hash = %+v %s %v", filled, hash, err)
	}
	if _, _, err := builds.Hash(capabilities.RuntimeRecipe{Runtime: PHP, Version: "8.5", Extensions: []capabilities.RuntimeExtension{{Name: "imap"}}}); err == nil {
		t.Error("a recipe that can't be built was hashed")
	}
	release, err := builds.Release(context.Background(), e.Store, site)
	if err != nil || len(release) != 1 || release[0].Op != changeset.OpDelete {
		t.Fatalf("release: %+v, %v", release, err)
	}
	// The builder keeps the recipe of a site that stays, so it goes in the
	// change set that removes the site, to which the site's module adds
	// what builder.runtimes released.
	e.MustApply(t, changeset.Request{Title: "Remove the site", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: site.Kind, ID: site.ID}}})
	e.Settle(t)
	if _, err := e.Machine.Backend().Files.Stat(context.Background(), plan.Path); err == nil {
		t.Error("the link of a released recipe is left")
	}
	if _, err := builds.Bundle(context.Background(), e.Store, "nothex"); !ErrBadHash.Is(err) {
		t.Errorf("a bad hash: %v", err)
	}
}

// The cache's settings are a singleton whose clean action removes what
// nothing uses, and the module cleans up on its own as well.
func TestCacheCleanup(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	id := createRecipe(t, e, RecipeSpec{Runtime: Python, Version: "3.13"})
	hash := getRecipe(t, e, id).Spec.Hash()
	cacheID := store.NewID(Cache.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Keep builds", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Cache.Name(), ID: cacheID, Scope: store.ServerScope(), Spec: modulestest.JSON(t, CacheSpec{KeepUnusedDays: 0, KeepRootsDays: 30}),
	}}})
	e.Settle(t)
	c, err := Cache.Get(context.Background(), e.Store, cacheID)
	if err != nil || len(c.Status.Bundles) != 1 || !c.Status.Bundles[0].InUse || len(c.Status.Roots) != 1 {
		t.Fatalf("cache status: %+v, %v", c.Status, err)
	}
	// Deleting the recipe leaves its build until a cleanup.
	e.MustApply(t, changeset.Request{Title: "Remove", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Recipe.Name(), ID: id}}})
	e.Settle(t)
	bundle := BundlePath(hash)
	if _, err := e.Machine.Backend().Files.Stat(context.Background(), bundle); err != nil {
		t.Fatal("the build went with its recipe")
	}
	preview, err := e.Submit(t, changeset.Request{DryRun: true, Title: "Clean", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Cache.Name(), ID: cacheID, Action: "clean", Input: modulestest.JSON(t, CleanInput{All: true}),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, eff := range preview.Effects {
		found = found || (eff.Action == "delete" && eff.Target == bundle)
	}
	if !found {
		t.Errorf("the preview doesn't say the build goes: %+v", preview.Effects)
	}
	cs := e.MustApply(t, changeset.Request{Title: "Clean", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Cache.Name(), ID: cacheID, Action: "clean", Input: modulestest.JSON(t, CleanInput{All: true}),
	}}})
	e.Settle(t)
	if _, err := e.Machine.Backend().Files.Stat(context.Background(), bundle); err == nil {
		t.Error("the clean action kept a build nothing uses")
	}
	// The action says what it removed, and the cache's status and the
	// timeline say so too.
	var out CleanOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Freed == 0 || !slices.Contains(out.Removed, bundle) {
		t.Errorf("the clean action's output: %s, %v", cs.Changes[0].Output, err)
	}
	c, err = Cache.Get(context.Background(), e.Store, cacheID)
	if err != nil || c.Status.Freed != out.Freed || c.Status.LastCleanup.IsZero() || len(c.Status.Bundles) != 0 {
		t.Errorf("cache status after the cleanup: %+v, %v", c.Status, err)
	}
	if !hasEvent(t, e, "builder.cache.pruned") {
		t.Error("no builder.cache.pruned event")
	}
	if _, err := m.Clean(context.Background(), false); err != nil {
		t.Error(err)
	}
}

func TestLifecycle(t *testing.T) {
	m := newModule()
	modulestest.Lifecycle(t, m, modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			return []changeset.Change{{
				Op: changeset.OpCreate, Kind: Recipe.Name(), ID: store.NewID(Recipe.Info().Prefix), Scope: store.ServerScope(),
				Spec: modulestest.JSON(t, RecipeSpec{Runtime: PHP, Version: "7.4", Extensions: []RecipeExtension{{Name: "gd"}}}),
			}}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			e.Settle(t)
			page, err := e.Store.List(context.Background(), store.Query{Kind: Recipe.Name(), Limit: 1})
			if err != nil || len(page.Items) == 0 {
				t.Fatalf("no recipe: %v", err)
			}
			if linkTarget(t, e, page.Items[0].ID) == "" {
				t.Error("the recipe's build isn't in use")
			}
		},
	}, modulestest.StandIn("network"), modulestest.StandIn("web"))
}

// A site runs the build its settings name, which may be one no recipe
// uses any more: no cleanup removes it while a unit names it.
func TestCleanupKeepsBuildsSitesRun(t *testing.T) {
	ctx := context.Background()
	m := newModule()
	e := newEnv(t, m)
	id := createRecipe(t, e, RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl"}}})
	hash := getRecipe(t, e, id).Spec.Hash()
	bundle := BundlePath(hash)
	units := e.Machine.Backend().Units
	site := "racksail-site-acme-shop-php.service"
	if err := units.WriteUnit(ctx, site, []byte("[Service]\nType=notify\nExecStart="+bundle+"/sbin/php-fpm --nodaemonize\n")); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Remove", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Recipe.Name(), ID: id}}})
	e.Settle(t)
	clean := func() {
		t.Helper()
		if _, err := m.Clean(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	clean()
	if _, err := e.Machine.Backend().Files.Stat(ctx, bundle); err != nil {
		t.Fatal("a cleanup removed the build a site's unit runs")
	}
	if err := units.RemoveUnit(ctx, site); err != nil {
		t.Fatal(err)
	}
	clean()
	if _, err := e.Machine.Backend().Files.Stat(ctx, bundle); err == nil {
		t.Error("the build stayed once nothing ran it")
	}
}
