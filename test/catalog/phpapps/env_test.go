package phpapps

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
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/databases"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

const (
	// slug is the account the apps are installed into. The recipes' install
	// tests name databases with its prefix, as a shared server wants.
	slug = "acme"
	// testKey names the OpenPGP key the stand-in releases are signed with,
	// in place of the vendor's.
	testKey = "phpapps-test"
	// serverID is the database server the recipes' install tests name,
	// which the tests' server has.
	serverID store.ID = "dbserver_01kbg000000000000000000mdb"
	// postgresID is the tests' PostgreSQL server, which apps that run on
	// PostgreSQL as well are installed on too.
	postgresID store.ID = "dbserver_01kbg000000000000000000pgs"
)

// signer signs stand-in releases for recipes whose upstream signs its own.
var signer = sync.OnceValue(func() *openpgp.Entity {
	entity, err := openpgp.NewEntity("Stand-in releases", "", "releases@example.test", nil)
	if err != nil {
		panic(err)
	}
	var armored bytes.Buffer
	w, err := armor.Encode(&armored, openpgp.PublicKeyType, nil)
	if err != nil {
		panic(err)
	}
	if err := entity.Serialize(w); err != nil {
		panic(err)
	}
	w.Close()
	if err := recipes.RegisterSigningKey(testKey, armored.Bytes()); err != nil {
		panic(err)
	}
	return entity
})

// env is a panel with the web and databases modules on, the recipe engine
// and the test catalog, and an account on a simulated server with a
// default MariaDB server and a PostgreSQL server.
type env struct {
	*modulestest.Env
	t        *testing.T
	app      app
	edge     *router
	upstream *upstream
	catalog  *catalogServer
	cat      store.ID
	scope    store.Scope
}

func newEnv(t *testing.T, a app) *env {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	te := &env{t: t, app: a, edge: &router{routes: map[store.ID][]edge.Route{}}, catalog: newCatalogServer(t)}
	dns := capabilitiestest.NewDNS()
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{
		ID: "addr_test", IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared,
	})
	te.Env = modulestest.New(t, modulestest.Options{
		Kinds: []store.Kind{recipes.CatalogKind, recipes.InstallationKind, recipes.ServerInstallationKind},
		Capabilities: map[string][]capabilities.Provision{
			"dns":             {capabilities.DNS.Provide(dns)},
			capabilities.Core: {capabilities.Edge.Provide(capabilitiestest.NewEdge())},
		},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			svc.Catalogs = recipes.NewCatalogs(recipes.CatalogOptions{Store: svc.Store, Cache: t.TempDir(), Logger: log})
			// What holds data is what the modules back up, as in the panel.
			backup := func(kind string) (modules.Backup, bool) { return modules.DataOf(te.Registry).Backup(kind) }
			svc.Recipes = recipes.NewEngine(recipes.EngineOptions{
				Store: svc.Store, Kinds: svc.Kinds, Catalogs: svc.Catalogs, Logger: log,
				Checker: reconcile.AgentChecker{Agent: svc.Agent, Interval: 10 * time.Millisecond, HTTP: &http.Client{
					Transport:     visitor{te},
					CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
				}},
				Verifier: &recipes.Verifier{HTTP: &http.Client{Transport: upstreamOf(te)}, Dir: t.TempDir()},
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
				Facts: func(ctx context.Context) (system.MachineFacts, error) {
					return agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
				},
			})
			return slices.Concat(svc.Recipes.Reconcilers(), []reconcile.Reconciler{svc.Catalogs.Reconciler()})
		},
	},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
		databases.New(), web.New(),
	)
	te.upstream = &upstream{files: map[string][]byte{}, machine: te.Machine}
	for _, h := range te.Services.Recipes.Hooks() {
		if err := te.Hooks.Registry.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	te.Services.Edge = te.edge
	te.scope = te.account(t)
	// The account's zone is served here, which verifies its sites'
	// domains without asking anyone's DNS.
	dns.AddZone("example.test", te.scope)
	te.TurnOn(t, "databases")
	te.TurnOn(t, "web")
	te.MustApply(t, changeset.Request{Title: "Create the database servers", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: databases.Server.Name(), ID: serverID, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, databases.ServerSpec{Name: "main", Engine: capabilities.EngineMariaDB, Default: true}),
	}, {
		Op: changeset.OpCreate, Kind: databases.Server.Name(), ID: postgresID, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, databases.ServerSpec{Name: "pg", Engine: capabilities.EnginePostgreSQL}),
	}}})
	te.cat = te.addCatalog(t)
	// A change set that outlasts its wait fails the test from inside the
	// env, so where things stood is told once the test is over.
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(te.describe())
		}
	})
	return te
}

// apply applies a change set and waits for what it set off, failing with
// the fields a refused change set names.
func (te *env) apply(t *testing.T, req changeset.Request) *changeset.ChangeSet {
	t.Helper()
	cs, err := te.Submit(t, req)
	if err != nil {
		if e := i18n.From(err); len(e.Fields) > 0 {
			t.Fatalf("%s: %v %+v", req.Title, err, e.Fields)
		}
		t.Fatalf("%s: %v\n%s", req.Title, err, te.describe())
	}
	if cs.State != changeset.StateApplied {
		t.Fatalf("%s: the change set ended %s: %s\n%s", cs.Title, cs.State, cs.Error, te.describe())
	}
	te.Settle(t)
	return cs
}

// describe says where the sites and installations stand, with the sites'
// deploy logs, for a failure's message.
func (te *env) describe() string {
	ctx := context.Background()
	var b strings.Builder
	sites, _, _ := web.Site.List(ctx, te.Store, store.Query{})
	for _, s := range sites {
		fmt.Fprintf(&b, "site %s: %s %q at %q\n", s.Spec.Name, s.Status.Phase, s.Status.Message, s.Status.Release)
		logs, _ := te.Machine.Backend().Files.ReadDir(ctx, path.Join(siteDir(s.Spec.Name), "logs"))
		for _, l := range logs {
			fmt.Fprintf(&b, "%s:\n%s\n", l.Path, te.read(l.Path))
		}
	}
	insts, _, _ := recipes.InstallationKind.List(ctx, te.Store, store.Query{})
	for _, i := range insts {
		fmt.Fprintf(&b, "installation %s: %s %q health %+v\n", i.Spec.Item, i.Status.Phase, i.Status.Message, i.Status.Health)
	}
	return b.String()
}

// upstreamOf is the transport of the panel's checks of upstream files,
// which the env fills in once the simulated server is there.
func upstreamOf(te *env) http.RoundTripper {
	return roundTripper(func(req *http.Request) (*http.Response, error) { return te.upstream.RoundTrip(req) })
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// account makes the account the apps go in, with its Linux user, as
// opening it would.
func (te *env) account(t *testing.T) store.Scope {
	t.Helper()
	ctx := context.Background()
	id := store.NewID(account.Kind.Info().Prefix)
	spec := account.AccountSpec{Slug: slug, Name: "Acme"}
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: account.Kind.Name(), Scope: store.AccountScope(id)}, Spec: modulestest.JSON(t, spec)})
	}); err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(spec, system.AccountUIDMin+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, te.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	return store.AccountScope(id)
}

// addCatalog adds the test catalog the way an admin does.
func (te *env) addCatalog(t *testing.T) store.ID {
	t.Helper()
	cs := te.MustApply(t, changeset.Request{Title: "Add the test catalog", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: recipes.CatalogKind.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, recipes.CatalogSpec{Name: "test", Title: "Test catalog", URL: te.catalog.srv.URL, Keys: []string{te.catalog.pub}}),
	}}})
	return cs.Changes[0].ID
}

// offer publishes a recipe in the test catalog and fetches the catalog
// again, as its daily fetch would.
func (te *env) offer(t *testing.T, recipe, icon []byte) {
	t.Helper()
	te.catalog.publish(t, te.app.id, recipe, icon)
	if _, err := te.Services.Catalogs.Sync(context.Background(), te.cat); err != nil {
		t.Fatal(err)
	}
}

// siteDir is the directory of one of the account's sites.
func siteDir(name string) string { return path.Join(system.AccountDir(slug), "sites", name) }

// resolve follows the symbolic links in a path, as the edge and the
// site's processes see it: the site's current release, and what its
// releases share.
func (te *env) resolve(p string) (string, error) {
	files := te.Machine.Backend().Files
	parts := strings.Split(strings.TrimPrefix(path.Clean(p), "/"), "/")
	done := "/"
	for hops := 0; len(parts) > 0; {
		next := path.Join(done, parts[0])
		parts = parts[1:]
		info, err := files.Stat(context.Background(), next)
		if err != nil {
			return "", err
		}
		if !info.IsSymlink() {
			done = next
			continue
		}
		if hops++; hops > 40 {
			return "", fmt.Errorf("%s: too many links", p)
		}
		target := info.Target
		if !path.IsAbs(target) {
			target = path.Join(done, target)
		}
		parts = append(strings.Split(strings.TrimPrefix(path.Clean(target), "/"), "/"), parts...)
		done = "/"
	}
	return done, nil
}

// read reads a file on the simulated server, or "" when there is none.
func (te *env) read(p string) string {
	data, err := te.Machine.Backend().Files.ReadFile(context.Background(), p, 16<<20)
	if err != nil {
		return ""
	}
	return string(data)
}

// router keeps the routes the web module gives the edge.
type router struct {
	mu     sync.Mutex
	routes map[store.ID][]edge.Route
}

func (r *router) SetRoutes(_ context.Context, owner store.ID, routes []edge.Route) error {
	for _, route := range routes {
		route.Owner = owner
		if err := route.Validate(); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes[owner] = slices.Clone(routes)
	return nil
}

func (r *router) DeleteRoutes(_ context.Context, owner store.ID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.routes, owner)
	return nil
}

func (r *router) Routes(context.Context) ([]edge.Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []edge.Route
	for _, rs := range r.routes {
		out = append(out, rs...)
	}
	return out, nil
}

// visitor answers the health checks' requests as the edge and the site
// would: through the route the site gave the edge for the request's host,
// with a file of its live release when the path names one, and otherwise
// with its front controller, which knows the app's routes.
type visitor struct{ te *env }

func (v visitor) RoundTrip(req *http.Request) (*http.Response, error) {
	routes, err := v.te.edge.Routes(req.Context())
	if err != nil {
		return nil, err
	}
	for _, r := range routes {
		if r.Path != "" || !slices.Contains(r.Hosts, req.URL.Hostname()) {
			continue
		}
		return &http.Response{
			StatusCode: v.answer(req.Context(), r.Handler, path.Clean("/"+req.URL.Path)),
			Header:     http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req,
		}, nil
	}
	return nil, fmt.Errorf("no site answers on %s", req.URL.Hostname())
}

func (v visitor) answer(ctx context.Context, h edge.Handler, p string) int {
	if h.Type != edge.HandleFastCGI {
		return http.StatusBadGateway
	}
	root, err := v.te.resolve(h.Root)
	if err != nil {
		// The site has no live release yet.
		return http.StatusServiceUnavailable
	}
	// What the app answers by itself comes first, as for a home page its
	// front controller serves.
	if code, ok := v.te.app.routes[p]; ok {
		if _, err := v.te.Machine.Backend().Files.Stat(ctx, path.Join(root, h.Index)); err != nil {
			return http.StatusNotFound
		}
		return code
	}
	files := v.te.Machine.Backend().Files
	if info, err := files.Stat(ctx, path.Join(root, p)); err == nil {
		if !info.IsDir() {
			return http.StatusOK
		}
		if _, err := files.Stat(ctx, path.Join(root, p, h.Index)); err == nil {
			return http.StatusOK
		}
	}
	return http.StatusNotFound
}

// upstream serves the stand-in upstream files at their addresses, to the
// panel's checks of them and to the simulated server's downloads alike.
type upstream struct {
	mu      sync.Mutex
	files   map[string][]byte
	machine interface{ SetDownload(string, []byte) }
}

func (u *upstream) set(url string, data []byte) {
	u.mu.Lock()
	u.files[url] = data
	u.mu.Unlock()
	u.machine.SetDownload(url, data)
}

func (u *upstream) RoundTrip(req *http.Request) (*http.Response, error) {
	u.mu.Lock()
	data, ok := u.files[req.URL.String()]
	u.mu.Unlock()
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK, ContentLength: int64(len(data)),
		Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data)), Request: req,
	}, nil
}

// catalogServer serves a signed catalog of one app, the way a catalog's
// web server would: index.json, its signature and the item's files.
type catalogServer struct {
	key    ed25519.PrivateKey
	pub    string
	mu     sync.Mutex
	served map[string][]byte
	built  time.Time
	srv    *httptest.Server
}

func newCatalogServer(t *testing.T) *catalogServer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &catalogServer{
		key: key, pub: base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)),
		served: map[string][]byte{}, built: time.Now().UTC().Truncate(time.Second).Add(-time.Hour),
	}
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
	c.publish(t, "", nil, nil)
	return c
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// publish builds and signs an index of the app, built after the one
// before, and serves it.
func (c *catalogServer) publish(t *testing.T, id string, recipe, icon []byte) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	served := map[string][]byte{}
	var items []recipes.IndexItem
	if id != "" {
		r, err := recipes.Parse(recipe)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		dir := "apps/" + id
		files := map[string][]byte{dir + "/recipe.yaml": recipe, dir + "/" + r.Icon: icon}
		it := recipes.IndexItem{
			ID: r.ID, Kind: r.Kind, Name: r.Name, Version: r.Version, Summary: r.Summary, LicenseClass: r.LicenseClass,
			Categories: r.Categories, Path: dir + "/recipe.yaml", SHA256: sum(recipe), Requires: r.Requires, Icon: dir + "/" + r.Icon,
		}
		names := make([]string, 0, len(files))
		for p := range files {
			names = append(names, p)
		}
		sort.Strings(names)
		for _, p := range names {
			it.Files = append(it.Files, recipes.IndexFile{Path: p, SHA256: sum(files[p]), Size: int64(len(files[p]))})
			served[p] = files[p]
		}
		items = append(items, it)
	}
	c.built = c.built.Add(time.Second)
	idx, err := json.Marshal(recipes.Index{Format: 1, Catalog: "test", Built: c.built, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	served[recipes.IndexName] = idx
	served[recipes.SignatureName] = ed25519.Sign(c.key, idx)
	c.served = served
}

// archive packs files below a top folder, when there is one, as a zip or
// a gzipped tar after the address's extension.
func archive(t *testing.T, url, top string, files map[string]string) []byte {
	t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	full := func(name string) string {
		if top == "" {
			return name
		}
		return top + "/" + name
	}
	var b bytes.Buffer
	switch {
	case strings.HasSuffix(url, ".zip"):
		w := zip.NewWriter(&b)
		for _, name := range names {
			f, err := w.Create(full(name))
			if err != nil {
				t.Fatal(err)
			}
			f.Write([]byte(files[name]))
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	case strings.HasSuffix(url, ".tar.gz"), strings.HasSuffix(url, ".tgz"):
		gz := gzip.NewWriter(&b)
		w := tar.NewWriter(gz)
		for _, name := range names {
			if err := w.WriteHeader(&tar.Header{Name: full(name), Mode: 0o644, Size: int64(len(files[name])), ModTime: time.Unix(1700000000, 0)}); err != nil {
				t.Fatal(err)
			}
			w.Write([]byte(files[name]))
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		gz.Close()
	default:
		t.Fatalf("%s: the tests make zip and tar.gz archives only", url)
	}
	return b.Bytes()
}

// siteArchive is the release a site of a recipe deploys.
type siteArchive struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Strip  int    `json:"strip"`
}

// siteArchives are the releases a recipe's sites deploy, by address.
func siteArchives(t *testing.T, r *recipes.Recipe) map[string]siteArchive {
	t.Helper()
	out := map[string]siteArchive{}
	for _, res := range r.Resources {
		if res.Kind != web.Site.Name() {
			continue
		}
		raw, err := json.Marshal(res.Spec)
		if err != nil {
			t.Fatal(err)
		}
		var spec struct {
			Source struct {
				Archive *siteArchive `json:"archive"`
			} `json:"source"`
		}
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		if a := spec.Source.Archive; a != nil {
			out[a.URL] = *a
		}
	}
	return out
}

var sizePattern = regexp.MustCompile(`(size:\s*)([0-9]+)\b`)

// standIn rewrites a recipe for the test catalog: each upstream file it
// pins is replaced by a stand-in at the same address, the site's release
// holding the app's files and a release.txt that says where it came from,
// and the recipe's checksums, sizes and signing key follow. What a file
// holds depends on its address alone, so a file a new version still pins
// at the same address is the same file, as upstream's would be.
func (te *env) standIn(t *testing.T, text string) []byte {
	t.Helper()
	r, err := recipes.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	sites := siteArchives(t, r)
	for _, d := range r.Downloads {
		var data []byte
		if a, ok := sites[d.URL]; ok {
			files := map[string]string{"release.txt": d.URL}
			for name, content := range te.app.files {
				files[name] = content
			}
			top := ""
			if a.Strip > 0 {
				top = "app"
			}
			data = archive(t, d.URL, top, files)
		} else {
			data = archive(t, d.URL, "extra", map[string]string{path.Base(d.URL) + ".txt": d.URL})
		}
		te.upstream.set(d.URL, data)
		text = strings.ReplaceAll(text, d.SHA256, sum(data))
		text = sizePattern.ReplaceAllStringFunc(text, func(m string) string {
			parts := sizePattern.FindStringSubmatch(m)
			if parts[2] != fmt.Sprint(d.Size) {
				return m
			}
			return parts[1] + fmt.Sprint(len(data))
		})
		if s := d.Signature; s != nil {
			if s.Type != recipes.SignatureGPG {
				t.Fatalf("%s: the tests sign with OpenPGP only", d.URL)
			}
			var sig bytes.Buffer
			if err := openpgp.ArmoredDetachSign(&sig, signer(), bytes.NewReader(data), nil); err != nil {
				t.Fatal(err)
			}
			te.upstream.set(s.URL, sig.Bytes())
			text = strings.ReplaceAll(text, "key: "+s.Key, "key: "+testKey)
		}
	}
	return []byte(text)
}
