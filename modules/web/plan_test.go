package web

import (
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
)

// planRefusals previews a site change and returns what its plan refuses,
// as path=code, or nil when it goes through.
func planRefusals(t *testing.T, e *testEnv, ch changeset.Change) []string {
	t.Helper()
	_, err := e.Submit(t, changeset.Request{Title: "Try a site", DryRun: true, Changes: []changeset.Change{ch}})
	if err == nil {
		return nil
	}
	var out []string
	for _, f := range i18n.From(err).Fields {
		if f.Code == capabilities.ErrNotInPlan.Code || f.Code == ErrPlanIsolation.Code {
			out = append(out, f.Path+"="+string(f.Code))
		}
	}
	if len(out) == 0 {
		t.Fatalf("the change is refused for something else: %v %+v", err, i18n.From(err).Fields)
	}
	return out
}

func createSite(t *testing.T, e *testEnv, spec SiteSpec) changeset.Change {
	return changeset.Change{Op: changeset.OpCreate, Kind: Site.Name(), Scope: e.scope, Spec: modulestest.JSON(t, spec)}
}

// A site is held to the features its account's plan includes: what a
// change turns on that the plan leaves out is refused, naming the field
// that asks for it, and what a site had before stays.
func TestSitesFollowTheirPlansFeatures(t *testing.T) {
	plans := capabilitiestest.NewPlans()
	e := newTestEnvWith(t, testEnvOptions{Plans: plans})
	acct := e.scope.ID
	plans.Put(acct, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic", Isolation: capabilities.IsolationSandbox})

	everything := SiteSpec{
		Name: "app", Stack: StackNode, Runtime: RuntimeRef{Version: "22", Build: "0123456789abcdef"}, AlwaysOn: true,
		Processes: []Process{{Name: "web", Command: "node server.js"}},
		Source:    SiteSource{Type: SourceGit, Git: GitSource{URL: "https://example.com/app.git", Branch: "main"}},
		Schedules: []Schedule{{Name: "cleanup", When: "@daily", Command: "node cleanup.js"}},
		Rules:     SiteRules{WAF: "block", Cache: &CacheRule{Enabled: true}},
	}
	got := planRefusals(t, e, createSite(t, e, everything))
	want := []string{"spec.alwaysOn", "spec.source.type", "spec.schedules", "spec.runtime.build", "spec.rules.waf", "spec.rules.cache.enabled"}
	for _, path := range want {
		if !slices.Contains(got, path+"=capabilities.not_in_plan") {
			t.Errorf("%s isn't refused: %v", path, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("refusals = %v", got)
	}
	image := SiteSpec{Name: "image", Stack: StackContainer, Container: ContainerSettings{Image: "ghcr.io/example/app:1.2"}}
	if got := planRefusals(t, e, createSite(t, e, image)); !slices.Equal(got, []string{"spec.stack=capabilities.not_in_plan"}) {
		t.Errorf("a container image = %v", got)
	}
	// What the refusal says names the plan and the feature, for forms to
	// mark the field and everywhere else to show.
	_, err := e.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{createSite(t, e, SiteSpec{Name: "on", AlwaysOn: true})}})
	f := i18n.From(err).Fields
	if len(f) != 1 || f[0].Params["plan"] != "Basic" || f[0].Params["feature"] != "always_on" {
		t.Errorf("refusal = %+v", f)
	}
	if reason := i18n.From(err).Params["reason"]; reason != "The account's plan, Basic, doesn't include sites that stay on when nobody visits. Choose a plan that does, or leave it off." {
		t.Errorf("refused with %v", reason)
	}
	// A disabled job runs nothing, so it needs no scheduled jobs.
	if got := planRefusals(t, e, createSite(t, e, SiteSpec{Name: "off", Schedules: []Schedule{{Name: "later", When: "@daily", Command: "x", Disabled: true}}})); got != nil {
		t.Errorf("a disabled job is refused: %v", got)
	}

	// The features a plan includes go through.
	plans.Put(acct, capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Features: []string{capabilities.FeatureAlwaysOn, capabilities.FeatureStaging}})
	s := e.create(t, SiteSpec{Name: "docs", Stack: StackStatic, AlwaysOn: true}, nil)
	if !s.Spec.AlwaysOn {
		t.Fatal("the site isn't always on")
	}
	staging := createSite(t, e, SiteSpec{Name: "docs-staging", Stack: StackStatic, Staging: &StagingLink{Of: s.ID}})
	if got := planRefusals(t, e, staging); got != nil {
		t.Errorf("a staging copy on a plan with them: %v", got)
	}

	// Once the account is on a plan without them, what the site has keeps
	// working and other changes go through, but nothing more is turned on.
	plans.Put(acct, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic"})
	s = e.update(t, s.ID, func(spec *SiteSpec) { spec.Env = map[string]string{"MODE": "quiet"} })
	if !s.Spec.AlwaysOn || s.Spec.Env["MODE"] != "quiet" {
		t.Errorf("site = %+v", s.Spec)
	}
	cache := s.Spec
	cache.Rules.Cache = &CacheRule{Enabled: true}
	update := changeset.Change{Op: changeset.OpUpdate, Kind: Site.Name(), ID: s.ID, Revision: s.Revision, Spec: modulestest.JSON(t, cache)}
	if got := planRefusals(t, e, update); !slices.Equal(got, []string{"spec.rules.cache.enabled=capabilities.not_in_plan"}) {
		t.Errorf("turning the page cache on = %v", got)
	}
	if got := planRefusals(t, e, staging); !slices.Equal(got, []string{"spec.staging=capabilities.not_in_plan"}) {
		t.Errorf("a staging copy on a plan without them = %v", got)
	}

	// An account without hosting, or a server without the hosting module,
	// holds nothing back.
	plans.Remove(acct)
	if got := planRefusals(t, e, update); got != nil {
		t.Errorf("an account without hosting = %v", got)
	}
	plans.Put(acct, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic"})
	e.SetAvailable(t, "hosting", false)
	if got := planRefusals(t, e, update); got != nil {
		t.Errorf("without the hosting module = %v", got)
	}
}

// A plan that keeps an account in containers, or in a system container or
// VM, keeps its sites from running anything on the server itself.
func TestSitesStayWithinTheirPlansIsolation(t *testing.T) {
	plans := capabilitiestest.NewPlans()
	e := newTestEnvWith(t, testEnvOptions{Plans: plans})
	acct := e.scope.ID
	put := func(level capabilities.PlanIsolation) {
		plans.Put(acct, capabilities.AccountPlan{ID: "plan_iso", Name: "Isolated", Isolation: level,
			Features: []string{capabilities.FeatureContainers, capabilities.FeatureCron}})
	}
	php := SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}}
	container := SiteSpec{Name: "app", Stack: StackContainer, Container: ContainerSettings{Image: "ghcr.io/example/app:1.2"}}
	incus := SiteSpec{Name: "vm", Stack: StackIncus, Incus: IncusSettings{Instance: "shop"}}
	files := SiteSpec{Name: "files", Stack: StackStatic}
	hugo := SiteSpec{Name: "blog", Framework: "hugo"}
	built := SiteSpec{Name: "built", Stack: StackStatic, Source: SiteSource{Type: SourceUpload}, Build: BuildSettings{Commands: []string{"make"}},
		Hooks: DeployHooks{After: []string{"notify"}}, Schedules: []Schedule{{Name: "sync", When: "@hourly", Command: "sync"}}}

	put(capabilities.IsolationSandbox)
	for _, spec := range []SiteSpec{php, container, files, built} {
		if got := planRefusals(t, e, createSite(t, e, spec)); got != nil {
			t.Errorf("%s in a sandbox = %v", spec.Name, got)
		}
	}

	put(capabilities.IsolationContainer)
	for _, spec := range []SiteSpec{container, incus, files} {
		if got := planRefusals(t, e, createSite(t, e, spec)); got != nil {
			t.Errorf("%s in containers = %v", spec.Name, got)
		}
	}
	if got := planRefusals(t, e, createSite(t, e, php)); !slices.Equal(got, []string{"spec.stack=web.plan_isolation"}) {
		t.Errorf("PHP in containers = %v", got)
	}
	for _, spec := range []SiteSpec{hugo, {Name: "found", Stack: StackStatic, Framework: "auto"}} {
		if got := planRefusals(t, e, createSite(t, e, spec)); !slices.Equal(got, []string{"spec.framework=web.plan_isolation"}) {
			t.Errorf("a static framework that builds, %s, in containers = %v", spec.Framework, got)
		}
	}
	got := planRefusals(t, e, createSite(t, e, built))
	for _, path := range []string{"spec.build.commands", "spec.hooks", "spec.schedules"} {
		if !slices.Contains(got, path+"=web.plan_isolation") {
			t.Errorf("%s in containers isn't refused: %v", path, got)
		}
	}
	_, err := e.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{createSite(t, e, php)}})
	if f := i18n.From(err).Fields; len(f) != 1 || f[0].Message != "The account's plan, Isolated, keeps what its sites run in containers, "+
		"so a site of this stack can't run on the server itself. Serve static files, or run a container image or send requests to an Incus instance." {
		t.Errorf("refusal = %+v", f)
	}

	put(capabilities.IsolationVM)
	if got := planRefusals(t, e, createSite(t, e, container)); !slices.Equal(got, []string{"spec.stack=web.plan_isolation"}) {
		t.Errorf("a container image in a VM = %v", got)
	}
	for _, spec := range []SiteSpec{incus, files} {
		if got := planRefusals(t, e, createSite(t, e, spec)); got != nil {
			t.Errorf("%s in a VM = %v", spec.Name, got)
		}
	}

	// A site from before the account moved to the plan keeps running as it
	// does until someone changes what the plan keeps it from.
	plans.Remove(acct)
	s := e.create(t, SiteSpec{Name: "kept", Stack: StackStatic, Source: SiteSource{Type: SourceUpload}, Hooks: DeployHooks{After: []string{"notify"}}}, nil)
	put(capabilities.IsolationContainer)
	s = e.update(t, s.ID, func(spec *SiteSpec) { spec.Env = map[string]string{"MODE": "kept"} })
	if s.Spec.Env["MODE"] != "kept" {
		t.Errorf("site = %+v", s.Spec)
	}
	more := s.Spec
	more.Schedules = []Schedule{{Name: "sync", When: "@hourly", Command: "sync"}}
	update := changeset.Change{Op: changeset.OpUpdate, Kind: Site.Name(), ID: s.ID, Revision: s.Revision, Spec: modulestest.JSON(t, more)}
	if got := planRefusals(t, e, update); !slices.Contains(got, "spec.schedules=web.plan_isolation") {
		t.Errorf("adding a job in containers = %v", got)
	}
}
