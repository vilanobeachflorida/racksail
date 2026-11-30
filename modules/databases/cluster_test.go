package databases

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// threeServers stands in for a cluster of the panel's server, web2 and
// db1, each reached as the panel's agent.
type threeServers struct {
	agent     agent.Client
	web2, db1 store.ID
}

func (c *threeServers) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return []capabilities.ClusterServer{
		{Name: "panel", Address: netip.MustParseAddr("10.0.0.10"), Online: true},
		{ID: c.web2, Name: "web2", Address: netip.MustParseAddr("10.0.0.12"), Online: true, Roles: []string{"web"}},
		{ID: c.db1, Name: "db1", Address: netip.MustParseAddr("10.0.0.13"), Online: true, Roles: []string{"databases"}},
	}, nil
}

func (c *threeServers) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	return c.agent, nil
}

func (c *threeServers) Moved(ctx context.Context, resource, server store.ID) error { return nil }

func newClusterEnv(t *testing.T) (*testEnv, *threeServers) {
	t.Helper()
	servers := &threeServers{web2: store.NewID("srv"), db1: store.NewID("srv")}
	te := newEnvWith(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{"cluster": {capabilities.Servers.Provide(servers)}}})
	servers.agent = te.Agent
	return te, servers
}

// runAccountOn has an account run on a server of the cluster.
func runAccountOn(t *testing.T, te *testEnv, account, server store.ID) {
	t.Helper()
	ctx := context.Background()
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, account)
		if err != nil {
			return err
		}
		r.Server = server
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}

// The sites of an account on one server of a cluster reach its database on
// a shared server running on another over the network with TLS, as a user
// who may connect from that server alone, through a port the cluster opens
// to that server alone; once the account runs beside it again, they reach
// it on its socket, and the user and the port are closed to the other
// server.
func TestDatabaseOnAnotherServer(t *testing.T) {
	ctx := context.Background()
	te, servers := newClusterEnv(t)
	scope, slug := te.account(t)
	runAccountOn(t, te, scope.ID, servers.web2)

	srv, db, user := store.NewID(Server.Info().Prefix), store.NewID(Database.Info().Prefix), store.NewID(User.Info().Prefix)
	server := create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Version: "11.8", Port: 3306}, nil)
	server.Server = servers.db1
	database := create(t, Database.Name(), db, scope, DatabaseSpec{Server: srv, Name: slug + "_blog"}, nil)
	database.Server = servers.db1
	login := create(t, User.Name(), user, scope, UserSpec{Server: srv, Username: slug + "_blog", Grants: []Grant{{Database: db, Access: accessAll}}}, map[string]string{"password": "a-long-password"})
	login.Server = servers.db1
	te.apply(t, "A shared server on db1 with the account's database", server, database, login)

	provider, err := capabilities.Databases.Get(te.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := provider.Connection(ctx, te.Store, db)
	if err != nil {
		t.Fatal(err)
	}
	if conn.Host != "10.0.0.13" || conn.Port != 3306 || conn.Socket != "" || !conn.TLS || conn.Username != slug+"_blog" {
		t.Errorf("the connection from web2 = %+v", conn)
	}
	if cnf := te.readFile(t, "/etc/racksail/databases/shared/my.cnf"); !strings.Contains(cnf, "bind_address = *") || !strings.Contains(cnf, "ssl_cert = ") {
		t.Errorf("the server doesn't take TLS clients on every address:\n%s", cnf)
	}
	if u := te.state(t, "shared").Users[slug+"_blog@10.0.0.12"]; u == nil || !u.SSL {
		t.Errorf("the user may connect from web2 as %+v", u)
	}
	ports, err := provider.(capabilities.ClusterPorts).ClusterPorts(ctx, te.Store)
	if err != nil || len(ports) != 1 || ports[0].Server != servers.db1 || ports[0].Port != 3306 || ports[0].Owner != srv ||
		len(ports[0].From) != 1 || ports[0].From[0].String() != "10.0.0.12/32" {
		t.Errorf("the cluster opens %+v, %v", ports, err)
	}
	if te.firewall.Opened("tcp", 3306) {
		t.Error("the panel's own firewall was opened for a server on db1")
	}

	// Beside it again, on db1.
	runAccountOn(t, te, scope.ID, servers.db1)
	if conn, err := provider.Connection(ctx, te.Store, db); err != nil || conn.Socket == "" || conn.TLS {
		t.Errorf("the connection on db1 = %+v, %v", conn, err)
	}
	if err := te.Runner.Reconcile(ctx, user, nil); err != nil {
		t.Fatal(err)
	}
	if u := te.state(t, "shared").Users[slug+"_blog@10.0.0.12"]; u != nil {
		t.Error("the user may still connect from web2")
	}
	if ports, err := provider.(capabilities.ClusterPorts).ClusterPorts(ctx, te.Store); err != nil || len(ports) != 0 {
		t.Errorf("the cluster still opens %+v, %v", ports, err)
	}
}

// PostgreSQL lets the user in from the server whose sites use its database,
// over TLS alone, by a rule for that server's address.
func TestPostgreSQLRuleForAnotherServer(t *testing.T) {
	ctx := context.Background()
	te, servers := newClusterEnv(t)
	scope, slug := te.account(t)
	runAccountOn(t, te, scope.ID, servers.web2)
	srv, db, user := store.NewID(Server.Info().Prefix), store.NewID(Database.Info().Prefix), store.NewID(User.Info().Prefix)
	server := create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "reports", Engine: enginePostgreSQL, Version: "17", Port: 5432}, nil)
	server.Server = servers.db1
	database := create(t, Database.Name(), db, scope, DatabaseSpec{Server: srv, Name: slug + "_stats"}, nil)
	database.Server = servers.db1
	login := create(t, User.Name(), user, scope, UserSpec{Server: srv, Username: slug + "_stats", Grants: []Grant{{Database: db, Access: accessAll}}}, map[string]string{"password": "a-long-password"})
	login.Server = servers.db1
	te.apply(t, "A PostgreSQL server on db1 with the account's database", server, database, login)
	if hba := te.readFile(t, "/etc/racksail/databases/reports/pg_hba.conf"); !strings.Contains(hba, "\nhostssl "+slug+"_stats "+slug+"_stats 10.0.0.12/32 ") {
		t.Errorf("pg_hba.conf:\n%s", hba)
	}
	if conf := te.readFile(t, "/etc/racksail/databases/reports/postgresql.conf"); !strings.Contains(conf, "listen_addresses = '*'") || !strings.Contains(conf, "ssl = 'on'") {
		t.Errorf("postgresql.conf doesn't take TLS clients everywhere:\n%s", conf)
	}
	provider, _ := capabilities.Databases.Get(te.Capabilities)
	if conn, err := provider.Connection(ctx, te.Store, db); err != nil || conn.Host != "10.0.0.13" || conn.Port != 5432 || !conn.TLS {
		t.Errorf("the connection from web2 = %+v, %v", conn, err)
	}
}

// In a cluster a site's database goes on the shared server of its engine
// wherever that runs, rather than on a new one beside the site.
func TestProvisionInACluster(t *testing.T) {
	ctx := context.Background()
	te, servers := newClusterEnv(t)
	scope, _ := te.account(t)
	runAccountOn(t, te, scope.ID, servers.web2)
	provider, _ := capabilities.Databases.Get(te.Capabilities)
	srv := store.NewID(Server.Info().Prefix)
	server := create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Version: "11.8", Port: 3306, Default: true}, nil)
	server.Server = servers.db1
	te.apply(t, "A shared server on db1", server)
	req := capabilities.DatabaseRequest{Owner: capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: scope}, Name: "blog", Engine: engineMariaDB, Version: "11.8"}
	plan, err := provider.Provision(ctx, te.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range plan.Changes {
		if c.Kind == Server.Name() {
			t.Errorf("another shared server was made: %s", c.Spec)
		}
		if c.Kind == Database.Name() && c.Server != servers.db1 {
			t.Errorf("the database goes on %q", c.Server)
		}
	}
	te.apply(t, "The site's database", plan.Changes...)
	if conn, err := provider.Connection(ctx, te.Store, plan.Database); err != nil || conn.Host != "10.0.0.13" || !conn.TLS {
		t.Errorf("the connection from web2 = %+v, %v", conn, err)
	}
}

// db1Apart stands in for a cluster of the panel's server and db1, a
// simulated server of its own.
type db1Apart struct {
	panel, agent agent.Client
	db1          store.ID
}

func (c *db1Apart) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return []capabilities.ClusterServer{
		{Name: "panel", Address: netip.MustParseAddr("10.0.0.10"), Online: true},
		{ID: c.db1, Name: "db1", Address: netip.MustParseAddr("10.0.0.13"), Online: true, Roles: []string{"databases"}},
	}, nil
}

func (c *db1Apart) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	if server == "" {
		return c.panel, nil
	}
	return c.agent, nil
}

func (c *db1Apart) Moved(ctx context.Context, resource, server store.ID) error { return nil }

// Turning the module off and on again stops and starts the servers on the
// panel's own server, where its transitions run, and leaves the one that
// runs on another server of the cluster running there.
func TestTurnOffInACluster(t *testing.T) {
	ctx := context.Background()
	machine := sim.New(sim.Options{Hostname: "db1"})
	c := &db1Apart{db1: store.NewID("srv"), agent: agent.NewLocal(machine.Backend(), nil)}
	te := newEnvWith(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{"cluster": {capabilities.Servers.Provide(c)}}})
	c.panel = te.Agent
	here := create(t, Server.Name(), store.NewID(Server.Info().Prefix), store.ServerScope(), ServerSpec{Name: "main", Engine: engineMariaDB, Version: "11.8", Port: 3306}, nil)
	away := create(t, Server.Name(), store.NewID(Server.Info().Prefix), store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Version: "11.8", Port: 3307}, nil)
	away.Server = c.db1
	te.apply(t, "A server here and one on db1", here, away)
	running := func(unit string) bool {
		t.Helper()
		st, err := machine.Backend().Units.Status(ctx, unit)
		if err != nil {
			t.Fatal(err)
		}
		return st.Active()
	}
	if !running("racksail-db-shared.service") {
		t.Fatal("the server on db1 doesn't run there")
	}

	te.TurnOff(t, "databases")
	te.RequireUnit(t, "racksail-db-main.service", "inactive")
	if !running("racksail-db-shared.service") {
		t.Error("turning the module off stopped the server on db1")
	}
	te.TurnOn(t, "databases")
	te.RequireUnit(t, "racksail-db-main.service", "active")
	if !running("racksail-db-shared.service") {
		t.Error("the server on db1 doesn't run after turning the module on")
	}
}

// A database server that runs on another server of the cluster is
// measured, and what its databases' actions leave is read, through that
// server's agent. Adminer, which runs on the panel's own server, doesn't
// open its databases; a copy to a server elsewhere is refused, and so are
// imports and exports of an account whose files are elsewhere.
func TestServerOnAnotherServerIsReached(t *testing.T) {
	ctx := context.Background()
	machine := sim.New(sim.Options{Hostname: "db1"})
	c := &db1Apart{db1: store.NewID("srv"), agent: agent.NewLocal(machine.Backend(), nil)}
	te := newEnvWith(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{"cluster": {capabilities.Servers.Provide(c)}}})
	c.panel = te.Agent
	scope, slug := te.account(t)

	srv, db := store.NewID(Server.Info().Prefix), store.NewID(Database.Info().Prefix)
	server := create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "shared", Engine: engineMariaDB, Version: "11.8", Port: 3307}, nil)
	server.Server = c.db1
	database := create(t, Database.Name(), db, scope, DatabaseSpec{Server: srv, Name: slug + "_app", QuotaBytes: 1 << 30}, nil)
	database.Server = c.db1
	here := store.NewID(Server.Info().Prefix)
	te.apply(t, "A server on db1 with a database, and one here", server, database,
		create(t, Server.Name(), here, store.ServerScope(), ServerSpec{Name: "main", Engine: engineMariaDB, Version: "11.8", Port: 3306}, nil))

	now := time.Now().UTC()
	if err := te.m.measureAll(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := te.serverObj(t, srv).Status.MeasuredAt; got.IsZero() {
		t.Error("the server on db1 wasn't measured")
	}
	obj, err := Database.Get(ctx, te.Store, db)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.MeasuredAt.IsZero() {
		t.Error("the database on db1 wasn't measured")
	}

	cs, err := te.Submit(t, changeset.Request{Title: "Dump app", Changes: []changeset.Change{action(db, Database.Name(), "dump", DumpInput{Label: "by hand"})}})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("dumping the database on db1 = %+v, %v", cs, err)
	}
	if obj, _ := Database.Get(ctx, te.Store, db); len(obj.Status.Dumps) != 1 || obj.Status.Dumps[0].Label != "by hand" {
		t.Errorf("the dumps of the database on db1 = %+v", obj.Status.Dumps)
	}

	if _, err := te.m.openAdminer(auth.WithActor(ctx, te.Admin), te.Services, db, "", true); !ErrAdminerElsewhere.Is(err) || !strings.Contains(err.Error(), "db1") {
		t.Errorf("opening the database on db1 in Adminer = %v", err)
	}
	if _, err := te.Submit(t, changeset.Request{Title: "Export app", Changes: []changeset.Change{action(db, Database.Name(), "export", ExportInput{})}}); !ErrFilesElsewhere.Is(err) {
		t.Errorf("exporting into the files of an account on the panel's own server = %v", err)
	}
	copied := create(t, Database.Name(), store.NewID(Database.Info().Prefix), scope, DatabaseSpec{Server: here, Name: slug + "_copy", Source: &DatabaseSource{Database: db}}, nil)
	if _, err := te.Submit(t, changeset.Request{Title: "Copy app here", Changes: []changeset.Change{copied}}); !ErrCopyElsewhere.Is(err) {
		t.Errorf("copying the database on db1 to the panel's own server = %v", err)
	}
}
