package files

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var ctx = context.Background()

// A key the tests sign in with.
const (
	testKey  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7 ada@laptop"
	otherKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOkYMg5mE0GNx2zHbGJ3eu0sFpz04BpmdJkJsF1ZD5LY bob@desk"
)

// testEnv is a panel with the module on, hosting's plans and suspensions
// as fakes, and an account with its user on the simulated server.
type testEnv struct {
	*modulestest.Env
	mod      *Module
	plans    *capabilitiestest.Plans
	held     *capabilitiestest.Suspensions
	scope    store.Scope
	slug     string
	accounts int
}

func newEnv(t *testing.T, more ...modules.Module) *testEnv {
	t.Helper()
	plans, held := capabilitiestest.NewPlans(), capabilitiestest.NewSuspensions()
	mod := New()
	mods := append([]modules.Module{
		modulestest.StandIn("hosting", capabilities.Plans.Provide(plans), capabilities.Suspensions.Provide(held)),
		modulestest.StandIn("backups"),
	}, more...)
	e := modulestest.New(t, modulestest.Options{Kinds: []store.Kind{identity.UserKind}}, append(mods, mod)...)
	te := &testEnv{Env: e, mod: mod, plans: plans, held: held}
	e.TurnOn(t, "files")
	e.SetAvailable(t, "hosting", true)
	te.scope, te.slug = te.account(t)
	return te
}

// account makes an account and its user and directory on the server, as
// the account's reconciler would.
func (e *testEnv) account(t *testing.T) (store.Scope, string) {
	t.Helper()
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.accounts++
	uid := system.AccountUIDMin + e.accounts
	steps, err := account.Steps(acct.Spec, uid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	acct.Status.UID = uid
	r, err := account.Kind.Encode(acct)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.UpdateStatus(ctx, r.ID, r.Status) }); err != nil {
		t.Fatal(err)
	}
	return scope, acct.Spec.Slug
}

// put writes a file of the account as its user.
func (e *testEnv) put(t *testing.T, rel, content string) {
	t.Helper()
	if _, err := Write.Call(ctx, e.Agent, WriteInput{PathInput: e.at(rel), Content: []byte(content)}, agent.CallOptions{}); err != nil {
		t.Fatalf("writing %s: %v", rel, err)
	}
}

// mkdir makes a folder of the account as its user.
func (e *testEnv) mkdir(t *testing.T, rel string) {
	t.Helper()
	if _, err := MakeDir.Call(ctx, e.Agent, MakeDirInput{PathInput: e.at(rel), Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatalf("making %s: %v", rel, err)
	}
}

// at names a path of the account's files.
func (e *testEnv) at(rel string) PathInput {
	return PathInput{accountInput: accountInput{Account: e.slug}, Path: rel}
}

// apply applies changes and waits for what they started.
func (e *testEnv) apply(t *testing.T, changes ...changeset.Change) *changeset.ChangeSet {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Test", Changes: changes})
	e.Settle(t)
	return cs
}

// sftpUser creates an SFTP user and returns it once reconciled.
func (e *testEnv) sftpUser(t *testing.T, spec SFTPUserSpec, password string) *store.Object[SFTPUserSpec, SFTPUserStatus] {
	t.Helper()
	ch := changeset.Change{Op: changeset.OpCreate, Kind: kindSFTPUser, Scope: e.scope, Spec: modulestest.JSON(t, spec)}
	if password != "" {
		ch.Secrets = map[string]string{"password": password}
	}
	cs := e.apply(t, ch)
	obj, err := SFTPUser.Get(ctx, e.Store, cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// person puts a user of the panel in the store, as the identity service
// would make them.
func (e *testEnv) person(t *testing.T, name string, role auth.Role, keys ...string) store.ID {
	t.Helper()
	id := store.NewID(identity.UserKind.Info().Prefix)
	spec := identity.UserSpec{Username: name, Grants: []auth.Grant{{Role: role, Scope: e.scope}}}
	for i, k := range keys {
		spec.SSHKeys = append(spec.SSHKeys, identity.UserSSHKey{ID: store.NewID("sshkey"), Name: name + " " + string(rune('a'+i)), PublicKey: k})
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: identity.UserKind.Name(), Scope: e.scope}, Spec: modulestest.JSON(t, spec)})
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// file reads a file of the simulated server.
func (e *testEnv) file(t *testing.T, p string) string {
	t.Helper()
	data, err := e.Machine.Backend().Files.ReadFile(ctx, p, 1<<20)
	if err != nil {
		t.Fatalf("reading %s: %v", p, err)
	}
	return string(data)
}

// exists reports whether a path is on the simulated server.
func (e *testEnv) exists(p string) bool {
	_, err := e.Machine.Backend().Files.Stat(ctx, p)
	return err == nil
}

// apiServer serves the module's operations to an actor, as the panel
// would once it signed them in.
func (e *testEnv) apiServer(t *testing.T, actor *auth.Actor) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	a := humago.New(mux, httpapi.Config("test", "1.0.0"))
	e.mod.RegisterAPI(a, e.Services)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithActor(r.Context(), actor)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// call calls an operation and decodes what it answers.
func call(t *testing.T, method, url string, body any, out any) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = jsonReader(raw)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, url, err, data)
		}
	}
	if resp.StatusCode >= 300 {
		t.Logf("%s %s = %d %s", method, url, resp.StatusCode, data)
	}
	return resp.StatusCode
}

type byteReader struct {
	data []byte
}

func (r *byteReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func jsonReader(b []byte) io.Reader { return &byteReader{data: b} }

// owner is a person who owns the test's account.
func (e *testEnv) owner() *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI, SessionID: "s1",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: e.scope}}}
}

// reader is a person who may only read the test's account.
func (e *testEnv) reader() *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "reader", Source: auth.SourceUI, SessionID: "s2",
		Grants: []auth.Grant{{Role: auth.RoleReadOnly, Scope: e.scope}}}
}

// admin is the server's admin, signed in to the panel, who confirmed it's
// them a moment ago.
func (e *testEnv) admin() *auth.Actor {
	a := e.Admin.Clone()
	a.Type, a.ID, a.Name, a.SessionID, a.SteppedUpAt, a.Source = auth.ActorUser, store.NewID("user"), "admin", "s3", time.Now(), auth.SourceUI
	return a
}
