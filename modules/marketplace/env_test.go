package marketplace

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	// The catalog's own operations, which the marketplace's screens use beside its own.
	_ "github.com/vilanobeachflorida/racksail/internal/recipes/recipesapi"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The notes module stands in for a module whose resources catalog items
// create: an account's pages, which hold data, and the server's engines.

type noteSpec struct {
	Title    string `json:"title"`
	Owner    string `json:"owner,omitempty"`
	Pages    int    `json:"pages,omitempty"`
	Password string `json:"password,omitempty"`
}

type engineSpec struct {
	Shards int `json:"shards"`
}

var (
	notePage = store.Define[noteSpec, store.Status](store.KindInfo{
		Name: "notes.page", Prefix: "npage", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
		Title: "Page", Plural: "pages", Description: "A page of notes.",
		UI: store.UIHints{Fields: map[string]store.FieldHint{"password": {Sensitive: true}}},
	})
	noteEngine = store.Define[engineSpec, store.Status](store.KindInfo{
		Name: "notes.engine", Prefix: "nengine", Scope: store.ScopeServer, Title: "Engine", Plural: "engines",
		Description: "The search engine notebooks share.",
	})
)

type ready[S any] struct{}

func (ready[S]) Plan(ctx context.Context, obj *store.Object[S, store.Status], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (ready[S]) Apply(ctx context.Context, obj *store.Object[S, store.Status], plan reconcile.Plan, ex reconcile.Executor) (store.Status, error) {
	st := obj.Status
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st, time.Now())
}

type notesModule struct{ modules.Base }

func (notesModule) Kinds() []store.Kind { return []store.Kind{notePage, noteEngine} }

func (notesModule) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{reconcile.Typed(notePage, ready[noteSpec]{}), reconcile.Typed(noteEngine, ready[engineSpec]{})}
}

// Backups says a page holds data, which uninstalling keeps.
func (notesModule) Backups() []modules.Backup {
	return []modules.Backup{{Kind: notePage.Name(), Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
		return []string{"/srv/racksail/notes/" + string(r.ID)}, nil
	}}}
}

func newNotesModule() notesModule {
	return notesModule{modules.NewBase([]byte(`id: notes
name: Notes
description: Pages of notes, for the marketplace's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: apps
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
`))}
}

// catalogServer serves the test catalog, signed, the way a catalog's web
// server would: index.json, its signature and the files the index lists.
type catalogServer struct {
	t   *testing.T
	key ed25519.PrivateKey
	// Pub is the public key, as a catalog's .pub file holds it.
	Pub string
	mu  sync.Mutex
	// files are the catalog's files by their paths, and served what was
	// published last.
	files  map[string][]byte
	served map[string][]byte
	// Featured, Broken and Unmaintained are the maintenance flags the next
	// index carries.
	Featured, Broken, Unmaintained []string
	built                          time.Time
	srv                            *httptest.Server
}

func newCatalogServer(t *testing.T) *catalogServer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &catalogServer{
		t: t, key: key, Pub: base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)),
		files: map[string][]byte{}, served: map[string][]byte{}, built: time.Now().UTC().Truncate(time.Second).Add(-time.Hour),
	}
	root := filepath.Join("testdata", "catalog")
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if !strings.Contains(rel, string(filepath.Separator)) {
			return nil
		}
		data, err := os.ReadFile(p)
		c.files[filepath.ToSlash(rel)] = data
		return err
	})
	if err != nil {
		t.Fatal(err)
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
	c.Publish()
	return c
}

// Set replaces a file of the catalog, or adds one, for the next Publish.
func (c *catalogServer) Set(p string, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.files[p] = data
}

// Edit changes a file of the catalog with a replacement of its text.
func (c *catalogServer) Edit(p, old, new string) {
	c.t.Helper()
	c.mu.Lock()
	text := string(c.files[p])
	c.mu.Unlock()
	if !strings.Contains(text, old) {
		c.t.Fatalf("%s doesn't hold %q", p, old)
	}
	c.Set(p, []byte(strings.Replace(text, old, new, 1)))
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// Publish builds and signs an index of the catalog's files, built after
// the one before, and serves it.
func (c *catalogServer) Publish() {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	byDir := map[string][]string{}
	for p := range c.files {
		byDir[path.Dir(p)] = append(byDir[path.Dir(p)], p)
	}
	var dirs []string
	for d := range byDir {
		if _, ok := c.files[d+"/recipe.yaml"]; ok {
			dirs = append(dirs, d)
		}
	}
	sort.Strings(dirs)
	var items []recipes.IndexItem
	for _, d := range dirs {
		data := c.files[d+"/recipe.yaml"]
		r, err := recipes.Parse(data)
		if err != nil {
			c.t.Fatalf("%s: %v", d, err)
		}
		it := recipes.IndexItem{
			ID: r.ID, Kind: r.Kind, Name: r.Name, Version: r.Version, Summary: r.Summary, LicenseClass: r.LicenseClass,
			Categories: r.Categories, Path: d + "/recipe.yaml", SHA256: sum(data), Requires: r.Requires,
			Featured: slices.Contains(c.Featured, r.ID), Broken: slices.Contains(c.Broken, r.ID), Unmaintained: slices.Contains(c.Unmaintained, r.ID),
		}
		if r.Icon != "" {
			it.Icon = d + "/" + r.Icon
		}
		// Files below the item's directory, such as a theme's logos, are its
		// too.
		var files []string
		for p := range c.files {
			if strings.HasPrefix(p, d+"/") {
				files = append(files, p)
			}
		}
		sort.Strings(files)
		for _, p := range files {
			it.Files = append(it.Files, recipes.IndexFile{Path: p, SHA256: sum(c.files[p]), Size: int64(len(c.files[p]))})
		}
		items = append(items, it)
	}
	c.built = c.built.Add(time.Second)
	idx, err := json.Marshal(recipes.Index{Format: 1, Catalog: "test", Built: c.built, Items: items})
	if err != nil {
		c.t.Fatal(err)
	}
	c.served = map[string][]byte{recipes.IndexName: idx, recipes.SignatureName: ed25519.Sign(c.key, idx)}
	for p, data := range c.files {
		c.served[p] = data
	}
}

// accountPlaces says where accounts' add-ons run, as the module that keeps
// accounts would.
type accountPlaces map[store.ID]addons.Placement

func (a accountPlaces) AddonPlacement(ctx context.Context, rd store.Reader, account store.ID) (addons.Placement, error) {
	p, ok := a[account]
	if !ok {
		return addons.Placement{}, store.ErrNotFound.New("what", string(account))
	}
	return p, nil
}

// testEnv is a panel with the notes module and the marketplace on, the
// recipe engine, the add-on runtime and the theme service wired as the
// panel wires them, and the test catalog added and fetched.
type testEnv struct {
	*modulestest.Env
	t       *testing.T
	mod     *Module
	catalog *catalogServer
	cat     store.ID
	api     http.Handler
	runtime *addons.Runtime
	sockets string
	places  accountPlaces
}

// shortTemp is a directory whose paths are short enough for Unix sockets.
func shortTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mkt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newEnv(t *testing.T, extra ...modules.Module) *testEnv {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	te := &testEnv{t: t, mod: New(), catalog: newCatalogServer(t), sockets: shortTemp(t), places: accountPlaces{}}
	var runtime *addons.Runtime
	e := modulestest.New(t, modulestest.Options{
		Kinds: []store.Kind{recipes.CatalogKind, recipes.InstallationKind, recipes.ServerInstallationKind, addons.Addon, addons.AccountAddon, themes.Kind},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			svc.Catalogs = recipes.NewCatalogs(recipes.CatalogOptions{
				Store: svc.Store, Cache: t.TempDir(), Logger: log,
				Active: func() bool { return svc.Modules.State(ID).IsOn() },
			})
			svc.Recipes = recipes.NewEngine(recipes.EngineOptions{
				Store: svc.Store, Kinds: svc.Kinds, Catalogs: svc.Catalogs, Checker: reconcile.AgentChecker{Agent: svc.Agent, Interval: 10 * time.Millisecond},
				ModuleOn: func(id string) bool { return svc.Modules.State(id).IsOn() },
				DataKinds: func(kind string) bool {
					data, err := capabilities.Data.Get(svc.Capabilities)
					if err != nil {
						return false
					}
					_, ok := data.Backup(kind)
					return ok
				},
				Facts: func(ctx context.Context) (system.MachineFacts, error) {
					return agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
				},
				Logger: log,
			})
			svc.Themes = themes.New(themes.Options{Store: svc.Store, Log: log})
			runtime = addons.NewRuntime(addons.Options{
				Registry: svc.Hooks.Registry, Store: svc.Store, Kinds: svc.Kinds, Reconcilers: reconcile.NewRegistry(),
				Agent: svc.Agent, Events: svc.Events, Audit: svc.Audit, Tokens: addons.NewMemoryTokens(),
				SafeMode: addons.OpenSafeMode(t.TempDir(), nil), TokenDir: t.TempDir(), SocketDir: te.sockets,
				Catalogs: svc.Catalogs, Modules: []string{"notes", ID}, Log: log,
				Accounts: func() addons.Accounts { return te.places },
				Resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
					return []netip.Addr{netip.MustParseAddr("203.0.113.9")}, nil
				},
			})
			svc.Addons = runtime
			return slices.Concat(svc.Recipes.Reconcilers(), []reconcile.Reconciler{svc.Catalogs.Reconciler()}, runtime.Reconcilers())
		},
	}, append([]modules.Module{newNotesModule(), te.mod}, extra...)...)
	te.Env, te.runtime = e, runtime
	// As the panel does, installations are held to their catalog, add-ons
	// to what was approved and themes to their files.
	for _, h := range slices.Concat(e.Services.Recipes.Hooks(), runtime.Hooks(), e.Services.Themes.Hooks()) {
		if err := e.Hooks.Registry.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	e.TurnOn(t, "notes")
	e.TurnOn(t, ID)
	te.cat = te.addCatalog(t, "test", "Test catalog", te.catalog)
	te.api = api.New(api.Options{Dev: true, Modules: e.Registry, Services: e.Services, Log: log}).Handler()
	return te
}

// addCatalog adds a catalog the way an admin does, and fetches it.
func (te *testEnv) addCatalog(t *testing.T, name, title string, c *catalogServer) store.ID {
	t.Helper()
	cs := te.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: recipes.CatalogKind.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, recipes.CatalogSpec{Name: name, Title: title, URL: c.srv.URL, Keys: []string{c.Pub}}),
	}}})
	id := cs.Changes[0].ID
	te.sync(t, id)
	return id
}

// sync fetches a catalog's index again, as its daily fetch would.
func (te *testEnv) sync(t *testing.T, id store.ID) {
	t.Helper()
	if _, err := te.Services.Catalogs.Sync(context.Background(), id); err != nil {
		t.Fatal(err)
	}
}

// republish publishes the test catalog again and fetches it.
func (te *testEnv) republish(t *testing.T) {
	t.Helper()
	te.catalog.Publish()
	te.sync(t, te.cat)
}

// serveAddon answers an installed add-on's health checks on its socket, as
// its program would once systemd starts it.
func (te *testEnv) serveAddon(t *testing.T, instance string) {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(te.sockets, instance+".sock"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(hooks.AddonHealth{Status: "ok", Version: "1.0.0", APIVersion: "v1"})
	})
	mux.HandleFunc("POST /hooks/{point}", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(hooks.HookReply{})
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// call makes an API request as the developer, an admin, and decodes what it
// answers into out when it is given.
func (te *testEnv) call(t *testing.T, method, target string, body, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	te.api.ServeHTTP(rec, req)
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s answered %d: %s", method, target, rec.Code, rec.Body.String())
		}
	}
	return rec.Code
}

// problem is the code of a refusal the API answered with.
type problem struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// denied reports whether a hook refused the change, saying why in words
// that hold want.
func (p problem) denied(want string) bool {
	return p.Code == "hooks.denied" && strings.Contains(p.Detail, want)
}

// apply submits a request built by the module as an actor and waits for
// its job; the admin when actor is nil.
func (te *testEnv) apply(t *testing.T, actor *auth.Actor, req changeset.Request) *changeset.ChangeSet {
	t.Helper()
	req.Actor = actor
	cs, err := te.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateApplied {
		t.Fatalf("%s ended %s: %s", cs.Title, cs.State, cs.Error)
	}
	te.Settle(t)
	return cs
}

// installation returns the one installation of an item, or nil.
func (te *testEnv) installation(t *testing.T, item string) *store.Object[recipes.InstallationSpec, recipes.InstallationStatus] {
	t.Helper()
	var found []*store.Object[recipes.InstallationSpec, recipes.InstallationStatus]
	err := eachInstallation(context.Background(), te.Store, func(inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) {
		if inst.Spec.Item == item {
			found = append(found, inst)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) > 1 {
		t.Fatalf("%d installations of %s", len(found), item)
	}
	if len(found) == 0 {
		return nil
	}
	return found[0]
}

// accountOwner is the owner of an account, signed in to the panel.
func accountOwner(account store.Scope) *auth.Actor {
	return &auth.Actor{
		Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: account}},
	}
}

// addonsPlacement is where an account's add-ons run: its slice.
func addonsPlacement(slug string) addons.Placement { return addons.Placement{Slug: slug} }

// serverTheme is the server's theme, or nil when it has none.
func serverTheme(ctx context.Context, te *testEnv) (*store.Object[themes.ThemeSpec, themes.ThemeStatus], error) {
	return themes.Of(ctx, te.Store, store.ServerScope())
}
