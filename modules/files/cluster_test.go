package files

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// web2 stands in for a cluster of the panel's own server and one more, a
// simulated server of its own.
type web2 struct {
	id      store.ID
	panel   agent.Client
	machine *sim.Machine
	agent   agent.Client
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

// The files of an account that runs on another server of a cluster are
// there: the file manager and what other modules read and write of them
// reach that server's files, not the panel's own.
func TestFilesOnAnotherServer(t *testing.T) {
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), machine: m, agent: agent.NewLocal(m.Backend(), nil)}
	e := newEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	e.TurnOn(t, "cluster")
	w.panel = e.Agent

	// The account runs on web2, with its user and files there.
	acct, err := account.Kind.Get(ctx, e.Store, e.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(acct.Spec, acct.Status.UID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, w.agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, acct.ID)
		if err != nil {
			return err
		}
		r.Server = w.id
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := MakeDir.Call(ctx, w.agent, MakeDirInput{PathInput: e.at("site"), Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Write.Call(ctx, w.agent, WriteInput{PathInput: e.at("site/index.html"), Content: []byte("<h1>web2</h1>\n")}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}

	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	var listing Listing
	if code := call(t, http.MethodGet, base+"/entries?path=site", nil, &listing); code != http.StatusOK || len(listing.Entries) != 1 || listing.Entries[0].Name != "index.html" {
		t.Fatalf("the file manager lists %d %+v", code, listing)
	}
	if code := call(t, http.MethodPut, base+"/content", map[string]any{"path": "site/about.html", "content": "<p>about</p>\n", "create": true}, nil); code != http.StatusOK {
		t.Fatalf("saving = %d", code)
	}
	dir := system.AccountDir(e.slug) + "/site/"
	if _, err := m.Backend().Files.Stat(ctx, dir+"about.html"); err != nil {
		t.Errorf("the file saved isn't on web2: %v", err)
	}
	if e.exists(dir + "about.html") {
		t.Error("the file saved is on the panel's own server")
	}

	files, err := capabilities.Files.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	r, err := files.Open(ctx, e.scope.ID, "site/index.html")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, _ := io.ReadAll(r); string(got) != "<h1>web2</h1>\n" {
		t.Errorf("another module reads %q", got)
	}
}
