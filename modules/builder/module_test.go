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

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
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
	if obj.Status.Failed == nil || obj.Status.Failed.Hash != obj.Spec.Hash() || obj.Status.Phase != store.PhaseFailed && obj.Status.Phase != store.PhaseDegraded {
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
	if f := obj.Status.Failed; f == nil || f.Hash != newHash || obj.Status.Phase == store.PhaseReady {
		t.Fatalf("status: phase %s failed %+v", obj.Status.Phase, obj.Status.Failed)
	}
	if !hasEvent(t, e, "builder.recipe.switched_back") {
		t.Error("no builder.recipe.switched_back event")
	}
	// The resync neither tries the build again nor calls it ready.
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	obj = getRecipe(t, e, id)
	if linkTarget(t, e, id) != BundlePath(first.Hash) || obj.Status.Active.Hash != first.Hash || obj.Status.Phase == store.PhaseReady {
		t.Fatalf("after the resync: link %q, active %+v, phase %s", linkTarget(t, e, id), obj.Status.Active, obj.Status.Phase)
	}
	if st, err := e.Machine.Backend().Units.Status(ctx, site); err != nil || !st.Active() {
		t.Errorf("the site's service on the build before: %+v %v", st, err)
	}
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
	m := newModule()
	e := newEnv(t, m)
	builds, err := capabilities.Runtimes.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	scope := e.Account(t)
	site := capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: scope}
	req := capabilities.RuntimeRequest{Owner: site, Name: "php", Recipe: capabilities.RuntimeRecipe{Runtime: PHP, Version: "8.1", Extensions: []capabilities.RuntimeExtension{{Name: "redis"}}}}
	plan, err := builds.Ensure(context.Background(), e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ready || len(plan.Changes) != 1 || plan.Path != LinkPath(plan.Recipe) || plan.Changes[0].Scope != scope {
		t.Fatalf("plan: %+v", plan)
	}
	e.MustApply(t, changeset.Request{Title: "Give the site its PHP", Changes: plan.Changes})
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
	if err != nil || hash != plan.Hash || filled.Version != "8.1.34" || filled.Extensions[0].Version != "6.3.0" {
		t.Errorf("Hash = %+v %s %v", filled, hash, err)
	}
	if _, _, err := builds.Hash(capabilities.RuntimeRecipe{Runtime: PHP, Version: "8.5", Extensions: []capabilities.RuntimeExtension{{Name: "imap"}}}); err == nil {
		t.Error("a recipe that can't be built was hashed")
	}
	release, err := builds.Release(context.Background(), e.Store, site)
	if err != nil || len(release) != 1 || release[0].Op != changeset.OpDelete {
		t.Fatalf("release: %+v, %v", release, err)
	}
	e.MustApply(t, changeset.Request{Title: "Remove the site", Changes: release})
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
