package monitoring

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// web2 stands in for a cluster of the panel's own server and one more,
// whose edge is a fake of its own.
type web2 struct {
	id   store.ID
	edge *fakeEdge
}

func (w *web2) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return []capabilities.ClusterServer{
		{Name: "panel", Address: netip.MustParseAddr("10.0.0.10"), Online: true},
		{ID: w.id, Name: "web2", Address: netip.MustParseAddr("10.0.0.12"), Online: true, Roles: []string{"web"}},
	}, nil
}

func (w *web2) Agent(ctx context.Context, server store.ID) (agent.Client, error) { return nil, nil }

func (w *web2) Moved(ctx context.Context, resource, server store.ID) error { return nil }

func (w *web2) Edge(ctx context.Context, server store.ID) (edge.Router, error) { return w.edge, nil }

// A site that runs on another server of the cluster is served by that
// server's edge: its visitor analytics come from that edge's access log,
// and its requests and bandwidth from that edge's traffic.
func TestSiteOnAnotherServer(t *testing.T) {
	w := &web2{id: store.NewID("srv"), edge: newFakeEdge()}
	e := newTestEnvOf(t, []modules.Module{modulestest.StandIn("cluster", capabilities.Servers.Provide(w))})
	e.TurnOn(t, "cluster")
	ctx := context.Background()
	shop := e.site(t, "shop", "shop.example.com")
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, shop.ID)
		if err != nil {
			return err
		}
		r.Server = w.id
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, e.analyticsRequest(t, shop.ID))

	at := e.clock().Add(10 * time.Second)
	w.edge.served(shop.ID, entry(at, "203.0.113.5", "/", 200, firefox), entry(at.Add(time.Second), "203.0.113.5", "/cart", 200, firefox))
	e.minutes(t, 1)

	resp := e.api(t, e.owner()).Get("/api/v1/monitoring/sites/" + string(shop.ID) + "/analytics?from=" + url.QueryEscape(start.Format(time.RFC3339)))
	if resp.Code != http.StatusOK {
		t.Fatalf("analytics = %d %s", resp.Code, resp.Body)
	}
	if a := decode[AnalyticsReport](t, resp.Body.Bytes()); a.Totals.Requests != 2 || a.Totals.Pageviews != 2 {
		t.Errorf("the analytics of the site on web2 = %+v", a.Totals)
	}

	// The round took what the edge had served; what it serves next is
	// sampled at the next.
	w.edge.served(shop.ID, entry(e.clock(), "203.0.113.5", "/about", 200, firefox))
	samples := e.m.col.trafficSamples(ctx, e.advance(time.Minute))
	requests := false
	for _, s := range samples {
		if s.Key.Name == MetricRequests && s.Resource == shop.ID && s.Value > 0 {
			requests = true
		}
	}
	if !requests {
		t.Errorf("the requests web2's edge served aren't sampled: %+v", samples)
	}
}
