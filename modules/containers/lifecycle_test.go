package containers

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// fakes are what the modules the containers module works with provide,
// in its tests.
type fakes struct {
	firewall  *capabilitiestest.Firewall
	bridges   *capabilitiestest.Bridges
	addresses *capabilitiestest.Addresses
	storage   *capabilitiestest.Storage
	edge      *capabilitiestest.Edge
	shares    *capabilitiestest.Archive
	snapshots *capabilitiestest.Snapshots
	restores  *capabilitiestest.Restores
	databases *capabilitiestest.Databases
	passwords *keptPasswords
	// plans, when set, stands in for the hosting module's plans.
	plans *capabilitiestest.Plans
}

// keptPasswords is the databases fake with the passwords the databases
// module keeps: a user's is there once its database is asked for.
type keptPasswords struct {
	*capabilitiestest.Databases
	secrets secrets.Store
	// socketOnly answers connections with the server's socket alone.
	socketOnly bool
}

func (k *keptPasswords) Connection(ctx context.Context, rd store.Reader, database store.ID) (capabilities.DatabaseConnection, error) {
	conn, err := k.Databases.Connection(ctx, rd, database)
	if k.socketOnly {
		conn.Host, conn.Port = "", 0
	}
	return conn, err
}

func (k *keptPasswords) Provision(ctx context.Context, rd store.Reader, req capabilities.DatabaseRequest) (capabilities.DatabasePlan, error) {
	plan, err := k.Databases.Provision(ctx, rd, req)
	if err == nil && plan.Connection.Password != "" && k.secrets != nil {
		err = k.secrets.Put(ctx, plan.Connection.Password, []byte("db-pass"))
	}
	return plan, err
}

func newFakes() *fakes {
	f := &fakes{
		firewall: capabilitiestest.NewFirewall(), bridges: capabilitiestest.NewBridges(),
		addresses: capabilitiestest.NewAddresses(capabilities.NetworkAddress{
			ID: store.NewID("addr"), IP: netip.MustParseAddr("192.168.1.10"), Prefix: 24, Interface: "enp1s0", Role: capabilities.AddressShared,
		}),
		storage: capabilitiestest.NewStorage(), edge: capabilitiestest.NewEdge(), snapshots: capabilitiestest.NewSnapshots(), restores: capabilitiestest.NewRestores(),
		shares:    capabilitiestest.NewArchive([]string{shareKind}, capabilities.ItemShare),
		databases: capabilitiestest.NewDatabases(),
	}
	f.passwords = &keptPasswords{Databases: f.databases}
	return f
}

// standIns are the modules the containers module requires and uses,
// providing the fakes.
func (f *fakes) standIns() []modules.Module {
	return []modules.Module{
		modulestest.StandIn("network", capabilities.Firewall.Provide(f.firewall), capabilities.Bridges.Provide(f.bridges), capabilities.Addresses.Provide(f.addresses)),
		modulestest.StandIn("storage", capabilities.Storage.Provide(f.storage)),
		newSharesModule(f.shares),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(f.snapshots), capabilities.Restores.Provide(f.restores)),
		modulestest.StandIn("databases", capabilities.Databases.Provide(f.passwords)),
	}
}

// core are the fakes of what the panel provides itself: publishing
// through the edge; and of the hosting module's plans, when a test has
// them.
func (f *fakes) core() map[string][]capabilities.Provision {
	out := map[string][]capabilities.Provision{"core": {capabilities.Edge.Provide(f.edge)}}
	if f.plans != nil {
		out["hosting"] = []capabilities.Provision{capabilities.Plans.Provide(f.plans)}
	}
	return out
}

func spec(t testing.TB, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

var docker = system.EngineRef{Runtime: system.RuntimeDocker}

// newEnv is a panel with the module and the modules it works with on.
func newEnv(t *testing.T, f *fakes) *modulestest.Env {
	t.Helper()
	return newEnvWith(t, f, modulestest.Options{})
}

// newEnvWith is newEnv with a panel set up by opts, such as with more of
// the core's kinds.
func newEnvWith(t *testing.T, f *fakes, opts modulestest.Options) *modulestest.Env {
	t.Helper()
	opts.Capabilities = f.core()
	e := modulestest.New(t, opts, append(f.standIns(), New())...)
	f.passwords.secrets = e.Services.Secrets
	for _, id := range []string{"storage", "shares", "backups", "databases", "containers"} {
		e.TurnOn(t, id)
	}
	return e
}

func TestLifecycle(t *testing.T) {
	f := newFakes()
	modulestest.Lifecycle(t, New(), modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			return []changeset.Change{{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
				Name: "web", Image: "nginx:1.27",
				Ports:   []AppPort{{Container: 80, Host: 8080, Open: true}},
				Volumes: []AppVolume{{Name: "html", Path: "/usr/share/nginx/html"}},
				Web:     &AppWeb{Port: 80, Publish: true, Access: AccessPublic},
			})}}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			c, ok := e.Machine.ContainerState(docker, "web")
			if !ok || c.State != "running" {
				t.Fatalf("the app's container is %+v", c)
			}
		},
		Packages: []string{"docker.io"},
	}, f.standIns()...)
}

func TestAppRunsAndPublishes(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	cs := e.MustApply(t, changeset.Request{Title: "Add jellyfin", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
			Name: "jellyfin", Image: "jellyfin/jellyfin:10.10",
			Ports:   []AppPort{{Container: 8920, Host: 8920, Open: true, From: []string{"192.168.1.0/24"}}},
			Volumes: []AppVolume{{Name: "config", Path: "/config"}, {Name: "cache", Path: "/cache", Exclude: true}},
			Web:     &AppWeb{Port: 8096, Publish: true, Access: AccessPublic, Host: "media.example.com"},
			GPU:     true,
		}),
	}}})
	id := cs.Changes[0].ID
	app, err := AppKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if app.Spec.DataDir != "/srv/racksail/apps/jellyfin" || app.Spec.Web.LocalPort != firstLocalPort {
		t.Fatalf("defaults: dataDir %q, local port %d", app.Spec.DataDir, app.Spec.Web.LocalPort)
	}
	if app.Status.Phase != store.PhaseReady || app.Status.Container == nil || app.Status.Container.State != "running" {
		t.Fatalf("status %+v", app.Status)
	}
	if app.Status.Image.Digest == "" || app.Status.Engine != "docker" {
		t.Fatalf("image %+v on %q", app.Status.Image, app.Status.Engine)
	}
	if app.Status.Web == nil || app.Status.Web.URL != "https://media.example.com" {
		t.Fatalf("web %+v", app.Status.Web)
	}
	if !f.firewall.Opened("tcp", 8920) {
		t.Fatal("the open port wasn't opened in the firewall")
	}
	// The firewall lets in only the network the port names, and the engine
	// publishes the port on every address for the firewall to decide.
	openings, err := f.firewall.Openings(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	lan := netip.MustParsePrefix("192.168.1.0/24")
	if len(openings) != 1 || !slices.Equal(openings[0].From, []netip.Prefix{lan}) || len(openings[0].To) != 0 {
		t.Fatalf("the open port's opening: %+v, want it from %s alone", openings, lan)
	}
	bound, _ := e.Machine.ContainerSpecOf(docker, "jellyfin")
	if !slices.ContainsFunc(bound.Ports, func(p system.PortBinding) bool { return p.HostPort == 8920 && p.HostIP == "" }) {
		t.Errorf("the open port isn't published on every address: %+v", bound.Ports)
	}
	c, ok := e.Machine.ContainerState(docker, "jellyfin")
	if !ok || c.State != "running" {
		t.Fatalf("container %+v", c)
	}
	for _, d := range []string{"/srv/racksail/apps/jellyfin/config", "/srv/racksail/apps/jellyfin/cache"} {
		if info, err := e.Machine.Backend().Files.Stat(ctx, d); err != nil || !info.IsDir() {
			t.Fatalf("%s: %v", d, err)
		}
	}
}
