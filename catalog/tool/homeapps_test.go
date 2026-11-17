package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/containers"
)

// The catalog's apps for home servers are installed here the way a panel
// installs them from the official catalog: the catalog is checked,
// indexed, signed and published by this tool, fetched by the panel's
// catalogs, and each app is installed with its install test's inputs on a
// simulated server, by the recipe engine and the containers module, then
// uninstalled.

// homeAppIDs are the catalog's apps for home servers.
var homeAppIDs = []string{
	"jellyfin", "immich", "home-assistant", "pihole", "vaultwarden",
	"syncthing", "paperless-ngx", "audiobookshelf", "navidrome", "plex",
}

// homeShares are the file shares the apps' install tests name, by ID, with
// the names they have on the simulated server.
var homeShares = map[store.ID]string{
	"share_02dsnm0c0qfvpg2evsx7xdbe00": "media",
	"share_02szac8ffs7a5dwdz0t7bmjvfr": "photos",
	"share_047x7krsezf304se1b1fmmdq3s": "music",
	"share_05krv70k0247r5v06tyfm4p3qh": "audiobooks",
	"share_052d6xep82czfg5thpw6qzp4n0": "documents",
	"share_05ak319j3wr63rrnef9taepzsj": "sync",
}

var homeDocker = system.EngineRef{Runtime: system.RuntimeDocker}

// homeShareSpec and homeShareStatus are the file shares of the shares
// module, as far as the apps that mount them need them.
type homeShareSpec struct {
	Name string `json:"name" doc:"The share's name"`
}

type homeShareStatus struct{ store.Status }

var homeShareKind = store.Define[homeShareSpec, homeShareStatus](store.KindInfo{
	Name: "shares.share", Prefix: "share", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Share", Plural: "shares", Description: "A file share, as the shares module keeps it.",
})

// homeSharesModule stands in for the shares module with its kind of
// shares.
type homeSharesModule struct{ modules.Base }

func (homeSharesModule) Kinds() []store.Kind { return []store.Kind{homeShareKind} }

func newHomeSharesModule() homeSharesModule {
	return homeSharesModule{modules.NewBase([]byte("id: shares\nname: Shares\ndescription: Takes the place of the shares module in the catalog's tests.\n" +
		"version: 0.0.0\nlicense: AGPL-3.0-or-later\ncategory: storage\ndependencies: {}\nprofiles: [all-in-one]\n" +
		"hardware: {arch: [amd64, arm64]}\ncost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}\nupstream: []\n"))}
}

// homeCatalog serves a catalog as a catalog's web server does, from the
// directory this tool last published it to.
type homeCatalog struct {
	key   ed25519.PrivateKey
	built time.Time
	srv   *httptest.Server
	mu    sync.Mutex
	dir   string
}

func newHomeCatalog(t *testing.T) *homeCatalog {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &homeCatalog{key: key, built: time.Now().UTC().Truncate(time.Second).Add(-time.Hour)}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		dir := c.dir
		c.mu.Unlock()
		http.FileServer(http.Dir(dir)).ServeHTTP(w, r)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

// publish checks the catalog in root, builds its index, newer than the one
// before, signs it and serves it.
func (c *homeCatalog) publish(t *testing.T, root string) {
	t.Helper()
	cat, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	c.built = c.built.Add(time.Minute)
	out := filepath.Join(t.TempDir(), "public")
	if err := Publish(cat, BuildIndex(cat, IndexOptions{Name: "home", Built: c.built}), out, c.key); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.dir = out
	c.mu.Unlock()
}

// homeEnv is a panel with the containers module and the modules it works
// with, the recipe engine wired as the panel wires it, and the catalog
// added and fetched.
type homeEnv struct {
	*modulestest.Env
	storage *capabilitiestest.Storage
	edge    *capabilitiestest.Edge
	catalog *homeCatalog
	cat     store.ID
	// shares are where the shares' files are, by share.
	shares map[store.ID]string
}

func newHomeEnv(t *testing.T) *homeEnv {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	h := &homeEnv{storage: capabilitiestest.NewStorage(), edge: capabilitiestest.NewEdge(), catalog: newHomeCatalog(t), shares: map[store.ID]string{}}
	addresses := capabilitiestest.NewAddresses(capabilities.NetworkAddress{
		ID: store.NewID("addr"), IP: netip.MustParseAddr("192.168.1.10"), Prefix: 24, Interface: "enp1s0", Role: capabilities.AddressShared,
	})
	backup := func(svc *modules.Services, kind string) (capabilities.Backup, bool) {
		data, err := capabilities.Data.Get(svc.Capabilities)
		if err != nil {
			return capabilities.Backup{}, false
		}
		return data.Backup(kind)
	}
	h.Env = modulestest.New(t, modulestest.Options{
		Kinds:        []store.Kind{recipes.CatalogKind, recipes.InstallationKind, recipes.ServerInstallationKind},
		Capabilities: map[string][]capabilities.Provision{"core": {capabilities.Edge.Provide(h.edge)}},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			svc.Catalogs = recipes.NewCatalogs(recipes.CatalogOptions{Store: svc.Store, Cache: t.TempDir(), Logger: log})
			svc.Recipes = recipes.NewEngine(recipes.EngineOptions{
				Store: svc.Store, Kinds: svc.Kinds, Catalogs: svc.Catalogs,
				Checker:  reconcile.AgentChecker{Agent: svc.Agent, Interval: 10 * time.Millisecond},
				ModuleOn: func(id string) bool { return svc.Modules.State(id).IsOn() },
				DataKinds: func(kind string) bool {
					_, ok := backup(svc, kind)
					return ok
				},
				DataPaths: func(ctx context.Context, r *store.Resource) ([]string, error) {
					b, ok := backup(svc, r.Kind)
					if !ok {
						return nil, nil
					}
					return b.Paths(ctx, r)
				},
				Facts: func(ctx context.Context) (system.MachineFacts, error) {
					return agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
				},
				Logger: log,
			})
			return append(svc.Recipes.Reconcilers(), svc.Catalogs.Reconciler())
		},
	},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()),
			capabilities.Bridges.Provide(capabilitiestest.NewBridges()), capabilities.Addresses.Provide(addresses)),
		modulestest.StandIn("storage", capabilities.Storage.Provide(h.storage)),
		newHomeSharesModule(),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
		modulestest.StandIn("databases", capabilities.Databases.Provide(capabilitiestest.NewDatabases())),
		containers.New(),
	)
	// As the panel does, installations are held to their catalog.
	for _, reg := range h.Services.Recipes.Hooks() {
		if err := h.Hooks.Registry.Register(reg); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"storage", "shares", "backups", "databases", "containers"} {
		h.TurnOn(t, id)
	}
	h.catalog.publish(t, "..")
	cs := h.apply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: recipes.CatalogKind.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, recipes.CatalogSpec{
			Name: "home", Title: "Apps for home servers", URL: h.catalog.srv.URL,
			Keys: []string{base64.StdEncoding.EncodeToString(h.catalog.key.Public().(ed25519.PublicKey))},
		}),
	}}})
	h.cat = cs.Changes[0].ID
	h.sync(t)
	for id, name := range homeShares {
		h.share(t, id, name)
	}
	return h
}

// apply submits a change set and waits for it and the work it starts to
// finish, failing the test with what is wrong with each field the change
// set's checks refused.
func (h *homeEnv) apply(t *testing.T, req changeset.Request) *changeset.ChangeSet {
	t.Helper()
	cs, err := h.Submit(t, req)
	if err != nil {
		t.Fatal(homeError(err))
	}
	if cs.State != changeset.StateApplied {
		t.Fatalf("%s: the change set ended %s: %s", cs.Title, cs.State, cs.Error)
	}
	h.Settle(t)
	return cs
}

// homeError is an error's message with what is wrong with each field it
// names.
func homeError(err error) string {
	msg := err.Error()
	for _, f := range i18n.From(err).Fields {
		msg += fmt.Sprintf("\n\t%s: %s", f.Path, f.Message)
	}
	return msg
}

// sync fetches the catalog's index again, as its daily fetch would.
func (h *homeEnv) sync(t *testing.T) {
	t.Helper()
	if _, err := h.Services.Catalogs.Sync(context.Background(), h.cat); err != nil {
		t.Fatal(err)
	}
}

// share makes a file share with the ID an install test names, and its
// directory, as the shares module has the storage module make it.
func (h *homeEnv) share(t *testing.T, id store.ID, name string) {
	t.Helper()
	ctx := context.Background()
	h.apply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: homeShareKind.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, homeShareSpec{Name: name}),
	}}})
	vol, err := h.storage.Allocate(ctx, h.Store, capabilities.VolumeRequest{
		Owner: capabilities.Owner{ID: id, Kind: homeShareKind.Name(), Scope: store.ServerScope()}, Name: "data", Purpose: capabilities.VolumeShare,
	})
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for dir := vol.Volume.Path; dir != "/"; dir = path.Dir(dir) {
		dirs = append([]string{dir}, dirs...)
	}
	for _, dir := range dirs {
		if err := h.Machine.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	h.shares[id] = vol.Volume.Path
}

// recipe is an item's recipe as the panel fetches it from the catalog.
func (h *homeEnv) recipe(t *testing.T, item string) *recipes.Recipe {
	t.Helper()
	r, _, err := h.Services.Recipes.Recipe(context.Background(), recipes.Source{Catalog: h.cat, Item: item})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// homeInstallation is an installed item.
type homeInstallation = store.Object[recipes.InstallationSpec, recipes.InstallationStatus]

// homeApp is a container app an installation made.
type homeApp = store.Object[containers.AppSpec, containers.AppStatus]

// installRequest builds the change set that installs an item from the
// catalog with its install test's inputs and the further ones given.
func (h *homeEnv) installRequest(t *testing.T, item string, more map[string]any, accept bool) (changeset.Request, error) {
	t.Helper()
	inputs := maps.Clone(h.recipe(t, item).Tests.Inputs)
	if inputs == nil {
		inputs = map[string]any{}
	}
	maps.Copy(inputs, more)
	return h.Services.Recipes.InstallRequest(context.Background(), recipes.InstallInput{
		Source: recipes.Source{Catalog: h.cat, Item: item}, Scope: store.ServerScope(), Inputs: inputs, AcceptLicense: accept,
	})
}

// install installs an item and returns its installation, once the change
// set that installs it, which ends with the recipe's health checks,
// applied.
func (h *homeEnv) install(t *testing.T, item string, more map[string]any, accept bool) *homeInstallation {
	t.Helper()
	req, err := h.installRequest(t, item, more, accept)
	if err != nil {
		t.Fatalf("installing %s: %s", item, homeError(err))
	}
	cs := h.apply(t, req)
	i := slices.IndexFunc(cs.Changes, func(c changeset.ResourceChange) bool {
		return c.Kind == recipes.ServerInstallationKind.Name() && c.Op == changeset.OpCreate
	})
	if i < 0 {
		t.Fatalf("installing %s made no installation: %+v", item, cs.Changes)
	}
	return h.installation(t, cs.Changes[i].ID)
}

func (h *homeEnv) installation(t *testing.T, id store.ID) *homeInstallation {
	t.Helper()
	inst, err := recipes.ServerInstallationKind.Get(context.Background(), h.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

// apps are the container apps an installation made, by their names in the
// recipe.
func (h *homeEnv) apps(t *testing.T, inst *homeInstallation) map[string]*homeApp {
	t.Helper()
	out := map[string]*homeApp{}
	for _, res := range inst.Spec.Resources {
		if res.Kind != containers.AppKind.Name() {
			continue
		}
		app, err := containers.AppKind.Get(context.Background(), h.Store, res.ID)
		if err != nil {
			t.Fatal(err)
		}
		out[res.Name] = app
	}
	return out
}

// container is an app's container as the engine has it.
func (h *homeEnv) container(t *testing.T, app *homeApp) (system.ContainerSpec, system.ContainerInfo) {
	t.Helper()
	spec, ok := h.Machine.ContainerSpecOf(homeDocker, app.Spec.Name)
	info, exists := h.Machine.ContainerState(homeDocker, app.Spec.Name)
	if !ok || !exists {
		t.Fatalf("%s has no container", app.Spec.Name)
	}
	return spec, info
}

// homeVars is a container's environment as a map.
func homeVars(c system.ContainerSpec) map[string]string {
	out := map[string]string{}
	for _, kv := range c.Env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

// homeMount is what a container mounts at a path.
func homeMount(c system.ContainerSpec, target string) (system.ContainerMount, bool) {
	i := slices.IndexFunc(c.Mounts, func(m system.ContainerMount) bool { return m.Target == target })
	if i < 0 {
		return system.ContainerMount{}, false
	}
	return c.Mounts[i], true
}

// backedUp are the directories backups and snapshots keep of an app.
func (h *homeEnv) backedUp(t *testing.T, app *homeApp) []string {
	t.Helper()
	data, err := capabilities.Data.Get(h.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	b, ok := data.Backup(containers.AppKind.Name())
	if !ok {
		t.Fatal("container apps hold no data")
	}
	res, err := h.Store.Get(context.Background(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := b.Paths(context.Background(), res)
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

// checkApp checks that an app runs as its settings say: from its image,
// healthy by its own check, with its data volumes in its data directory,
// its shares where the shares' files are, its variables, its ports, its
// web interface published through the edge at the host given, and its
// data, but for its caches, backed up.
func (h *homeEnv) checkApp(t *testing.T, app *homeApp, host string) {
	t.Helper()
	s := app.Spec
	if app.Status.Phase != store.PhaseReady {
		t.Errorf("%s is %s: %s", s.Name, app.Status.Phase, app.Status.Message)
	}
	c, info := h.container(t, app)
	if info.State != "running" {
		t.Errorf("%s's container is %s", s.Name, info.State)
	}
	ref, err := system.ParseImageRef(s.Image)
	if err != nil {
		t.Fatal(err)
	}
	want := ref.Tagged()
	if s.Digest != "" {
		want = ref.WithDigest(s.Digest)
	}
	if c.Image != want {
		t.Errorf("%s runs %s, not %s", s.Name, c.Image, want)
	}
	if s.HealthCheck == nil || c.Health == nil || info.Health != "healthy" {
		t.Errorf("%s has no health check of its own, or fails it: %+v, %q", s.Name, c.Health, info.Health)
	}
	if s.GPU != slices.Contains(c.Devices, "/dev/dri") {
		t.Errorf("%s asks for the GPU: %v, and its container has the devices %v", s.Name, s.GPU, c.Devices)
	}
	vars := homeVars(c)
	for k, v := range s.Env {
		if vars[k] != v {
			t.Errorf("%s's container has %s=%q, not %q", s.Name, k, vars[k], v)
		}
	}
	for _, k := range s.SecretEnvNames {
		if _, ok := vars[k]; !ok {
			t.Errorf("%s's container lacks the secret variable %s", s.Name, k)
		}
	}
	for _, v := range s.Volumes {
		m, ok := homeMount(c, v.Path)
		switch {
		case !ok:
			t.Errorf("%s mounts nothing at %s", s.Name, v.Path)
		case v.Type == containers.VolumeData && m.Source != path.Join(s.DataDir, v.Name):
			t.Errorf("%s mounts %s at %s, not its data volume %s", s.Name, m.Source, v.Path, v.Name)
		case v.Type == containers.VolumeShare && m.Source != h.shares[v.Share]:
			t.Errorf("%s mounts %s at %s, not the share %s at %s", s.Name, m.Source, v.Path, v.Share, h.shares[v.Share])
		case m.ReadOnly != v.ReadOnly:
			t.Errorf("%s mounts %s read-only: %v", s.Name, v.Path, m.ReadOnly)
		}
	}
	var data []string
	for _, name := range homeData[s.Name] {
		data = append(data, path.Join(s.DataDir, name))
	}
	if got := h.backedUp(t, app); !slices.Equal(got, data) {
		t.Errorf("backups keep %v of %s, not %v", got, s.Name, data)
	}
	for _, p := range s.Ports {
		if !slices.ContainsFunc(c.Ports, func(b system.PortBinding) bool {
			return b.HostPort == p.Host && b.ContainerPort == p.Container && b.Protocol == p.Protocol && (b.HostIP == "127.0.0.1") != p.Open
		}) {
			t.Errorf("%s publishes %+v, not %+v", s.Name, c.Ports, p)
		}
	}
	pubs, err := h.edge.Publications(context.Background(), h.Store, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := s.Web
	if w == nil || !w.Publish {
		if len(pubs) != 0 {
			t.Errorf("%s is published: %+v", s.Name, pubs)
		}
		return
	}
	access := capabilities.EdgeAccess(w.Access)
	if access == "" {
		access = capabilities.EdgePublic
	}
	upstream := fmt.Sprintf("127.0.0.1:%d", w.LocalPort)
	if len(pubs) != 1 || pubs[0].Access != access || pubs[0].HealthPath != w.HealthPath || pubs[0].Upstream.Address != upstream ||
		host != "" && pubs[0].Host != host || pubs[0].Host == "" {
		t.Errorf("%s is published as %+v, not at %q with %s access, checked at %s", s.Name, pubs, host, access, w.HealthPath)
	}
	if !slices.Contains(c.Ports, system.PortBinding{HostIP: "127.0.0.1", HostPort: w.LocalPort, ContainerPort: w.Port, Protocol: "tcp"}) {
		t.Errorf("%s doesn't give the edge its port %d on %d: %+v", s.Name, w.Port, w.LocalPort, c.Ports)
	}
	if len(pubs) == 1 && (app.Status.Web == nil || !strings.HasPrefix(app.Status.Web.URL, "https://"+pubs[0].Host)) {
		t.Errorf("%s's address is %+v", s.Name, app.Status.Web)
	}
}

// homeData are the data volumes each app's backups and snapshots keep, by
// the app's name: its settings, libraries and databases, and not the caches,
// thumbnails, transcodes and exports it makes again, nor the shares, which
// the shares' own backups keep.
var homeData = map[string][]string{
	"jellyfin":                {"config"},
	"immich-postgres":         {"postgres"},
	"immich-redis":            nil,
	"immich-machine-learning": nil,
	"immich-server":           nil,
	"home-assistant":          {"config"},
	"pihole":                  {"pihole"},
	"vaultwarden":             {"data"},
	"syncthing":               {"home"},
	"paperless-broker":        {"data"},
	"paperless-ngx":           {"data", "media"},
	"audiobookshelf":          {"config", "metadata", "podcasts"},
	"navidrome":               {"data"},
	"plex":                    {"config"},
}

// homeCheck checks what is particular to one of the apps.
type homeCheck func(t *testing.T, h *homeEnv, apps map[string]*homeApp)

// homeChecks are what each app's recipe chose besides what checkApp
// checks of every app.
var homeChecks = map[string]homeCheck{
	"jellyfin": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		app := apps["app"]
		c, _ := h.container(t, app)
		if m, ok := homeMount(c, "/media"); !ok || !m.ReadOnly {
			t.Errorf("Jellyfin mounts the media share as %+v", m)
		}
		if !app.Spec.GPU || app.Spec.Web.Access != containers.AccessPublic {
			t.Errorf("Jellyfin's GPU and access: %v, %s", app.Spec.GPU, app.Spec.Web.Access)
		}
	},
	"immich": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		if len(apps) != 4 {
			t.Fatalf("Immich made %d apps", len(apps))
		}
		server, db := apps["server"], apps["database"]
		c, _ := h.container(t, server)
		vars := homeVars(c)
		dbc, _ := h.container(t, db)
		if vars["DB_PASSWORD"] != "Tr4inStationPhotos2026" || homeVars(dbc)["POSTGRES_PASSWORD"] != vars["DB_PASSWORD"] {
			t.Errorf("Immich's server and database don't share the database password: %q, %q", vars["DB_PASSWORD"], homeVars(dbc)["POSTGRES_PASSWORD"])
		}
		// The server finds the others by their names on the engine's
		// network, which every app here is on.
		for _, name := range []string{vars["DB_HOSTNAME"], vars["REDIS_HOSTNAME"], strings.TrimSuffix(strings.TrimPrefix(vars["IMMICH_MACHINE_LEARNING_URL"], "http://"), ":3003")} {
			i := slices.IndexFunc(slices.Collect(maps.Values(apps)), func(a *homeApp) bool { return a.Spec.Name == name })
			if i < 0 {
				t.Errorf("Immich's server looks for %q, which isn't one of its apps", name)
			}
		}
		if m, ok := homeMount(c, "/data"); !ok || m.ReadOnly || m.Source != h.shares["share_02szac8ffs7a5dwdz0t7bmjvfr"] {
			t.Errorf("Immich keeps its library at %+v", m)
		}
		if !server.Spec.GPU || dbc.ShmSizeBytes != 128<<20 {
			t.Errorf("Immich's server GPU %v, its database's /dev/shm %d", server.Spec.GPU, dbc.ShmSizeBytes)
		}
	},
	"home-assistant": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		c, _ := h.container(t, apps["app"])
		if len(c.Entrypoint) != 2 || len(c.Command) != 1 || !strings.Contains(c.Command[0], "trusted_proxies") || !strings.HasSuffix(strings.TrimSpace(c.Command[0]), "exec /init") {
			t.Errorf("Home Assistant starts with %q %q", c.Entrypoint, c.Command)
		}
	},
	"pihole": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		app := apps["app"]
		c, _ := h.container(t, app)
		for _, protocol := range []string{"udp", "tcp"} {
			i := slices.IndexFunc(app.Spec.Ports, func(p containers.AppPort) bool { return p.Host == 53 && p.Protocol == protocol })
			if i < 0 || !app.Spec.Ports[i].Open || !slices.Contains(app.Spec.Ports[i].From, "192.168.0.0/16") || slices.Contains(app.Spec.Ports[i].From, "0.0.0.0/0") {
				t.Errorf("Pi-hole answers DNS over %s as %+v", protocol, app.Spec.Ports)
			}
		}
		if homeVars(c)["FTLCONF_webserver_api_password"] != "correct-horse-battery" || app.Spec.Web.Access != containers.AccessPanel {
			t.Errorf("Pi-hole's password and access: %q, %s", homeVars(c)["FTLCONF_webserver_api_password"], app.Spec.Web.Access)
		}
	},
	"vaultwarden": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		c, _ := h.container(t, apps["app"])
		vars := homeVars(c)
		if vars["DOMAIN"] != "https://vault.example.test" || vars["SIGNUPS_ALLOWED"] != "false" || vars["ADMIN_TOKEN"] != "correct-horse-battery-staple" {
			t.Errorf("Vaultwarden's variables %v", vars)
		}
	},
	"syncthing": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		app := apps["app"]
		c, _ := h.container(t, app)
		if c.Hostname != "home-server" || homeVars(c)["PUID"] != "0" || app.Spec.Web.Access != containers.AccessPanel {
			t.Errorf("Syncthing is %q, runs as %q, opens to %s", c.Hostname, homeVars(c)["PUID"], app.Spec.Web.Access)
		}
		if m, ok := homeMount(c, "/var/syncthing/Sync"); !ok || m.ReadOnly {
			t.Errorf("Syncthing syncs into %+v", m)
		}
	},
	"paperless-ngx": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		app := apps["app"]
		c, _ := h.container(t, app)
		vars := homeVars(c)
		if vars["PAPERLESS_SECRET_KEY"] != "9f3c1e7a5b2d8e4f6a0c3b5d7e9f1a2c4e6b8d0f" || vars["PAPERLESS_ADMIN_PASSWORD"] != "correct-horse-battery" ||
			vars["PAPERLESS_ADMIN_USER"] != "admin" || vars["USERMAP_UID"] != "0" {
			t.Errorf("Paperless's variables %v", vars)
		}
		broker := strings.TrimSuffix(strings.TrimPrefix(vars["PAPERLESS_REDIS"], "redis://"), ":6379")
		if apps["broker"] == nil || apps["broker"].Spec.Name != broker {
			t.Errorf("Paperless hands its work to %q", vars["PAPERLESS_REDIS"])
		}
		if m, ok := homeMount(c, "/usr/src/paperless/consume"); !ok || m.ReadOnly || m.Source != h.shares["share_052d6xep82czfg5thpw6qzp4n0"] {
			t.Errorf("Paperless takes documents in from %+v", m)
		}
	},
	"audiobookshelf": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		c, _ := h.container(t, apps["app"])
		if m, ok := homeMount(c, "/audiobooks"); !ok || m.ReadOnly {
			t.Errorf("Audiobookshelf finds its books at %+v", m)
		}
	},
	"navidrome": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		c, _ := h.container(t, apps["app"])
		if m, ok := homeMount(c, "/music"); !ok || !m.ReadOnly {
			t.Errorf("Navidrome reads the music share as %+v", m)
		}
	},
	"plex": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		app := apps["app"]
		c, _ := h.container(t, app)
		vars := homeVars(c)
		if vars["PLEX_UID"] != "0" || vars["PLEX_CLAIM"] != "" || vars["ADVERTISE_IP"] != "" || !app.Spec.GPU {
			t.Errorf("Plex's variables %v, GPU %v", vars, app.Spec.GPU)
		}
		if m, ok := homeMount(c, "/data"); !ok || !m.ReadOnly {
			t.Errorf("Plex reads the media share as %+v", m)
		}
	},
}

// homeMore are the inputs given besides each install test's, or instead of
// them: the GPU for the apps that transcode with it, and no domain for two
// of them, as a form left empty sends it, so they are served at a
// temporary name under the server's.
var homeMore = map[string]map[string]any{
	"jellyfin":  {"gpu": true},
	"immich":    {"gpu": true},
	"plex":      {"gpu": true},
	"syncthing": {"domain": ""},
	"navidrome": {"domain": ""},
}

func TestHomeServerAppsInstallAndUninstall(t *testing.T) {
	if testing.Short() {
		t.Skip("installs every app for home servers on a simulated server")
	}
	h := newHomeEnv(t)
	ctx := context.Background()

	// The catalog lists Plex as proprietary, so the panel shows its license
	// notice and never installs it without the license accepted first; the
	// rest are open source.
	for _, id := range homeAppIDs {
		it, err := h.Services.Catalogs.Item(ctx, h.cat, id)
		if err != nil {
			t.Fatal(err)
		}
		want := recipes.OpenSource
		if id == "plex" {
			want = recipes.Proprietary
		}
		if it.Kind != recipes.KindApp || it.LicenseClass != want || h.recipe(t, id).LicenseClass != want {
			t.Errorf("%s is listed as a %s, %s", id, it.Kind, it.LicenseClass)
		}
	}
	if _, err := h.installRequest(t, "plex", nil, false); !recipes.ErrLicenseNotice.Is(err) {
		t.Errorf("Plex was offered without its license notice: %v", err)
	}

	installed := map[string]*homeInstallation{}
	secrets := map[string]map[string]string{}
	for _, id := range homeAppIDs {
		inst := h.install(t, id, homeMore[id], id == "plex")
		installed[id] = inst
		if inst.Status.Phase != store.PhaseReady || inst.Status.Applied != inst.Spec.Version || len(inst.Status.Health) == 0 {
			t.Errorf("%s's installation: %+v", id, inst.Status)
		}
		for _, hc := range inst.Status.Health {
			if !hc.OK {
				t.Errorf("%s's health check of %s: %s", id, hc.Target, hc.Message)
			}
		}
		apps := h.apps(t, inst)
		if len(apps) == 0 {
			t.Fatalf("%s made no container app", id)
		}
		host, _ := h.recipe(t, id).Tests.Inputs["domain"].(string)
		if d, ok := homeMore[id]["domain"]; ok {
			host = d.(string)
		}
		secrets[id] = map[string]string{}
		for _, app := range apps {
			web := ""
			if app.Spec.Web != nil {
				web = host
			}
			h.checkApp(t, app, web)
			// Secret values are in the change's secrets, never in the
			// app's settings.
			raw, err := h.Store.Get(ctx, app.ID)
			if err != nil {
				t.Fatal(err)
			}
			c, _ := h.container(t, app)
			for _, k := range app.Spec.SecretEnvNames {
				v := homeVars(c)[k]
				secrets[id][app.Spec.Name+" "+k] = v
				if v != "" && strings.Contains(string(raw.Spec), v) {
					t.Errorf("%s's settings hold the value of %s", app.Spec.Name, k)
				}
			}
		}
		if check := homeChecks[id]; check != nil {
			check(t, h, apps)
		}
	}
	if t.Failed() {
		return
	}

	// Uninstalling keeps the apps' data, as every one of these recipes
	// says it does unless asked otherwise: the apps stay, with their data,
	// detached from the installation. Navidrome is uninstalled without its
	// data, which goes with it. The shares are never touched.
	files := h.Machine.Backend().Files
	for _, id := range homeAppIDs {
		var in recipes.UninstallInput
		keep := id != "navidrome"
		if !keep {
			in.KeepData = &keep
		}
		apps := h.apps(t, installed[id])
		req, err := h.Services.Recipes.UninstallRequest(ctx, installed[id].ID, in)
		if err != nil {
			t.Fatal(homeError(err))
		}
		h.apply(t, req)
		if _, err := h.Store.Get(ctx, installed[id].ID); !store.ErrNotFound.Is(err) {
			t.Errorf("%s's installation is still there: %v", id, err)
		}
		for _, app := range apps {
			res, err := h.Store.Get(ctx, app.ID)
			info, exists := h.Machine.ContainerState(homeDocker, app.Spec.Name)
			_, statErr := files.Stat(ctx, app.Spec.DataDir)
			// An app without data volumes, as Immich's Valkey, never had a
			// data directory.
			data := slices.ContainsFunc(app.Spec.Volumes, func(v containers.AppVolume) bool { return v.Type == containers.VolumeData })
			switch {
			case keep && (err != nil || res.Labels["racksail.com/kept-from"] != id || !exists || info.State != "running" || data && statErr != nil):
				t.Errorf("uninstalling %s didn't keep %s and its data: %v, %+v, %v", id, app.Spec.Name, err, info, statErr)
			case !keep && (!store.ErrNotFound.Is(err) || exists || statErr == nil):
				t.Errorf("uninstalling %s without its data kept %s or its data", id, app.Spec.Name)
			}
		}
	}
	for id, dir := range h.shares {
		if _, err := h.Store.Get(ctx, id); err != nil {
			t.Errorf("the share %s is gone: %v", id, err)
		}
		if _, err := files.Stat(ctx, dir); err != nil {
			t.Errorf("the share %s's files are gone: %v", id, err)
		}
	}
}
