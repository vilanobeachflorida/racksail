package home

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

// joinedFiles joins rendered files for a golden file, sorted by name.
func joinedFiles(files map[string][]byte) []byte {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	for _, n := range names {
		fmt.Fprintf(&b, "### %s\n%s\n", n, files[n])
	}
	return b.Bytes()
}

// testEnv is a panel with the home module on, with the network module's
// firewall, the DNS module's records and the panel's edge as fakes.
type testEnv struct {
	*modulestest.Env
	m        *Module
	firewall *capabilitiestest.Firewall
	dns      *capabilitiestest.DNS
	edge     *capabilitiestest.Edge
	restores *capabilitiestest.Restores
	api      humatest.TestAPI
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	te := &testEnv{m: New(), firewall: capabilitiestest.NewFirewall(), dns: capabilitiestest.NewDNS("example.com"), edge: capabilitiestest.NewEdge(), restores: capabilitiestest.NewRestores()}
	te.Env = modulestest.New(t, modulestest.Options{
		// The panel's users, whom the apps behind sign-in are given to.
		Kinds: []store.Kind{identity.UserKind},
		Capabilities: map[string][]capabilities.Provision{
			capabilities.Core: {capabilities.Edge.Provide(te.edge)},
		},
	}, te.deps()...)
	te.TurnOn(t, "home")
	// The DNS module is one the home module uses rather than requires, so
	// it is turned on as a home server would have it.
	te.TurnOn(t, "dns")
	_, te.api = humatest.New(t)
	te.m.RegisterAPI(te.api, te.Services)
	return te
}

func (te *testEnv) deps() []modules.Module {
	return []modules.Module{
		modulestest.StandIn("network", capabilities.Firewall.Provide(te.firewall)),
		modulestest.StandIn("dns", capabilities.DNS.Provide(te.dns)),
		modulestest.StandIn("backups", capabilities.Restores.Provide(te.restores)),
		te.m,
	}
}

// ctx is a request's context signed in as the admin.
func (te *testEnv) ctx() context.Context {
	return auth.WithAuthorizer(auth.WithActor(context.Background(), te.Admin), te.Services.Authorizer)
}

// apply applies changes as one change set and fails the test unless it
// was applied.
func (te *testEnv) apply(t *testing.T, title string, changes ...changeset.Change) *changeset.ChangeSet {
	t.Helper()
	return te.MustApply(t, changeset.Request{Title: title, Changes: changes})
}

func create(t *testing.T, kind string, id store.ID, spec any, secrets map[string]string) changeset.Change {
	t.Helper()
	return changeset.Change{Op: changeset.OpCreate, Kind: kind, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec), Secrets: secrets}
}

func remove(kind string, id store.ID) changeset.Change {
	return changeset.Change{Op: changeset.OpDelete, Kind: kind, ID: id}
}

func action(kind string, id store.ID, name string, input any) changeset.Change {
	var raw json.RawMessage
	if input != nil {
		raw, _ = json.Marshal(input)
	}
	return changeset.Change{Op: changeset.OpAction, Kind: kind, ID: id, Action: name, Input: raw}
}

// readFile reads a file of the simulated server.
func (te *testEnv) readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := te.Machine.Backend().Files.ReadFile(context.Background(), path, 1<<20)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

// exists reports whether a path is on the simulated server.
func (te *testEnv) exists(path string) bool {
	_, err := te.Machine.Backend().Files.Stat(context.Background(), path)
	return err == nil
}

// ran reports whether the agent ran a program on the simulated server.
func (te *testEnv) ran(program string) bool {
	for _, c := range te.Machine.Calls() {
		if c.Area == "exec" && c.Target == program {
			return true
		}
	}
	return false
}

// get reads a resource of a kind.
func get[S, T any](t *testing.T, te *testEnv, kind *store.KindOf[S, T], id store.ID) *store.Object[S, T] {
	t.Helper()
	obj, err := kind.Get(context.Background(), te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// eventsOf lists the events of a type published so far.
func (te *testEnv) eventsOf(t *testing.T, typ string) []string {
	t.Helper()
	evs, _, err := te.Events.QueryEvents(context.Background(), eventsQuery(typ))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		out = append(out, e.Message)
	}
	return out
}

// post calls one of the module's operations as the admin.
func (te *testEnv) post(t *testing.T, path string, body any) (int, []byte) {
	t.Helper()
	args := []any{}
	if body != nil {
		args = append(args, body)
	}
	resp := te.api.PostCtx(te.ctx(), path, args...)
	return resp.Code, resp.Body.Bytes()
}

// getJSON calls one of the module's read operations as the admin and
// decodes what it answers.
func (te *testEnv) getJSON(t *testing.T, path string, out any) {
	t.Helper()
	resp := te.api.GetCtx(te.ctx(), path)
	if resp.Code != 200 {
		t.Fatalf("GET %s = %d: %s", path, resp.Code, resp.Body)
	}
	if err := json.Unmarshal(resp.Body.Bytes(), out); err != nil {
		t.Fatal(err)
	}
}

// eventually waits for cond, which background work makes true.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s didn't happen", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

var _ huma.API = humatest.TestAPI(nil)

// runner is a program runner that only notes what it was asked to run.
type runner func(cmd system.Command)

func (r runner) Run(ctx context.Context, cmd system.Command) (system.Output, error) {
	r(cmd)
	return system.Output{}, nil
}

// readDir lists the names in a directory of the test's machine.
func readDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out, nil
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}
