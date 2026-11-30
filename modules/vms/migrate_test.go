package vms

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// twoServers is a panel with the module on and a cluster of its own
// server and another, each simulated.
func twoServers(t *testing.T) (*testEnv, *capabilitiestest.Cluster, *sim.Machine, capabilities.ClusterServer) {
	t.Helper()
	panel := sim.New(sim.Options{Hostname: "panel"})
	own := capabilities.ClusterServer{Name: "panel", Address: netip.MustParseAddr("10.0.0.11"), Online: true, Arch: "amd64", KVM: true, CPU: "Intel Core i7-12700"}
	cl := capabilitiestest.NewCluster(own, agent.NewLocal(panel.Backend(), nil))
	te := newEnv(t, modulestest.Options{Machine: panel}, capabilities.Servers.Provide(cl))
	te.TurnOn(t, "cluster")
	other := sim.New(sim.Options{Hostname: "web2"})
	web2 := capabilities.ClusterServer{ID: store.NewID("srv"), Name: "web2", Address: netip.MustParseAddr("10.0.0.12"), Online: true, Arch: "amd64", KVM: true, CPU: own.CPU}
	cl.Join(web2, agent.NewLocal(other.Backend(), nil))
	return te, cl, other, web2
}

// A running virtual machine with live migration on moves to another
// server while it runs: the other server gets Incus and the pool, the
// machine runs there and is gone from here, and the cluster is told.
func TestLiveMigration(t *testing.T) {
	te, cl, other, web2 := twoServers(t)
	s := debian("mover")
	s.LiveMigration = true
	obj := te.create(t, s)
	cs := te.action(t, obj.ID, "migrate", MigrateInput{Server: web2.ID, Live: true})
	var out MigrateOutput
	if json.Unmarshal(cs.Changes[0].Output, &out) != nil || out.Server != web2.ID || !out.Live {
		t.Errorf("output = %s", cs.Changes[0].Output)
	}
	in := instance(t, other, "mover")
	if in.State != system.StateRunning || in.Owner != string(obj.ID) {
		t.Errorf("on web2 = %+v", in)
	}
	if _, err := te.Machine.Backend().Virt.Instance(ctx, "mover"); err == nil {
		t.Error("the machine is still on the panel's server")
	}
	if cl.Moves()[obj.ID] != web2.ID {
		t.Errorf("moves = %v", cl.Moves())
	}
	if installed, _ := other.Backend().Packages.Installed(ctx, "incus"); len(installed) != 1 {
		t.Error("web2 didn't get Incus")
	}
	// Incus answered web2 on the module's own port, not the panel's, and
	// stopped once the move was done.
	if st, err := te.Machine.Backend().Virt.Status(ctx); err != nil || st.Listen != "" {
		t.Errorf("Incus still listens on %q after the move: %v", st.Listen, err)
	}
	sends := 0
	for _, c := range te.Machine.Calls() {
		if c.Area == "virt" && c.Op == "send" {
			sends++
		}
	}
	if sends != 1 {
		t.Errorf("%d sends", sends)
	}
}

// A machine that can't move is refused before anything happens: what
// stays on its server goes with it nowhere.
func TestMigrationRefused(t *testing.T) {
	te, _, _, web2 := twoServers(t)
	s := debian("stays")
	s.Disks = append(s.Disks, Disk{Name: "data", SizeGB: 5})
	obj := te.create(t, s)
	plain := te.create(t, debian("plain"))
	te.bridge(t, "rsbr0")
	carded := debian("carded")
	carded.Networks = []NIC{{Name: "eth0", Mode: "nat"}}
	nic := te.create(t, carded)
	for name, c := range map[string]struct {
		id   store.ID
		in   MigrateInput
		want string
	}{
		"extra disk":   {obj.ID, MigrateInput{Server: web2.ID}, "disks besides its root disk"},
		"network card": {nic.ID, MigrateInput{Server: web2.ID}, "bridges, which the Network module makes on the panel's own server alone"},
		"live off":     {plain.ID, MigrateInput{Server: web2.ID, Live: true}, "live migration is off"},
		"same server":  {plain.ID, MigrateInput{}, "runs there already"},
		"no such host": {plain.ID, MigrateInput{Server: store.NewID("srv")}, "isn't a server of the cluster"},
	} {
		_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Machine.Name(), ID: c.id, Action: "migrate", Input: spec(t, c.in)}}})
		if !ErrMigrate.Is(err) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	te.Settle(t)
	if in := instance(t, te.Machine, "plain"); in.State != system.StateRunning {
		t.Errorf("a refused move changed the machine: %+v", in)
	}
}

// Without the cluster module, moving is refused for want of it.
func TestMigrationNeedsCluster(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	obj := te.create(t, debian("alone"))
	_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Machine.Name(), ID: obj.ID, Action: "migrate", Input: spec(t, MigrateInput{Server: store.NewID("srv")})}}})
	if !ErrClusterNeeded.Is(err) {
		t.Errorf("moving without a cluster: %v", err)
	}
}

// The servers a machine can move to say whether it moves there, while it
// runs or not, and why not.
func TestMigrationTargets(t *testing.T) {
	te, cl, _, web2 := twoServers(t)
	s := debian("roamer")
	s.LiveMigration = true
	obj := te.create(t, s)
	far := capabilities.ClusterServer{ID: store.NewID("srv"), Name: "arm1", Address: netip.MustParseAddr("10.0.0.13"), Online: true, Arch: "arm64", KVM: true}
	cl.Join(far, agent.NewLocal(sim.New(sim.Options{Hostname: "arm1"}).Backend(), nil))
	srv := te.apiServer(t, te.Admin)
	var out TargetsOutput
	if code := call(t, http.MethodGet, srv.URL+"/api/v1/vms/machines/"+string(obj.ID)+"/targets", nil, &out.Body); code != http.StatusOK {
		t.Fatalf("targets = %d", code)
	}
	byName := map[string]MigrationTarget{}
	for _, tg := range out.Body.Servers {
		byName[tg.Name] = tg
	}
	if own := byName["panel"]; !own.Current || own.Moves {
		t.Errorf("its own server = %+v", own)
	}
	if got := byName["web2"]; got.Server != web2.ID || !got.Moves || !got.Live || got.Address != "10.0.0.12" {
		t.Errorf("web2 = %+v", got)
	}
	if got := byName["arm1"]; got.Moves || !strings.Contains(got.Reason, "arm64") {
		t.Errorf("an arm64 server = %+v", got)
	}
	if code := call(t, http.MethodGet, te.apiServer(t, nobody()).URL+"/api/v1/vms/machines/"+string(obj.ID)+"/targets", nil, nil); code != http.StatusNotFound && code != http.StatusForbidden {
		t.Errorf("targets without a grant = %d", code)
	}
}
