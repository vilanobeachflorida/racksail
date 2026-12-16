package databases

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// testEnv is a panel with the databases module on, the network module's
// firewall, the web module's edge and the backups module's snapshots
// standing in for theirs.
type testEnv struct {
	*modulestest.Env
	m        *Module
	firewall *capabilitiestest.Firewall
	edge     *capabilitiestest.Edge
	snaps    *capabilitiestest.Snapshots
	// cluster is the cluster the panel is in, when a test put it in one.
	cluster *capabilitiestest.Cluster
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	return newEnvWith(t, modulestest.Options{})
}

// newEnvWith is newEnv with a panel set up by opts, such as on another
// machine.
func newEnvWith(t *testing.T, opts modulestest.Options) *testEnv {
	t.Helper()
	te := &testEnv{m: New(), firewall: capabilitiestest.NewFirewall(), edge: capabilitiestest.NewEdge(), snaps: capabilitiestest.NewSnapshots()}
	// The edge is the core's, which a panel without the panel's own
	// publishing service gets as a fake.
	caps := map[string][]capabilities.Provision{}
	for id, fakes := range opts.Capabilities {
		caps[id] = fakes
	}
	caps[capabilities.Core] = append(caps[capabilities.Core], capabilities.Edge.Provide(te.edge))
	opts.Capabilities = caps
	te.Env = modulestest.New(t, opts, te.deps()...)
	te.TurnOn(t, "databases")
	return te
}

// deps are the stand-ins of the modules the databases module needs or
// uses, and the module itself.
func (te *testEnv) deps() []modules.Module {
	return []modules.Module{
		modulestest.StandIn("network", capabilities.Firewall.Provide(te.firewall)),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(te.snaps)),
		te.m,
	}
}

// account makes an account with its Linux user and group, as opening one
// would, and returns its scope and slug.
func (te *testEnv) account(t *testing.T) (store.Scope, string) {
	t.Helper()
	ctx := context.Background()
	scope := te.Account(t)
	acct, err := account.Kind.Get(ctx, te.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	slug := acct.Spec.Slug
	id, err := agent.AllocateAccountID.Call(ctx, te.Agent, agent.AllocateAccountIDInput{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []agent.Step{
		agent.EnsureGroup.Step(agent.EnsureGroupInput{Name: slug, GID: id.UID}),
		agent.EnsureUser.Step(agent.EnsureUserInput{Name: slug, UID: id.UID, GID: id.UID, Home: system.AccountDir(slug)}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: system.AccountDir(slug), Mode: 0o750, Owner: system.Owner{User: slug, Group: slug}, Parents: true}),
	} {
		if _, err := agent.Execute(ctx, te.Agent, []agent.Step{step}, agent.CallOptions{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	return scope, slug
}

// apply applies changes as one change set and fails the test unless it
// was applied.
func (te *testEnv) apply(t *testing.T, title string, changes ...changeset.Change) *changeset.ChangeSet {
	t.Helper()
	return te.MustApply(t, changeset.Request{Title: title, Changes: changes})
}

func create(t *testing.T, kind string, id store.ID, scope store.Scope, spec any, secrets map[string]string) changeset.Change {
	t.Helper()
	return changeset.Change{Op: changeset.OpCreate, Kind: kind, ID: id, Scope: scope, Spec: modulestest.JSON(t, spec), Secrets: secrets}
}

func action(id store.ID, kind, name string, input any) changeset.Change {
	raw, _ := json.Marshal(input)
	if input == nil {
		raw = nil
	}
	return changeset.Change{Op: changeset.OpAction, Kind: kind, ID: id, Action: name, Input: raw}
}

// server makes a shared server of an engine and returns its ID.
func (te *testEnv) server(t *testing.T, name, engineID, version string) store.ID {
	t.Helper()
	id := store.NewID(Server.Info().Prefix)
	te.apply(t, "Create "+name, create(t, Server.Name(), id, store.ServerScope(), ServerSpec{Name: name, Engine: engineID, Version: version}, nil))
	return id
}

// state reads a simulated server's contents.
func (te *testEnv) state(t *testing.T, name string) *simState {
	t.Helper()
	st, err := loadState(context.Background(), te.Machine, dataDirOf(name))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (te *testEnv) serverObj(t *testing.T, id store.ID) *store.Object[ServerSpec, ServerStatus] {
	t.Helper()
	s, err := Server.Get(context.Background(), te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (te *testEnv) dbObj(t *testing.T, id store.ID) *store.Object[DatabaseSpec, DatabaseStatus] {
	t.Helper()
	d, err := Database.Get(context.Background(), te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (te *testEnv) userObj(t *testing.T, id store.ID) *store.Object[UserSpec, UserStatus] {
	t.Helper()
	u, err := User.Get(context.Background(), te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// writeFile puts a file on the simulated server.
func (te *testEnv) writeFile(t *testing.T, path, content string, owner system.Owner) {
	t.Helper()
	if err := te.Machine.Backend().Files.WriteFile(context.Background(), path, []byte(content), 0o640, owner); err != nil {
		t.Fatal(err)
	}
}

func (te *testEnv) readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := te.Machine.Backend().Files.ReadFile(context.Background(), path, 0)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (te *testEnv) exists(path string) bool {
	_, err := te.Machine.Backend().Files.Stat(context.Background(), path)
	return err == nil
}

// refused reports whether err refuses a change with def, on its own or on
// one of the change's fields.
func refused(err error, def *i18n.Def) bool {
	if err == nil {
		return false
	}
	if def.Is(err) {
		return true
	}
	for _, f := range i18n.From(err).Fields {
		if f.Code == def.Code {
			return true
		}
	}
	return false
}

// sqlRoutines are what a dump of a MySQL-family database with a trigger and
// a function ends with.
const sqlRoutines = "/*!50003 CREATE*/ /*!50017 DEFINER=`acme_shop`@`localhost`*/ /*!50003 TRIGGER `stamp` BEFORE INSERT ON `posts` FOR EACH ROW SET NEW.created = NOW() */;\n" +
	"CREATE DEFINER=`acme_shop`@`localhost` FUNCTION `double`(n int) RETURNS int DETERMINISTIC RETURN n * 2;\n"

// sqlFile is an SQL file with tables, as an app's installer leaves them.
func sqlFile(tables map[string]int) string {
	var b strings.Builder
	for name, rows := range tables {
		b.WriteString("CREATE TABLE `" + name + "` (`id` int, `email` varchar(255), `created` datetime, PRIMARY KEY (`id`));\n")
		b.WriteString("INSERT INTO `" + name + "` VALUES ")
		for i := 0; i < rows; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString("(1,'someone@example.com','2026-10-19 12:00:00')")
		}
		b.WriteString(";\n")
	}
	return b.String()
}
