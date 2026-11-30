package marketplace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// web2 stands in for a cluster of the panel's own server and one more.
type web2 struct {
	id    store.ID
	panel agent.Client
	agent agent.Client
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

// fullDisk is the agent of a server whose filesystems have no room left.
type fullDisk struct{ agent.Client }

func (f fullDisk) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	out, err := f.Client.Call(ctx, op, input, opts)
	if err != nil || op != agent.GetMetrics.Name() {
		return out, err
	}
	var m agent.MachineMetrics
	if err := json.Unmarshal(out, &m); err != nil {
		return nil, err
	}
	for i := range m.System.Filesystems {
		m.System.Filesystems[i].FreeBytes = 0
	}
	return json.Marshal(m)
}

// An install into an account that runs on another server of the cluster
// needs free disk space on that server, where its data goes.
func TestInstallNeedsRoomOnTheAccountServer(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), agent: fullDisk{agent.NewLocal(m.Backend(), nil)}}
	te := newEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	te.TurnOn(t, "cluster")
	w.panel = te.Agent
	install := func(account store.Scope) (int, problem) {
		var p problem
		code := te.call(t, http.MethodPost, "/api/v1/catalog/install?dryRun=true", recipes.InstallInput{
			Source: recipes.Source{Catalog: te.cat, Item: "notes"}, Scope: account,
			Inputs: map[string]any{"title": "Welcome", "owner": "ann@example.com", "password": "correct-horse-battery"},
		}, &p)
		return code, p
	}
	here := te.Account(t)
	if code, p := install(here); code != http.StatusOK {
		t.Fatalf("an install on the panel's own server = %d %+v", code, p)
	}
	away := te.Account(t)
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, away.ID)
		if err != nil {
			return err
		}
		r.Server = w.id
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if code, p := install(away); code != http.StatusForbidden || !p.denied("free disk space") {
		t.Errorf("an install into an account on a full web2 = %d %+v", code, p)
	}
}
