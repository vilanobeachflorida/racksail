package databases

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// refusedAt reports whether err refuses a change at a field of its spec.
func refusedAt(err error, path string) bool {
	if err == nil {
		return false
	}
	for _, f := range i18n.From(err).Fields {
		if f.Path == path {
			return true
		}
	}
	return false
}

// TestCacheSignIn checks who reaches key-value servers: clients of a
// shared Valkey server, or of one listening on TCP, sign in with a
// password the module makes unless one is set; a site's cache on its
// account's socket needs none; and Memcached, which runs without a
// sign-in, never listens where other accounts reach it for them.
func TestCacheSignIn(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	scope, slug := te.account(t)
	p := &provisioning{m: te.m}
	requirePass := func(name string) string {
		t.Helper()
		for _, line := range strings.Split(te.readFile(t, "/etc/racksail/databases/"+name+"/valkey.conf"), "\n") {
			if pw, ok := strings.CutPrefix(line, "requirepass "); ok {
				return pw
			}
		}
		return ""
	}

	// A shared Valkey server gets a password nobody typed.
	shared := te.server(t, "kv", engineValkey, "")
	made, err := te.Services.Secrets.Get(ctx, generatedRef(shared))
	if err != nil || len(made) < 24 || requirePass("kv") != string(made) {
		t.Fatalf("the shared server's password: %q, configured %q (%v)", made, requirePass("kv"), err)
	}
	te.RequireUnit(t, "racksail-db-kv.service", "active")
	if st, _ := te.Machine.Backend().Units.Status(ctx, "valkey-server.service"); st.Active() {
		t.Error("the package's own server still runs")
	}
	conn, err := p.Connection(ctx, te.Store, shared)
	if err != nil || conn.Password != generatedRef(shared) || conn.Port == 0 || conn.Host != "127.0.0.1" {
		t.Errorf("connecting to the shared server: %+v (%v)", conn, err)
	}
	// One someone sets takes its place.
	s := te.serverObj(t, shared)
	te.apply(t, "Set the password", changeset.Change{
		Op: changeset.OpUpdate, Kind: Server.Name(), ID: shared, Spec: modulestest.JSON(t, s.Spec),
		Secrets: map[string]string{"password": "an-own-cache-password"},
	})
	if got := requirePass("kv"); got != "an-own-cache-password" {
		t.Errorf("after setting it, the password is %q", got)
	}
	if conn, _ := p.Connection(ctx, te.Store, shared); conn.Password == generatedRef(shared) || conn.Password == "" {
		t.Errorf("the connection names %q", conn.Password)
	}

	// A cache for a site of the server's own listens on loopback, behind
	// a password its connection names.
	own := capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: store.ServerScope()}
	plan, err := p.Provision(ctx, te.Store, capabilities.DatabaseRequest{Owner: own, Name: "cache", Family: capabilities.DatabaseKeyValue})
	if err != nil {
		t.Fatal(err)
	}
	te.MustApply(t, changeset.Request{Title: "A cache of the server's own", Changes: plan.Changes})
	if plan.Connection.Port == 0 || plan.Connection.Password == "" {
		t.Fatalf("the server's cache: %+v", plan.Connection)
	}
	pw, err := te.Services.Secrets.Get(ctx, plan.Connection.Password)
	if err != nil || requirePass(te.serverObj(t, plan.Database).Spec.Name) != string(pw) {
		t.Errorf("the cache's password isn't the one its connection names (%v)", err)
	}
	if again, err := p.Connection(ctx, te.Store, plan.Database); err != nil || again != plan.Connection {
		t.Errorf("connecting again: %+v, the plan said %+v (%v)", again, plan.Connection, err)
	}
	if _, err := p.Provision(ctx, te.Store, capabilities.DatabaseRequest{Owner: own, Name: "memo", Engine: engineMemcached}); !ErrCacheNoSignIn.Is(err) {
		t.Errorf("a Memcached cache of the server's own: %v", err)
	}

	// A site of an account gets a cache on a socket only its account
	// reaches, with no password.
	site := capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: scope}
	plan, err = p.Provision(ctx, te.Store, capabilities.DatabaseRequest{Owner: site, Name: "cache", Engine: engineValkey})
	if err != nil {
		t.Fatal(err)
	}
	te.MustApply(t, changeset.Request{Title: "A site's cache", Changes: plan.Changes})
	if plan.Connection.Port != 0 || plan.Connection.Password != "" || requirePass(te.serverObj(t, plan.Database).Spec.Name) != "" {
		t.Errorf("the site's cache: %+v", plan.Connection)
	}
	// Caches on their sockets alone have no port to take from each other.
	other := capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: scope}
	second, err := p.Provision(ctx, te.Store, capabilities.DatabaseRequest{Owner: other, Name: "cache", Engine: engineMemcached})
	if err != nil {
		t.Fatal(err)
	}
	te.MustApply(t, changeset.Request{Title: "Another site's cache", Changes: second.Changes})
	if second.Connection.Port != 0 || second.Connection.Socket == plan.Connection.Socket {
		t.Errorf("the second site's cache: %+v", second.Connection)
	}

	// An account's own Valkey server on TCP makes its clients sign in, and
	// its own Memcached server stays on its socket.
	dedicated := store.NewID(Server.Info().Prefix)
	te.apply(t, "A Valkey server on TCP", create(t, Server.Name(), dedicated, scope, ServerSpec{Name: slug + "-kv", Engine: engineValkey, Port: 26390}, nil))
	if requirePass(slug+"-kv") == "" {
		t.Error("an account's Valkey server on TCP takes clients without a password")
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{
		create(t, Server.Name(), "", scope, ServerSpec{Name: slug + "-memo", Engine: engineMemcached, Port: 11300}, nil),
	}}); !refusedAt(err, "spec.port") {
		t.Errorf("an account's Memcached server on TCP: %v", err)
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{
		create(t, Server.Name(), "", store.ServerScope(), ServerSpec{Name: "remote-kv", Engine: engineValkey, RemoteAccess: true}, nil),
	}}); !refusedAt(err, "spec.remoteAccess") {
		t.Errorf("a Valkey server taking remote clients: %v", err)
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{
		create(t, Server.Name(), "", store.ServerScope(), ServerSpec{Name: "memo-pw", Engine: engineMemcached}, map[string]string{"password": "anything-at-all"}),
	}}); !refusedAt(err, "spec.password") {
		t.Errorf("a Memcached server with a password: %v", err)
	}
}
