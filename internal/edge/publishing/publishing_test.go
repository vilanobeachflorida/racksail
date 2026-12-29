package publishing

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io/fs"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// An apps module of the tests, whose apps publish their web interfaces and
// ask for certificates as containers and mail do: through the capabilities
// the panel provides, from hooks at their plan stage.

type appCertificate struct {
	Name   string   `json:"name" doc:"The certificate's name"`
	Hosts  []string `json:"hosts" doc:"Its hosts"`
	Group  string   `json:"group,omitempty" doc:"Who reads its key"`
	Reload []string `json:"reload,omitempty" doc:"Units reloaded with it"`
}

type appSpec struct {
	Publications []capabilities.EdgePublication `json:"publications,omitempty" doc:"What the app publishes"`
	Certificate  *appCertificate                `json:"certificate,omitempty" doc:"The certificate the app's service reads"`
}

type appStatus struct{ store.Status }

var appKind = store.Define[appSpec, appStatus](store.KindInfo{
	Name: "apps.app", Prefix: "tapp", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
	Title: "App", Plural: "apps", Description: "An app of the publishing tests.",
})

type appsModule struct{ modules.Base }

func (appsModule) Kinds() []store.Kind { return []store.Kind{appKind} }

func (appsModule) Hooks(svc *modules.Services) []hooks.Registration {
	keep := func(ctx context.Context, c *hooks.Context) error {
		rd, _ := store.ReaderFrom(ctx)
		for _, i := range c.Changes {
			app := c.ChangeSet.Changes[i]
			var spec appSpec
			if err := json.Unmarshal(app.After, &spec); err != nil {
				return err
			}
			owner := capabilities.Owner{ID: app.ID, Kind: app.Kind, Scope: app.Scope}
			edges, err := capabilities.Edge.Get(svc.Capabilities)
			if err != nil {
				return err
			}
			plan, err := edges.Publish(ctx, rd, capabilities.PublishRequest{Owner: owner, Publications: spec.Publications})
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
				return err
			}
			certs, err := capabilities.Certificates.Get(svc.Capabilities)
			if err != nil {
				return err
			}
			var changes []changeset.Change
			if spec.Certificate == nil {
				changes, err = certs.Release(ctx, rd, app.ID)
			} else {
				var cp capabilities.CertificatePlan
				cp, err = certs.Request(ctx, rd, capabilities.CertificateRequest{
					Owner: owner, Name: spec.Certificate.Name, Hosts: spec.Certificate.Hosts, Group: spec.Certificate.Group, Reload: spec.Certificate.Reload,
				})
				changes = cp.Changes
			}
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
		return nil
	}
	release := func(ctx context.Context, c *hooks.Context) error {
		rd, _ := store.ReaderFrom(ctx)
		for _, i := range c.Changes {
			edges, _ := capabilities.Edge.Get(svc.Capabilities)
			certs, _ := capabilities.Certificates.Get(svc.Capabilities)
			published, err := edges.Unpublish(ctx, rd, c.ChangeSet.Changes[i].ID)
			if err != nil {
				return err
			}
			released, err := certs.Release(ctx, rd, c.ChangeSet.Changes[i].ID)
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, append(published, released...)); err != nil {
				return err
			}
		}
		return nil
	}
	reg := func(op string, fn func(context.Context, *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(appKind.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: "module:apps",
			Failure: hooks.Block, OnModify: fn,
		}
	}
	return []hooks.Registration{reg("create", keep), reg("update", keep), reg("delete", release)}
}

const appsManifest = "id: apps\nname: Test apps\ndescription: Apps of the publishing tests.\nversion: 0.1.0\n" +
	"license: AGPL-3.0-or-later\ncategory: hosting\ndependencies: {}\nprofiles: [all-in-one]\nhardware: {arch: [amd64, arm64]}\n" +
	"cost: {idleMemoryMB: 1, activeMemoryMB: 1, diskMB: 1}\nupstream: []\ncapabilities: {needs: [edge.routes, edge.certificates]}\n"

// keeper is the edge's routing table with the certificates of bundle
// routes a test gives it, as the edge would obtain them.
type keeper struct {
	*edge.Table
	mu     sync.Mutex
	certs  map[string]edge.ExportedCertificate
	states map[string]edge.Certificate
}

func newKeeper() *keeper {
	return &keeper{Table: edge.NewTable(), certs: map[string]edge.ExportedCertificate{}, states: map[string]edge.Certificate{}}
}

func (k *keeper) Certificates(ctx context.Context) ([]edge.Certificate, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []edge.Certificate
	for _, c := range k.states {
		out = append(out, c)
	}
	return out, nil
}

func (k *keeper) RouteCertificate(ctx context.Context, owner store.ID, route string) (edge.ExportedCertificate, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	c, ok := k.certs[string(owner)+"/"+route]
	if !ok {
		return edge.ExportedCertificate{}, fmt.Errorf("none yet: %w", fs.ErrNotExist)
	}
	return c, nil
}

// issue has the edge hold a certificate for a bundle route, valid until
// notAfter, and returns it.
func (k *keeper) issue(t *testing.T, owner store.ID, notAfter time.Time, hosts ...string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		// Self-signed, it is its own issuer.
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "Test CA"},
		DNSNames: hosts, NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	leaf, _ := x509.ParseCertificate(der)
	route := string(owner) + "/" + certRouteID
	k.mu.Lock()
	defer k.mu.Unlock()
	k.certs[route] = edge.ExportedCertificate{
		Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		Key:         string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
	}
	k.states[route] = edge.Certificate{Subject: hosts[0], Bundle: route, Names: hosts, Status: edge.CertValid, NotAfter: leaf.NotAfter}
	return leaf
}

// fail has the edge say it couldn't obtain a bundle route's certificate.
func (k *keeper) fail(owner store.ID, reason string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	route := string(owner) + "/" + certRouteID
	k.states[route] = edge.Certificate{Bundle: route, Status: edge.CertFailed, Error: reason}
}

// testEnv is a panel with the apps module and the panel's publishing.
type testEnv struct {
	*modulestest.Env
	service *Service
	edge    *keeper

	mu       sync.Mutex
	enqueued []store.ID
}

// reconcileAsked reconciles what the service asked to have reconciled
// again, as the panel's reconcile queue would.
func (te *testEnv) reconcileAsked(t *testing.T) {
	t.Helper()
	te.mu.Lock()
	ids := te.enqueued
	te.enqueued = nil
	te.mu.Unlock()
	for _, id := range ids {
		if err := te.Runner.Reconcile(context.Background(), id, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// refused is why Publish or Request refused what an owner asks for, called
// directly rather than from the apps module's hook, whose circuit breaker
// would switch it off after a few refusals in a row.
func (te *testEnv) refused(owner capabilities.Owner, spec appSpec) error {
	ctx := context.Background()
	if len(spec.Publications) > 0 {
		edges, err := capabilities.Edge.Get(te.Capabilities)
		if err != nil {
			return err
		}
		if _, err := edges.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: owner, Publications: spec.Publications}); err != nil {
			return err
		}
	}
	if c := spec.Certificate; c != nil {
		certs, err := capabilities.Certificates.Get(te.Capabilities)
		if err != nil {
			return err
		}
		_, err = certs.Request(ctx, te.Store, capabilities.CertificateRequest{Owner: owner, Name: c.Name, Hosts: c.Hosts, Group: c.Group, Reload: c.Reload})
		return err
	}
	return nil
}

// appIn is an app of a scope that isn't there yet.
func appIn(scope store.Scope) capabilities.Owner {
	return capabilities.Owner{ID: store.NewID("tapp"), Kind: appKind.Name(), Scope: scope}
}

func newEnv(t *testing.T, hostname string, extra map[string][]capabilities.Provision) *testEnv {
	t.Helper()
	te := &testEnv{edge: newKeeper()}
	opts := modulestest.Options{
		Kinds: []store.Kind{PublicationKind, CertificateKind, themes.Kind},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			te.service = New(Options{
				Store: svc.Store, Capabilities: svc.Capabilities, Router: te.edge, Authorizer: svc.Authorizer,
				Hostname: hostname, RunDir: "/run/racksail",
				Panel: func() (edge.Upstream, error) {
					return edge.Upstream{Network: "unix", Address: "/run/racksail/panel.sock"}, nil
				},
				PanelURL: func() string { return "https://panel.example.test" },
			})
			svc.Publishing = te.service
			return te.service.Reconcilers()
		},
		Capabilities: extra,
	}
	te.Env = modulestest.New(t, opts, &appsModule{Base: modules.NewBase([]byte(appsManifest))})
	for _, h := range ManagedHooks() {
		if err := te.Hooks.Registry.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	te.service.opts.Enqueue = func(id store.ID, reason string) {
		te.mu.Lock()
		defer te.mu.Unlock()
		te.enqueued = append(te.enqueued, id)
	}
	te.TurnOn(t, "apps")
	return te
}

func (te *testEnv) newApp(t *testing.T, scope store.Scope, spec appSpec) store.ID {
	t.Helper()
	cs := te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: appKind.Name(), Scope: scope, Spec: modulestest.JSON(t, spec)}}})
	return cs.Changes[0].ID
}

func (te *testEnv) changeApp(t *testing.T, id store.ID, spec appSpec) (*changeset.ChangeSet, error) {
	t.Helper()
	obj, err := appKind.Get(context.Background(), te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: appKind.Name(), ID: id, Spec: modulestest.JSON(t, spec), Revision: obj.Revision}}})
}

func (te *testEnv) publications(t *testing.T, owner store.ID) map[string]*publication {
	t.Helper()
	have, err := owned(context.Background(), te.Store, PublicationKind, owner, func(p PublicationSpec) string { return p.Name })
	if err != nil {
		t.Fatal(err)
	}
	return have
}

func (te *testEnv) routes(t *testing.T) map[string]edge.Route {
	t.Helper()
	routes, _ := te.edge.Routes(context.Background())
	out := map[string]edge.Route{}
	for _, r := range routes {
		out[string(r.Owner)+"/"+r.ID] = r
	}
	return out
}

func web(name string, access capabilities.EdgeAccess) capabilities.EdgePublication {
	return capabilities.EdgePublication{Name: name, Access: access, Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:8096"}}
}

// Publications are the panel's resources in their owner's scope, which the
// edge serves as routes: the panel's sign-in in front of those that ask for
// it, temporary names under the server's for those without a host, and
// changing or removing the owner's changes or removes them.
func TestPublishingThroughTheEdge(t *testing.T) {
	te := newEnv(t, "server.example.test", nil)
	scope := te.Account(t)
	api := web("api", capabilities.EdgePublic)
	api.Host, api.Path, api.Upstream = "Media.Example.org.", "/api/", capabilities.EdgeUpstream{Network: "unix", Address: "/srv/apps/media.sock"}
	api.SignIns = capabilities.EdgeWebDAVSignIns
	app := te.newApp(t, scope, appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePanel), api}})

	have := te.publications(t, app)
	if len(have) != 2 {
		t.Fatalf("publications = %+v", have)
	}
	pub, other := have["web"], have["api"]
	suffix := strings.ToLower(string(app)[len(app)-8:])
	if pub.Spec.Host != "web-"+suffix+".server.example.test" || !pub.Spec.Temporary || pub.Scope != scope || pub.Spec.Permission != "apps.app.read" ||
		pub.Labels[capabilities.OwnerLabel] != string(app) {
		t.Errorf("the temporary publication = %+v", pub)
	}
	if other.Spec.Host != "media.example.org" || other.Spec.Path != "/api" || other.Spec.Temporary {
		t.Errorf("the publication with a host = %+v", other.Spec)
	}
	if pub.Status.Phase != store.PhaseReady || pub.Status.URL != "https://"+pub.Spec.Host+"/" {
		t.Errorf("status = %+v", pub.Status)
	}
	routes := te.routes(t)
	r, ok := routes[string(pub.ID)+"/web"]
	if !ok || r.Auth == nil || r.Auth.Check != CheckPrefix+string(pub.ID) || r.Auth.SignInTo != CallbackPrefix+string(pub.ID) ||
		r.Auth.Cookie != CookieName || !slices.Equal(r.Auth.Headers, capabilities.EdgeHeaders) || r.Auth.Panel.Address != "/run/racksail/panel.sock" {
		t.Errorf("the panel's sign-in in front = %+v", r.Auth)
	}
	if r := routes[string(other.ID)+"/web"]; r.Auth != nil || r.Path != "/api" || r.Hosts[0] != "media.example.org" || r.Handler.Upstreams[0].Address != "/srv/apps/media.sock" {
		t.Errorf("the public route = %+v", r)
	}
	// The edge watches the sign-ins of what asks it to, and only those.
	if a, w := routes[string(other.ID)+"/web"], routes[string(pub.ID)+"/web"]; a.SignIns != edge.AppWebDAV || w.SignIns != "" {
		t.Errorf("the routes watch the sign-ins %q and %q", a.SignIns, w.SignIns)
	}
	edges, _ := capabilities.Edge.Get(te.Capabilities)
	if list, err := edges.Publications(context.Background(), te.Store, app); err != nil || len(list) != 2 || list[0].Name != "api" || list[1].Host != pub.Spec.Host ||
		list[0].SignIns != capabilities.EdgeWebDAVSignIns {
		t.Errorf("Publications = %+v, %v", list, err)
	}

	// Changing what the app asks for changes its publications; asking
	// again keeps the temporary name.
	cs, err := te.changeApp(t, app, appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the update = %+v, %v", cs, err)
	}
	te.Settle(t)
	have = te.publications(t, app)
	if len(have) != 1 || have["web"].ID != pub.ID || have["web"].Spec.Host != pub.Spec.Host || have["web"].Spec.Access != capabilities.EdgePublic {
		t.Errorf("after the update = %+v", have)
	}
	routes = te.routes(t)
	if _, ok := routes[string(other.ID)+"/web"]; ok || routes[string(pub.ID)+"/web"].Auth != nil {
		t.Errorf("routes after the update = %+v", routes)
	}

	// Another account can't have a host one publishes, nor anyone the
	// server's own names; the same account can, at another path. The api
	// publication went with the update, so its host is free again.
	stranger := te.Account(t)
	mine := web("mine", capabilities.EdgePublic)
	mine.Host = pub.Spec.Host
	if err := te.refused(appIn(stranger), appSpec{Publications: []capabilities.EdgePublication{mine}}); !capabilities.ErrHostReserved.Is(err) {
		t.Errorf("another account's app at a name under the server's = %v", err)
	}
	shared := web("shared", capabilities.EdgePublic)
	shared.Host = "media.example.org"
	first := te.newApp(t, stranger, appSpec{Publications: []capabilities.EdgePublication{shared}})
	if err := te.refused(appIn(scope), appSpec{Publications: []capabilities.EdgePublication{shared}}); !capabilities.ErrHostTaken.Is(err) {
		t.Errorf("a host another account publishes = %v", err)
	}
	below := shared
	below.Path = "/admin"
	if err := te.refused(appIn(stranger), appSpec{Publications: []capabilities.EdgePublication{below}}); err != nil {
		t.Errorf("the account's own host at another path = %v", err)
	}
	if err := te.refused(appIn(stranger), appSpec{Publications: []capabilities.EdgePublication{shared}}); !capabilities.ErrHostTaken.Is(err) {
		t.Errorf("another app of the account at the same host and path = %v", err)
	}

	// Removing the app takes its publications off the edge.
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: appKind.Name(), ID: app}}})
	if have := te.publications(t, app); len(have) != 0 {
		t.Errorf("publications left = %+v", have)
	}
	if _, ok := te.routes(t)[string(pub.ID)+"/web"]; ok {
		t.Error("the route stayed")
	}
	if len(te.publications(t, first)) != 1 {
		t.Error("removing one app took another's publications")
	}
}

// Hosts the edge serves for what other modules keep, such as an account's
// website, are that account's: another account can neither publish at
// them, nor at a name a wildcard of theirs covers, nor have a certificate
// for them, and the account itself publishes there only at another path,
// though its services may have certificates for them.
func TestHostsOtherModulesServe(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t, "server.example.test", nil)
	owner, stranger := te.Account(t), te.Account(t)
	site := te.newApp(t, owner, appSpec{})
	if err := te.edge.SetRoutes(ctx, site, []edge.Route{{
		ID: "main", Owner: site, Hosts: []string{"shop.example.org", "*.shop.example.org"}, TLS: edge.TLS{Mode: edge.TLSAuto},
		Handler: edge.Handler{Type: edge.HandleRespond, Body: "the shop"},
	}}); err != nil {
		t.Fatal(err)
	}
	at := func(host, path string) appSpec {
		p := web("web", capabilities.EdgePublic)
		p.Host, p.Path = host, path
		return appSpec{Publications: []capabilities.EdgePublication{p}}
	}
	for name, spec := range map[string]appSpec{
		"the site's name":         at("shop.example.org", ""),
		"below the site's path":   at("shop.example.org", "/admin"),
		"a name its wildcard has": at("cart.shop.example.org", ""),
		"a certificate for it":    {Certificate: &appCertificate{Name: "shop", Hosts: []string{"shop.example.org"}}},
	} {
		if err := te.refused(appIn(stranger), spec); !capabilities.ErrHostTaken.Is(err) {
			t.Errorf("another account's app at %s = %v", name, err)
		}
	}
	if err := te.refused(appIn(owner), at("shop.example.org", "")); !capabilities.ErrHostTaken.Is(err) {
		t.Errorf("another resource of the account at the site's path = %v", err)
	}
	for name, spec := range map[string]appSpec{
		"another path":                at("shop.example.org", "/admin"),
		"a name two labels below":     at("a.b.shop.example.org", ""),
		"a certificate for its names": {Certificate: &appCertificate{Name: "shop", Hosts: []string{"shop.example.org", "cart.shop.example.org"}}},
	} {
		if err := te.refused(appIn(owner), spec); err != nil {
			t.Errorf("the account's own app at %s = %v", name, err)
		}
	}
	if err := te.refused(appIn(stranger), at("a.b.shop.example.org", "")); err != nil {
		t.Errorf("a name the wildcard doesn't cover = %v", err)
	}
	// What the edge serves for something that is gone is nobody's.
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: appKind.Name(), ID: site}}})
	if err := te.refused(appIn(stranger), at("shop.example.org", "")); err != nil {
		t.Errorf("a host whose owner is gone = %v", err)
	}
}

// What Publish refuses: upstreams that are Racksail's own, and bad names
// and paths.
func TestPublishRefuses(t *testing.T) {
	te := newEnv(t, "", nil)
	scope := te.Account(t)
	bad := map[string]func(p *capabilities.EdgePublication){
		"the panel's socket": func(p *capabilities.EdgePublication) {
			p.Upstream = capabilities.EdgeUpstream{Network: "unix", Address: "/run/racksail/panel.sock"}
		},
		"a relative socket": func(p *capabilities.EdgePublication) {
			p.Upstream = capabilities.EdgeUpstream{Network: "unix", Address: "app.sock"}
		},
		"port zero": func(p *capabilities.EdgePublication) { p.Upstream.Address = "127.0.0.1:0" },
		"HTTPS elsewhere": func(p *capabilities.EdgePublication) {
			p.Upstream = capabilities.EdgeUpstream{Network: "tcp", Address: "10.0.0.5:443", TLS: true}
		},
		"a wildcard":          func(p *capabilities.EdgePublication) { p.Host = "*.example.org" },
		"a path with braces":  func(p *capabilities.EdgePublication) { p.Path = "/{env.HOME}" },
		"a path going up":     func(p *capabilities.EdgePublication) { p.Path = "/a/../b" },
		"an uppercase name":   func(p *capabilities.EdgePublication) { p.Name = "Web" },
		"an unknown access":   func(p *capabilities.EdgePublication) { p.Access = "friends" },
		"a bad permission":    func(p *capabilities.EdgePublication) { p.Permission = "everything" },
		"a bad health path":   func(p *capabilities.EdgePublication) { p.HealthPath = "health" },
		"a health query":      func(p *capabilities.EdgePublication) { p.HealthPath = "/health?deep=1" },
		"two slashes at last": func(p *capabilities.EdgePublication) { p.HealthPath = "/health//" },
		"a long health path":  func(p *capabilities.EdgePublication) { p.HealthPath = "/" + strings.Repeat("h", maxPathLen) },
		"unknown sign-ins":    func(p *capabilities.EdgePublication) { p.SignIns = "ldap" },
	}
	for name, change := range bad {
		p := web("web", capabilities.EdgePanel)
		p.Host = "app.example.org"
		change(&p)
		if err := te.refused(appIn(scope), appSpec{Publications: []capabilities.EdgePublication{p}}); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	twice := []capabilities.EdgePublication{web("web", capabilities.EdgePublic), web("web", capabilities.EdgePublic)}
	twice[0].Host, twice[1].Host = "a.example.org", "b.example.org"
	if err := te.refused(appIn(scope), appSpec{Publications: twice}); err == nil {
		t.Error("two publications with one name passed")
	}
	same := []capabilities.EdgePublication{web("web", capabilities.EdgePublic), web("api", capabilities.EdgePublic)}
	same[0].Host, same[1].Host = "a.example.org", "a.example.org"
	if err := te.refused(appIn(scope), appSpec{Publications: same}); err == nil {
		t.Error("two publications at one host and path passed")
	}
	// What passes Publish passes the kind's own checks too. Some
	// applications only answer their health check with a slash at the end.
	for _, health := range []string{"", "/", "/health", "/accounts/login/"} {
		good := web("web", capabilities.EdgePanel)
		good.Host, good.HealthPath = "app.example.org", health
		if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: appKind.Name(), Scope: scope, Spec: modulestest.JSON(t, appSpec{Publications: []capabilities.EdgePublication{good}})}}}); err != nil {
			t.Errorf("a good publication checked on %q = %v", health, err)
		}
	}
	for name, spec := range map[string]appCertificate{
		"no hosts":       {Name: "mail"},
		"a wildcard":     {Name: "mail", Hosts: []string{"*.example.org"}},
		"a bad name":     {Name: "../mail", Hosts: []string{"mail.example.org"}},
		"a bad group":    {Name: "mail", Hosts: []string{"mail.example.org"}, Group: "mail group"},
		"a bad unit":     {Name: "mail", Hosts: []string{"mail.example.org"}, Reload: []string{"postfix; rm -rf /"}},
		"too many units": {Name: "mail", Hosts: []string{"mail.example.org"}, Reload: slices.Repeat([]string{"postfix.service"}, maxUnits+1)},
	} {
		if err := te.refused(appIn(scope), appSpec{Certificate: &spec}); err == nil {
			t.Errorf("a certificate with %s passed", name)
		}
	}
}

// Publications and certificates are the panel's to change: a change from
// outside its code, as the API's generic operations make, is refused, and
// so are the reserved labels they carry.
func TestOnlyThePanelChangesWhatItPublishes(t *testing.T) {
	te := newEnv(t, "server.example.test", nil)
	scope := te.Account(t)
	app := te.newApp(t, scope, appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePanel)}})
	pub := te.publications(t, app)["web"]
	ctx := store.WithOutsideChanges(context.Background())
	spec := pub.Spec
	spec.Access = capabilities.EdgePublic
	spec.Upstream.Address = "127.0.0.1:9999"
	for name, c := range map[string]changeset.Change{
		"opening it to everyone": {Op: changeset.OpUpdate, Kind: PublicationKind.Name(), ID: pub.ID, Spec: modulestest.JSON(t, spec)},
		"deleting it":            {Op: changeset.OpDelete, Kind: PublicationKind.Name(), ID: pub.ID},
		"making one":             {Op: changeset.OpCreate, Kind: PublicationKind.Name(), Scope: scope, Spec: modulestest.JSON(t, spec)},
		"making a certificate": {Op: changeset.OpCreate, Kind: CertificateKind.Name(), Scope: scope,
			Spec: modulestest.JSON(t, ServiceCertificateSpec{Owner: app, Name: "stolen", Hosts: []string{"mail.example.org"}})},
	} {
		if _, err := te.Pipeline.Submit(ctx, changeset.Request{Actor: te.Admin, DryRun: true, Changes: []changeset.Change{c}}); err == nil || !strings.Contains(err.Error(), "kept by what they belong to") {
			t.Errorf("%s from outside the panel = %v", name, err)
		}
	}
	if got := te.publications(t, app)["web"]; got.Spec.Access != capabilities.EdgePanel {
		t.Errorf("the publication changed: %+v", got.Spec)
	}
}

// A certificate for a service is kept by the edge for all its hosts, and
// installed where the service reads it once the edge has it, reloading the
// service's units that run; the edge's renewals reach it the same way.
func TestCertificatesForServices(t *testing.T) {
	te := newEnv(t, "server.example.test", nil)
	ctx := context.Background()
	b := te.Machine.Backend()
	unit := "racksail-mailtest.service"
	if err := b.Units.WriteUnit(ctx, unit, []byte("[Service]\nExecStart=/usr/bin/sleep infinity\nExecReload=/bin/kill -HUP $MAINPID\n")); err != nil {
		t.Fatal(err)
	}
	b.Units.DaemonReload(ctx)
	if err := b.Units.Start(ctx, unit); err != nil {
		t.Fatal(err)
	}
	scope := store.ServerScope()
	cert := &appCertificate{Name: "mail", Hosts: []string{"mail.example.org", "imap.example.org", "mail.example.org"}, Group: "mail", Reload: []string{unit, "racksail-stopped.service"}}
	app := te.newApp(t, scope, appSpec{Certificate: cert})
	certs, _ := capabilities.Certificates.Get(te.Capabilities)
	list, err := certs.Certificates(ctx, te.Store, app)
	if err != nil || len(list) != 1 || list[0].Chain != "/etc/racksail/certs/mail/fullchain.pem" || list[0].Key != "/etc/racksail/certs/mail/privkey.pem" ||
		!slices.Equal(list[0].Hosts, []string{"mail.example.org", "imap.example.org"}) || !list[0].NotAfter.IsZero() {
		t.Fatalf("certificates = %+v, %v", list, err)
	}
	have, _ := owned(ctx, te.Store, CertificateKind, app, func(c ServiceCertificateSpec) string { return c.Name })
	res := have["mail"]
	if res.Status.Phase != store.PhasePending || !strings.Contains(res.Status.Message, "Waiting") {
		t.Errorf("before the edge has it = %+v", res.Status)
	}
	route, ok := te.routes(t)[string(res.ID)+"/"+certRouteID]
	if !ok || route.TLS.Mode != edge.TLSBundle || route.Priority >= 0 || !slices.Equal(route.Hosts, []string{"mail.example.org", "imap.example.org"}) {
		t.Fatalf("the bundle route = %+v", route)
	}

	// The edge gets it: it is installed and the running unit reloaded.
	te.Machine.ResetCalls()
	leaf := te.edge.issue(t, res.ID, time.Now().Add(90*24*time.Hour), "imap.example.org", "mail.example.org")
	te.service.followCertificates(ctx)
	te.reconcileAsked(t)
	obj, _ := CertificateKind.Get(ctx, te.Store, res.ID)
	if obj.Status.Phase != store.PhaseReady {
		t.Fatalf("once the edge has it = %+v", obj.Status)
	}
	sum := sha256.Sum256(leaf.Raw)
	if !obj.Status.NotAfter.Equal(leaf.NotAfter) || obj.Status.Fingerprint != hex.EncodeToString(sum[:]) || obj.Status.Issuer != "Test CA" {
		t.Errorf("installed = %+v", obj.Status)
	}
	chain, err := b.Files.ReadFile(ctx, "/etc/racksail/certs/mail/fullchain.pem", 1<<20)
	if err != nil || !strings.Contains(string(chain), "BEGIN CERTIFICATE") {
		t.Fatalf("the installed chain = %q, %v", chain, err)
	}
	reloads := 0
	for _, c := range te.Machine.Calls() {
		if c.Op == "reload" {
			if c.Target != unit {
				t.Errorf("reloaded %s, which doesn't run", c.Target)
			}
			reloads++
		}
	}
	if reloads != 1 {
		t.Errorf("reloads = %d", reloads)
	}
	if list, _ := certs.Certificates(ctx, te.Store, app); !list[0].NotAfter.Equal(leaf.NotAfter) {
		t.Errorf("certificates once installed = %+v", list)
	}
	// Nothing changed at the edge, nothing to do; a reconcile all the same
	// installs nothing and reloads nothing.
	te.Machine.ResetCalls()
	te.service.followCertificates(ctx)
	te.mu.Lock()
	asked := len(te.enqueued)
	te.mu.Unlock()
	if asked != 0 {
		t.Errorf("an unchanged certificate was reconciled again")
	}
	if err := te.Runner.Reconcile(ctx, res.ID, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range te.Machine.Calls() {
		if c.Op == "reload" {
			t.Errorf("a reconcile without a new certificate reloaded %s", c.Target)
		}
	}

	// A renewal the edge can't make leaves the installed one, saying why.
	te.edge.fail(res.ID, "the CA said no")
	te.edge.mu.Lock()
	state := te.edge.states[string(res.ID)+"/"+certRouteID]
	te.edge.mu.Unlock()
	if state.Status != edge.CertFailed {
		t.Fatal("the edge's state didn't change")
	}
	te.service.followCertificates(ctx)
	te.reconcileAsked(t)
	if obj, _ := CertificateKind.Get(ctx, te.Store, res.ID); obj.Status.Phase != store.PhaseDegraded || obj.Status.Error != "the CA said no" || !obj.Status.NotAfter.Equal(leaf.NotAfter) {
		t.Errorf("a failed renewal = %+v", obj.Status)
	}

	// Another owner can't take the name, which names the files.
	other := &appCertificate{Name: "mail", Hosts: []string{"smtp.example.org"}}
	if err := te.refused(appIn(scope), appSpec{Certificate: other}); !capabilities.ErrCertificateNameTaken.Is(err) {
		t.Errorf("another owner's certificate name = %v", err)
	}
	// Nor an account a host another scope has a certificate for.
	other.Name = "mine"
	other.Hosts = []string{"imap.example.org"}
	if err := te.refused(appIn(te.Account(t)), appSpec{Certificate: other}); !capabilities.ErrHostTaken.Is(err) {
		t.Errorf("a host another scope has a certificate for = %v", err)
	}

	// Removing it removes the files and the route.
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: appKind.Name(), ID: app}}})
	if _, err := b.Files.ReadFile(ctx, "/etc/racksail/certs/mail/fullchain.pem", 1<<20); err == nil {
		t.Error("the certificate's files stayed")
	}
	if _, ok := te.routes(t)[string(res.ID)+"/"+certRouteID]; ok {
		t.Error("the bundle route stayed")
	}
}

// ownerReconciler reconciles the apps of the tests and tells a test each
// time, as a service's module renders its configuration again.
type ownerReconciler struct{ seen chan store.ID }

func (ownerReconciler) Plan(context.Context, *store.Object[appSpec, appStatus], reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (o ownerReconciler) Apply(ctx context.Context, obj *store.Object[appSpec, appStatus], plan reconcile.Plan, ex reconcile.Executor) (appStatus, error) {
	select {
	case o.seen <- obj.ID:
	default:
	}
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	return st, err
}

// A certificate's owner is reconciled again as soon as its certificate is
// installed, renewed or can't be had, so the service's configuration and
// status follow at once rather than at a resync, which would take what
// they change for drift.
func TestOwnersFollowTheirCertificates(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t, "server.example.test", nil)
	seen := make(chan store.ID, 16)
	if err := te.Runner.Registry.Register(reconcile.Typed(appKind, ownerReconciler{seen: seen})); err != nil {
		t.Fatal(err)
	}
	app := te.newApp(t, store.ServerScope(), appSpec{Certificate: &appCertificate{Name: "mail", Hosts: []string{"mail.example.org"}}})
	have, _ := owned(ctx, te.Store, CertificateKind, app, func(c ServiceCertificateSpec) string { return c.Name })
	cert := have["mail"].ID

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		te.Runner.Run(runCtx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	// The queue's first pass reconciles everything, the app included, and
	// is over once the queue has stayed quiet for a moment.
	idle := func() bool {
		st := te.Runner.Stats()
		return st.Resyncs > 0 && st.Queued == 0 && st.Running == 0
	}
	deadline := time.Now().Add(30 * time.Second)
	for quiet := 0; quiet < 3; {
		time.Sleep(20 * time.Millisecond)
		if idle() {
			quiet++
		} else {
			quiet = 0
		}
		if time.Now().After(deadline) {
			t.Fatal("the reconcile queue never went quiet")
		}
	}
	for len(seen) > 0 {
		<-seen
	}

	followed := func(what string) {
		t.Helper()
		te.service.followCertificates(ctx)
		te.reconcileAsked(t)
		select {
		case id := <-seen:
			if id != app {
				t.Errorf("once %s, %s was reconciled", what, id)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("the owner wasn't reconciled once %s", what)
		}
	}
	te.edge.issue(t, cert, time.Now().Add(90*24*time.Hour), "mail.example.org")
	followed("its certificate was installed")
	te.edge.issue(t, cert, time.Now().Add(180*24*time.Hour), "mail.example.org")
	followed("its certificate was renewed")
	te.edge.fail(cert, "the CA said no")
	followed("the edge couldn't renew it")
}

// What the owner is told of: what is installed and why the edge couldn't
// get a certificate, and nothing else.
func TestCertificateReasonsToReconcileItsOwner(t *testing.T) {
	ctx := context.Background()
	owner := store.NewID("tapp")
	expires := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	installed := ServiceCertificateStatus{NotAfter: expires, Issuer: "Test CA", Fingerprint: "aa"}
	renewed := ServiceCertificateStatus{NotAfter: expires.AddDate(0, 3, 0), Issuer: "Test CA", Fingerprint: "bb"}
	failing := installed
	failing.Error = "the CA said no"
	ready := installed
	ready.Phase = store.PhaseReady
	resource := func(st ServiceCertificateStatus, deleted bool) *store.Resource {
		t.Helper()
		obj := CertificateKind.New(store.ServerScope(), ServiceCertificateSpec{Owner: owner, Name: "mail", Hosts: []string{"mail.example.org"}})
		obj.Status = st
		if deleted {
			now := time.Now()
			obj.DeletedAt = &now
		}
		r, err := CertificateKind.Encode(obj)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, c := range []struct {
		name     string
		was, now ServiceCertificateStatus
		deleted  bool
		want     string
	}{
		{name: "the first certificate", now: installed, want: "its certificate mail was installed"},
		{name: "a renewal", was: installed, now: renewed, want: "its certificate mail was renewed"},
		{name: "a renewal that failed", was: installed, now: failing, want: "what the edge says of its certificate mail changed"},
		{name: "a certificate that can't be had", now: ServiceCertificateStatus{Error: "the CA said no"}, want: "what the edge says of its certificate mail changed"},
		{name: "nothing new", was: installed, now: installed},
		{name: "only the phase", was: installed, now: ready},
		{name: "a certificate that goes", was: installed, now: renewed, deleted: true},
	} {
		applied, err := json.Marshal(c.now)
		if err != nil {
			t.Fatal(err)
		}
		got := certificateReconciler{}.Notify(ctx, resource(c.was, c.deleted), applied)
		switch {
		case c.want == "" && len(got) != 0:
			t.Errorf("%s: the owner was told %+v", c.name, got)
		case c.want != "" && (len(got) != 1 || got[0].ID != owner || got[0].Reason != c.want):
			t.Errorf("%s: the owner was told %+v, want %q", c.name, got, c.want)
		}
	}
	if got := (certificateReconciler{}).Notify(ctx, resource(installed, false), json.RawMessage("not json")); len(got) != 0 {
		t.Errorf("a status that doesn't parse told the owner %+v", got)
	}
}

// Where the server serves a host's zone, the publication's records point it
// at where the owner is reached; elsewhere, they come back to be made by
// hand.
func TestPublicationRecords(t *testing.T) {
	dns := capabilitiestest.NewDNS("example.org")
	addrs := capabilitiestest.NewAddresses()
	te := newEnv(t, "server.example.test", map[string][]capabilities.Provision{
		"dns": {capabilities.DNS.Provide(dns)}, "network": {capabilities.Addresses.Provide(addrs)},
	})
	served, elsewhere := web("web", capabilities.EdgePublic), web("docs", capabilities.EdgePublic)
	served.Host, elsewhere.Host = "media.example.org", "docs.example.net"
	ctx := context.Background()
	edges, _ := capabilities.Edge.Get(te.Capabilities)
	owner := capabilities.Owner{ID: store.NewID("tapp"), Kind: appKind.Name(), Scope: store.ServerScope()}
	plan, err := edges.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: owner, Publications: []capabilities.EdgePublication{served, elsewhere}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.URLs["web"] != "https://media.example.org/" || plan.URLs["docs"] != "https://docs.example.net/" {
		t.Errorf("URLs = %v", plan.URLs)
	}
	var manual []string
	for _, r := range plan.Manual {
		manual = append(manual, string(r.Type)+" "+r.Name+" "+r.Value)
	}
	slices.Sort(manual)
	if !slices.Equal(manual, []string{"A docs.example.net 203.0.113.10", "AAAA docs.example.net 2001:db8::10"}) {
		t.Errorf("records to make elsewhere = %v", manual)
	}
	var kept []string
	for _, req := range dns.Requests() {
		if req.Owner.Kind != PublicationKind.Name() {
			t.Errorf("records are kept for %+v, not the publication", req.Owner)
		}
		for _, r := range req.Records {
			kept = append(kept, string(r.Type)+" "+r.Name)
		}
	}
	slices.Sort(kept)
	if !slices.Equal(kept, []string{"A docs.example.net", "A media.example.org", "AAAA docs.example.net", "AAAA media.example.org"}) {
		t.Errorf("records asked for = %v", kept)
	}
	// An account can't have a host in a zone the server serves for
	// someone else.
	owner.Scope = te.Account(t)
	if _, err := edges.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: owner, Publications: []capabilities.EdgePublication{served}}); !capabilities.ErrHostTaken.Is(err) {
		t.Errorf("a host in the server's zone = %v", err)
	}
}

// The edge is reached on its ports for what the panel keeps through it on
// a server without web hosting too: each publication opens HTTP, HTTPS and
// HTTP/3, and each certificate for a service the ports its names are
// validated on, until they go, and while any is kept the module manager
// knows those ports are the edge's.
func TestEdgePortsStayOpenForWhatItKeeps(t *testing.T) {
	ctx := context.Background()
	fw := capabilitiestest.NewFirewall()
	te := newEnv(t, "server.example.test", map[string][]capabilities.Provision{"network": {capabilities.Firewall.Provide(fw)}})
	scope := te.Account(t)
	app := te.newApp(t, scope, appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}})
	pub := te.publications(t, app)["web"]
	opened, _ := fw.Openings(ctx, te.Store, pub.ID)
	if !reflect.DeepEqual(opened, publicationPorts) {
		t.Fatalf("the publication's openings = %+v", opened)
	}
	for _, port := range []struct {
		protocol string
		port     uint16
	}{{"tcp", 80}, {"tcp", 443}, {"udp", 443}} {
		if !fw.Opened(port.protocol, port.port) {
			t.Errorf("%s/%d isn't open", port.protocol, port.port)
		}
	}
	kept, err := te.service.KeptPorts(ctx, te.Store)
	if err != nil || kept["tcp/80"] != capabilities.Edge.Info().Title || kept["udp/443"] != capabilities.Edge.Info().Title {
		t.Errorf("the ports kept = %v, %v", kept, err)
	}

	// A certificate for a service opens what its names are validated on.
	mail := te.newApp(t, store.ServerScope(), appSpec{Certificate: &appCertificate{Name: "mail", Hosts: []string{"mail.example.org"}}})
	cert, err := capabilities.OwnedBy(ctx, te.Store, CertificateKind.Name(), mail)
	if err != nil || len(cert) != 1 {
		t.Fatalf("the certificate = %+v, %v", cert, err)
	}
	if opened, _ := fw.Openings(ctx, te.Store, cert[0].ID); !reflect.DeepEqual(opened, certificatePorts) {
		t.Errorf("the certificate's openings = %+v", opened)
	}

	// Taking the publication away closes its openings; the certificate's
	// stay, and keep their ports the edge's.
	if cs, err := te.changeApp(t, app, appSpec{}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("unpublishing = %+v, %v", cs, err)
	}
	if opened, _ := fw.Openings(ctx, te.Store, pub.ID); len(opened) != 0 || fw.Opened("udp", 443) || !fw.Opened("tcp", 443) {
		t.Errorf("after unpublishing, the publication's openings = %+v", opened)
	}
	kept, err = te.service.KeptPorts(ctx, te.Store)
	if err != nil || len(kept) != 2 || kept["tcp/443"] != capabilities.Certificates.Info().Title {
		t.Errorf("the ports kept for the certificate = %v, %v", kept, err)
	}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: appKind.Name(), ID: mail}}})
	if fw.Opened("tcp", 80) || fw.Opened("tcp", 443) {
		t.Error("the certificate's openings stayed once it went")
	}
	if kept, err := te.service.KeptPorts(ctx, te.Store); err != nil || len(kept) != 0 {
		t.Errorf("the ports kept with nothing published = %v, %v", kept, err)
	}
}

// What Publications answers, temporary names included, can be published
// again as it is, as a form that shows the host and is saved unchanged
// does; the server's own resources may have names under its hostname, but
// no publication the hostname itself, where the panel answers, while the
// server's services may have certificates for it.
func TestPublishingWhatWasPublished(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t, "server.example.test", nil)
	edges, _ := capabilities.Edge.Get(te.Capabilities)
	certs, _ := capabilities.Certificates.Get(te.Capabilities)
	app := te.newApp(t, te.Account(t), appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePanel)}})
	owner := capabilities.Owner{ID: app, Kind: appKind.Name(), Scope: te.publications(t, app)["web"].Scope}
	list, err := edges.Publications(ctx, te.Store, app)
	if err != nil || len(list) != 1 {
		t.Fatalf("Publications = %+v, %v", list, err)
	}
	plan, err := edges.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: owner, Publications: list})
	if err != nil {
		t.Fatalf("publishing what Publications answered = %v", err)
	}
	if len(plan.Changes) != 0 || plan.Publications[0].Host != list[0].Host {
		t.Errorf("publishing it again changes %+v, at %s", plan.Changes, plan.Publications[0].Host)
	}
	// So can what a plan answered before the publication was made.
	fresh := appIn(owner.Scope)
	first, err := edges.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: fresh, Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := edges.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: fresh, Publications: first.Publications}); err != nil {
		t.Errorf("publishing what a plan answered = %v", err)
	}
	// Someone else's temporary name is still the server's.
	if err := te.refused(fresh, appSpec{Publications: list}); !capabilities.ErrHostReserved.Is(err) {
		t.Errorf("another app at an app's temporary name = %v", err)
	}

	// Where people reach the panel at home, only the server's own is
	// published, and what was there before the server got the name.
	theirs := web("home", capabilities.EdgePublic)
	theirs.Host = "nas.lan"
	early := te.newApp(t, te.Account(t), appSpec{Publications: []capabilities.EdgePublication{theirs}})
	te.service.opts.GoesBy = func(host string) bool { return slices.Contains([]string{"nas", "nas.local", "nas.lan"}, host) }
	theirs.Access = capabilities.EdgePanel
	if _, err := te.changeApp(t, early, appSpec{Publications: []capabilities.EdgePublication{theirs}}); err != nil {
		t.Errorf("changing what was published at a name the server got since = %v", err)
	}
	theirs.Host = "nas.local"
	if err := te.refused(fresh, appSpec{Publications: []capabilities.EdgePublication{theirs}}); !capabilities.ErrHostReserved.Is(err) {
		t.Errorf("an account's app where people reach the panel = %v", err)
	}
	if _, err := certs.Request(ctx, te.Store, capabilities.CertificateRequest{Owner: fresh, Name: "imap", Hosts: []string{"nas.local"}}); !capabilities.ErrHostReserved.Is(err) {
		t.Errorf("a certificate of an account's for a name of the panel's = %v", err)
	}
	if err := te.refused(fresh, appSpec{Publications: []capabilities.EdgePublication{{Name: "web", Host: "photos.nas.local", Access: capabilities.EdgePublic, Upstream: theirs.Upstream}}}); err != nil {
		t.Errorf("an account's app at a name under the server's at home = %v", err)
	}

	server := appIn(store.ServerScope())
	at := func(host, path string) appSpec {
		p := web("web", capabilities.EdgePublic)
		p.Host, p.Path = host, path
		return appSpec{Publications: []capabilities.EdgePublication{p}}
	}
	for _, spec := range []appSpec{at("server.example.test", ""), at("server.example.test", "/api")} {
		if err := te.refused(server, spec); !capabilities.ErrHostReserved.Is(err) {
			t.Errorf("a publication of the server's at the panel's hostname, %s = %v", spec.Publications[0].Path, err)
		}
	}
	if err := te.refused(server, at("nas.local", "")); err != nil {
		t.Errorf("a publication of the server's at its name at home = %v", err)
	}
	if err := te.refused(server, at("media.server.example.test", "")); err != nil {
		t.Errorf("a publication of the server's under its hostname = %v", err)
	}
	if _, err := certs.Request(ctx, te.Store, capabilities.CertificateRequest{Owner: server, Name: "mail", Hosts: []string{"server.example.test"}}); err != nil {
		t.Errorf("a certificate of the server's services for its hostname = %v", err)
	}
}

// onePerPage reads a page of one resource at a time, as a store with more
// certificates than a page holds would.
type onePerPage struct{ store.Reader }

func (r onePerPage) List(ctx context.Context, q store.Query) (*store.Page, error) {
	q.Limit = 1
	return r.Reader.List(ctx, q)
}

// The edge's renewals reach every certificate for a service, however many
// pages of them there are.
func TestFollowingEveryCertificate(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t, "server.example.test", nil)
	var ids []store.ID
	for _, name := range []string{"mail", "dns", "ldap"} {
		app := te.newApp(t, store.ServerScope(), appSpec{Certificate: &appCertificate{Name: name, Hosts: []string{name + ".example.org"}}})
		have, _ := owned(ctx, te.Store, CertificateKind, app, func(c ServiceCertificateSpec) string { return c.Name })
		ids = append(ids, have[name].ID)
		te.edge.issue(t, have[name].ID, time.Now().Add(90*24*time.Hour), name+".example.org")
	}
	te.service.opts.Store = onePerPage{te.Store}
	te.service.followCertificates(ctx)
	te.mu.Lock()
	defer te.mu.Unlock()
	for _, id := range ids {
		if !slices.Contains(te.enqueued, id) {
			t.Errorf("the renewal of %s wasn't followed: %v", id, te.enqueued)
		}
	}
}
