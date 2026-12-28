package web

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// archived is what an account's archive has of sites, with the files of each
// packed.
func (e *testEnv) archived(t *testing.T, ids ...store.ID) capabilities.ArchiveImport {
	t.Helper()
	ctx := context.Background()
	dir := system.StateDir + "/backups/archives/arc_1"
	if _, err := agent.EnsureDir.Call(ctx, e.Agent, agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	out := capabilities.ArchiveImport{
		Source:    capabilities.ArchiveSource{Product: capabilities.ProductRacksail, Hostname: "old.example.com"},
		Resources: map[store.ID]capabilities.ArchivedResource{},
	}
	for _, id := range ids {
		r, err := e.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		exp, err := accountArchive{m: e.mod}.Export(ctx, e.Store, r, dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := agent.Execute(ctx, e.Agent, exp.Steps, agent.CallOptions{}, nil); err != nil {
			t.Fatal(err)
		}
		out.Items, out.Secrets = append(out.Items, exp.Items...), append(out.Secrets, exp.Secrets...)
		out.Resources[id] = capabilities.ArchivedResource{Kind: r.Kind, ID: r.ID, Labels: r.Labels, Spec: r.Spec}
		for _, c := range exp.Contents {
			out.Data = append(out.Data, capabilities.ImportData{Item: c.Item, Name: c.Name, Type: c.Type, Format: c.Format, Path: path.Join(dir, c.Path)})
		}
	}
	return out
}

// planImport plans an archive's import into an account as the backups module
// does: the items of one type after those of another.
func (e *testEnv) planImport(t *testing.T, scope store.Scope, archive capabilities.ArchiveImport) capabilities.ArchivePlan {
	t.Helper()
	out := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	for _, typ := range capabilities.ItemOrder {
		req := archive
		req.Scope, req.IDs, req.Items = scope, out.IDs, nil
		for _, it := range archive.Items {
			if it.Type == typ {
				req.Items = append(req.Items, it)
			}
		}
		if len(req.Items) == 0 {
			continue
		}
		plan, err := accountArchive{m: e.mod}.Import(context.Background(), e.Store, req)
		if err != nil {
			t.Fatal(err)
		}
		out.Changes, out.Steps = append(out.Changes, plan.Changes...), append(out.Steps, plan.Steps...)
		out.Skipped = append(out.Skipped, plan.Skipped...)
		for k, id := range plan.IDs {
			out.IDs[k] = id
		}
	}
	return out
}

// tarNames are the names of what a .tar.gz on the simulated server holds.
func (e *testEnv) tarNames(t *testing.T, name string) []string {
	t.Helper()
	zr, err := gzip.NewReader(strings.NewReader(e.file(t, name)))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for tr := tar.NewReader(zr); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSuffix(path.Clean(h.Name), "/"))
	}
}

// tree lists the files under a directory of the simulated server.
func (e *testEnv) tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	var walk func(string)
	walk = func(p string) {
		list, err := e.Machine.Backend().Files.ReadDir(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range list {
			if x.IsDir() {
				walk(x.Path)
			} else {
				out = append(out, strings.TrimPrefix(x.Path, dir+"/"))
			}
		}
	}
	walk(dir)
	return out
}

// write puts a file of an account on the simulated server.
func (e *testEnv) write(t *testing.T, slug, name, content string) {
	t.Helper()
	ctx := context.Background()
	owner := system.Owner{User: slug, Group: slug}
	if _, err := agent.EnsureDir.Call(ctx, e.Agent, agent.EnsureDirInput{Path: path.Dir(name), Mode: 0o750, Owner: owner, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Machine.Backend().Files.WriteFile(ctx, name, []byte(content), 0o644, owner); err != nil {
		t.Fatal(err)
	}
}

// deployedShop is a site deployed from Git twice and rolled back, with files
// its releases share, a worker and a scheduled job.
func (e *testEnv) deployedShop(t *testing.T, url string) *store.Object[SiteSpec, SiteStatus] {
	t.Helper()
	commit := func(text string) SimCommit {
		return SimCommit{Author: "Ann", Message: text, Files: map[string]string{"package.json": `{"name":"shop"}`, "server.js": "// " + text}}
	}
	SimulateRepository(url, map[string]SimCommit{"main": commit("first")})
	s := e.create(t, SiteSpec{
		Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackNode, Runtime: RuntimeRef{Version: "24"},
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url, AutoDeploy: true}, Keep: 7},
		Build:  BuildSettings{TimeoutMinutes: 7}, Hooks: DeployHooks{After: []string{"node migrate.js"}}, Shared: []string{"uploads"},
		Processes: []Process{{Name: "web", Command: "node server.js"}, {Name: "queue", Command: "node queue.js"}},
		Schedules: []Schedule{{Name: "cleanup", When: "@daily", Command: "node cleanup.js"}},
	}, map[string]string{"source.git.webhookSecret": "s3cret"})
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	SimulatePush(url, "main", commit("second"))
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	e.act(t, Site.Name(), s.ID, actionRollback, RollbackInput{})
	e.write(t, e.slug, path.Join(siteDirOf(e.slug, "shop"), "shared", "uploads", "logo.svg"), "<svg/>")
	s = e.site(t, s.ID)
	if s.Status.Phase != store.PhaseReady || s.Status.Release != "r1" || s.Spec.Release != "r1" || len(s.Status.Releases) != 2 {
		t.Fatalf("the site is %s, %q of %+v is live: %s", s.Status.Phase, s.Status.Release, s.Status.Releases, s.Status.Message)
	}
	return s
}

// started are the units that were started or enabled since the calls were
// last forgotten.
func (e *testEnv) startedUnits() []string {
	var out []string
	for _, c := range e.Machine.Calls() {
		if c.Area == "units" && (c.Op == "start" || c.Op == "enable" || c.Op == "restart") {
			out = append(out, c.Target)
		}
	}
	return out
}

// Sites of an account's archive are the same sites where they go: with every
// file where it was, the release that was live and those to go back to, and
// the settings and secrets they deploy with. What the archive has no use for,
// or that is of the server it was made on, stays out of it.
func TestAccountsSitesTravelWhole(t *testing.T) {
	restores := capabilitiestest.NewRestores()
	e := newTestEnvWith(t, testEnvOptions{Restores: restores})
	url := "https://git.example.com/acme/travels.git"
	shop := e.deployedShop(t, url)
	blog := e.create(t, SiteSpec{Name: "blog", Stack: StackPHP, Source: SiteSource{Type: SourceDirect}}, nil)
	from, blogFrom := siteDirOf(e.slug, "shop"), siteDirOf(e.slug, "blog")
	e.write(t, e.slug, path.Join(blogFrom, "files", "index.php"), "<?php // blog")
	e.write(t, e.slug, path.Join(blogFrom, "files", "wp-content", "uploads", "a.txt"), "a")
	e.write(t, e.slug, path.Join(from, ".racksail", "deploy_key"), "not a key")
	e.write(t, e.slug, path.Join(from, ".racksail", "edge-access"), "")

	archive := e.archived(t, shop.ID, blog.ID)
	for _, name := range e.tarNames(t, archive.Data[0].Path) {
		if strings.Contains(name, "deploy_key") || strings.Contains(name, "edge-access") {
			t.Errorf("the archive has %s", name)
		}
	}
	archive.Domains = map[string]string{"shop.example.com": "shop.example.net"}
	other, slug := e.account(t)
	plan := e.planImport(t, other, archive)
	if len(plan.Changes) != 2 || len(plan.Skipped) != 0 {
		t.Fatalf("the import makes %d resources and leaves out %+v", len(plan.Changes), plan.Skipped)
	}
	newShop, newBlog := plan.IDs[archive.Items[0].Key], plan.IDs[siteItemKey(blog.Spec)]

	// Nothing of them starts, deploys or goes live before their files are
	// there.
	restores.Await(newShop, newBlog)
	e.Machine.ResetCalls()
	e.MustApply(t, changeset.Request{Title: "Import", Changes: plan.Changes})
	base := unitBase(slug, "shop")
	for _, u := range e.startedUnits() {
		if strings.HasPrefix(u, unitBase(slug, "")) {
			t.Errorf("%s was started or enabled before the site's files were there", u)
		}
	}
	for _, id := range []store.ID{newShop, newBlog} {
		if s := e.site(t, id); s.Status.Phase != store.PhasePending || s.Status.Code != ErrAwaitsData.Code || !strings.Contains(s.Status.Message, s.Spec.Name) || s.Status.Release != "" {
			t.Errorf("%s waits as %s %s: %s", s.Spec.Name, s.Status.Phase, s.Status.Code, s.Status.Message)
		}
	}

	if _, err := agent.Execute(context.Background(), e.Agent, plan.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	restores.Await()
	for _, id := range []store.ID{newShop, newBlog} {
		if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
			t.Fatal(err)
		}
	}
	got := e.site(t, newShop)
	if got.Status.Phase != store.PhaseReady || got.Status.Release != "r1" || len(got.Status.Releases) != 2 {
		t.Errorf("the shop is %s, %q of %+v is live: %s", got.Status.Phase, got.Status.Release, got.Status.Releases, got.Status.Message)
	}
	for _, u := range []string{base + ".socket", base + "-worker-queue.service", base + "-job-cleanup.timer"} {
		e.RequireUnit(t, u, "active")
	}
	want := shop.Spec
	want.Domains = []SiteDomain{{Name: "shop.example.net"}}
	want.Port, want.Source.Git.WebhookSecret, want.Source.Git.DeployKey = got.Spec.Port, got.Spec.Source.Git.WebhookSecret, got.Spec.Source.Git.DeployKey
	if !reflect.DeepEqual(got.Spec, want) || got.Spec.Port == shop.Spec.Port || got.Spec.Source.Git.WebhookSecret == "" || got.Spec.Source.Git.WebhookSecret == shop.Spec.Source.Git.WebhookSecret {
		t.Errorf("the shop's settings came over as %+v, not %+v", got.Spec, want)
	}
	to := siteDirOf(slug, "shop")
	kept := func(names []string) []string {
		return slices.DeleteFunc(names, func(n string) bool { return strings.HasPrefix(n, ".racksail/") || strings.HasPrefix(n, "tmp/") })
	}
	if had, has := kept(e.tree(t, from)), kept(e.tree(t, to)); !slices.Equal(had, has) || !slices.Contains(has, "shared/uploads/logo.svg") {
		t.Errorf("the shop has %q, not %q", has, had)
	}
	if e.exists(path.Join(to, ".racksail", "deploy_key")) {
		t.Error("the shop came with a key of the server it was on")
	}
	if b := e.site(t, newBlog); b.Status.Phase != store.PhaseReady || e.file(t, path.Join(siteDirOf(slug, "blog"), "files", "index.php")) != "<?php // blog" ||
		!slices.Equal(kept(e.tree(t, siteDirOf(slug, "blog"))), kept(e.tree(t, blogFrom))) {
		t.Errorf("the blog is %s: %s, with %q", b.Status.Phase, b.Status.Message, e.tree(t, siteDirOf(slug, "blog")))
	}

	// It deploys as it did.
	head := SimulatePush(url, "main", SimCommit{Author: "Ann", Message: "Third", Files: map[string]string{"package.json": `{"name":"shop"}`, "server.js": "// third"}})
	if res := e.push(t, newShop, "s3cret", map[string]any{"ref": "refs/heads/main", "after": head}); res.Result != "deployed" {
		t.Fatalf("a push did %q: %s", res.Result, res.Reason)
	}
	if got = e.site(t, newShop); got.Status.Release != "r3" || e.file(t, path.Join(to, "releases", "r3", "server.js")) != "// third" {
		t.Errorf("after a push %q is live", got.Status.Release)
	}
}

// An account whose plan holds scheduled jobs back gets its sites without
// them, and learns of each. The archive lists the jobs beside the settings
// that have them, so a job that came with its site isn't told of.
func TestAccountsJobsTravelWithTheirSites(t *testing.T) {
	plans := capabilitiestest.NewPlans()
	e := newTestEnvWith(t, testEnvOptions{Plans: plans})
	site := e.create(t, SiteSpec{Name: "app", Stack: StackNode, Runtime: RuntimeRef{Version: "24"}, Source: SiteSource{Type: SourceDirect},
		Processes: []Process{{Name: "web", Command: "node server.js"}},
		Schedules: []Schedule{{Name: "daily", When: "@daily", Command: "node daily.js"}, {Name: "hourly", When: "@hourly", Command: "node hourly.js"}}}, nil)
	archive := e.archived(t, site.ID)
	brought := func(plan capabilities.AccountPlan) (SiteSpec, []capabilities.SkippedItem) {
		t.Helper()
		other, _ := e.account(t)
		plans.Put(other.ID, plan)
		out := e.planImport(t, other, archive)
		if len(out.Changes) != 1 {
			t.Fatalf("on %s the import makes %+v", plan.Name, out.Changes)
		}
		var spec SiteSpec
		if err := json.Unmarshal(out.Changes[0].Spec, &spec); err != nil {
			t.Fatal(err)
		}
		if got := planRefusals(t, e, out.Changes[0]); got != nil {
			t.Errorf("on %s the plan refuses the site: %v", plan.Name, got)
		}
		return spec, out.Skipped
	}
	pro := capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Isolation: capabilities.IsolationSandbox, Features: []string{capabilities.FeatureCron}}
	if spec, skipped := brought(pro); len(spec.Schedules) != 2 || len(skipped) != 0 {
		t.Errorf("on a plan with scheduled jobs: jobs %+v, left out %+v", spec.Schedules, skipped)
	}
	basic := capabilities.AccountPlan{ID: "plan_basic", Name: "Basic", Isolation: capabilities.IsolationSandbox}
	reason := jobsOutsidePlan(basic)
	want := []capabilities.SkippedItem{{Key: "cron:app:daily", Reason: reason}, {Key: "cron:app:hourly", Reason: reason}}
	if spec, skipped := brought(basic); len(spec.Schedules) != 0 || !slices.Equal(skipped, want) {
		t.Errorf("on a plan without them: jobs %+v, left out %+v, want %+v", spec.Schedules, skipped, want)
	}
}

// A site that comes back uses the database that comes back with it, or its
// own when that was never gone, and none that isn't its account's.
func TestSitesFindTheirDatabaseAgain(t *testing.T) {
	e := newDBEnv(t)
	ctx := context.Background()
	db := e.database(t, e.scope, e.slug, e.slug+"_shop", "")
	shop := e.create(t, SiteSpec{Name: "shop", Stack: StackStatic, Database: db}, nil)
	archive := e.archived(t, shop.ID)
	key := archive.Items[0].Site.Databases[0]
	database := func(scope store.Scope, ids map[string]store.ID) store.ID {
		t.Helper()
		req := archive
		req.Scope, req.IDs = scope, ids
		plan, err := accountArchive{m: e.mod}.Import(ctx, e.Store, req)
		if err != nil || len(plan.Changes) != 1 {
			t.Fatalf("the import = %+v, %v", plan, err)
		}
		var spec SiteSpec
		if err := json.Unmarshal(plan.Changes[0].Spec, &spec); err != nil {
			t.Fatal(err)
		}
		return spec.Database
	}
	if got := database(e.scope, map[string]store.ID{key: "db_new"}); got != "db_new" {
		t.Errorf("with a database that comes with it, the site uses %q", got)
	}
	if got := database(e.scope, nil); got != db {
		t.Errorf("made again beside its database, the site uses %q", got)
	}
	other, _ := e.account(t)
	if got := database(other, nil); got != "" {
		t.Errorf("in another account, the site uses %q", got)
	}
	e.update(t, shop.ID, func(s *SiteSpec) { s.Database = "" })
	e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: databaseKind, ID: db}}})
	if got := database(e.scope, nil); got != "" {
		t.Errorf("with its database deleted, the site uses %q", got)
	}
}
