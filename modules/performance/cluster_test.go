package performance

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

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
	id    store.ID
	panel agent.Client
	agent agent.Client
	edge  *fakeEdge
}

func (w *web2) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return []capabilities.ClusterServer{
		{Name: "panel", Address: netip.MustParseAddr("10.0.0.10"), Online: true},
		{ID: w.id, Name: "web2", Address: netip.MustParseAddr("10.0.0.12"), Online: true, Roles: []string{"web"}},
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

// A site that runs on another server of the cluster is measured there:
// its PHP pool, the requests its pool's access log has, and what that
// server's edge answered for it.
func TestSiteOnAnotherServer(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), agent: agent.NewLocal(m.Backend(), nil), edge: &fakeEdge{Table: edge.NewTable(), entries: map[store.ID][]edge.AccessEntry{}}}
	e := newEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	e.TurnOn(t, "cluster")
	w.panel = e.Agent

	// The account runs on web2 with its site, whose user, files and pool
	// are there.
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
	s := e.site(t, "shop", nil)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		for _, id := range []store.ID{e.scope.ID, s.ID} {
			r, err := tx.Get(ctx, id)
			if err != nil {
				return err
			}
			r.Server = w.id
			if err := tx.Update(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.runPHPOn(t, m, s, 5, 128)
	at := e.clock.Now()
	e.accessLogOn(t, m, "shop", accessLine(at, 120, 30, "GET", "/")+accessLine(at, 2500, 80, "POST", "/checkout"))
	w.edge.answered(s.ID, edge.AccessEntry{Time: at, Method: "GET", Path: "/", Status: 200, DurationMS: 130, Cache: "MISS"})
	e.round(t)

	slow := false
	for _, d := range e.findings(t, s.ID).SlowRequests {
		if d.Path == "/checkout" && d.MaxMS == 2500 {
			slow = true
		}
	}
	if !slow {
		t.Errorf("the slow checkout on web2 wasn't read: %+v", e.findings(t, s.ID).SlowRequests)
	}
	series, err := e.m.store().Series(ctx, s.ID, at.Add(-time.Minute))
	if err != nil || len(series) == 0 {
		t.Fatalf("samples: %v, %v", series, err)
	}
	if v := series[len(series)-1].Values; v[mOPcacheLimit] != 128 || v[mEdgeRequests] != 1 {
		t.Errorf("the pool and the edge of web2 weren't read: %v", v)
	}
}
