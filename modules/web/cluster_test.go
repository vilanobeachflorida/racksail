package web

import (
	"context"
	"encoding/json"
	"net/netip"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// web2 stands in for a cluster of the panel's own server and one more, a
// simulated server of its own with an edge of its own.
type web2 struct {
	id      store.ID
	panel   agent.Client
	machine *sim.Machine
	agent   agent.Client
	edge    *activeEdge
}

func (w *web2) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return []capabilities.ClusterServer{
		{Name: "panel", Address: serverIP, Online: true},
		{ID: w.id, Name: "web2", Address: netip.MustParseAddr("203.0.113.12"), Online: true, Roles: []string{"web"}},
	}, nil
}

func (w *web2) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	if server == "" {
		return w.panel, nil
	}
	return w.agent, nil
}

func (w *web2) Moved(ctx context.Context, resource, server store.ID) error { return nil }

func (w *web2) Edge(ctx context.Context, server store.ID) (edge.Router, error) { return w.edge, nil }

// addAccount adds the test account's user and directory on web2.
func (w *web2) addAccount(t *testing.T, e *testEnv) {
	t.Helper()
	r, err := e.Store.Get(context.Background(), e.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	var spec account.AccountSpec
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(spec, system.AccountUIDMin+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(context.Background(), w.agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
}

// activeEdge is a fake edge whose activity the tests set.
type activeEdge struct {
	*fakeEdge
	activity []edge.RouteActivity
}

func (a *activeEdge) Activity(context.Context) ([]edge.RouteActivity, error) { return a.activity, nil }

// A site that runs on another server of the cluster is read and written
// there: its PHP errors, the requests that server's edge serves for it,
// and the uploads its deploys take.
func TestSiteOnAnotherServer(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), machine: m, agent: agent.NewLocal(m.Backend(), nil), edge: &activeEdge{fakeEdge: newFakeEdge()}}
	e := newTestEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	e.TurnOn(t, "cluster")
	w.panel = e.Agent
	site := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.com"}}, Stack: StackStatic}, nil)

	// The account and its site run on web2 now, as after a move, with
	// the account's user and the site's files there.
	w.addAccount(t, e)
	site.Server = w.id
	dir := SiteDir{Account: e.slug, Name: "blog"}.Path()
	if _, err := agent.EnsureDir.Call(ctx, w.agent, agent.EnsureDirInput{Path: dir + "/logs", Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.Backend().Files.WriteFile(ctx, dir+"/logs/php-error.log", []byte("[23-Nov-2026 10:00:00 UTC] PHP Warning:  logged on web2\n"), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}

	lines, err := e.mod.readLogs(ctx, e.Services, site, logsInput{Source: LogPHP})
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0].Message, "logged on web2") {
		t.Errorf("the site's PHP errors = %+v, %v", lines, err)
	}

	w.edge.activity = []edge.RouteActivity{{Owner: site.ID, Route: "main", Requests: 7}}
	if u, err := e.mod.siteUsage(ctx, e.Services, site); err != nil || u.Requests != 7 {
		t.Errorf("the site's requests = %+v, %v", u, err)
	}

	up, err := e.mod.upload(ctx, e.Services, site, []byte("PK\x03\x04 a deploy's files"), false)
	if err != nil {
		t.Fatal(err)
	}
	at := path.Join(dir, ".racksail", "uploads", up.Body.Upload)
	if _, err := m.Backend().Files.Stat(ctx, at); err != nil {
		t.Errorf("the upload isn't on web2: %v", err)
	}
	if e.exists(at) {
		t.Error("the upload is on the panel's own server")
	}
}

// A tool run in a site that runs on another server of the cluster runs
// there, beside the site's files.
func TestToolRunsOnTheSiteServer(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), machine: m, agent: agent.NewLocal(m.Backend(), nil), edge: &activeEdge{fakeEdge: newFakeEdge()}}
	e := newTestEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	e.TurnOn(t, "cluster")
	w.panel = e.Agent
	site := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}}, nil)
	if site.Status.Phase != store.PhaseReady {
		t.Fatalf("the site is %s: %s", site.Status.Phase, site.Status.Message)
	}
	res, err := e.Store.Get(ctx, site.ID)
	if err != nil {
		t.Fatal(err)
	}

	// The site runs on web2 now, as after a move, with the account's
	// user there.
	w.addAccount(t, e)
	site.Server, res.Server = w.id, w.id
	e.Machine.ResetCalls()
	m.ResetCalls()
	r := &siteReconciler{m: e.mod}
	if _, err := r.runTool(ctx, site, reconcile.Request{Resource: res, Read: e.Store}, RunInput{Tool: "php", Args: []string{"-v"}}); err != nil {
		t.Fatal(err)
	}
	ran := func(machine *sim.Machine) bool {
		for _, c := range machine.Calls() {
			if c.Area == "exec" && c.Op == "run" && strings.HasSuffix(c.Target, "systemd-run") {
				return true
			}
		}
		return false
	}
	if !ran(m) {
		t.Error("the tool didn't run on web2")
	}
	if ran(e.Machine) {
		t.Error("the tool ran on the panel's own server")
	}
}

// What another server's edge answers for its sites is measured with that
// server's name.
func TestRequestsOnAnotherServerAreMeasured(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), machine: m, agent: agent.NewLocal(m.Backend(), nil), edge: &activeEdge{fakeEdge: newFakeEdge()}}
	e := newTestEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	e.TurnOn(t, "cluster")
	w.panel = e.Agent
	site := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.com"}}, Stack: StackStatic}, nil)
	w.edge.activity = []edge.RouteActivity{{Owner: site.ID, Route: "main", Requests: 7}}

	samples, err := monitoringTargets{m: e.mod}.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range samples {
		if s.Name == "racksail_web_requests_total" && s.Resource == site.ID {
			found = s.Value == 7 && s.Labels["server"] == "web2" && s.Labels["route"] == "main"
		}
	}
	if !found {
		t.Errorf("the requests web2's edge answered aren't measured: %+v", samples)
	}
}

// A site on another server of the cluster installs the runtimes it needs
// there, though the panel's own server has them already.
func TestRuntimeInstalledOnTheSiteServer(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), machine: m, agent: agent.NewLocal(m.Backend(), nil), edge: &activeEdge{fakeEdge: newFakeEdge()}}
	e := newTestEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	e.TurnOn(t, "cluster")
	w.panel = e.Agent
	w.addAccount(t, e)
	spec := func(name string) SiteSpec {
		return SiteSpec{Name: name, Domains: []SiteDomain{{Name: name + ".example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}}
	}
	if s := e.create(t, spec("shop"), nil); s.Status.Phase != store.PhaseReady {
		t.Fatalf("the site is %s: %s", s.Status.Phase, s.Status.Message)
	}
	if rt := e.runtimeOf(t, RuntimePHP, "8.4"); !rt.Status.Installed {
		t.Fatalf("PHP 8.4 isn't installed: %+v", rt.Status)
	}
	if got, _ := m.Backend().Packages.Installed(ctx, "php8.4-fpm"); len(got) != 0 {
		t.Fatalf("PHP 8.4 is on web2 already: %v", got)
	}

	cs := e.MustApply(t, changeset.Request{Title: "Create blog on web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Site.Name(), Scope: e.scope, Server: w.id, Spec: modulestest.JSON(t, spec("blog")),
	}}})
	if s := e.site(t, cs.Changes[0].ID); s.Status.Phase != store.PhaseReady || s.Server != w.id {
		t.Fatalf("the site on web2 is %s on %q: %s", s.Status.Phase, s.Server, s.Status.Message)
	}
	got, err := m.Backend().Packages.Installed(ctx, "php8.4-fpm", "php8.4-cli")
	if err != nil || len(got) != 2 {
		t.Errorf("PHP 8.4's packages on web2: %v, %v", got, err)
	}
	composer := runtimeDir(RuntimeComposer, "2")
	patch := e.runtimeOf(t, RuntimeComposer, "2").Status.Patch
	if info, err := m.Backend().Files.Stat(ctx, composer); err != nil || info.Target != patch {
		t.Fatalf("Composer on web2 = %+v, %v, want %s", info, err, patch)
	}

	// web2 still has an older Composer, as before an update: the site
	// brings it to the panel's and removes the old one.
	old := runtimeDir(RuntimeComposer, "2.9.0")
	if _, err := agent.Execute(ctx, w.agent, []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: old, Mode: 0o755}),
		agent.EnsureSymlink.Step(agent.EnsureSymlinkInput{Path: composer, Target: "2.9.0"}),
	}, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	e.update(t, cs.Changes[0].ID, func(s *SiteSpec) { s.Env = map[string]string{"MODE": "quiet"} })
	if info, err := m.Backend().Files.Stat(ctx, composer); err != nil || info.Target != patch {
		t.Errorf("Composer on web2 after the update = %+v, %v, want %s", info, err, patch)
	}
	if _, err := m.Backend().Files.Stat(ctx, old); err == nil {
		t.Error("the older Composer is still on web2")
	}
}
