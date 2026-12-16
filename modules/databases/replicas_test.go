package databases

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// onNetwork puts simulated machines on a simulated network of their own,
// by address, so a replica on one reaches its server on another, and
// nothing on another test's network.
func onNetwork(t *testing.T, machines map[string]*sim.Machine) {
	t.Helper()
	lan := sim.NewLAN()
	for addr, m := range machines {
		lan.Join(addr, m)
	}
}

// replicasOnDB1 is a panel at 10.0.0.10 in a cluster with db1 at
// 10.0.0.13, on a network between them, with a standby pair of the
// panel's own server whose standby is db1, and the module's replicas.
func replicasOnDB1(t *testing.T) (*testEnv, store.ID, *sim.Machine, capabilities.DatabaseReplicas) {
	t.Helper()
	te, db1, machine := onDB1(t)
	onNetwork(t, map[string]*sim.Machine{"10.0.0.10": te.Machine, "10.0.0.13": machine})
	te.cluster.Pair("", db1)
	provider, err := capabilities.Databases.Get(te.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	reps, ok := provider.(capabilities.DatabaseReplicas)
	if !ok {
		t.Fatal("the module's provisioning keeps no replicas")
	}
	return te, db1, machine, reps
}

// stateOn reads a simulated server's state on a machine.
func stateOn(t *testing.T, m *sim.Machine, name string) *simState {
	t.Helper()
	st, err := loadState(context.Background(), m, dataDirOf(name))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func existsOn(m *sim.Machine, path string) bool {
	_, err := m.Backend().Files.Stat(context.Background(), path)
	return err == nil
}

// keepReplica has the servers on the panel's own keep their replicas on
// a server of the cluster, as a standby pair's copy does.
func keepReplica(t *testing.T, te *testEnv, reps capabilities.DatabaseReplicas, on store.ID, want ...store.ID) {
	t.Helper()
	changes, kept, err := reps.ReplicaChanges(context.Background(), te.Store, want, on)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(kept)
	slices.Sort(want)
	if !slices.Equal(kept, want) || len(changes) != len(want) {
		t.Fatalf("replicas kept by %v with %d changes, want %v", kept, len(changes), want)
	}
	te.apply(t, "Keep the replicas on another server", changes...)
}

func setUnit(t *testing.T, m *sim.Machine, unit string, up bool) {
	t.Helper()
	var err error
	if up {
		err = m.Backend().Units.Start(context.Background(), unit)
	} else {
		err = m.Backend().Units.Stop(context.Background(), unit)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A database server's replica on another server of the cluster is seeded
// from it over the network, follows what it writes, keeps trying while it
// doesn't reach it, is seeded anew once it broke off, and takes over: the
// server stops taking writes, the replica catches up with all it wrote and
// is promoted, and the server takes writes again once unlocked.
func TestReplicaFollowsItsServer(t *testing.T) {
	for _, engine := range []string{engineMariaDB, enginePostgreSQL} {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			te, db1, machine, reps := replicasOnDB1(t)
			port := map[string]int{engineMariaDB: 3306, enginePostgreSQL: 5432}[engine]
			srv, db := store.NewID(Server.Info().Prefix), store.NewID(Database.Info().Prefix)
			te.apply(t, "A shared server with a database",
				create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engine, Port: port}, nil),
				create(t, Database.Name(), db, store.ServerScope(), DatabaseSpec{Server: srv, Name: "reports"}, nil))
			if _, err := reps.SyncReplica(ctx, te.Store, srv); !ErrNoReplicaWanted.Is(err) {
				t.Errorf("a server that keeps no replica synced one: %v", err)
			}
			if _, err := reps.PromoteReplica(ctx, te.Store, srv); !errors.Is(err, capabilities.ErrNoReplica) {
				t.Errorf("promoting the replica of a server that keeps none = %v", err)
			}

			keepReplica(t, te, reps, db1, srv)
			primary := te.state(t, "shared")
			if engine == engineMariaDB {
				u := primary.Users["racksail_replica@10.0.0.13"]
				if u == nil || !u.SSL || !slices.Contains(primary.Grants["racksail_replica@10.0.0.13"]["*"], "REPLICATION SLAVE") {
					t.Errorf("the replica's user on the server is %+v, %v", u, primary.Grants["racksail_replica@10.0.0.13"])
				}
				if cnf := te.readFile(t, "/etc/racksail/databases/shared/my.cnf"); !strings.Contains(cnf, "log_bin = ") || !strings.Contains(cnf, "bind_address = *") {
					t.Errorf("the server keeps no binary log for its replica:\n%s", cnf)
				}
			} else {
				if r := primary.Roles["racksail_replica"]; r == nil || !r.Replication {
					t.Errorf("the replica's role on the server is %+v", r)
				}
				if _, ok := primary.Slots["racksail_shared"]; !ok {
					t.Errorf("the server keeps no slot for its replica: %v", primary.Slots)
				}
				if hba := te.readFile(t, "/etc/racksail/databases/shared/pg_hba.conf"); !strings.Contains(hba, "hostssl replication racksail_replica 10.0.0.13/32 md5\n") {
					t.Errorf("the server doesn't let its replica in:\n%s", hba)
				}
			}
			provider, _ := capabilities.Databases.Get(te.Capabilities)
			ports, err := provider.(capabilities.ClusterPorts).ClusterPorts(ctx, te.Store)
			if err != nil || len(ports) != 1 || ports[0].Server != "" || ports[0].Port != port || len(ports[0].From) != 1 || ports[0].From[0].String() != "10.0.0.13/32" {
				t.Errorf("the cluster opens %+v, %v", ports, err)
			}

			// Nothing was seeded yet, so nothing can take over.
			if _, err := reps.PromoteReplica(ctx, te.Store, srv); !errors.Is(err, capabilities.ErrNoReplica) {
				t.Errorf("promoting a replica never seeded = %v", err)
			}
			rep, err := reps.SyncReplica(ctx, te.Store, srv)
			if err != nil || rep.State != capabilities.ReplicaFollowing || rep.On != db1 || rep.Name != "shared" {
				t.Fatalf("the replica seeded as %+v, %v", rep, err)
			}
			if got := unitOn(t, machine, "racksail-db-shared.service"); got != "active" {
				t.Errorf("the replica on db1 is %s", got)
			}
			if _, ok := stateOn(t, machine, "shared").Databases["reports"]; !ok {
				t.Error("the replica doesn't hold the server's database")
			}

			// What the server writes reaches its replica, which a second
			// sync leaves alone.
			seeded := stateOn(t, machine, "shared").Applied
			te.apply(t, "Another database", create(t, Database.Name(), store.NewID(Database.Info().Prefix), store.ServerScope(), DatabaseSpec{Server: srv, Name: "sales"}, nil))
			if rep, err := reps.SyncReplica(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
				t.Errorf("synced again, the replica is %+v, %v", rep, err)
			}
			replica := stateOn(t, machine, "shared")
			if _, ok := replica.Databases["sales"]; !ok || replica.Applied <= seeded {
				t.Errorf("the replica didn't follow the server: %v, applied %d after %d", sortedKeys(replica.Databases), replica.Applied, seeded)
			}

			// A replica that doesn't reach its server keeps trying.
			setUnit(t, te.Machine, "racksail-db-shared.service", false)
			if rep, err := reps.ReplicaState(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaConnecting || rep.Error == "" {
				t.Errorf("with its server down, the replica is %+v, %v", rep, err)
			}
			setUnit(t, te.Machine, "racksail-db-shared.service", true)
			if rep, err := reps.ReplicaState(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
				t.Errorf("with its server back, the replica is %+v, %v", rep, err)
			}

			// One that broke off is seeded anew.
			setUnit(t, machine, "racksail-db-shared.service", false)
			if rep, err := reps.ReplicaState(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaBroken {
				t.Errorf("stopped, the replica is %+v, %v", rep, err)
			}
			if rep, err := reps.SyncReplica(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
				t.Errorf("seeded anew, the replica is %+v, %v", rep, err)
			}

			// It takes over with all the server wrote.
			rep, err = reps.PromoteReplica(ctx, te.Store, srv)
			if err != nil || rep.State != capabilities.ReplicaFollowing {
				t.Fatalf("promoting the replica = %+v, %v", rep, err)
			}
			primary, replica = te.state(t, "shared"), stateOn(t, machine, "shared")
			if !primary.ReadOnly {
				t.Error("the server still takes writes once its replica took over")
			}
			if replica.Applied != primary.Seq || replica.Source != nil || replica.ReadOnly {
				t.Errorf("the replica applied %d of %d writes and follows %+v, read-only %v", replica.Applied, primary.Seq, replica.Source, replica.ReadOnly)
			}
			if existsOn(machine, "/var/lib/racksail-db/shared/replica") || existsOn(machine, "/var/lib/racksail-db/shared/data/standby.signal") ||
				existsOn(machine, "/etc/racksail/databases/shared/replica.conf") {
				t.Error("the replica still reads as one once promoted")
			}
			if rep, err := reps.ReplicaState(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaPromoted {
				t.Errorf("promoted, the replica is %+v, %v", rep, err)
			}
			if rep, err := reps.PromoteReplica(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaPromoted {
				t.Errorf("promoting it again = %+v, %v", rep, err)
			}
			if err := reps.UnlockServer(ctx, te.Store, srv); err != nil {
				t.Fatal(err)
			}
			if te.state(t, "shared").ReadOnly {
				t.Error("unlocked, the server still takes no writes")
			}
		})
	}
}

// A MariaDB server that keeps a replica has a binary log, with which only a
// superuser may make triggers and functions unless it is told otherwise. A
// database that has them still loads.
func TestTriggersLoadOnAServerWithAReplica(t *testing.T) {
	te, db1, _, reps := replicasOnDB1(t)
	srv, db := store.NewID(Server.Info().Prefix), store.NewID(Database.Info().Prefix)
	te.apply(t, "A shared server with a database",
		create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Port: 3306}, nil),
		create(t, Database.Name(), db, store.ServerScope(), DatabaseSpec{Server: srv, Name: "reports"}, nil))
	keepReplica(t, te, reps, db1, srv)
	if cnf := te.readFile(t, "/etc/racksail/databases/shared/my.cnf"); !strings.Contains(cnf, "\nlog_bin = ") {
		t.Fatalf("the server keeps no binary log for its replica:\n%s", cnf)
	}
	if err := ensureDirs(context.Background(), te.Machine.Backend().Files, "/srv", transferDir, 0o755); err != nil {
		t.Fatal(err)
	}
	te.writeFile(t, transferDir+"/reports.sql", sqlFile(map[string]int{"posts": 3})+sqlRoutines, system.Owner{})
	te.apply(t, "Import", action(db, Database.Name(), "import", ImportInput{Path: "reports.sql"}))
	if tables := te.state(t, "shared").Databases["reports"].Tables; tables["posts"] == nil {
		t.Errorf("the import left %v", tables)
	}
}

// Simulated networks are apart: two clusters at the same addresses, each
// with a server at the same port that keeps a replica, seed and follow
// their own servers alone.
func TestReplicaNetworksStayApart(t *testing.T) {
	ctx := context.Background()
	type cluster struct {
		te      *testEnv
		reps    capabilities.DatabaseReplicas
		machine *sim.Machine
		srv     store.ID
		db      string
	}
	var clusters []cluster
	for _, db := range []string{"first", "second"} {
		te, db1, machine, reps := replicasOnDB1(t)
		srv := store.NewID(Server.Info().Prefix)
		te.apply(t, "A shared server with a database",
			create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Port: 3306}, nil),
			create(t, Database.Name(), store.NewID(Database.Info().Prefix), store.ServerScope(), DatabaseSpec{Server: srv, Name: db}, nil))
		keepReplica(t, te, reps, db1, srv)
		clusters = append(clusters, cluster{te: te, reps: reps, machine: machine, srv: srv, db: db})
	}
	for i, c := range clusters {
		rep, err := c.reps.SyncReplica(ctx, c.te.Store, c.srv)
		if err != nil || rep.State != capabilities.ReplicaFollowing {
			t.Fatalf("the replica of the %s cluster seeded as %+v, %v", c.db, rep, err)
		}
		other := clusters[1-i].db
		dbs := stateOn(t, c.machine, "shared").Databases
		if _, own := dbs[c.db]; !own {
			t.Errorf("the replica of the %s cluster doesn't hold its server's database: %v", c.db, sortedKeys(dbs))
		}
		if _, theirs := dbs[other]; theirs {
			t.Errorf("the replica of the %s cluster holds the %s cluster's database", c.db, other)
		}
	}
}

// A replica that can't catch up with its server within two minutes
// doesn't take over, and the server takes writes again.
func TestReplicaBehindDoesntTakeOver(t *testing.T) {
	ctx := context.Background()
	te, db1, machine, reps := replicasOnDB1(t)
	srv := store.NewID(Server.Info().Prefix)
	te.apply(t, "A shared server", create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Port: 3306}, nil))
	keepReplica(t, te, reps, db1, srv)
	if rep, err := reps.SyncReplica(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
		t.Fatalf("the replica seeded as %+v, %v", rep, err)
	}
	// The server lets the replica in no more, so it stops getting what
	// the server writes, and the server writes more.
	if err := te.Machine.Backend().Files.WriteFile(ctx, "/etc/racksail/databases/shared/my.cnf",
		[]byte(strings.Replace(te.readFile(t, "/etc/racksail/databases/shared/my.cnf"), "bind_address = *", "bind_address = 127.0.0.1", 1)), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	te.apply(t, "A database", create(t, Database.Name(), store.NewID(Database.Info().Prefix), store.ServerScope(), DatabaseSpec{Server: srv, Name: "late"}, nil))
	_, err := reps.PromoteReplica(ctx, te.Store, srv)
	if !ErrReplicaBehind.Is(err) {
		t.Fatalf("promoting a replica that missed writes = %v", err)
	}
	if te.state(t, "shared").ReadOnly {
		t.Error("the server takes no writes after its replica didn't take over")
	}
	if replica := stateOn(t, machine, "shared"); replica.Source == nil || !existsOn(machine, "/var/lib/racksail-db/shared/replica") {
		t.Error("the replica took over without all the server wrote")
	}
}

// A replica that follows its server at an address the server doesn't
// listen on any more stands as broken, as a sync seeds it anew, so what
// reads how it stands knows the seed is coming.
func TestReplicaOfAnotherAddress(t *testing.T) {
	ctx := context.Background()
	te, db1, machine, reps := replicasOnDB1(t)
	srv := store.NewID(Server.Info().Prefix)
	te.apply(t, "A shared server", create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Port: 3306}, nil))
	keepReplica(t, te, reps, db1, srv)
	if rep, err := reps.SyncReplica(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
		t.Fatalf("the replica seeded as %+v, %v", rep, err)
	}
	if rep, err := reps.ReplicaState(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
		t.Fatalf("seeded, the replica stands as %+v, %v", rep, err)
	}
	const mark = "/var/lib/racksail-db/shared/replica"
	if err := machine.Backend().Files.WriteFile(ctx, mark, []byte("10.0.0.99:3306\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	rep, err := reps.ReplicaState(ctx, te.Store, srv)
	if err != nil || rep.State != capabilities.ReplicaBroken || !strings.Contains(rep.Error, "10.0.0.99:3306") {
		t.Errorf("following the server where it doesn't listen, the replica stands as %+v, %v", rep, err)
	}
	if rep, err := reps.SyncReplica(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
		t.Errorf("seeded anew, the replica is %+v, %v", rep, err)
	}
	got, err := machine.Backend().Files.ReadFile(ctx, mark, 256)
	if err != nil || strings.TrimSpace(string(got)) != "10.0.0.10:3306" {
		t.Errorf("seeded anew, the replica follows %q, %v", got, err)
	}
}

// Once its server keeps no replica there, the replica goes from the server
// it ran on, with its data and the user it ran as, and the server lets no
// replica in any more.
func TestReplicaGoes(t *testing.T) {
	for _, engine := range []string{engineMariaDB, enginePostgreSQL} {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			te, db1, machine, reps := replicasOnDB1(t)
			srv := store.NewID(Server.Info().Prefix)
			te.apply(t, "A shared server", create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engine, Port: 6000}, nil))
			keepReplica(t, te, reps, db1, srv)
			if rep, err := reps.SyncReplica(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
				t.Fatalf("the replica seeded as %+v, %v", rep, err)
			}
			changes, err := reps.NoReplicaChanges(ctx, te.Store, db1)
			if err != nil || len(changes) != 1 {
				t.Fatalf("keeping no replica takes %d changes, %v", len(changes), err)
			}
			te.apply(t, "Keep no replica", changes...)
			if existsOn(machine, "/var/lib/racksail-db/shared") || existsOn(machine, "/etc/systemd/system/racksail-db-shared.service") {
				t.Error("the replica's data or unit stayed on db1")
			}
			if _, err := machine.Backend().Users.LookupUser(ctx, "racksail-db-shared"); err == nil {
				t.Error("the user the replica ran as stayed on db1")
			}
			primary := te.state(t, "shared")
			if primary.Users["racksail_replica@10.0.0.13"] != nil || primary.Roles["racksail_replica"] != nil || len(primary.Slots) > 0 {
				t.Errorf("the server still lets a replica in: %v, %v", sortedKeys(primary.Users), primary.Slots)
			}
			if st := te.serverObj(t, srv).Status; st.Replica != nil {
				t.Errorf("the server still records a replica on %+v", st.Replica)
			}
			if rep, err := reps.ReplicaState(ctx, te.Store, srv); !ErrNoReplicaWanted.Is(err) {
				t.Errorf("a server keeping no replica has one standing as %+v, %v", rep, err)
			}
		})
	}
}

// The replica of an account's server runs as a system user of its own;
// once it took over, and the server runs where it did, the server runs on
// from its data as the account.
func TestReplicaOfAnAccountsServerTakesOver(t *testing.T) {
	ctx := context.Background()
	te, db1, machine, reps := replicasOnDB1(t)
	scope, slug := te.account(t)
	name := slug + "-pg"
	srv, db := store.NewID(Server.Info().Prefix), store.NewID(Database.Info().Prefix)
	te.apply(t, "An account's PostgreSQL server",
		create(t, Server.Name(), srv, scope, ServerSpec{Name: name, Engine: enginePostgreSQL, Port: 25433}, nil),
		create(t, Database.Name(), db, scope, DatabaseSpec{Server: srv, Name: slug + "_stats"}, nil))
	keepReplica(t, te, reps, db1, srv)
	if rep, err := reps.SyncReplica(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
		t.Fatalf("the replica seeded as %+v, %v", rep, err)
	}
	data := "/var/lib/racksail-db/" + name + "/data"
	if info, err := machine.Backend().Files.Stat(ctx, data); err != nil || info.Owner != "racksail-db-"+name {
		t.Fatalf("the replica's data on db1 is %+v, %v", info, err)
	}
	if _, err := reps.PromoteReplica(ctx, te.Store, srv); err != nil {
		t.Fatal(err)
	}
	// What the engine keeps in the data directory is the replica's user's.
	files := machine.Backend().Files
	replicaOwner := system.Owner{User: "racksail-db-" + name, Group: "racksail-db-" + name}
	if err := files.Mkdir(ctx, data+"/base", 0o700, replicaOwner); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, data+"/base/1259", []byte("pg_class"), 0o600, replicaOwner); err != nil {
		t.Fatal(err)
	}

	// The account and its server run on db1 now, as after a failover.
	user, err := te.Machine.Backend().Users.LookupUser(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	there := agent.NewLocal(machine.Backend(), slog.New(slog.DiscardHandler))
	if _, err := agent.Execute(ctx, there, []agent.Step{
		agent.EnsureGroup.Step(agent.EnsureGroupInput{Name: slug, GID: user.UID}),
		agent.EnsureUser.Step(agent.EnsureUserInput{Name: slug, UID: user.UID, GID: user.UID, Home: system.AccountDir(slug)}),
	}, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	runAccountOn(t, te, scope.ID, db1)
	runAccountOn(t, te, srv, db1)
	if err := te.Runner.Reconcile(ctx, srv, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{data, data + "/base", data + "/base/1259"} {
		if info, err := files.Stat(ctx, p); err != nil || info.Owner != slug || info.Group != slug {
			t.Errorf("%s on db1 is %+v, %v", p, info, err)
		}
	}
	if got := unitOn(t, machine, "racksail-db-"+name+".service"); got != "active" {
		t.Errorf("the server on db1 is %s", got)
	}
	unit, err := machine.Backend().Files.ReadFile(ctx, "/etc/systemd/system/racksail-db-"+name+".service", 0)
	if err != nil || !strings.Contains(string(unit), "\nUser="+slug+"\n") {
		t.Errorf("the server's unit on db1:\n%s%v", unit, err)
	}
	st := stateOn(t, machine, name)
	if _, ok := st.Databases[slug+"_stats"]; !ok || st.Roles["racksail_replica"] != nil {
		t.Errorf("the server on db1 holds %v and roles %v", sortedKeys(st.Databases), sortedKeys(st.Roles))
	}
	if obj := te.serverObj(t, srv); obj.Status.Replica != nil || obj.Status.Phase != store.PhaseReady {
		t.Errorf("the server's status is %+v", obj.Status)
	}
}

// Turning the module off on a server of the cluster stops the replicas
// there, turning it on starts them, and removing it removes them with their
// data, which a replica's server makes again, and their users.
func TestReplicaTransitions(t *testing.T) {
	packages := []string{"mariadb-server", "mariadb-client"}
	for _, keep := range []bool{false, true} {
		t.Run(map[bool]string{false: "with its data", true: "keeping its data"}[keep], func(t *testing.T) {
			ctx := context.Background()
			te, db1, machine, reps := replicasOnDB1(t)
			before := modulestest.MachineFootprint(t, machine, packages...)
			srv := store.NewID(Server.Info().Prefix)
			te.apply(t, "A shared server", create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Port: 3306}, nil))
			keepReplica(t, te, reps, db1, srv)
			if rep, err := reps.SyncReplica(ctx, te.Store, srv); err != nil || rep.State != capabilities.ReplicaFollowing {
				t.Fatalf("the replica seeded as %+v, %v", rep, err)
			}

			te.TurnOff(t, "databases")
			if got := unitOn(t, machine, "racksail-db-shared.service"); got != "inactive" {
				t.Errorf("turned off, the replica on db1 is %s", got)
			}
			te.TurnOn(t, "databases")
			te.Settle(t)
			if got := unitOn(t, machine, "racksail-db-shared.service"); got != "active" {
				t.Errorf("turned on again, the replica on db1 is %s", got)
			}
			te.Remove(t, "databases", keep)
			if existsOn(machine, "/var/lib/racksail-db/shared") {
				t.Error("the replica's data stayed on db1")
			}
			if left := modulestest.Leftovers(before, modulestest.MachineFootprint(t, machine, packages...), "/var/lib/racksail-db"); len(left) > 0 {
				t.Errorf("removing the module left on db1: %v", left)
			}
		})
	}
}

// The servers a standby pair names keep their replicas on its other
// server, but for one that can't keep one or runs there itself; any other
// that keeps one there keeps none any more, as one an account's move took
// off the pair's primary; and once the pair goes, none keeps one there.
func TestReplicaChanges(t *testing.T) {
	ctx := context.Background()
	te, db1, _, reps := replicasOnDB1(t)
	server := func(name, engine string, port int, on store.ID, replica *ReplicaPlace) store.ID {
		t.Helper()
		id := store.NewID(Server.Info().Prefix)
		if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
			return tx.Create(ctx, &store.Resource{
				Meta: store.Meta{ID: id, Kind: Server.Name(), Scope: store.ServerScope(), Server: on},
				Spec: modulestest.JSON(t, ServerSpec{Name: name, Engine: engine, Port: port, Replica: replica}),
			})
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	maria := server("maria", engineMariaDB, 3306, "", nil)
	mysql := server("mysql", engineMySQL, 3307, "", nil)
	socket := server("socket", engineMariaDB, 0, "", nil)
	there := server("there", enginePostgreSQL, 5433, db1, &ReplicaPlace{})
	kept := server("kept", enginePostgreSQL, 5432, "", &ReplicaPlace{On: db1})
	moved := server("moved", engineMariaDB, 3308, store.NewID("srv"), &ReplicaPlace{On: db1})
	other := server("other", engineMariaDB, 3309, db1, &ReplicaPlace{})

	places := func(changes []changeset.Change) map[store.ID]*ReplicaPlace {
		t.Helper()
		out := map[store.ID]*ReplicaPlace{}
		for _, c := range changes {
			var spec ServerSpec
			if err := json.Unmarshal(c.Spec, &spec); err != nil {
				t.Fatal(err)
			}
			out[c.ID] = spec.Replica
		}
		return out
	}
	changes, keeping, err := reps.ReplicaChanges(ctx, te.Store, []store.ID{maria, mysql, socket, there, kept}, db1)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keeping)
	want := []store.ID{maria, kept}
	slices.Sort(want)
	if !slices.Equal(keeping, want) {
		t.Errorf("kept replicas: %v, want %v", keeping, want)
	}
	got := places(changes)
	if p, ok := got[maria]; !ok || p == nil || p.On != db1 {
		t.Errorf("maria keeps its replica on %+v", p)
	}
	if p, ok := got[there]; !ok || p != nil {
		t.Errorf("a server that runs on db1 keeps its replica on %+v", p)
	}
	if p, ok := got[moved]; !ok || p != nil {
		t.Errorf("a server moved off the primary keeps its replica on %+v", p)
	}
	for _, id := range []store.ID{mysql, socket, kept, other} {
		if p, ok := got[id]; ok {
			t.Errorf("%s changes to keep its replica on %+v", id, p)
		}
	}

	changes, err = reps.NoReplicaChanges(ctx, te.Store, db1)
	if err != nil {
		t.Fatal(err)
	}
	got = places(changes)
	if len(got) != 2 || got[kept] != nil || got[moved] != nil {
		t.Errorf("once the pair goes, the changes place replicas %v", got)
	}
	if _, ok := got[kept]; !ok {
		t.Error("a server keeps its replica on db1 once the pair goes")
	}
}

// Where a server keeps its replica is its standby pair's to say: a change
// from outside the panel's own code, as people, API tokens, add-ons and
// workflows send, can't place a server's replica or move it, even where a
// pair would, since the server would listen on the network and let another
// server in for nothing, while one that leaves the replica out or sends it
// back as it is keeps the pair's. What the panel's own code builds, such
// as from a recipe, places a replica only where a standby pair joins the
// server it runs on with the one it names.
func TestReplicaIsThePairsToPlace(t *testing.T) {
	ctx := context.Background()
	te, db1, _, reps := replicasOnDB1(t)
	db2 := store.NewID("srv")
	te.cluster.Join(capabilities.ClusterServer{ID: db2, Name: "db2", Address: netip.MustParseAddr("10.0.0.14"), Online: true}, nil)
	scope, slug := te.account(t)
	srv := store.NewID(Server.Info().Prefix)
	te.apply(t, "An account's server", create(t, Server.Name(), srv, scope, ServerSpec{Name: slug + "-db", Engine: engineMariaDB, Port: 23307}, nil))

	submit := func(ctx context.Context, change changeset.Change) (*changeset.ChangeSet, error) {
		t.Helper()
		cs, err := te.Pipeline.Submit(ctx, changeset.Request{Actor: te.Admin, Title: "A change", Changes: []changeset.Change{change}})
		if err != nil {
			return nil, err
		}
		if _, err := te.Queue.Wait(ctx, cs.Job); err != nil {
			t.Fatal(err)
		}
		te.Settle(t)
		return te.Pipeline.Get(ctx, cs.ID)
	}
	outside := func(change changeset.Change) (*changeset.ChangeSet, error) {
		t.Helper()
		return submit(store.WithOutsideChanges(ctx), change)
	}
	update := func(spec ServerSpec) changeset.Change {
		return changeset.Change{Op: changeset.OpUpdate, Kind: Server.Name(), ID: srv, Spec: modulestest.JSON(t, spec)}
	}
	refused := func(what string, cs *changeset.ChangeSet, err error) {
		t.Helper()
		if !ErrReplicaManaged.Is(err) {
			t.Errorf("%s: %+v, %v", what, cs, err)
		}
	}

	applied := func(what string, cs *changeset.ChangeSet, err error) {
		t.Helper()
		if err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("%s: %+v, %v", what, cs, err)
		}
	}
	keepsNone := func(what string, id store.ID) {
		t.Helper()
		if r := te.serverObj(t, id).Spec.Replica; r != nil {
			t.Errorf("%s, the server keeps its replica on %+v", what, r)
		}
	}

	spec := te.serverObj(t, srv).Spec
	spec.Replica = &ReplicaPlace{On: db1}
	cs, err := outside(update(spec))
	refused("placing a server's replica by hand where its pair would", cs, err)
	// The server runs on the panel's own server, so a replica there is
	// none, as a form sends that sends every field it shows.
	spec.Replica = &ReplicaPlace{}
	cs, err = outside(update(spec))
	applied("placing it on the server it runs on", cs, err)
	keepsNone("placed on the server it runs on", srv)
	made := store.NewID(Server.Info().Prefix)
	cs, err = outside(create(t, Server.Name(), made, scope,
		ServerSpec{Name: slug + "-form", Engine: engineMariaDB, Port: 23309, Replica: &ReplicaPlace{}}, nil))
	applied("making a server whose replica is on the server it runs on", cs, err)
	keepsNone("made with its replica on the server it runs on", made)
	// For a server on db1, the panel's own server is another.
	away := create(t, Server.Name(), store.NewID(Server.Info().Prefix), store.ServerScope(),
		ServerSpec{Name: "away", Engine: enginePostgreSQL, Port: 25435, Replica: &ReplicaPlace{}}, nil)
	away.Server = db1
	cs, err = outside(away)
	refused("placing the replica of a server on db1 on the panel's own server", cs, err)
	away.Spec = modulestest.JSON(t, ServerSpec{Name: "away", Engine: enginePostgreSQL, Port: 25435, Replica: &ReplicaPlace{On: db1}})
	cs, err = outside(away)
	applied("making a server on db1 whose replica is on db1", cs, err)
	keepsNone("made on db1 with its replica on db1", away.ID)

	cs, err = outside(create(t, Server.Name(), store.NewID(Server.Info().Prefix), scope,
		ServerSpec{Name: slug + "-two", Engine: enginePostgreSQL, Port: 25434, Replica: &ReplicaPlace{On: db1}}, nil))
	refused("placing a new server's replica", cs, err)
	spec.Replica = &ReplicaPlace{On: db2}
	cs, err = submit(ctx, update(spec))
	refused("the panel's own code placing it where no pair joins the servers", cs, err)
	cs, err = submit(ctx, create(t, Server.Name(), store.NewID(Server.Info().Prefix), scope,
		ServerSpec{Name: slug + "-three", Engine: engineMariaDB, Port: 23308, Replica: &ReplicaPlace{On: db2}}, nil))
	refused("the panel's own code making a server whose replica no pair places", cs, err)
	if r := te.serverObj(t, srv).Spec.Replica; r != nil {
		t.Fatalf("the server keeps its replica on %+v", r)
	}

	keepReplica(t, te, reps, db1, srv)
	spec = te.serverObj(t, srv).Spec
	spec.Replica = &ReplicaPlace{On: store.NewID("srv")}
	cs, err = outside(update(spec))
	refused("moving the replica", cs, err)
	spec.Replica = &ReplicaPlace{On: db2}
	cs, err = submit(ctx, update(spec))
	refused("the panel's own code moving it off its pair", cs, err)

	spec.Replica, spec.MaxConnections = nil, 50
	if cs, err := outside(update(spec)); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("a change leaving the replica out: %+v, %v", cs, err)
	}
	got := te.serverObj(t, srv).Spec
	if got.Replica == nil || got.Replica.On != db1 || got.MaxConnections != 50 {
		t.Errorf("leaving the replica out, the server is %+v", got)
	}
	got.MaxConnections = 60
	if cs, err := outside(update(got)); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("a change sending the replica back: %+v, %v", cs, err)
	}
	if got := te.serverObj(t, srv).Spec; got.Replica == nil || got.Replica.On != db1 || got.MaxConnections != 60 {
		t.Errorf("sending the replica back, the server is %+v", got)
	}
	got.Replica, got.MaxConnections = &ReplicaPlace{}, 70
	cs, err = outside(update(got))
	applied("a change placing the replica on the server it runs on", cs, err)
	if got := te.serverObj(t, srv).Spec; got.Replica == nil || got.Replica.On != db1 || got.MaxConnections != 70 {
		t.Errorf("placing the replica on the server it runs on, the server is %+v", got)
	}

	te.cluster.Unpair("", db1)
	changes, err := reps.NoReplicaChanges(ctx, te.Store, db1)
	if err != nil {
		t.Fatal(err)
	}
	te.apply(t, "Keep no replica", changes...)
	if r := te.serverObj(t, srv).Spec.Replica; r != nil {
		t.Errorf("once the pair goes, the server keeps its replica on %+v", r)
	}
	changes, _, err = reps.ReplicaChanges(ctx, te.Store, []store.ID{srv}, db1)
	if err != nil || len(changes) != 1 {
		t.Fatalf("placing the replica again takes %d changes, %v", len(changes), err)
	}
	cs, err = submit(ctx, changes[0])
	refused("placing the replica once its pair went", cs, err)
}

// Undoing a change puts back what it changed but leaves where the server
// keeps its replica as its standby pair has it now: a replica a pair placed
// while the change was made doesn't come back once the pair went, nor does
// one the pair placed since go, and a server an undo brings back keeps
// none until a pair places one again.
func TestUndoLeavesReplicasToThePairs(t *testing.T) {
	ctx := context.Background()
	te, db1, _, reps := replicasOnDB1(t)
	scope, slug := te.account(t)
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
	srv := store.NewID(Server.Info().Prefix)
	te.apply(t, "An account's server", create(t, Server.Name(), srv, scope, ServerSpec{Name: slug + "-db", Engine: engineMariaDB, Port: 23307}, nil))
	wait := func(cs *changeset.ChangeSet, err error) *changeset.ChangeSet {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := te.Queue.Wait(ctx, cs.Job); err != nil {
			t.Fatal(err)
		}
		te.Settle(t)
		got, err := te.Pipeline.Get(ctx, cs.ID)
		if err != nil || got.State != changeset.StateApplied {
			t.Fatalf("%s: %+v, %v", cs.Title, got, err)
		}
		return got
	}
	change := func(title string, connections int) *changeset.ChangeSet {
		t.Helper()
		spec := te.serverObj(t, srv).Spec
		spec.Replica, spec.MaxConnections = nil, connections
		return wait(te.Pipeline.Submit(store.WithOutsideChanges(ctx), changeset.Request{Actor: owner, Title: title, Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Server.Name(), ID: srv, Spec: modulestest.JSON(t, spec),
		}}}))
	}
	undo := func(cs *changeset.ChangeSet) {
		t.Helper()
		wait(te.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: owner, ChangeSet: cs.ID}))
	}
	noPair := func() {
		t.Helper()
		te.cluster.Unpair("", db1)
		changes, err := reps.NoReplicaChanges(ctx, te.Store, db1)
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) > 0 {
			te.apply(t, "The pair goes", changes...)
		}
	}

	keepReplica(t, te, reps, db1, srv)
	carried := change("More connections", 50)
	if got := te.serverObj(t, srv).Spec; got.Replica == nil || got.MaxConnections != 50 {
		t.Fatalf("the account's change left the server %+v", got)
	}
	noPair()
	undo(carried)
	if got := te.serverObj(t, srv).Spec; got.Replica != nil || got.MaxConnections != 0 {
		t.Errorf("undoing the account's change once the pair went left the server %+v", got)
	}

	before := change("Fewer connections", 20)
	te.cluster.Pair("", db1)
	keepReplica(t, te, reps, db1, srv)
	undo(before)
	if got := te.serverObj(t, srv).Spec; got.Replica == nil || got.Replica.On != db1 || got.MaxConnections != 0 {
		t.Errorf("undoing a change made before the pair placed the replica left the server %+v", got)
	}

	deleted := wait(te.Pipeline.Submit(store.WithOutsideChanges(ctx), changeset.Request{Actor: owner, Title: "Delete the server", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Server.Name(), ID: srv,
	}}}))
	noPair()
	undo(deleted)
	if got := te.serverObj(t, srv); got.Deleted() || got.Spec.Replica != nil {
		t.Errorf("the server an undo brought back is %+v, keeping its replica on %+v", got.Meta, got.Spec.Replica)
	}
}
