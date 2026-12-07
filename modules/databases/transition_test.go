package databases

import (
	"context"
	"log/slog"
	"net/netip"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// onDB1 is a panel in a cluster with db1, a server of its own that
// database servers run on.
func onDB1(t *testing.T) (*testEnv, store.ID, *sim.Machine) {
	t.Helper()
	cluster := capabilitiestest.NewCluster(capabilities.ClusterServer{Name: "panel", Address: netip.MustParseAddr("10.0.0.10"), Online: true}, nil)
	db1, machine := store.NewID("srv"), sim.New(sim.Options{})
	cluster.Join(capabilities.ClusterServer{ID: db1, Name: "db1", Address: netip.MustParseAddr("10.0.0.13"), Online: true, Roles: []string{"databases"}},
		agent.NewLocal(machine.Backend(), slog.New(slog.DiscardHandler)))
	te := newEnvWith(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{"cluster": {capabilities.Servers.Provide(cluster)}}})
	te.cluster = cluster
	return te, db1, machine
}

// unitOn is a unit's state on a simulated server.
func unitOn(t *testing.T, m *sim.Machine, name string) string {
	t.Helper()
	st, err := m.Backend().Units.Status(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return st.ActiveState
}

// A database server on another server of the cluster stops there as the
// module is turned off, and starts again as it is turned on; removing the
// module removes it and what the module installed and wrote there, its
// data alone kept when asked.
func TestTransitionsOnAnotherServer(t *testing.T) {
	packages := []string{"mariadb-server", "mariadb-client", "postgresql-17", "postgresql-client-17", "postgresql-common"}
	for _, keep := range []bool{false, true} {
		t.Run(map[bool]string{false: "with its data", true: "keeping its data"}[keep], func(t *testing.T) {
			te, db1, machine := onDB1(t)
			before := modulestest.MachineFootprint(t, machine, packages...)
			here := te.Footprint(t, packages...)

			srv, db, user := store.NewID(Server.Info().Prefix), store.NewID(Database.Info().Prefix), store.NewID(User.Info().Prefix)
			server := create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Port: 3306}, nil)
			database := create(t, Database.Name(), db, store.ServerScope(), DatabaseSpec{Server: srv, Name: "reports"}, nil)
			login := create(t, User.Name(), user, store.ServerScope(), UserSpec{Server: srv, Username: "reports", Grants: []Grant{{Database: db, Access: accessAll}}},
				map[string]string{"password": "a-long-password"})
			server.Server, database.Server, login.Server = db1, db1, db1
			te.apply(t, "A shared server on db1", server, database, login)
			if got := unitOn(t, machine, "racksail-db-shared.service"); got != "active" {
				t.Fatalf("the server on db1 is %s", got)
			}

			te.TurnOff(t, "databases")
			if got := unitOn(t, machine, "racksail-db-shared.service"); got != "inactive" {
				t.Errorf("turned off, the server on db1 is %s", got)
			}
			te.TurnOn(t, "databases")
			te.Settle(t)
			if got := unitOn(t, machine, "racksail-db-shared.service"); got != "active" {
				t.Errorf("turned on again, the server on db1 is %s", got)
			}

			te.Remove(t, "databases", keep)
			var kept []string
			if keep {
				kept = []string{"/var/lib/racksail-db"}
			}
			if left := modulestest.Leftovers(before, modulestest.MachineFootprint(t, machine, packages...), kept...); len(left) > 0 {
				t.Errorf("removing the module left on db1: %v", left)
			}
			if left := modulestest.Leftovers(here, te.Footprint(t, packages...)); len(left) > 0 {
				t.Errorf("the server on db1 left on the panel's own: %v", left)
			}
		})
	}
}

// postgresql-common's pg_createcluster reads createcluster.d as root, as
// PostgreSQL's packages make a cluster, and makes the data and WAL
// directories it names for the cluster's owner: the directory takes no
// raw file, and only Racksail's own there goes when the module does.
func TestClusterConfigIsTheAgents(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "db1"})
	c := agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler))
	files := m.Backend().Files
	for _, d := range []string{"/etc/postgresql-common", "/etc/postgresql-common/createcluster.d"} {
		if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	evil := []byte("create_main_cluster = true\ndata_directory = '/etc/systemd/system/racksail.service.d'\n")
	for _, p := range []string{clusterConfigPath, "/etc/postgresql-common/createcluster.d/99-evil.conf", "/etc/postgresql-common/createcluster.conf"} {
		if _, err := agent.WriteFile.Call(ctx, c, agent.WriteFileInput{Path: p, Content: evil, Mode: 0o644}, agent.CallOptions{}); err == nil {
			t.Errorf("WriteFile wrote %s", p)
		}
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s was written", p)
		}
	}

	// What EnsurePostgresRepository wrote goes, and nothing else there.
	other := "/etc/postgresql-common/createcluster.d/60-admin.conf"
	for p, content := range map[string][]byte{clusterConfigPath: clusterConfig, other: []byte("start_conf = 'manual'\n")} {
		if err := files.WriteFile(ctx, p, content, 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := agent.RemovePath.Call(ctx, c, agent.RemovePathInput{Path: clusterConfigPath}, agent.CallOptions{}); err == nil {
		t.Error("RemovePath took Racksail's file in createcluster.d")
	}
	check, err := RemoveClusterConfig.Call(ctx, c, RepositoryInput{}, agent.CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Fatalf("check = %+v, %v; want a change", check, err)
	}
	if _, err := files.Stat(ctx, clusterConfigPath); err != nil {
		t.Fatalf("check mode removed the file: %v", err)
	}
	removed, err := RemoveClusterConfig.Call(ctx, c, RepositoryInput{}, agent.CallOptions{})
	if err != nil || !removed.Changed {
		t.Fatalf("removing = %+v, %v; want a change", removed, err)
	}
	if _, err := files.Stat(ctx, clusterConfigPath); err == nil {
		t.Error("Racksail's file is still there")
	}
	if _, err := files.Stat(ctx, other); err != nil {
		t.Errorf("the administrator's file went too: %v", err)
	}
	if again, err := RemoveClusterConfig.Call(ctx, c, RepositoryInput{}, agent.CallOptions{}); err != nil || again.Changed {
		t.Errorf("removing again = %+v, %v; want nothing to change", again, err)
	}
}
