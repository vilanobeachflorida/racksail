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
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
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
	r, err := e.Store.Get(ctx, e.scope.ID)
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
	if _, err := agent.Execute(ctx, w.agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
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
