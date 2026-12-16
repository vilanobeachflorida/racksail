package all

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/containers"
	"github.com/vilanobeachflorida/racksail/modules/databases"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The official catalog's web apps, starters and stacks are installed here
// the way a panel installs them: the catalog's own files, signed into an
// index and fetched, installed with each recipe's test inputs on a fresh
// simulated server, with every health check answered by what that server
// runs. A site answers when the edge routes its host to a release whose
// files or processes are there; a container app or a compose stack answers
// when the edge publishes its host and the container behind it runs with
// the port the edge sends requests to.

// webCatalogRoot is the official catalog, from this package's directory.
const webCatalogRoot = "../../catalog"

// webItems are the items these tests install, by their directory.
var webItems = []string{
	"apps/ghost", "apps/umami", "apps/forgejo", "apps/uptime-kuma", "apps/static-site",
	"apps/nextjs-starter", "apps/nuxt-starter", "apps/astro-starter",
	"stacks/nuxt-postgres-valkey", "stacks/nextjs-postgres",
}

// webSignedCatalog serves catalog items the way the official catalog's web
// server does: index.json, its signature and the files the index lists.
type webSignedCatalog struct {
	key ed25519.PrivateKey
	pub string
	srv *httptest.Server

	mu     sync.Mutex
	served map[string][]byte
	// built is when the last index was built; each release is later.
	built time.Time
}

// newWebSignedCatalog reads the items from the official catalog. Rewrite
// changes a file's contents first, as re-pinning a download does.
func newWebSignedCatalog(t *testing.T, items []string, rewrite func(p string, data []byte) []byte) *webSignedCatalog {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &webSignedCatalog{key: key, pub: base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))}
	c.publish(t, items, rewrite)
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		data, ok := c.served[strings.TrimPrefix(r.URL.Path, "/")]
		c.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

// publish signs and serves a new index of the items, as a release of the
// catalog does.
func (c *webSignedCatalog) publish(t *testing.T, items []string, rewrite func(p string, data []byte) []byte) {
	t.Helper()
	files := map[string][]byte{}
	var entries []recipes.IndexItem
	for _, dir := range items {
		root := filepath.Join(webCatalogRoot, filepath.FromSlash(dir))
		var listed []recipes.IndexFile
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(webCatalogRoot, p)
			rel = filepath.ToSlash(rel)
			if rewrite != nil {
				data = rewrite(rel, data)
			}
			files[rel] = data
			listed = append(listed, recipes.IndexFile{Path: rel, SHA256: webHexSum(data), Size: int64(len(data))})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		data := files[dir+"/recipe.yaml"]
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		sort.Slice(listed, func(i, j int) bool { return listed[i].Path < listed[j].Path })
		it := recipes.IndexItem{
			ID: r.ID, Kind: r.Kind, Name: r.Name, Version: r.Version, Summary: r.Summary, LicenseClass: r.LicenseClass,
			Categories: r.Categories, Path: dir + "/recipe.yaml", SHA256: webHexSum(data), Requires: r.Requires, Files: listed,
		}
		if r.Icon != "" {
			it.Icon = dir + "/" + r.Icon
		}
		entries = append(entries, it)
	}
	if now := time.Now().UTC().Truncate(time.Second); now.After(c.built) {
		c.built = now
	} else {
		c.built = c.built.Add(time.Second)
	}
	idx, err := json.Marshal(recipes.Index{Format: 1, Catalog: "official", Built: c.built, Items: entries})
	if err != nil {
		t.Fatal(err)
	}
	files[recipes.IndexName], files[recipes.SignatureName] = idx, ed25519.Sign(c.key, idx)
	c.mu.Lock()
	c.served = files
	c.mu.Unlock()
}

func webHexSum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// webInternet is the world outside the simulated server as the panel sees
// it: upstream downloads it was given, and the server's own sites and apps
// reached through the edge.
type webInternet struct {
	mu        sync.Mutex
	env       *modulestest.Env
	table     *edge.Table
	downloads map[string][]byte
	// answered counts the requests each host answered with 200.
	answered map[string]int
}

func (s *webInternet) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	data, ok := s.downloads[req.URL.String()]
	s.mu.Unlock()
	if ok {
		return webRespond(req, http.StatusOK, data), nil
	}
	ctx := req.Context()
	host := req.URL.Hostname()
	status, body, err := s.answer(ctx, host, req.URL.Path)
	if err != nil {
		return nil, err
	}
	if status == http.StatusOK {
		s.mu.Lock()
		s.answered[host]++
		s.mu.Unlock()
	}
	return webRespond(req, status, body), nil
}

func webRespond(req *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}
}

// answer is what a visitor of host gets at p, by the edge's routes: a
// site's own, and the ones of what container apps and stacks publish.
func (s *webInternet) answer(ctx context.Context, host, p string) (int, []byte, error) {
	route, ok := s.table.Match(host, p)
	if !ok {
		return 0, nil, fmt.Errorf("dial tcp: lookup %s: no such host", host)
	}
	pub, err := publishing.PublicationKind.Get(ctx, s.env.Store, route.Owner)
	if err != nil {
		return s.site(ctx, route, p)
	}
	switch pub.Spec.Owner.Prefix() {
	case containers.AppKind.Info().Prefix:
		app, err := containers.AppKind.Get(ctx, s.env.Store, pub.Spec.Owner)
		if err != nil {
			return 0, nil, err
		}
		if app.Status.Container != nil {
			return s.container(system.EngineRef{Runtime: app.Status.Engine}, app.Status.Container.Name, pub.Spec.Upstream)
		}
	case containers.StackKind.Info().Prefix:
		st, err := containers.StackKind.Get(ctx, s.env.Store, pub.Spec.Owner)
		if err != nil {
			return 0, nil, err
		}
		return s.stack(st, host, pub.Spec.Upstream)
	}
	return http.StatusBadGateway, nil, nil
}

// stack answers from a stack's publication through the container of the
// service whose web interface the host is.
func (s *webInternet) stack(st *store.Object[containers.StackSpec, containers.StackStatus], host string, upstream capabilities.EdgeUpstream) (int, []byte, error) {
	for _, w := range st.Spec.Web {
		if w.Host != host {
			continue
		}
		for _, svc := range st.Status.Services {
			if svc.Name == w.Service && svc.Container != nil {
				return s.container(system.EngineRef{Runtime: st.Status.Engine}, svc.Container.Name, upstream)
			}
		}
	}
	return http.StatusBadGateway, nil, nil
}

// site answers from a site's route: its files for a static handler, and
// for a proxy whatever runs behind it, as long as its units are up.
func (s *webInternet) site(ctx context.Context, route edge.Route, p string) (int, []byte, error) {
	files := s.env.Machine.Backend().Files
	switch route.Handler.Type {
	case edge.HandleStatic:
		name := path.Join(route.Handler.Root, p)
		if strings.HasSuffix(p, "/") {
			name = path.Join(name, "index.html")
		}
		data, err := files.ReadFile(ctx, webResolveLinks(ctx, files, name), 1<<20)
		if err != nil {
			return http.StatusNotFound, nil, nil
		}
		return http.StatusOK, data, nil
	case edge.HandleProxy:
		site, err := web.Site.Get(ctx, s.env.Store, route.Owner)
		if err != nil {
			return http.StatusBadGateway, nil, nil
		}
		if site.Status.Release == "" || len(site.Status.Units) == 0 {
			return http.StatusBadGateway, nil, nil
		}
		// The sockets must listen; the services behind them start with
		// the first request.
		for _, u := range site.Status.Units {
			st, err := s.env.Machine.Backend().Units.Status(ctx, u)
			if err != nil || (st.ActiveState != "active" && !strings.HasSuffix(u, ".service")) {
				return http.StatusBadGateway, nil, nil
			}
		}
		return http.StatusOK, []byte("ok"), nil
	case edge.HandleRedirect, edge.HandleRespond:
		code := route.Handler.Code
		if code == 0 {
			code = http.StatusOK
		}
		return code, []byte(route.Handler.Body), nil
	}
	return http.StatusNotImplemented, nil, nil
}

// webResolveLinks follows the symbolic links on a path, such as a site's
// current link to its live release, as the edge's file server does; the
// simulated files read none themselves.
func webResolveLinks(ctx context.Context, files system.Files, name string) string {
	resolved := "/"
	parts := strings.Split(strings.Trim(name, "/"), "/")
	for hops := 0; len(parts) > 0 && hops < 40; {
		next := path.Join(resolved, parts[0])
		parts = parts[1:]
		info, err := files.Stat(ctx, next)
		if err != nil || info.Mode&fs.ModeSymlink == 0 {
			resolved = next
			continue
		}
		hops++
		target := info.Target
		if !path.IsAbs(target) {
			target = path.Join(resolved, target)
		}
		parts = append(strings.Split(strings.Trim(target, "/"), "/"), parts...)
		resolved = "/"
	}
	return resolved
}

// container answers from a publication when the container behind it runs
// and publishes the port the edge sends requests to.
func (s *webInternet) container(ref system.EngineRef, name string, upstream capabilities.EdgeUpstream) (int, []byte, error) {
	c, ok := s.env.Machine.ContainerState(ref, name)
	if !ok || c.State != "running" {
		return http.StatusBadGateway, nil, nil
	}
	_, port, err := webAddrPort(upstream.Address)
	if err != nil {
		return 0, nil, err
	}
	spec, _ := s.env.Machine.ContainerSpecOf(ref, name)
	for _, b := range spec.Ports {
		if int(b.HostPort) == port {
			return http.StatusOK, []byte("ok"), nil
		}
	}
	return http.StatusBadGateway, nil, nil
}

func webAddrPort(address string) (netip.Addr, int, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return netip.Addr{}, 0, err
	}
	return ap.Addr(), int(ap.Port()), nil
}

// webQuickChecker gives each health check a few seconds, which the simulated
// server needs at most, so a broken recipe fails the test quickly instead
// of waiting out the minutes its checks allow on a real server.
type webQuickChecker struct{ reconcile.AgentChecker }

func (q webQuickChecker) Check(ctx context.Context, server store.ID, hc reconcile.HealthCheck) error {
	hc.Timeout = min(hc.Timeout, 8*time.Second)
	return q.AgentChecker.Check(ctx, server, hc)
}

// webAppsEnv is a panel with the web, containers and databases modules on,
// the recipe engine wired as the panel wires it, and the official items
// added as a catalog.
type webAppsEnv struct {
	*modulestest.Env
	internet *webInternet
	dns      *capabilitiestest.DNS
	accounts int
	// catalog is the official catalog as the panel has it.
	catalog store.ID
}

func newWebAppsEnv(t *testing.T, downloads map[string][]byte, rewrite func(p string, data []byte) []byte) *webAppsEnv {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	net := &webInternet{table: edge.NewTable(), downloads: downloads, answered: map[string]int{}}
	client := &http.Client{Transport: net, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	dns := capabilitiestest.NewDNS()
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{
		ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared,
	})
	e := modulestest.New(t, modulestest.Options{
		Kinds: []store.Kind{recipes.CatalogKind, recipes.InstallationKind, recipes.ServerInstallationKind, publishing.PublicationKind, publishing.CertificateKind},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			svc.Catalogs = recipes.NewCatalogs(recipes.CatalogOptions{Store: svc.Store, Cache: t.TempDir(), Logger: log, Active: func() bool { return true }})
			// What holds data, and where, comes from the kinds' backups,
			// as the panel has it.
			backup := func(kind string) (capabilities.Backup, bool) {
				data, err := capabilities.Data.Get(svc.Capabilities)
				if err != nil {
					return capabilities.Backup{}, false
				}
				return data.Backup(kind)
			}
			svc.Recipes = recipes.NewEngine(recipes.EngineOptions{
				Store: svc.Store, Kinds: svc.Kinds, Catalogs: svc.Catalogs,
				Checker:  webQuickChecker{reconcile.AgentChecker{Agent: svc.Agent, HTTP: client, Interval: 10 * time.Millisecond}},
				Verifier: &recipes.Verifier{HTTP: client, Dir: t.TempDir()},
				ModuleOn: func(id string) bool { return svc.Modules.State(id).IsOn() },
				DataKinds: func(kind string) bool {
					_, ok := backup(kind)
					return ok
				},
				DataPaths: func(ctx context.Context, r *store.Resource) ([]string, error) {
					if b, ok := backup(r.Kind); ok && b.Paths != nil {
						return b.Paths(ctx, r)
					}
					return nil, nil
				},
				HoldsData: func(ctx context.Context, r *store.Resource) (bool, error) {
					b, ok := backup(r.Kind)
					if !ok {
						return false, nil
					}
					return b.Holds(ctx, r)
				},
				Facts: func(ctx context.Context) (system.MachineFacts, error) {
					return agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
				},
				Logger: log,
			})
			// What apps publish goes through the panel's own publishing to
			// the edge's routes, so an app answers once its publication is
			// carried out and not before.
			published := publishing.New(publishing.Options{Store: svc.Store, Capabilities: svc.Capabilities, Router: net.table, Hostname: "server.example.com"})
			svc.Publishing = published
			return slices.Concat(svc.Recipes.Reconcilers(), published.Reconcilers(), []reconcile.Reconciler{svc.Catalogs.Reconciler()})
		},
		Capabilities: map[string][]capabilities.Provision{"dns": {capabilities.DNS.Provide(dns)}},
	},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()),
			capabilities.Bridges.Provide(capabilitiestest.NewBridges()), capabilities.Addresses.Provide(addrs)),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
		modulestest.StandIn("storage", capabilities.Storage.Provide(capabilitiestest.NewStorage())),
		modulestest.StandIn("shares"),
		web.New(), containers.New(), databases.New(),
	)
	e.Services.Edge = net.table
	net.env = e
	for _, h := range e.Services.Recipes.Hooks() {
		if err := e.Hooks.Registry.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"backups", "web", "containers", "databases"} {
		e.TurnOn(t, id)
	}
	for url, data := range downloads {
		e.Machine.SetDownload(url, data)
	}
	return &webAppsEnv{Env: e, internet: net, dns: dns}
}

// addCatalog adds the catalog as an admin does and fetches its index.
func (e *webAppsEnv) addCatalog(t *testing.T, c *webSignedCatalog) {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: recipes.CatalogKind.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, recipes.CatalogSpec{Name: "official", Title: "Racksail", URL: c.srv.URL, Keys: []string{c.pub}}),
	}}})
	e.catalog = cs.Changes[0].ID
	e.sync(t)
}

// sync fetches the catalog's index again, as the panel does on a schedule.
func (e *webAppsEnv) sync(t *testing.T) {
	t.Helper()
	if _, err := e.Services.Catalogs.Sync(context.Background(), e.catalog); err != nil {
		t.Fatal(err)
	}
}

// account opens an account with its Linux user, as the account's
// reconciler would, and gives it the DNS zone of the test domains, which
// verifies them for its sites.
func (e *webAppsEnv) account(t *testing.T) (store.Scope, string) {
	t.Helper()
	ctx := context.Background()
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.accounts++
	steps, err := account.Steps(acct.Spec, system.AccountUIDMin+e.accounts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	e.dns.AddZone("example.test", scope)
	return scope, acct.Spec.Slug
}

// install installs an item with its recipe's test inputs and returns the
// installation once its health checks passed.
func (e *webAppsEnv) install(t *testing.T, id string, scope store.Scope) *store.Object[recipes.InstallationSpec, recipes.InstallationStatus] {
	t.Helper()
	ctx := context.Background()
	r, _, err := e.Services.Recipes.Recipe(ctx, recipes.Source{Catalog: "official", Item: id})
	if err != nil {
		t.Fatal(err)
	}
	req, err := e.Services.Recipes.InstallRequest(ctx, recipes.InstallInput{
		Source: recipes.Source{Catalog: "official", Item: id}, Scope: scope, Inputs: r.Tests.Inputs,
	})
	if err != nil {
		t.Fatal(err)
	}
	cs := e.MustApply(t, req)
	instID := cs.Changes[0].ID
	if scope.Level == store.ScopeServer {
		inst, err := recipes.ServerInstallationKind.Get(ctx, e.Store, instID)
		if err != nil {
			t.Fatal(err)
		}
		return inst
	}
	inst, err := recipes.InstallationKind.Get(ctx, e.Store, instID)
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

// healthy fails the test unless every health check of the installation
// passed and the hosts its http checks name were answered.
func (e *webAppsEnv) healthy(t *testing.T, inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus], want int) {
	t.Helper()
	if inst.Status.Phase != store.PhaseReady || len(inst.Status.Health) != want {
		t.Fatalf("the installation is %s with %d health results: %+v", inst.Status.Phase, len(inst.Status.Health), inst.Status.Health)
	}
	for _, h := range inst.Status.Health {
		if !h.OK {
			t.Errorf("%s %s didn't pass: %s", h.Type, h.Target, h.Message)
		}
		if h.Type == "http" {
			host := strings.SplitN(strings.TrimPrefix(h.Target, "https://"), "/", 2)[0]
			e.internet.mu.Lock()
			n := e.internet.answered[host]
			e.internet.mu.Unlock()
			if n == 0 {
				t.Errorf("nothing answered %s", host)
			}
		}
	}
}

// webResource returns the resource an installation made under a name.
func webResource(t *testing.T, inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus], name string) store.ID {
	t.Helper()
	for _, r := range inst.Spec.Resources {
		if r.Name == name {
			return r.ID
		}
	}
	t.Fatalf("the installation has no resource called %s: %+v", name, inst.Spec.Resources)
	return ""
}

// app returns a container app an installation made, and its container as
// the simulated engine runs it.
func (e *webAppsEnv) app(t *testing.T, id store.ID) (*store.Object[containers.AppSpec, containers.AppStatus], system.ContainerSpec) {
	t.Helper()
	app, err := containers.AppKind.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if app.Status.Phase != store.PhaseReady || app.Status.Container == nil || app.Status.Container.State != "running" {
		t.Fatalf("the app %s is %s: %+v", app.Spec.Name, app.Status.Phase, app.Status.Container)
	}
	spec, ok := e.Machine.ContainerSpecOf(system.EngineRef{Runtime: app.Status.Engine}, app.Status.Container.Name)
	if !ok {
		t.Fatalf("the engine has no container %s", app.Status.Container.Name)
	}
	return app, spec
}

// webEnvOf turns a container's variables into a map.
func webEnvOf(c system.ContainerSpec) map[string]string {
	out := map[string]string{}
	for _, kv := range c.Env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

// webRecipeOf reads an item's recipe from the official catalog.
func webRecipeOf(t *testing.T, dir string) *recipes.Recipe {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(webCatalogRoot, filepath.FromSlash(dir), "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	return r
}

// The container apps run their project's own image at the version the
// recipe names, pinned by digest, keep their data in volumes, and publish
// their web interface at the domain with HTTPS.
func TestWebContainerAppsInstall(t *testing.T) {
	for _, tc := range []struct {
		item, repository string
		volumes          []string
		check            func(t *testing.T, e *webAppsEnv, app *store.Object[containers.AppSpec, containers.AppStatus], c system.ContainerSpec)
	}{
		{item: "forgejo", repository: "codeberg.org/forgejo/forgejo", volumes: []string{"/data"}, check: func(t *testing.T, e *webAppsEnv, app *store.Object[containers.AppSpec, containers.AppStatus], c system.ContainerSpec) {
			env := webEnvOf(c)
			if env["FORGEJO__server__ROOT_URL"] != "https://git.example.test/" || env["FORGEJO__database__DB_TYPE"] != "sqlite3" {
				t.Errorf("Forgejo's variables: %v", env)
			}
			// OpenSSH listens on 22 in the container, and clone addresses
			// name the port the server publishes it on.
			if len(app.Spec.Ports) != 1 || app.Spec.Ports[0].Host != 2222 || app.Spec.Ports[0].Container != 22 || !app.Spec.Ports[0].Open {
				t.Errorf("Forgejo's SSH port: %+v", app.Spec.Ports)
			}
			// The image's own entrypoint and command run, whatever a new
			// release makes them, and Forgejo's setup gets the SSH port
			// from the app's variables, which hold it as text. It isn't a
			// secret, so it is shown with the others.
			if len(c.Command) != 0 || len(c.Entrypoint) != 0 || len(app.Spec.Command) != 0 || len(app.Spec.Entrypoint) != 0 {
				t.Errorf("the app replaces the image's command with %q and entrypoint with %q", c.Command, c.Entrypoint)
			}
			if env["FORGEJO__server__SSH_PORT"] != "2222" || env["FORGEJO__server__SSH_DOMAIN"] != "git.example.test" || app.Spec.Env["FORGEJO__server__SSH_PORT"] != "2222" {
				t.Errorf("clone addresses don't name the published SSH port: %v", env)
			}
			if app.Spec.SecretEnv != "" || len(app.Spec.SecretEnvNames) != 0 {
				t.Errorf("Forgejo keeps %q among its secret variables", app.Spec.SecretEnvNames)
			}
		}},
		{item: "uptime-kuma", repository: "louislam/uptime-kuma", volumes: []string{"/app/data"}, check: func(t *testing.T, e *webAppsEnv, app *store.Object[containers.AppSpec, containers.AppStatus], c system.ContainerSpec) {
			if webEnvOf(c)["UPTIME_KUMA_DB_TYPE"] != "sqlite" {
				t.Errorf("Uptime Kuma's variables: %v", c.Env)
			}
			if app.Spec.Database != nil {
				t.Error("Uptime Kuma depends on a database server")
			}
		}},
	} {
		t.Run(tc.item, func(t *testing.T) {
			e := newWebAppsEnv(t, nil, nil)
			e.addCatalog(t, newWebSignedCatalog(t, []string{"apps/" + tc.item}, nil))
			inst := e.install(t, tc.item, store.ServerScope())
			e.healthy(t, inst, 1)
			app, c := e.app(t, webResource(t, inst, "app"))
			r := webRecipeOf(t, "apps/"+tc.item)
			pinned, _ := r.Resources[0].Spec["digest"].(string)
			// The containers module makes the directories volumes mount
			// owned by root, or by the account's user, root in the
			// container, and leaves them to the containers. Both images
			// start as root and give their data to the user their app runs
			// as, which their rootless variants can't, so the app runs the
			// image itself, as its root, at the version the recipe names.
			if app.Spec.Image != tc.repository+":"+r.Version || !strings.HasPrefix(pinned, "sha256:") || app.Spec.Digest != pinned || !strings.Contains(c.Image, pinned) {
				t.Errorf("the app runs %s (%s), the container %s; the recipe is %s %s, pinned at %s", app.Spec.Image, app.Spec.Digest, c.Image, r.ID, r.Version, pinned)
			}
			if c.User != "" || app.Spec.User != "" {
				t.Errorf("the container starts as %q, not as its image's root", c.User)
			}
			if app.Status.Web == nil || app.Status.Web.URL != "https://"+r.Tests.Inputs["domain"].(string) {
				t.Errorf("the web interface: %+v", app.Status.Web)
			}
			var paths []string
			for _, v := range app.Spec.Volumes {
				paths = append(paths, v.Path)
				if v.Exclude {
					t.Errorf("backups leave out %s", v.Path)
				}
			}
			if !slices.Equal(paths, tc.volumes) {
				t.Errorf("the app keeps %v, not what its image does at %v", paths, tc.volumes)
			}
			tc.check(t, e, app, c)
		})
	}
}

// webUmamiTwoFactorKey is the two-factor key Umami's test inputs give.
const webUmamiTwoFactorKey = "3c6f9e2b5a8d1f4c7e0b3a6d9f2c5e8b1a4d7f0c3e6b9a2d5f8c1e4b7a0d3f6c"

// Ghost and Umami run as their projects' own compose files run them: the
// app and its database in containers of one stack, on the stack's network,
// every image pinned by digest and the passwords in its secret variables.
func TestWebStackAppsInstall(t *testing.T) {
	for _, tc := range []struct {
		item, app, domain string
		volumes           []string
		check             func(t *testing.T, app, db map[string]string)
	}{
		{item: "ghost", app: "ghost", domain: "ghost.example.test", volumes: []string{"content", "mysql"}, check: func(t *testing.T, app, db map[string]string) {
			if app["url"] != "https://ghost.example.test" || app["NODE_ENV"] != "production" || app["database__client"] != "mysql" {
				t.Errorf("Ghost's variables: %v", app)
			}
			if app["database__connection__host"] != "db" || app["database__connection__password"] != "staple-battery-horse-42" ||
				app["database__connection__user"] != db["MYSQL_USER"] || app["database__connection__database"] != db["MYSQL_DATABASE"] {
				t.Errorf("Ghost doesn't sign in to the database it has: %v, %v", app, db)
			}
			if db["MYSQL_PASSWORD"] != "staple-battery-horse-42" || db["MYSQL_RANDOM_ROOT_PASSWORD"] != "yes" {
				t.Errorf("MySQL's variables: %v", db)
			}
			if app["mail__options__host"] != "smtp.example.test" || app["mail__options__port"] != "587" || app["mail__options__secure"] != "false" ||
				app["mail__options__auth__user"] != "ghost@example.test" || app["mail__options__auth__pass"] != "correct-horse-battery" || app["mail__from"] != "ghost@example.test" {
				t.Errorf("Ghost's mail settings: %v", app)
			}
		}},
		{item: "umami", app: "umami", domain: "stats.example.test", volumes: []string{"db"}, check: func(t *testing.T, app, db map[string]string) {
			if app["DATABASE_URL"] != "postgresql://umami:staple-battery-horse-42@db:5432/umami" || app["DISABLE_TELEMETRY"] != "1" {
				t.Errorf("Umami's variables: %v", app)
			}
			if len(app["APP_SECRET"]) < 32 {
				t.Errorf("Umami's app secret is %q", app["APP_SECRET"])
			}
			// Without the key Umami can't turn on two-factor sign-in.
			if app["TWO_FACTOR_ENCRYPTION_KEY"] != webUmamiTwoFactorKey {
				t.Errorf("Umami's two-factor key is %q", app["TWO_FACTOR_ENCRYPTION_KEY"])
			}
			if db["POSTGRES_PASSWORD"] != "staple-battery-horse-42" || db["POSTGRES_USER"] != "umami" || db["POSTGRES_DB"] != "umami" {
				t.Errorf("PostgreSQL's variables: %v", db)
			}
		}},
	} {
		t.Run(tc.item, func(t *testing.T) {
			ctx := context.Background()
			e := newWebAppsEnv(t, nil, nil)
			e.addCatalog(t, newWebSignedCatalog(t, []string{"apps/" + tc.item}, nil))
			inst := e.install(t, tc.item, store.ServerScope())
			e.healthy(t, inst, 1)
			st, err := containers.StackKind.Get(ctx, e.Store, webResource(t, inst, "stack"))
			if err != nil {
				t.Fatal(err)
			}
			if st.Status.Phase != store.PhaseReady || len(st.Status.Services) != 2 {
				t.Fatalf("the stack is %s with services %+v", st.Status.Phase, st.Status.Services)
			}
			ref := system.EngineRef{Runtime: st.Status.Engine}
			env := map[string]map[string]string{}
			for _, svc := range st.Status.Services {
				if svc.Container == nil || svc.Container.State != "running" {
					t.Fatalf("%s doesn't run: %+v", svc.Name, svc.Container)
				}
				c, ok := e.Machine.ContainerSpecOf(ref, svc.Container.Name)
				if !ok {
					t.Fatalf("the engine has no container %s", svc.Container.Name)
				}
				_, digest, pinned := strings.Cut(c.Image, "@")
				if !pinned || !strings.HasPrefix(digest, "sha256:") || !strings.Contains(st.Spec.Compose, "@"+digest) {
					t.Errorf("%s runs %s, which isn't an image the compose file pins by digest", svc.Name, c.Image)
				}
				env[svc.Name] = webEnvOf(c)
				// Only the app reaches the database, on the stack's network.
				if svc.Name == "db" && len(c.Ports) > 0 {
					t.Errorf("the database publishes %+v", c.Ports)
				}
			}
			if _, ok := env["db"]; !ok {
				t.Fatalf("the stack has no database service: %v", env)
			}
			tc.check(t, env[tc.app], env["db"])
			for _, secret := range []string{"staple-battery", "correct-horse", webUmamiTwoFactorKey} {
				if strings.Contains(string(webMustJSON(t, st.Spec)), secret) {
					t.Errorf("%s is in the stack's settings", secret)
				}
			}
			if len(st.Status.Web) != 1 || st.Status.Web[0].URL != "https://"+tc.domain {
				t.Errorf("the web interface: %+v", st.Status.Web)
			}
			// The named volumes are directories of the stack's data
			// directory, which its snapshots and backups take.
			for _, name := range tc.volumes {
				p := path.Join(st.Spec.DataDir, "volumes", name)
				if info, err := e.Machine.Backend().Files.Stat(ctx, p); err != nil || !info.IsDir() {
					t.Errorf("the %s volume isn't in the stack's data directory: %v", name, err)
				}
			}
		})
	}
}

func webMustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// webBoilerplate is a zip with HTML5 Boilerplate's files, standing in for its
// release, which the simulated server can't download.
func webBoilerplate(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range map[string]string{
		"index.html":       "<!doctype html>\n<html lang=\"en\">\n<head><meta charset=\"utf-8\"><title></title></head>\n<body><p>Hello world! This is HTML5 Boilerplate.</p></body>\n</html>\n",
		"404.html":         "<!doctype html><title>Page Not Found</title><h1>Page Not Found</h1>\n",
		"css/style.css":    "html { color: #222; }\n",
		"js/app.js":        "",
		"robots.txt":       "# www.robotstxt.org/\n\nUser-agent: *\nDisallow:\n",
		"site.webmanifest": "{}\n",
	} {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, body)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// webRepin points a recipe's pins of a download at other bytes, keeping its
// address, as catalog/tool pin does when upstream changes a file.
func webRepin(r *recipes.Recipe, data []byte) func(p string, file []byte) []byte {
	return func(p string, file []byte) []byte {
		if path.Base(p) != "recipe.yaml" {
			return file
		}
		text := string(file)
		for _, d := range r.Downloads {
			text = strings.ReplaceAll(text, d.SHA256, webHexSum(data))
			text = strings.ReplaceAll(text, "size: "+strconv.FormatInt(d.Size, 10), "size: "+strconv.Itoa(len(data)))
		}
		return []byte(text)
	}
}

// The static site starts from HTML5 Boilerplate's release, checked against
// the checksum the recipe pins before anything is unpacked, and the edge
// serves its files itself.
func TestWebStaticSiteInstalls(t *testing.T) {
	ctx := context.Background()
	r := webRecipeOf(t, "apps/static-site")
	release := webBoilerplate(t)
	url := r.Downloads[0].URL
	e := newWebAppsEnv(t, map[string][]byte{url: release}, nil)
	e.addCatalog(t, newWebSignedCatalog(t, []string{"apps/static-site"}, webRepin(r, release)))
	scope, slug := e.account(t)
	inst := e.install(t, "static-site", scope)
	e.healthy(t, inst, 1)
	if len(inst.Status.Downloads) != 1 || inst.Status.Downloads[0].URL != url || inst.Status.Downloads[0].SHA256 != webHexSum(release) {
		t.Errorf("the release wasn't checked: %+v", inst.Status.Downloads)
	}
	site, err := web.Site.Get(ctx, e.Store, webResource(t, inst, "site"))
	if err != nil {
		t.Fatal(err)
	}
	if site.Status.Phase != store.PhaseReady || !site.Status.Filled || len(site.Status.Units) != 0 {
		t.Fatalf("the site is %s, filled %v, with units %v", site.Status.Phase, site.Status.Filled, site.Status.Units)
	}
	status, body, err := e.internet.answer(ctx, "site.example.test", "/")
	if err != nil || status != http.StatusOK || !strings.Contains(string(body), "HTML5 Boilerplate") {
		t.Errorf("the home page answered %d: %s %v", status, body, err)
	}
	if !strings.Contains(site.Status.Dir, slug) {
		t.Errorf("the site's files are in %s, not the account's", site.Status.Dir)
	}
	// A release that isn't what the recipe pins, though just as long, is
	// refused before anything of it is unpacked.
	changed := bytes.Clone(release)
	changed[len(changed)-1] ^= 0xff
	tampered := newWebAppsEnv(t, map[string][]byte{url: changed}, nil)
	tampered.addCatalog(t, newWebSignedCatalog(t, []string{"apps/static-site"}, webRepin(r, release)))
	other, _ := tampered.account(t)
	req, err := tampered.Services.Recipes.InstallRequest(ctx, recipes.InstallInput{
		Source: recipes.Source{Catalog: "official", Item: "static-site"}, Scope: other, Inputs: r.Tests.Inputs,
	})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := tampered.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "Nothing of Static site "+r.Version+" was installed") {
		t.Errorf("a tampered release ended %s: %s", cs.State, cs.Error)
	}
	for _, ch := range cs.Changes[1:] {
		if ch.State == changeset.ChangeDone {
			t.Errorf("%s %s was applied from a tampered release", ch.Op, ch.Kind)
		}
	}
	sites, _, err := web.Site.List(ctx, tampered.Store, store.Query{Kind: web.Site.Name()})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sites {
		if s.Status.Filled || s.Status.Phase == store.PhaseReady {
			t.Errorf("a tampered release filled %s", s.Spec.Name)
		}
	}
}

// webTarball is a tar.gz with files in one top folder, as GitHub's archives of
// a commit and npm's package tarballs have them.
func webTarball(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		body := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: top + "/" + name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, body)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Stand-ins for the starters' upstream archives, which the simulated server
// can't download, with the files each has. Builds succeed on a simulated
// server without writing anything, so the Astro project carries what its
// build would leave in dist.
var (
	webNuxtStarter = map[string]string{
		"package.json":      `{"name": "nuxt-app", "type": "module", "private": true, "scripts": {"build": "nuxt build", "dev": "nuxt dev", "generate": "nuxt generate", "preview": "nuxt preview", "postinstall": "nuxt prepare"}, "dependencies": {"nuxt": "^4.6.4", "vue": "^3.5.45", "vue-router": "^5.4.0"}}`,
		"nuxt.config.ts":    "export default defineNuxtConfig({\n  compatibilityDate: '2025-07-15',\n  devtools: { enabled: true }\n})\n",
		"app/app.vue":       "<template>\n  <div>\n    <NuxtRouteAnnouncer />\n    <NuxtWelcome />\n  </div>\n</template>\n",
		"public/robots.txt": "User-Agent: *\nDisallow:\n",
		"tsconfig.json":     `{"files": [], "references": [{"path": "./.nuxt/tsconfig.app.json"}, {"path": "./.nuxt/tsconfig.server.json"}]}`,
	}
	webAstroTutorial = map[string]string{
		"package.json":          `{"name": "@example/minimal", "type": "module", "version": "0.0.1", "private": true, "scripts": {"dev": "astro dev", "build": "astro build", "preview": "astro preview"}, "dependencies": {"@astrojs/preact": "^6.0.0", "@astrojs/rss": "^4.0.18", "astro": "^7.0.3", "preact": "^10.29.3"}}`,
		"package-lock.json":     `{"name": "@example/minimal", "lockfileVersion": 3, "requires": true, "packages": {}}`,
		"astro.config.mjs":      "import { defineConfig } from \"astro/config\";\nimport preact from \"@astrojs/preact\";\n\nexport default defineConfig({\n  site: \"https://example.com\",\n  integrations: [preact()],\n});\n",
		"src/pages/index.astro": "---\nimport BaseLayout from '../layouts/BaseLayout.astro';\nconst pageTitle = \"Home Page\";\n---\n<BaseLayout pageTitle={pageTitle}>\n  <h2>My awesome blog subtitle</h2>\n</BaseLayout>\n",
		"dist/index.html":       "<!DOCTYPE html><html lang=\"en\"><head><title>Home Page</title></head><body><h1>Home Page</h1><h2>My awesome blog subtitle</h2></body></html>",
	}
	webCreateNextApp = map[string]string{
		"package.json":                       `{"name": "create-next-app", "version": "16.4.6", "license": "MIT", "bin": {"create-next-app": "./dist/index.js"}, "files": ["dist"], "engines": {"node": ">=20.9.0"}}`,
		"dist/index.js":                      "#!/usr/bin/env node\n",
		"dist/templates/app/ts/app/page.tsx": "export default function Home() {\n  return <main>To get started, edit the page.tsx file.</main>;\n}\n",
	}
)

// webInstallStarter installs an item whose site starts from an upstream
// archive, standing in the files given for the archive.
func webInstallStarter(t *testing.T, dir string, files map[string]string) (*webAppsEnv, *store.Object[recipes.InstallationSpec, recipes.InstallationStatus], store.Scope, []byte) {
	t.Helper()
	r := webRecipeOf(t, dir)
	if len(r.Downloads) != 1 {
		t.Fatalf("%s has %d downloads", dir, len(r.Downloads))
	}
	release := webTarball(t, "starter-0123abc", files)
	e := newWebAppsEnv(t, map[string][]byte{r.Downloads[0].URL: release}, nil)
	e.addCatalog(t, newWebSignedCatalog(t, []string{dir}, webRepin(r, release)))
	scope, _ := e.account(t)
	inst := e.install(t, path.Base(dir), scope)
	if len(inst.Status.Downloads) != 1 || inst.Status.Downloads[0].URL != r.Downloads[0].URL || inst.Status.Downloads[0].SHA256 != webHexSum(release) {
		t.Errorf("the starter's archive wasn't checked: %+v", inst.Status.Downloads)
	}
	return e, inst, scope, release
}

// builtSite returns the site an installation made, live from the release
// its first build made of the archive.
func (e *webAppsEnv) builtSite(t *testing.T, inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus], release []byte) *store.Object[web.SiteSpec, web.SiteStatus] {
	t.Helper()
	site, err := web.Site.Get(context.Background(), e.Store, webResource(t, inst, "site"))
	if err != nil {
		t.Fatal(err)
	}
	if site.Status.Phase != store.PhaseReady || site.Status.Release == "" || len(site.Status.Releases) != 1 {
		t.Fatalf("the site is %s with release %q of %d: %s", site.Status.Phase, site.Status.Release, len(site.Status.Releases), site.Status.Message)
	}
	if site.Spec.Source.Archive == nil || site.Spec.Source.Archive.SHA256 != webHexSum(release) || site.Spec.Source.Archive.Strip != 1 {
		t.Errorf("the site's archive: %+v", site.Spec.Source.Archive)
	}
	return site
}

// siteEnv reads the environment a site's processes get, from the file the
// web module writes for systemd.
func (e *webAppsEnv) siteEnv(t *testing.T, site *store.Object[web.SiteSpec, web.SiteStatus]) map[string]string {
	t.Helper()
	data, err := e.Machine.Backend().Files.ReadFile(context.Background(), path.Join(system.GeneratedDir, "web", string(site.ID), "env"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	unquote := strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\$`, `$`, "\\`", "`")
	env := map[string]string{}
	for line := range strings.Lines(string(data)) {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.HasPrefix(k, "#") {
			continue
		}
		env[k] = unquote.Replace(strings.TrimSuffix(strings.TrimPrefix(v, `"`), `"`))
	}
	return env
}

// listens fails the test unless a site's web process is told to listen on
// the port its wake proxy sends requests to. systemd reads the env file
// over the unit's own variables, so a PORT there would win.
func (e *webAppsEnv) listens(t *testing.T, site *store.Object[web.SiteSpec, web.SiteStatus]) {
	t.Helper()
	ctx := context.Background()
	env := e.siteEnv(t, site)
	if v, ok := env["PORT"]; ok {
		t.Errorf("the env file sets PORT=%s over the unit's", v)
	}
	portRe := regexp.MustCompile(`(?m)^Environment=.*"PORT=([0-9]+)"`)
	upstreamRe := regexp.MustCompile(`--upstream 127\.0\.0\.1:([0-9]+)`)
	var port, upstream string
	for _, u := range site.Status.Units {
		data, err := e.Machine.Backend().Files.ReadFile(ctx, path.Join(system.UnitDir, u), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if m := portRe.FindSubmatch(data); m != nil {
			port = string(m[1])
		}
		if m := upstreamRe.FindSubmatch(data); m != nil {
			upstream = string(m[1])
		}
	}
	if port == "" || port != upstream {
		t.Errorf("the web process is told PORT=%q, and its wake proxy sends requests to port %q", port, upstream)
	}
}

// The starters build their first release from the framework's own starter,
// on the Node.js line chosen, and serve it at the domain.
func TestWebStartersBuildTheirFirstRelease(t *testing.T) {
	for _, tc := range []struct {
		item  string
		files map[string]string
		check func(t *testing.T, e *webAppsEnv, site *store.Object[web.SiteSpec, web.SiteStatus])
	}{
		{item: "nextjs-starter", files: webCreateNextApp, check: func(t *testing.T, e *webAppsEnv, site *store.Object[web.SiteSpec, web.SiteStatus]) {
			cmds := site.Spec.Build.Commands
			if len(cmds) != 3 || !strings.HasPrefix(cmds[0], "node dist/index.js starter --yes") || !strings.Contains(cmds[0], "--skip-install") || cmds[1] != "npm install --prefix starter" || cmds[2] != "npm run build --prefix starter" {
				t.Errorf("the build: %q", cmds)
			}
			// The app is what the description says create-next-app makes of
			// it, and nothing else.
			for _, flag := range []string{" --ts ", " --app ", " --cache-components ", " --tailwind ", " --eslint ", " --no-agents-md", " --no-agent-feedback"} {
				if len(cmds) > 0 && !strings.Contains(cmds[0]+" ", flag) {
					t.Errorf("create-next-app runs without %s: %s", strings.TrimSpace(flag), cmds[0])
				}
			}
			if len(site.Spec.Processes) != 1 || !strings.Contains(site.Spec.Processes[0].Command, "next start starter") {
				t.Errorf("the app's processes: %+v", site.Spec.Processes)
			}
			if len(site.Status.Units) == 0 {
				t.Error("the app runs no units")
			}
		}},
		{item: "nuxt-starter", files: webNuxtStarter, check: func(t *testing.T, e *webAppsEnv, site *store.Object[web.SiteSpec, web.SiteStatus]) {
			if site.Spec.Framework != "nuxt" || len(site.Status.Units) == 0 {
				t.Errorf("the site runs as %q with units %v", site.Spec.Framework, site.Status.Units)
			}
			if env := e.siteEnv(t, site); env["HOST"] != "127.0.0.1" || env["NODE_ENV"] != "production" {
				t.Errorf("Nitro's variables: %v", env)
			}
		}},
		{item: "astro-starter", files: webAstroTutorial, check: func(t *testing.T, e *webAppsEnv, site *store.Object[web.SiteSpec, web.SiteStatus]) {
			if site.Spec.Framework != "astro" || len(site.Status.Units) != 0 {
				t.Errorf("a static Astro site runs as %q with units %v", site.Spec.Framework, site.Status.Units)
			}
			// The tutorial names example.com as the site, which the RSS
			// feed's links are made from; the build makes it the blog's own
			// address before astro build runs.
			want := []string{"sed -i 's|site: \"https://example.com\"|site: \"https://astro.example.test\"|' astro.config.mjs", "npm ci", "npm run build"}
			if !slices.Equal(site.Spec.Build.Commands, want) {
				t.Errorf("the build: %q", site.Spec.Build.Commands)
			}
			status, body, _ := e.internet.answer(context.Background(), "astro.example.test", "/")
			if status != http.StatusOK || !strings.Contains(string(body), "My awesome blog subtitle") {
				t.Errorf("the home page answered %d: %s", status, body)
			}
		}},
	} {
		t.Run(tc.item, func(t *testing.T) {
			e, inst, _, release := webInstallStarter(t, "apps/"+tc.item, tc.files)
			e.healthy(t, inst, 1)
			site := e.builtSite(t, inst, release)
			if site.Spec.Runtime.Version != "24" {
				t.Errorf("the site runs Node.js %q", site.Spec.Runtime.Version)
			}
			if len(site.Status.Units) > 0 {
				e.listens(t, site)
			}
			tc.check(t, e, site)
		})
	}
}

// The stacks install their database servers, database and user with the
// site in one change set; the site gets the connection and the cache's
// socket, and every part's health check passes.
func TestWebStacksInstall(t *testing.T) {
	for _, tc := range []struct {
		item  string
		files map[string]string
		units []string
		cache bool
	}{
		{item: "nuxt-postgres-valkey", files: webNuxtStarter, units: []string{"racksail-db-nuxt-db.service", "racksail-db-nuxt-cache.service"}, cache: true},
		{item: "nextjs-postgres", files: webCreateNextApp, units: []string{"racksail-db-next-db.service"}},
	} {
		t.Run(tc.item, func(t *testing.T) {
			ctx := context.Background()
			e, inst, scope, release := webInstallStarter(t, "stacks/"+tc.item, tc.files)
			e.healthy(t, inst, 1+len(tc.units))
			site := e.builtSite(t, inst, release)
			for _, u := range tc.units {
				st, err := e.Machine.Backend().Units.Status(ctx, u)
				if err != nil || st.ActiveState != "active" {
					t.Errorf("%s is %+v: %v", u, st, err)
				}
			}
			db, err := databases.Database.Get(ctx, e.Store, webResource(t, inst, "database"))
			if err != nil {
				t.Fatal(err)
			}
			if site.Spec.Database != db.ID || site.Status.Database == nil || site.Status.Database.Engine != "postgresql" || site.Status.Database.Username != "app" {
				t.Errorf("the site's database: %q, %+v", site.Spec.Database, site.Status.Database)
			}
			srv, err := databases.Server.Get(ctx, e.Store, webResource(t, inst, "postgres"))
			if err != nil {
				t.Fatal(err)
			}
			if srv.Scope != scope || srv.Status.Phase != store.PhaseReady {
				t.Errorf("the PostgreSQL server belongs to %v and is %s", srv.Scope, srv.Status.Phase)
			}
			// DATABASE_URL is what Prisma, Drizzle, node-postgres,
			// postgres.js and libpq read: an address of the server's port
			// on the loopback address with nothing after the database, as
			// the descriptions say. postgres.js and pgx would pass a query
			// parameter on to the server, which refuses what it doesn't
			// know, and libpq refuses a socket parameter itself.
			env := e.siteEnv(t, site)
			if want := "postgresql://app:correct-horse-battery@127.0.0.1:" + strconv.Itoa(srv.Status.Port) + "/app"; env["DATABASE_URL"] != want || srv.Status.Port == 0 {
				t.Errorf("the app's DATABASE_URL is %s, not %s", env["DATABASE_URL"], want)
			}
			e.listens(t, site)
			if tc.cache {
				cache, err := databases.Server.Get(ctx, e.Store, webResource(t, inst, "valkey"))
				if err != nil {
					t.Fatal(err)
				}
				// The socket is the one the databases module reports, so
				// a change to where it keeps sockets fails here.
				want := "unix://" + cache.Status.Socket
				if cache.Spec.Engine != "valkey" || cache.Scope != scope || cache.Status.Socket == "" || site.Spec.Env["REDIS_URL"] != want || env["REDIS_URL"] != want {
					t.Errorf("the cache is %s at %q; the site looks at %q, its processes at %q", cache.Spec.Engine, want, site.Spec.Env["REDIS_URL"], env["REDIS_URL"])
				}
			}
			// The database password went to the secrets, never a spec.
			for _, ir := range inst.Spec.Resources {
				res, err := e.Store.Get(ctx, ir.ID)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(res.Spec), "correct-horse") {
					t.Errorf("%s holds the database password", ir.Name)
				}
			}
		})
	}
}

// Every archive a recipe's site unpacks is one of its downloads, so the
// install checks the release the site gets before anything is created.
func TestWebSiteArchivesArePinnedDownloads(t *testing.T) {
	for _, dir := range webItems {
		r := webRecipeOf(t, dir)
		for _, res := range r.Resources {
			if res.Kind != web.Site.Name() {
				continue
			}
			source, _ := res.Spec["source"].(map[string]any)
			archive, ok := source["archive"].(map[string]any)
			if !ok {
				continue
			}
			found := false
			for _, d := range r.Downloads {
				size, _ := archive["size"].(int)
				found = found || (d.URL == archive["url"] && d.SHA256 == archive["sha256"] && d.Size == int64(size))
			}
			if !found {
				t.Errorf("%s: the site's release %v isn't among the recipe's downloads", dir, archive["url"])
			}
		}
	}
}
