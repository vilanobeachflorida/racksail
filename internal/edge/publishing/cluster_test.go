package publishing

import (
	"context"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// otherServers stands in for the cluster's servers: one more server, whose
// edge is a table of its own, reached as the panel's agent.
type otherServers struct {
	mu     sync.Mutex
	agent  agent.Client
	tables map[store.ID]*edge.Table
}

func (o *otherServers) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return nil, nil
}

func (o *otherServers) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	return o.agent, nil
}

func (o *otherServers) Moved(ctx context.Context, resource, server store.ID) error { return nil }

func (o *otherServers) Edge(ctx context.Context, server store.ID) (edge.Router, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.tables[server] == nil {
		o.tables[server] = edge.NewTable()
	}
	return o.tables[server], nil
}

// A publication placed on another server of a cluster is served by that
// server's edge, which can't put the panel's sign-in in front, and taken
// off it with its owner.
func TestPublicationOnAnotherServer(t *testing.T) {
	ctx := context.Background()
	servers := &otherServers{tables: map[store.ID]*edge.Table{}}
	te := newEnv(t, "server.example.test", map[string][]capabilities.Provision{"cluster": {capabilities.Servers.Provide(servers)}})
	servers.agent = te.Agent
	scope := te.Account(t)
	app := te.newApp(t, scope, appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}})
	pub := te.publications(t, app)["web"]
	if _, ok := te.routes(t)[string(pub.ID)+"/web"]; !ok {
		t.Fatal("the panel's edge doesn't serve the publication")
	}

	web2 := store.NewID("srv")
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, pub.ID)
		if err != nil {
			return err
		}
		r.Server = web2
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if err := te.Runner.Reconcile(ctx, pub.ID, nil); err != nil {
		t.Fatal(err)
	}
	routes, _ := servers.tables[web2].Routes(ctx)
	if len(routes) != 1 || routes[0].Owner != pub.ID || routes[0].Auth != nil {
		t.Fatalf("web2's edge serves %+v", routes)
	}

	// The panel's sign-in needs the panel's own server's edge.
	obj, err := PublicationKind.Get(ctx, te.Store, pub.ID)
	if err != nil {
		t.Fatal(err)
	}
	obj.Spec.Access = capabilities.EdgePanel
	if _, err := (publicationReconciler{te.service}).Plan(ctx, obj, reconcile.Request{}); !ErrNoForwardAuth.Is(err) {
		t.Errorf("the panel's sign-in on another server's edge = %v", err)
	}

	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: appKind.Name(), ID: app}}})
	if routes, _ := servers.tables[web2].Routes(ctx); len(routes) != 0 {
		t.Errorf("web2's edge still serves %+v", routes)
	}
}
