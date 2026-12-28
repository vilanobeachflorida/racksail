package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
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
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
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

	"actual-budget", "adguard-home", "authentik", "autobrr", "bazarr", "beszel", "bookstack", "calibre",
	"calibre-web", "cloudbeaver", "cloudcmd", "cloudflared", "code-server", "collabora", "deluge", "directus",
	"duplicati", "emby", "esphome", "firefly-iii", "freshrss", "frigate", "gitea", "gitlab", "gogs", "gotify",
	"grafana", "grocy", "handbrake", "heimdall", "homarr", "homepage", "homer", "influxdb", "iobroker", "jackett",
	"jenkins", "karakeep", "keycloak", "komga", "lazylibrarian", "librespeed", "lidarr", "linkwarden", "litellm",
	"lm-studio", "maildev", "mailpit", "matomo", "mattermost", "mealie", "medusa", "metabase", "metube", "minecraft",
	"miniflux", "mosquitto", "muximux", "n8n", "node-red", "ntfy", "nzbget", "nzbhydra2", "odoo", "ollama", "ombi",
	"onlyoffice", "open-webui", "openclaw", "openhab", "openspeedtest", "owncloud", "password-pusher", "pgadmin",
	"photoprism", "piwigo", "plantuml", "privatebin", "prometheus", "prowlarr", "qbittorrent", "radarr", "redmine",
	"resilio-sync", "sabnzbd", "searxng", "seerr", "sftpgo", "shaarli", "shlink", "sickchill", "smokeping",
	"snipe-it", "sonarr", "synapse", "tautulli", "tdarr", "teslamate", "transmission", "tvheadend", "unifi",
	"verdaccio", "wallabag", "wikijs", "xwiki", "youtrack", "zigbee2mqtt",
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
	// The server's clock runs as the test does: an app with a long start
	// period, as Paperless-ngx and Immich's server have, is ready at its
	// first passing check, as with Docker, rather than once the period is
	// over.
	h.Env = modulestest.New(t, modulestest.Options{
		Machine:      sim.New(sim.Options{}),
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
				HoldsData: func(ctx context.Context, r *store.Resource) (bool, error) {
					b, ok := backup(svc, r.Kind)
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

// homeNetwork is a container network an installation made.
type homeNetwork = store.Object[containers.NetworkSpec, containers.NetworkStatus]

// networks are the container networks an installation made.
func (h *homeEnv) networks(t *testing.T, inst *homeInstallation) []*homeNetwork {
	t.Helper()
	var out []*homeNetwork
	for _, res := range inst.Spec.Resources {
		if res.Kind != containers.NetworkKind.Name() {
			continue
		}
		n, err := containers.NetworkKind.Get(context.Background(), h.Store, res.ID)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

// engineNetwork is a network as the engine has it.
func (h *homeEnv) engineNetwork(t *testing.T, name string) (system.NetworkInfo, bool) {
	t.Helper()
	nets, err := h.Machine.Backend().Containers.Networks(context.Background(), homeDocker)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(nets, func(n system.NetworkInfo) bool { return n.Name == name })
	if i < 0 {
		return system.NetworkInfo{}, false
	}
	return nets[i], true
}

// ownNetwork checks that an installation's apps, and no others, join the
// network of the name given, which the installation made.
func (h *homeEnv) ownNetwork(t *testing.T, apps map[string]*homeApp, name string) {
	t.Helper()
	var names []string
	for _, app := range apps {
		names = append(names, app.Spec.Name)
		c, _ := h.container(t, app)
		n, err := containers.NetworkKind.Get(context.Background(), h.Store, app.Spec.Network.Network)
		if err != nil || app.Spec.Network.Mode != containers.NetworkCustom || n.Spec.Name != name || n.Status.Phase != store.PhaseReady || c.Network != name {
			t.Errorf("%s joins %+v, and its container %q: %v", app.Spec.Name, app.Spec.Network, c.Network, err)
		}
	}
	slices.Sort(names)
	n, ok := h.engineNetwork(t, name)
	if !ok || n.Driver != "bridge" || !slices.Equal(slices.Sorted(slices.Values(n.Containers)), names) {
		t.Errorf("the network %s is %+v, not a bridge for %v alone", name, n, names)
	}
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

// homeVarsOf is an environment as env prints it, as a map.
func homeVarsOf(env string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(env) {
		k, v, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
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
	if !homeDigest.MatchString(s.Digest) {
		t.Errorf("%s's image %s isn't pinned to a digest: %q", s.Name, s.Image, s.Digest)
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

// homeDigest is an image digest as the apps are pinned to them.
var homeDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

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
	"paperless-broker":        nil,
	"paperless-ngx":           {"data", "media"},
	"audiobookshelf":          {"config", "metadata", "podcasts"},
	"navidrome":               {"data"},
	"plex":                    {"config"},

	"actual-budget":        {"data"},
	"adguard-home":         {"conf", "work"},
	"authentik-postgres":   {"postgres"},
	"authentik":            {"data", "certs", "templates"},
	"autobrr":              {"config"},
	"bazarr":               {"config"},
	"beszel":               {"data"},
	"bookstack-mariadb":    {"mariadb"},
	"bookstack":            {"config"},
	"calibre":              {"config"},
	"calibre-web":          {"config"},
	"cloudbeaver":          {"workspace"},
	"cloudcmd":             {"config"},
	"cloudflared":          nil,
	"code-server":          {"home"},
	"collabora":            nil,
	"deluge":               {"config"},
	"directus":             {"database", "uploads", "extensions"},
	"duplicati":            {"data"},
	"emby":                 {"config"},
	"esphome":              {"config"},
	"firefly-iii-mariadb":  {"mariadb"},
	"firefly-iii":          {"upload"},
	"firefly-iii-jobs":     nil,
	"freshrss":             {"data", "extensions"},
	"frigate":              {"config"},
	"gitea":                {"data"},
	"gitlab":               {"config", "data"},
	"gogs":                 {"data"},
	"gotify":               {"data"},
	"grafana":              {"data"},
	"grocy":                {"config"},
	"handbrake":            {"config"},
	"heimdall":             {"config"},
	"homarr":               {"appdata"},
	"homepage":             {"config"},
	"homer":                {"assets"},
	"influxdb":             {"data", "config"},
	"iobroker":             {"data"},
	"jackett":              {"config"},
	"jenkins":              {"home"},
	"karakeep-meilisearch": {"meilisearch"},
	"karakeep-chrome":      nil,
	"karakeep":             {"data"},
	"keycloak-postgres":    {"postgres"},
	"keycloak":             nil,
	"komga":                {"config"},
	"lazylibrarian":        {"config"},
	"librespeed":           nil,
	"lidarr":               {"config"},
	"linkwarden-postgres":  {"postgres"},
	"linkwarden":           {"data"},
	"litellm-postgres":     {"postgres"},
	"litellm":              nil,
	"lm-studio":            {"config"},
	"maildev":              nil,
	"mailpit":              nil,
	"matomo-mariadb":       {"mariadb"},
	"matomo":               {"html"},
	"mattermost-postgres":  {"postgres"},
	"mattermost":           {"config", "data", "plugins", "client-plugins"},
	"mealie":               {"data"},
	"medusa":               {"config"},
	"metabase-postgres":    {"postgres"},
	"metabase":             nil,
	"metube":               {"state"},
	"minecraft":            {"data"},
	"miniflux-postgres":    {"postgres"},
	"miniflux":             nil,
	"mosquitto":            {"config", "data"},
	"muximux":              {"data"},
	"n8n":                  {"data"},
	"node-red":             {"data"},
	"ntfy":                 {"data"},
	"nzbget":               {"config"},
	"nzbhydra2":            {"config"},
	"odoo-postgres":        {"postgres"},
	"odoo":                 {"config", "data", "addons"},
	"ollama":               nil,
	"ombi":                 {"config"},
	"onlyoffice":           nil,
	"open-webui":           {"data"},
	"openclaw":             {"state", "secrets"},
	"openhab":              {"conf", "userdata", "addons"},
	"openspeedtest":        nil,
	"owncloud-mariadb":     {"mariadb"},
	"owncloud-redis":       nil,
	"owncloud":             {"data"},
	"password-pusher":      {"storage"},
	"pgadmin":              {"data"},
	"photoprism-mariadb":   {"mariadb"},
	"photoprism":           {"storage"},
	"piwigo-mariadb":       {"mariadb"},
	"piwigo":               {"gallery"},
	"plantuml":             nil,
	"privatebin":           {"data"},
	"prometheus":           {"config", "data"},
	"prowlarr":             {"config"},
	"qbittorrent":          {"config"},
	"radarr":               {"config"},
	"redmine-postgres":     {"postgres"},
	"redmine":              {"files"},
	"resilio-sync":         {"config"},
	"sabnzbd":              {"config"},
	"searxng":              {"config"},
	"seerr":                {"config"},
	"sftpgo":               {"data"},
	"shaarli":              {"data"},
	"shlink-postgres":      {"postgres"},
	"shlink":               nil,
	"sickchill":            {"config"},
	"smokeping":            {"config", "data"},
	"snipe-it-mariadb":     {"mariadb"},
	"snipe-it":             {"data"},
	"sonarr":               {"config"},
	"synapse-postgres":     {"postgres"},
	"synapse":              {"data"},
	"tautulli":             {"config"},
	"tdarr":                {"server", "configs"},
	"teslamate-postgres":   {"postgres"},
	"teslamate":            nil,
	"teslamate-grafana":    {"data"},
	"transmission":         {"config"},
	"tvheadend":            {"config"},
	"unifi-mongodb":        {"mongodb"},
	"unifi":                {"config"},
	"verdaccio":            {"storage", "conf"},
	"wallabag":             {"data", "images"},
	"wikijs-postgres":      {"postgres"},
	"wikijs":               {"content"},
	"xwiki-postgres":       {"postgres"},
	"xwiki":                {"data"},
	"youtrack":             {"data", "conf", "backups"},
	"zigbee2mqtt":          {"data"},
}

// homeNeeded are the apps, by name, that hold nothing worth keeping but
// that an app that does can't do without, which its recipe says it
// depends on, so they stay with it when it is kept: Paperless-ngx hands
// its work to its broker, Karakeep takes pictures of pages with its
// browser, and ownCloud locks files in its Valkey, which they reach by
// their host names.
var homeNeeded = map[string]bool{"paperless-broker": true, "karakeep-chrome": true, "owncloud-redis": true}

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
		// The server finds the others by their names on a network the four
		// of them join and no other app does, as Valkey takes jobs from
		// anyone who reaches it.
		h.ownNetwork(t, apps, "immich")
		for _, name := range []string{vars["DB_HOSTNAME"], vars["REDIS_HOSTNAME"], strings.TrimSuffix(strings.TrimPrefix(vars["IMMICH_MACHINE_LEARNING_URL"], "http://"), ":3003")} {
			i := slices.IndexFunc(slices.Collect(maps.Values(apps)), func(a *homeApp) bool { return a.Spec.Name == name })
			if i < 0 {
				t.Errorf("Immich's server looks for %q, which isn't one of its apps", name)
			}
		}
		if m, ok := homeMount(c, "/data"); !ok || m.ReadOnly || m.Source != h.shares["share_02szac8ffs7a5dwdz0t7bmjvfr"] {
			t.Errorf("Immich keeps its library at %+v", m)
		}
		homeImmichBackups(t, h, c)
		if !server.Spec.GPU || dbc.ShmSizeBytes != 128<<20 {
			t.Errorf("Immich's server GPU %v, its database's /dev/shm %d", server.Spec.GPU, dbc.ShmSizeBytes)
		}
		// An upgrade migrates the database before the server answers, which
		// its health check waits for.
		if c.Health == nil || c.Health.StartPeriod != 900*time.Second {
			t.Errorf("Immich's server counts failed health checks from the start: %+v", c.Health)
		}
		homeValkey(t, h, apps["redis"], "redis-cli")
		homeImmichServer(t, server, c)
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
		// The admin token was given as an Argon2 PHC string, which reaches
		// Vaultwarden as it is, so it never holds the token itself.
		if vars["DOMAIN"] != "https://vault.example.test" || vars["SIGNUPS_ALLOWED"] != "false" || vars["ADMIN_TOKEN"] != homeAdminTokenHash {
			t.Errorf("Vaultwarden's variables %v", vars)
		}
		// Sign-ins are told apart by the address the edge says they came
		// from, rather than all coming from the edge.
		if vars["IP_HEADER"] != "X-Forwarded-For" {
			t.Errorf("Vaultwarden reads who connected from %q", vars["IP_HEADER"])
		}
	},
	"syncthing": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		app := apps["app"]
		c, _ := h.container(t, app)
		vars := homeVars(c)
		if c.Hostname != "home-server" || app.Spec.Web.Access != containers.AccessPanel {
			t.Errorf("Syncthing is %q and opens to %s", c.Hostname, app.Spec.Web.Access)
		}
		if m, ok := homeMount(c, "/var/syncthing/Sync"); !ok || m.ReadOnly {
			t.Errorf("Syncthing syncs into %+v", m)
		}
		// Its web interface has no password at first, so no other app
		// reaches it.
		h.ownNetwork(t, apps, "syncthing")
		// It runs as the image's own user in the shares' group, which the
		// image's entrypoint is given, and what it writes in the share the
		// share's users may change.
		if _, set := vars["PUID"]; set || vars["UMASK"] != "002" || !slices.Equal(c.Command, []string{"/bin/entrypoint.sh", "/bin/syncthing"}) {
			t.Errorf("Syncthing runs as %q with the umask %q, started by %q", vars["PUID"], vars["UMASK"], c.Command)
		}
		homeGroup(t, c, homeSharePath(t, app), "PGID")
	},
	"paperless-ngx": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		app := apps["app"]
		c, _ := h.container(t, app)
		vars := homeVars(c)
		if vars["PAPERLESS_SECRET_KEY"] != "9f3c1e7a5b2d8e4f6a0c3b5d7e9f1a2c4e6b8d0f" || vars["PAPERLESS_ADMIN_PASSWORD"] != "correct-horse-battery" ||
			vars["PAPERLESS_ADMIN_USER"] != "admin" {
			t.Errorf("Paperless's variables %v", vars)
		}
		// It runs as the image's own user, in the shares' group.
		if _, set := vars["USERMAP_UID"]; set {
			t.Errorf("Paperless runs as %q", vars["USERMAP_UID"])
		}
		broker := strings.TrimSuffix(strings.TrimPrefix(vars["PAPERLESS_REDIS"], "redis://"), ":6379")
		if apps["broker"] == nil || apps["broker"].Spec.Name != broker {
			t.Errorf("Paperless hands its work to %q", vars["PAPERLESS_REDIS"])
		}
		if m, ok := homeMount(c, "/usr/src/paperless/consume"); !ok || m.ReadOnly || m.Source != h.shares["share_052d6xep82czfg5thpw6qzp4n0"] {
			t.Errorf("Paperless takes documents in from %+v", m)
		}
		// The broker takes tasks from anyone who reaches it, so only
		// Paperless does.
		h.ownNetwork(t, apps, "paperless-ngx")
		homeValkey(t, h, apps["broker"], "valkey-cli")
		// The first start installs OCR languages, and an upgrade migrates
		// the database, before Paperless answers, which its health check
		// waits for.
		if c.Health == nil || c.Health.StartPeriod != 900*time.Second {
			t.Errorf("Paperless counts failed health checks from the start: %+v", c.Health)
		}
		// OCR reads the languages given, and Paperless starts from the
		// image's own /init in the shares' group, with the Tesseract
		// languages it installs named from them, as Debian's packages are.
		if vars["PAPERLESS_OCR_LANGUAGE"] != "deu+por+chi_sim" {
			t.Errorf("Paperless reads %q", vars["PAPERLESS_OCR_LANGUAGE"])
		}
		if !slices.Equal(c.Command, []string{"/init"}) {
			t.Fatalf("Paperless starts with %q %q", c.Entrypoint, c.Command)
		}
		consume := homeSharePath(t, app)
		homeGroup(t, c, consume, "USERMAP_GID", "PAPERLESS_OCR_LANGUAGE=eng")
		for ocr, want := range map[string]string{
			vars["PAPERLESS_OCR_LANGUAGE"]: "deu por chi-sim",
			"eng":                          "eng",
			"chi_tra_vert+deu_latf+eng":    "chi-tra-vert deu-latf eng",
		} {
			env, ok, err := homeStart(t, c, consume, "PAPERLESS_OCR_LANGUAGE="+ocr)
			if !ok {
				return
			}
			if err != nil {
				t.Fatalf("Paperless's entrypoint: %v", err)
			}
			if got := env["PAPERLESS_OCR_LANGUAGES"]; got != want {
				t.Errorf("for OCR in %q Paperless installs %q, not %q", ocr, got, want)
			}
		}
	},
	"audiobookshelf": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		app := apps["app"]
		c, _ := h.container(t, app)
		if m, ok := homeMount(c, "/audiobooks"); !ok || m.ReadOnly {
			t.Errorf("Audiobookshelf finds its books at %+v", m)
		}
		// Its own user listens on the port the edge reaches, which its
		// health check asks too.
		port := fmt.Sprint(app.Spec.Web.Port)
		if v := homeVars(c)["PORT"]; v != port {
			t.Errorf("Audiobookshelf listens on %q, and the edge reaches it on %s", v, port)
		}
		url := "http://127.0.0.1:" + port + app.Spec.Web.HealthPath
		if passed, ok := homeHealthCheck(t, c, map[string]string{"wget": "[ \"$*\" = " + homeQuote("-q --spider "+url) + " ]\n"}); ok && !passed {
			t.Errorf("Audiobookshelf's health check %q doesn't ask %s", c.Health.Test, url)
		}
		// Its first start as its own user goes through the whole share, and
		// an upgrade migrates the database, before it answers, which its
		// health check waits for.
		if c.Health.StartPeriod != 600*time.Second {
			t.Errorf("Audiobookshelf counts failed health checks after %v", c.Health.StartPeriod)
		}
		homeAudiobookshelf(t, app, c)
	},
	"navidrome": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		c, _ := h.container(t, apps["app"])
		if m, ok := homeMount(c, "/music"); !ok || !m.ReadOnly {
			t.Errorf("Navidrome reads the music share as %+v", m)
		}
		// It trusts the engine's gateway, which the edge reaches it from,
		// for the client's address, read from the routes as it starts
		// rather than set beforehand, and doesn't start without it.
		vars := homeVars(c)
		if v, set := vars["ND_EXTAUTH_TRUSTEDSOURCES"]; set || !slices.Equal(c.Command, []string{"/app/navidrome"}) {
			t.Errorf("Navidrome is given the trusted sources %q, started by %q", v, c.Command)
		}
		link := "172.18.0.0/16 dev eth0 scope link  src 172.18.0.5\n"
		for routes, want := range map[string]string{"default via 172.18.0.1 dev eth0 \n" + link: "172.18.0.1/32", link: ""} {
			ip := "[ \"$*\" = route ] || exit 1\nprintf '%s' '" + routes + "'\n"
			env, ok, err := homeRun(t, c, map[string]string{"ip": ip}, []string{"awk"})
			if !ok {
				break
			}
			switch {
			case want == "" && err == nil:
				t.Errorf("Navidrome starts without a gateway, trusting %q", env["ND_EXTAUTH_TRUSTEDSOURCES"])
			case want != "" && (err != nil || env["ND_EXTAUTH_TRUSTEDSOURCES"] != want):
				t.Errorf("with the routes %q Navidrome trusts %q, not %s: %v", routes, env["ND_EXTAUTH_TRUSTEDSOURCES"], want, err)
			}
		}
		// What a trusted source says in the header Navidrome takes users
		// from signs them in, so it is one no request can carry.
		homeNoRequestCarries(t, vars["ND_EXTAUTH_USERHEADER"])
	},
	"plex": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		app := apps["app"]
		c, _ := h.container(t, app)
		vars := homeVars(c)
		if vars["PLEX_CLAIM"] != "" || vars["ADVERTISE_IP"] != "" || !app.Spec.GPU {
			t.Errorf("Plex's variables %v, GPU %v", vars, app.Spec.GPU)
		}
		if m, ok := homeMount(c, "/data"); !ok || !m.ReadOnly {
			t.Errorf("Plex reads the media share as %+v", m)
		}
		// It runs as the image's own user, in the shares' group, which the
		// image's /init is given.
		if _, set := vars["PLEX_UID"]; set || !slices.Equal(c.Command, []string{"/init"}) {
			t.Errorf("Plex runs as %q, started by %q", vars["PLEX_UID"], c.Command)
		}
		homeGroup(t, c, homeSharePath(t, app), "PLEX_GID")
	},
	"owncloud": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		c, _ := h.container(t, apps["app"])
		vars := homeVars(c)
		// Without a password, the image makes the administrator admin with
		// the password admin, and without a domain it answers only to
		// localhost.
		if vars["OWNCLOUD_ADMIN_USERNAME"] != "admin" || vars["OWNCLOUD_ADMIN_PASSWORD"] != "Lanterns7Harbour" || vars["OWNCLOUD_DOMAIN"] != "cloud.example.test" {
			t.Errorf("ownCloud's administrator is %q with the password %q, at %q", vars["OWNCLOUD_ADMIN_USERNAME"], vars["OWNCLOUD_ADMIN_PASSWORD"], vars["OWNCLOUD_DOMAIN"])
		}
		homeValkey(t, h, apps["redis"], "valkey-cli")
	},
	"keycloak": func(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
		c, _ := h.container(t, apps["app"])
		vars := homeVars(c)
		// Without the first two, the image makes no administrator, and
		// without an address it doesn't start.
		if vars["KC_BOOTSTRAP_ADMIN_USERNAME"] != "admin" || vars["KC_BOOTSTRAP_ADMIN_PASSWORD"] != "Lanterns7Harbour" || vars["KC_HOSTNAME"] != "https://login.example.test" {
			t.Errorf("Keycloak's administrator is %q with the password %q, at %q", vars["KC_BOOTSTRAP_ADMIN_USERNAME"], vars["KC_BOOTSTRAP_ADMIN_PASSWORD"], vars["KC_HOSTNAME"])
		}
		// The image has Java take most of the memory it finds, which
		// without a limit is the server's.
		if c.MemoryBytes != 2048<<20 {
			t.Errorf("Keycloak may use %d bytes of memory", c.MemoryBytes)
		}
	},
	"adguard-home": homeAdGuard,
	"firefly-iii":  homeFireflyJobs,
}

// homeShareGID is the number of the shares' group on the server the apps'
// containers are started for here.
const homeShareGID = "1990"

// homeSharePath is where an app mounts its share.
func homeSharePath(t *testing.T, app *homeApp) string {
	t.Helper()
	i := slices.IndexFunc(app.Spec.Volumes, func(v containers.AppVolume) bool { return v.Type == containers.VolumeShare })
	if i < 0 {
		t.Fatalf("%s mounts no share", app.Spec.Name)
	}
	return app.Spec.Volumes[i].Path
}

// homeStart runs the shell an app's container starts with on this
// machine, as homeRun does, with a stat that gives the shares' group of
// the share mounted at share alone.
func homeStart(t *testing.T, c system.ContainerSpec, share string, vars ...string) (env map[string]string, ok bool, err error) {
	t.Helper()
	return homeRun(t, c, map[string]string{"stat": homeStat(map[string]string{"-c %g " + share: homeShareGID})}, []string{"tr"}, vars...)
}

// homeRun runs the shell an app's container starts with on this machine,
// as the container does, with env in place of what the shell ends by
// running, and returns the environment env ran with. The shell finds the
// stand-ins given and the programs named in real, besides env, and
// nothing else, as homeBin has them; ok is false on a machine without
// them.
func homeRun(t *testing.T, c system.ContainerSpec, fakes map[string]string, real []string, vars ...string) (env map[string]string, ok bool, err error) {
	t.Helper()
	return homeRunWith(t, c, []string{"env"}, fakes, real, vars...)
}

// homeRunWith runs the shell an app's container starts with as homeRun
// does, with command in place of what the shell ends by running, such as
// the container's own command with homeImage standing in for the program
// it starts; command prints the environment it runs with, as env does,
// and that environment is returned.
func homeRunWith(t *testing.T, c system.ContainerSpec, command []string, fakes map[string]string, real []string, vars ...string) (env map[string]string, ok bool, err error) {
	t.Helper()
	if len(c.Entrypoint) != 4 || c.Entrypoint[0] != "/bin/sh" || c.Entrypoint[1] != "-c" {
		t.Fatalf("%s starts with %q", c.Name, c.Entrypoint)
	}
	bin, ok := homeBin(t, fakes, append([]string{"env"}, real...)...)
	if !ok {
		return nil, false, nil
	}
	cmd := exec.Command(c.Entrypoint[0], slices.Concat(c.Entrypoint[1:], command)...)
	cmd.Env = append([]string{"PATH=" + bin}, vars...)
	out, err := cmd.Output()
	if err != nil {
		return nil, true, err
	}
	return homeVarsOf(string(out)), true, nil
}

// homeStat is a stand-in for stat that answers each of the argument lists
// given, such as "-c %g /data", with its answer, and fails for any other.
func homeStat(answers map[string]string) string {
	var b strings.Builder
	b.WriteString("case \"$*\" in\n")
	for _, args := range slices.Sorted(maps.Keys(answers)) {
		fmt.Fprintf(&b, "%q) echo %s ;;\n", args, answers[args])
	}
	b.WriteString("*) exit 1 ;;\nesac\n")
	return b.String()
}

// homeGroup checks that an app's container gives its image the variable
// named, with the group of the share mounted at share, read as the
// container starts rather than set beforehand, and doesn't start the
// image when the group can't be read.
func homeGroup(t *testing.T, c system.ContainerSpec, share, variable string, vars ...string) {
	t.Helper()
	if v, set := homeVars(c)[variable]; set {
		t.Errorf("%s's container is given %s=%q", c.Name, variable, v)
	}
	env, ok, err := homeStart(t, c, share, vars...)
	if !ok {
		return
	}
	if err != nil || env[variable] != homeShareGID {
		t.Errorf("%s starts with %s=%q, not the group %s of the share at %s: %v", c.Name, variable, env[variable], homeShareGID, share, err)
	}
	if _, _, err := homeStart(t, c, "/elsewhere", vars...); err == nil {
		t.Errorf("%s starts without the group of the share at %s", c.Name, share)
	}
}

// homeBin is a directory holding stand-ins for the programs a container
// runs, each a shell script, and links to the programs named in real on
// this machine, to be the whole of a PATH: a shell line run with it can
// run nothing else, so nothing it does reaches this machine unasked. ok
// is false on a machine without the shell or one of those programs.
func homeBin(t *testing.T, fakes map[string]string, real ...string) (bin string, ok bool) {
	t.Helper()
	for _, name := range append([]string{"/bin/sh"}, real...) {
		if _, err := exec.LookPath(name); err != nil {
			t.Logf("what needs %s isn't run on this machine", name)
			return "", false
		}
	}
	bin = t.TempDir()
	for name, script := range fakes {
		homeScript(t, bin, name, script)
	}
	for _, name := range real {
		p, _ := exec.LookPath(name)
		if err := os.Symlink(p, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	return bin, true
}

// homeScript writes one of those stand-ins, a script of the shell's.
func homeScript(t *testing.T, bin, name, script string) {
	t.Helper()
	homeProgram(t, filepath.Join(bin, name), "#!/bin/sh\n"+script)
}

// homeProgram writes a file that is run, at a moment when no other test
// is starting a program: a process being started holds open what this one
// has open until its program runs, and Linux runs no file that anyone has
// open for writing.
func homeProgram(t *testing.T, file, text string) {
	t.Helper()
	syscall.ForkLock.RLock()
	err := os.WriteFile(file, []byte(text), 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
}

// homeHealthCheck runs a container's shell health check on this machine,
// with stand-ins for what it runs, and reports whether it passes; ok is
// false on a machine without what it needs.
func homeHealthCheck(t *testing.T, c system.ContainerSpec, fakes map[string]string, real ...string) (passed, ok bool) {
	t.Helper()
	if c.Health == nil || len(c.Health.Test) != 2 || c.Health.Test[0] != "CMD-SHELL" {
		t.Fatalf("%s's health check is %+v, not a shell line", c.Name, c.Health)
	}
	bin, ok := homeBin(t, fakes, real...)
	if !ok {
		return false, false
	}
	cmd := exec.Command("/bin/sh", "-c", c.Health.Test[1])
	cmd.Env = []string{"PATH=" + bin}
	return cmd.Run() == nil, true
}

// homeValkey checks that a Valkey's health check passes once the server
// answers PONG, and not while it answers with an error, such as LOADING
// as it loads its data, which its client prints with a zero exit status,
// nor when the client can't reach it.
func homeValkey(t *testing.T, h *homeEnv, app *homeApp, client string) {
	t.Helper()
	c, _ := h.container(t, app)
	for _, answer := range []struct {
		script  string
		healthy bool
	}{
		{"echo PONG", true},
		{"echo 'LOADING Valkey is loading the dataset in memory'", false},
		{"echo 'MASTERDOWN Link with MASTER is down and replica-serve-stale-data is set to no'", false},
		{"echo 'Could not connect to Valkey at 127.0.0.1:6379: Connection refused' >&2; exit 1", false},
	} {
		passed, ok := homeHealthCheck(t, c, map[string]string{client: "[ \"$*\" = ping ] || exit 2\n" + answer.script + "\n"}, "grep")
		if !ok {
			return
		}
		if passed != answer.healthy {
			t.Errorf("%s's health check passes: %v, when %s does: %s", app.Spec.Name, passed, client, answer.script)
		}
	}
}

// homeNoRequestCarries checks that no request can carry a header of the
// name given: an HTTP server, such as Go's that Navidrome and the edge
// are built on, refuses a request with it, while it takes one with a
// header of an ordinary name.
func homeNoRequestCarries(t *testing.T, name string) {
	t.Helper()
	if name == "" {
		t.Error("no header is named")
		return
	}
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	for header, want := range map[string]int{name: http.StatusBadRequest, "Remote-User": http.StatusOK} {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: app.test\r\n%s: admin\r\nConnection: close\r\n\r\n", header)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		conn.Close()
		if resp.StatusCode != want {
			t.Errorf("a request with the header %q was answered %d, not %d", header, resp.StatusCode, want)
		}
	}
}

// homeImmichServer checks that Immich's server starts from the image's
// own command as the image's user 1000 rather than as root: in the shares'
// group, read from the share as it starts, with the groups the engine
// gives the container besides, such as the graphics', the umask 002 that
// lets the share's users change what it writes, and /tmp for a home.
// While anything at the top of the share is root's, as the thumbnails'
// and transcodes' volumes mounted there are when made, everything root
// owns in it is given to that user first, made writable by the group but
// for links, whose targets that would change; it doesn't start when the
// share's group can't be read.
func homeImmichServer(t *testing.T, server *homeApp, c system.ContainerSpec) {
	t.Helper()
	if c.User != "" || !slices.Equal(c.Command, []string{"tini", "--", "/bin/bash", "-c", "start.sh"}) {
		t.Fatalf("Immich's server starts as %q with %q", c.User, c.Command)
	}
	// Its volumes are mounted in the share, where what it gives its user
	// reaches them.
	for _, v := range server.Spec.Volumes {
		if v.Type == containers.VolumeData && !strings.HasPrefix(v.Path, "/data/") {
			t.Errorf("Immich's server mounts its volume %s at %s, out of its share", v.Name, v.Path)
		}
	}
	top := "/data -mindepth 1 -maxdepth 1 -user 0"
	given := []string{
		"/data -mindepth 1 -user 0 ! -type l -exec chmod g+w {} +",
		"/data -mindepth 1 -user 0 -exec chown -h 1000:" + homeShareGID + " {} +",
	}
	fakes := func(share, log string, answers map[string]string) map[string]string {
		return map[string]string{
			"stat": homeStat(map[string]string{"-c %g " + share: homeShareGID}),
			// Root's own group, those the engine adds for the graphics and
			// the shares', which the server is given once.
			"id":      "[ \"$*\" = -G ] || exit 1\necho 0 44 " + homeShareGID + " 993\n",
			"find":    homeRecorder(log, answers),
			"setpriv": homeSetpriv,
			"tini":    homeImage,
		}
	}
	for _, start := range []struct {
		rooted string
		want   []string
	}{
		{"/data/thumbs\n/data/upload", append([]string{top}, given...)},
		{"", []string{top}},
	} {
		log := filepath.Join(t.TempDir(), "find")
		answers := map[string]string{}
		if start.rooted != "" {
			answers[top] = start.rooted
		}
		env, ok, err := homeRunWith(t, c, c.Command, fakes("/data", log, answers), nil)
		if !ok {
			return
		}
		if err != nil {
			t.Fatalf("Immich's server doesn't start: %v", err)
		}
		if got := homeLines(t, log); !slices.Equal(got, start.want) {
			t.Errorf("with %q of root's at the top of its share, Immich's server has find do %q, not %q", start.rooted, got, start.want)
		}
		want := "--reuid=1000 --regid=" + homeShareGID + " --groups=" + homeShareGID + ",44,993 -- tini -- /bin/bash -c start.sh"
		if env["SETPRIV"] != want || strings.TrimLeft(env["UMASK"], "0") != "2" || env["HOME"] != "/tmp" || env["IMAGE"] != "-- /bin/bash -c start.sh" {
			t.Errorf("Immich's server starts by setpriv %q with the umask %q and the home %q, the image's program given %q", env["SETPRIV"], env["UMASK"], env["HOME"], env["IMAGE"])
		}
	}
	log := filepath.Join(t.TempDir(), "find")
	if env, ok, err := homeRunWith(t, c, c.Command, fakes("/elsewhere", log, nil), nil); ok && err == nil {
		t.Errorf("Immich's server starts without the group of its share, by setpriv %q", env["SETPRIV"])
	}
}

// homeNodeUser is the node user of the images built on Node's Alpine
// image, as Audiobookshelf's is, and homeNodePasswd their users file.
const (
	homeNodeUser   = "node:x:1000:1000:Linux User,,,:/home/node:/bin/sh\n"
	homeNodePasswd = "root:x:0:0:root:/root:/bin/sh\n" +
		"daemon:x:2:2:daemon:/sbin:/sbin/nologin\n" +
		"nobody:x:65534:65534:nobody:/:/sbin/nologin\n" +
		homeNodeUser
)

// homeAudiobookshelf checks that Audiobookshelf starts from the image's
// own command as the image's node user rather than as root: given the
// shares' group, read from the share as it starts, for its own in the
// image's users file, and with the umask 002 that lets the share's users
// change what it writes. Each of its data's directories still root's is
// given to that user first, and while its settings' is, as on its first
// start, so is everything root owns in the share, made writable by the
// group but for links; it doesn't start when the share's group can't be
// read, nor without a node user to run as.
func homeAudiobookshelf(t *testing.T, app *homeApp, c system.ContainerSpec) {
	t.Helper()
	if c.User != "" || !slices.Equal(c.Command, []string{"tini", "--", "node", "dist-server/index.js"}) {
		t.Fatalf("Audiobookshelf starts as %q with %q", c.User, c.Command)
	}
	sed, err := exec.LookPath("sed")
	if err != nil {
		t.Log("what needs sed isn't run on this machine")
		return
	}
	// Every data volume's directory is root's when made, and those kept out
	// of backups are made again when the rest is restored.
	var volumes, remade []string
	for _, v := range app.Spec.Volumes {
		if v.Type == containers.VolumeData {
			volumes = append(volumes, v.Path)
			if v.Exclude {
				remade = append(remade, v.Path)
			}
		}
	}
	if len(remade) == 0 {
		t.Fatal("Audiobookshelf keeps every volume in its backups")
	}
	chown := func(dirs ...string) []string {
		var out []string
		for _, d := range dirs {
			out = append(out, d+" -user 0 -exec chown -h 1000:"+homeShareGID+" {} +")
		}
		return out
	}
	share := []string{
		"/audiobooks -mindepth 1 -user 0 ! -type l -exec chmod g+w {} +",
		"/audiobooks -mindepth 1 -user 0 -exec chown -h 1000:" + homeShareGID + " {} +",
	}
	given := strings.Replace(homeNodePasswd, homeNodeUser, strings.Replace(homeNodeUser, ":1000:1000:", ":1000:"+homeShareGID+":", 1), 1)
	// start runs the shell the container starts with, the share's group
	// read from the share mounted where it is, the image's users file
	// passwd and the data's directories rooted root's, and returns the
	// environment the image's program runs with, what find was asked to do
	// and the users file afterwards.
	start := func(mounted, passwd string, rooted []string) (env map[string]string, finds []string, after string, ok bool, err error) {
		dir := t.TempDir()
		users, log := filepath.Join(dir, "passwd"), filepath.Join(dir, "find")
		if err := os.WriteFile(users, []byte(passwd), 0o644); err != nil {
			t.Fatal(err)
		}
		answers := map[string]string{"-c %g " + mounted: homeShareGID}
		for _, v := range volumes {
			owner := "1000"
			if slices.Contains(rooted, v) {
				owner = "0"
			}
			answers["-c %u "+v] = owner
		}
		env, ok, err = homeRunWith(t, c, c.Command, map[string]string{
			"stat": homeStat(answers),
			"sed":  homeSed(sed, users),
			"id":   homeID(sed, users),
			"find": homeRecorder(log, nil),
			"su":   homeSu,
			"tini": homeImage,
		}, nil)
		raw, rerr := os.ReadFile(users)
		if rerr != nil {
			t.Fatal(rerr)
		}
		return env, homeLines(t, log), string(raw), ok, err
	}
	for _, s := range []struct {
		name   string
		passwd string
		rooted []string
		want   []string
	}{
		{"its first start", homeNodePasswd, volumes, slices.Concat(share, chown(volumes...))},
		{"a start again", given, nil, nil},
		{"a start after its data is restored", homeNodePasswd, remade, chown(remade...)},
	} {
		env, finds, after, ok, err := start("/audiobooks", s.passwd, s.rooted)
		if !ok {
			return
		}
		if err != nil {
			t.Fatalf("on %s Audiobookshelf doesn't start: %v", s.name, err)
		}
		if !slices.Equal(finds, s.want) {
			t.Errorf("on %s Audiobookshelf has find do %q, not %q", s.name, finds, s.want)
		}
		if after != given {
			t.Errorf("on %s Audiobookshelf leaves the users file as\n%s", s.name, after)
		}
		if env["SU_USER"] != "node" || strings.TrimLeft(env["UMASK"], "0") != "2" || env["IMAGE"] != "-- node dist-server/index.js" {
			t.Errorf("on %s Audiobookshelf starts as %q with the umask %q, the image's program given %q", s.name, env["SU_USER"], env["UMASK"], env["IMAGE"])
		}
	}
	if env, _, _, ok, err := start("/elsewhere", homeNodePasswd, nil); ok && err == nil {
		t.Errorf("Audiobookshelf starts without the group of its share, as %q", env["SU_USER"])
	}
	if env, _, _, ok, err := start("/audiobooks", strings.TrimSuffix(homeNodePasswd, homeNodeUser), nil); ok && err == nil {
		t.Errorf("Audiobookshelf starts without a node user, as %q", env["SU_USER"])
	}
}

// homeImage is a stand-in for the program an image starts, which notes
// the arguments it is given in IMAGE and prints the environment it runs
// with.
const homeImage = "IMAGE=\"$*\"\nexport IMAGE\nexec env\n"

// homeSetpriv is a stand-in for util-linux's setpriv, which notes the
// arguments it is given in SETPRIV and the umask it runs with in UMASK,
// and runs what follows its options, after --.
const homeSetpriv = `SETPRIV="$*"
UMASK=$(umask)
export SETPRIV UMASK
while [ $# -gt 0 ] && [ "$1" != -- ]; do
	shift
done
[ $# -gt 0 ] || exit 3
shift
exec "$@"
`

// homeSu is a stand-in for BusyBox's su as root runs it, which notes the
// user it is given in SU_USER and the umask it runs with in UMASK. Its
// options, -s and -c, are taken wherever they are up to --, as musl's
// getopt_long finds them, and what is left is the user and the arguments
// the shell runs the command with: a -- of the command's own is taken as
// the end of su's options unless one comes before.
const homeSu = `shell=/bin/sh
command=
n=$#
while [ "$n" -gt 0 ]; do
	case $1 in
	-s | -c)
		[ "$n" -ge 2 ] || exit 3
		if [ "$1" = -s ]; then shell=$2; else command=$2; fi
		shift 2
		n=$((n - 2))
		;;
	--)
		shift
		n=$((n - 1))
		break
		;;
	-*) exit 3 ;;
	*)
		set -- "$@" "$1"
		shift
		n=$((n - 1))
		;;
	esac
done
while [ "$n" -gt 0 ]; do
	set -- "$@" "$1"
	shift
	n=$((n - 1))
done
[ $# -gt 0 ] && [ "$shell" = /bin/sh ] || exit 3
SU_USER=$1
UMASK=$(umask)
export SU_USER UMASK
shift
exec /bin/sh -c "$command" "$@"
`

// homeSed is a stand-in for sed -i on /etc/passwd, which applies the
// expression it is given to the file passwd in its place, with the sed
// on this machine at sed.
func homeSed(sed, passwd string) string {
	return fmt.Sprintf(`[ $# = 3 ] && [ "$1" = -i ] && [ "$3" = /etc/passwd ] || exit 3
out=$(%[1]s "$2" %[2]s) || exit 3
printf '%%s\n' "$out" > %[2]s
`, homeQuote(sed), homeQuote(passwd))
}

// homeID is a stand-in for id -g, which answers with the group the file
// passwd gives the user named, read with the sed on this machine at sed,
// and fails for a user the file hasn't.
func homeID(sed, passwd string) string {
	return fmt.Sprintf(`[ $# = 2 ] && [ "$1" = -g ] || exit 3
gid=$(%[1]s -n "s/^$2:[^:]*:[0-9]*:\([0-9]*\):.*/\1/p" %[2]s)
[ -n "$gid" ] || exit 1
echo "$gid"
`, homeQuote(sed), homeQuote(passwd))
}

// homeRecorder is a stand-in that notes each argument list it is run
// with as a line of the file log, and prints the answer given for that
// list, if any.
func homeRecorder(log string, answers map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "printf '%%s\\n' \"$*\" >> %s\n", homeQuote(log))
	b.WriteString("case \"$*\" in\n")
	for _, args := range slices.Sorted(maps.Keys(answers)) {
		fmt.Fprintf(&b, "%s) printf '%%s\\n' %s ;;\n", homeQuote(args), homeQuote(answers[args]))
	}
	b.WriteString("esac\n")
	return b.String()
}

// homeLines are the argument lists a stand-in from homeRecorder noted in
// log, none when it wasn't run.
func homeLines(t *testing.T, log string) []string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// homeQuote quotes s as one word of the shell's.
func homeQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// homeMore are the inputs given besides each install test's, or instead of
// them: the GPU for the apps that work with it, and no domain for two of
// them, as a form left empty sends it, so they are served at a temporary
// name under the server's.
var homeMore = map[string]map[string]any{
	"jellyfin":  {"gpu": true},
	"immich":    {"gpu": true},
	"plex":      {"gpu": true},
	"emby":      {"gpu": true},
	"frigate":   {"gpu": true},
	"handbrake": {"gpu": true},
	"lm-studio": {"gpu": true},
	"ollama":    {"gpu": true},
	"tdarr":     {"gpu": true},
	"syncthing": {"domain": ""},
	"navidrome": {"domain": ""},
	// Two languages beyond the five Paperless comes with, one of them with
	// a script.
	"paperless-ngx": {"ocrLanguage": "deu+por+chi_sim"},
	"vaultwarden":   {"adminToken": homeAdminTokenHash},
	// Two DNS servers answer on port 53 of the same server, each on an
	// address of its own.
	"pihole":       {"address": "192.168.1.10"},
	"adguard-home": {"address": "192.168.1.11"},
}

// homeLicenses are the apps that aren't open source, whose license the
// panel shows before it installs them. Those free to use either hold
// something in their image that isn't open source, such as UnRAR, or have a
// license with limits of its own, such as on offering the app to others.
var homeLicenses = map[string]recipes.LicenseClass{
	"authentik":     recipes.FreeToUse,
	"bazarr":        recipes.FreeToUse,
	"calibre-web":   recipes.FreeToUse,
	"collabora":     recipes.FreeToUse,
	"deluge":        recipes.FreeToUse,
	"directus":      recipes.FreeToUse,
	"duplicati":     recipes.FreeToUse,
	"handbrake":     recipes.FreeToUse,
	"karakeep":      recipes.FreeToUse,
	"lazylibrarian": recipes.FreeToUse,
	"litellm":       recipes.FreeToUse,
	"medusa":        recipes.FreeToUse,
	"n8n":           recipes.FreeToUse,
	"nzbget":        recipes.FreeToUse,
	"open-webui":    recipes.FreeToUse,
	"owncloud":      recipes.FreeToUse,
	"sabnzbd":       recipes.FreeToUse,
	"sickchill":     recipes.FreeToUse,
	"transmission":  recipes.FreeToUse,
	"emby":          recipes.Proprietary,
	"lm-studio":     recipes.Proprietary,
	"minecraft":     recipes.Proprietary,
	"plex":          recipes.Proprietary,
	"resilio-sync":  recipes.Proprietary,
	"tdarr":         recipes.Proprietary,
	"unifi":         recipes.Proprietary,
	"youtrack":      recipes.Proprietary,
}

// homeLicense is the class of an app's license.
func homeLicense(id string) recipes.LicenseClass {
	if class, ok := homeLicenses[id]; ok {
		return class
	}
	return recipes.OpenSource
}

// homeAdminTokenHash is an Argon2 PHC string of an admin token, as
// `vaultwarden hash` makes them, which Vaultwarden takes in place of the
// token.
const homeAdminTokenHash = "$argon2id$v=19$m=65540,t=3,p=4$bm90LWEtcmVhbC1zYWx0LWF0LWFsbA$Wq3HcdTjyM9L1dV8oQ5o2dAb8f0rCj1oZ2mR4tYx6uE"

// homeDomains are the apps, by name, served somewhere else than at the
// domain their recipe asks for first, with the input that names it:
// TeslaMate's dashboards have an address of their own.
var homeDomains = map[string]string{"teslamate-grafana": "dashboardsDomain"}

// host is where one of an item's apps is served, as its install test and
// homeMore say.
func (h *homeEnv) host(t *testing.T, id string, app *homeApp) string {
	t.Helper()
	input := "domain"
	if other, ok := homeDomains[app.Spec.Name]; ok {
		input = other
	}
	host, _ := h.recipe(t, id).Tests.Inputs[input].(string)
	if d, ok := homeMore[id][input]; ok {
		host = d.(string)
	}
	return host
}

// homeRelease is the release an image's tag names, whose tags some
// projects prefix with a v, Firefly III with more, and XWiki follows with
// the database and the server it comes with.
func homeRelease(tag string) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(tag, "version-"), "v"), "-postgres-tomcat")
}

func TestHomeServerAppsInstallAndUninstall(t *testing.T) {
	if testing.Short() {
		t.Skip("installs every app for home servers on a simulated server")
	}
	h := newHomeEnv(t)
	ctx := context.Background()

	// The catalog says which apps aren't open source, so the panel shows
	// their license notice and never installs them without the license
	// accepted first.
	for _, id := range homeAppIDs {
		it, err := h.Services.Catalogs.Item(ctx, h.cat, id)
		if err != nil {
			t.Fatal(err)
		}
		want := homeLicense(id)
		if it.Kind != recipes.KindApp || it.LicenseClass != want || h.recipe(t, id).LicenseClass != want {
			t.Errorf("%s is listed as a %s, %s", id, it.Kind, it.LicenseClass)
		}
		if want == recipes.OpenSource {
			continue
		}
		if _, err := h.installRequest(t, id, homeMore[id], false); !recipes.ErrLicenseNotice.Is(err) {
			t.Errorf("%s was offered without its license notice: %v", id, err)
		}
	}

	installed := map[string]*homeInstallation{}
	secrets := map[string]map[string]string{}
	for _, id := range homeAppIDs {
		inst := h.install(t, id, homeMore[id], homeLicense(id) != recipes.OpenSource)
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
		secrets[id] = map[string]string{}
		for _, app := range apps {
			web := ""
			if app.Spec.Web != nil {
				web = h.host(t, id, app)
				// The version the catalog lists is the release of the image
				// the app is served from.
				if ref, err := system.ParseImageRef(app.Spec.Image); err != nil || homeRelease(ref.Tag) != inst.Spec.Version {
					t.Errorf("%s %s is served from %s", id, inst.Spec.Version, app.Spec.Image)
				}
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
		h.checkAccess(t, id, apps)
		h.checkTogether(t, id, inst, apps)
	}
	// What the containers start with runs for real, several at a time, as
	// macOS takes its time over each new program.
	t.Run("starts", func(t *testing.T) {
		for _, id := range homeAppIDs {
			for _, app := range h.apps(t, installed[id]) {
				t.Run(app.Spec.Name, func(t *testing.T) {
					t.Parallel()
					h.checkStep(t, app)
				})
			}
		}
	})
	if t.Failed() {
		return
	}

	// Uninstalling keeps the apps' data, as every one of these recipes
	// says it does unless asked otherwise: the apps that hold data stay,
	// running, with it, detached from the installation, and so do the
	// networks they join and the apps they can't do without, as
	// Paperless-ngx's broker, while the rest, whose volumes are all
	// caches, as Immich's machine learning with its models, go. An item
	// none of whose apps holds data, such as Mailpit, goes whole, and so do
	// Navidrome and Syncthing, uninstalled without their data, which goes
	// with them, network and all. The shares are never touched.
	files := h.Machine.Backend().Files
	for _, id := range homeAppIDs {
		var in recipes.UninstallInput
		keep := id != "navidrome" && id != "syncthing"
		if !keep {
			in.KeepData = &keep
		}
		apps := h.apps(t, installed[id])
		if !slices.ContainsFunc(slices.Collect(maps.Values(apps)), func(a *homeApp) bool { return len(homeData[a.Spec.Name]) > 0 }) {
			keep = false
		}
		networks := h.networks(t, installed[id])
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
			switch kept := keep && (len(homeData[app.Spec.Name]) > 0 || homeNeeded[app.Spec.Name]); {
			case kept && (err != nil || res.Labels["racksail.com/kept-from"] != id || !exists || info.State != "running" || statErr != nil && len(app.Spec.Volumes) > 0):
				t.Errorf("uninstalling %s didn't keep %s and its data: %v, %+v, %v", id, app.Spec.Name, err, info, statErr)
			case !kept && (!store.ErrNotFound.Is(err) || exists || statErr == nil):
				t.Errorf("uninstalling %s kept %s, which holds nothing to keep, or its data", id, app.Spec.Name)
			}
		}
		for _, n := range networks {
			res, err := h.Store.Get(ctx, n.ID)
			_, there := h.engineNetwork(t, n.Spec.Name)
			switch {
			case keep && (err != nil || res.Labels["racksail.com/kept-from"] != id || !there):
				t.Errorf("uninstalling %s didn't keep the network %s its apps that stay join: %v", id, n.Spec.Name, err)
			case !keep && (!store.ErrNotFound.Is(err) || there):
				t.Errorf("uninstalling %s whole kept the network %s", id, n.Spec.Name)
			}
		}
		// What stays holds the names the recipe gives it, so the item can't
		// be installed again until that is removed, as its notes say, and
		// one uninstalled without its data can.
		req, err = h.installRequest(t, id, homeMore[id], homeLicense(id) != recipes.OpenSource)
		if err == nil {
			var cs *changeset.ChangeSet
			if cs, err = h.Submit(t, req); err == nil && cs.State != changeset.StateApplied {
				err = errors.New(cs.Error)
			}
		}
		switch {
		case keep && !containers.ErrNameClash.Is(err) && !containers.ErrNameTaken.Is(err):
			t.Errorf("installing %s again while what it kept is there wasn't refused for its name: %v", id, err)
		case !keep && err != nil:
			t.Errorf("installing %s again after uninstalling it whole: %s", id, homeError(err))
		case !keep:
			h.Settle(t)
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

// A server at home often has no full name, so none that a temporary name goes
// under. Every app whose domain may be left empty is served at a port of the
// server there, one of its own, and its recipe uses the domain for nothing
// else, which would come out empty.
func TestHomeAppsWithoutADomainGetPorts(t *testing.T) {
	if testing.Short() {
		t.Skip("plans the install of every app for home servers")
	}
	h := newHomeEnv(t)
	h.edge.Nameless = true
	ctx := context.Background()
	at := map[int]string{}
	for _, id := range homeAppIDs {
		r := h.recipe(t, id)
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		inputs := map[string]any{}
		maps.Copy(inputs, homeMore[id])
		left := false
		for _, in := range r.Inputs {
			if in.Type != "domain" || in.Required {
				continue
			}
			inputs[in.Name], left = "", true
			value := "${inputs." + in.Name + "}"
			if strings.Count(string(raw), value) != strings.Count(string(raw), `"host":"`+value+`"`) {
				t.Errorf("%s can be installed without its %s, and uses it for more than where it is served", id, in.Name)
			}
		}
		if !left {
			continue
		}
		req, err := h.installRequest(t, id, inputs, homeLicense(id) != recipes.OpenSource)
		if err != nil {
			t.Errorf("installing %s without a domain: %s", id, homeError(err))
			continue
		}
		req.DryRun = true
		cs, err := h.Submit(t, req)
		if err != nil {
			t.Errorf("installing %s without a domain: %s", id, homeError(err))
			continue
		}
		served := false
		for _, c := range cs.Changes {
			if c.Kind != containers.AppKind.Name() {
				continue
			}
			pubs, err := h.edge.Publications(ctx, h.Store, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range pubs {
				if p.Host != "" {
					continue
				}
				if p.Port == 0 || at[p.Port] != "" {
					t.Errorf("%s is served at port %d, where %q is", id, p.Port, at[p.Port])
				}
				at[p.Port], served = id, true
			}
		}
		if !served {
			t.Errorf("%s, installed without a domain, is served nowhere", id)
		}
	}
	if len(at) < 70 {
		t.Errorf("only %d apps can do without a domain", len(at))
	}
}

// An installed app's health checks, which run every few minutes long after
// the install, fail while its container fails its own health check, and
// pass again once it passes, with no domain to check it at: the resource
// check reads the app's phase, which says so once the app is reconciled
// again, as the containers module's watch has it be as soon as the check
// starts or stops failing.
func TestHomeAppHealthFollowsItsContainer(t *testing.T) {
	if testing.Short() {
		t.Skip("installs an app for home servers on a simulated server")
	}
	h := newHomeEnv(t)
	ctx := context.Background()
	inst := h.install(t, "navidrome", homeMore["navidrome"], false)
	app := h.apps(t, inst)["app"]
	if app == nil || app.Spec.Web == nil || app.Spec.Web.Host != "" {
		t.Fatalf("navidrome isn't installed as an app served at a temporary name: %+v", app)
	}
	check := func() recipes.InstallationHealth {
		t.Helper()
		if err := h.Runner.Reconcile(ctx, app.ID, nil); err != nil {
			t.Fatal(err)
		}
		health, err := h.Services.Recipes.Check(ctx, inst.ID)
		if err != nil {
			t.Fatal(err)
		}
		return health
	}
	if health := check(); !health.Healthy {
		t.Fatalf("navidrome isn't healthy once installed: %+v", health.Health)
	}
	if !h.Machine.FailHealthCheck(homeDocker, app.Spec.Name) {
		t.Fatal("navidrome runs without a health check")
	}
	health := check()
	if health.Healthy || len(health.Health) != 1 || !strings.Contains(health.Health[0].Message, "The health check of navidrome fails.") {
		t.Errorf("with its container failing its health check, navidrome's health is %+v", health)
	}
	if st := h.installation(t, inst.ID).Status; st.Phase != store.PhaseDegraded {
		t.Errorf("with its container failing its health check, the installation is %s", st.Phase)
	}
	// The engine starts the container again, and its check passes.
	engine := h.Machine.Backend().Containers
	if err := engine.StopContainer(ctx, homeDocker, app.Spec.Name, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := engine.StartContainer(ctx, homeDocker, app.Spec.Name); err != nil {
		t.Fatal(err)
	}
	if health := check(); !health.Healthy {
		t.Errorf("once its container's check passes again, navidrome's health is %+v", health.Health)
	}
	if st := h.installation(t, inst.ID).Status; st.Phase != store.PhaseReady {
		t.Errorf("once its container's check passes again, the installation is %s: %s", st.Phase, st.Message)
	}
}

// An item whose app never stays up isn't installed: the engine answers
// that the app's container runs each time it starts it again, and its
// health check never passes, so the install would otherwise wait out the
// check and call it installed. It fails once the engine started the
// container again a few times, with the end of what it wrote, which says
// why, and the app works once its program starts.
func TestHomeAppThatNeverStaysUpIsntInstalled(t *testing.T) {
	if testing.Short() {
		t.Skip("installs an app for home servers on a simulated server")
	}
	h := newHomeEnv(t)
	h.Machine.CrashLoop(homeDocker, "navidrome", 1, "FATAL: unable to open the music folder /music")
	req, err := h.installRequest(t, "navidrome", homeMore["navidrome"], false)
	if err != nil {
		t.Fatal(homeError(err))
	}
	cs, err := h.Submit(t, req)
	if err != nil {
		t.Fatal(homeError(err))
	}
	if cs.State != changeset.StateFailed {
		t.Fatalf("navidrome's install %s: %s", cs.State, cs.Error)
	}
	for _, want := range []string{"the container navidrome keeps stopping", "FATAL: unable to open the music folder /music"} {
		if !strings.Contains(cs.Error, want) {
			t.Errorf("navidrome's install failed with %q, without %q", cs.Error, want)
		}
	}
	i := slices.IndexFunc(cs.Changes, func(c changeset.ResourceChange) bool {
		return c.Kind == recipes.ServerInstallationKind.Name() && c.Op == changeset.OpCreate
	})
	if i < 0 {
		t.Fatalf("installing navidrome made no installation: %+v", cs.Changes)
	}
	inst := h.installation(t, cs.Changes[i].ID)
	app := h.apps(t, inst)["app"]
	if app == nil || app.Status.Phase != store.PhaseFailed || !strings.Contains(app.Status.Message, "keeps stopping") {
		t.Fatalf("navidrome's app after its install failed: %+v", app)
	}
	h.Machine.FixCrash(homeDocker, "navidrome")
	ctx := context.Background()
	if err := h.Runner.Reconcile(ctx, app.ID, nil); err != nil {
		t.Fatal(err)
	}
	if health, err := h.Services.Recipes.Check(ctx, inst.ID); err != nil || !health.Healthy {
		t.Errorf("navidrome once it starts: %+v, %v", health, err)
	}
}

// An upgrade from the catalog replaces what the recipes set and keeps what
// the apps and networks were given when they were made, such as where an
// app's data is, the port the edge reaches it at and a network's driver,
// none of which can change; the data is snapshotted first.
func TestHomeServerAppsUpgrade(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and upgrades apps for home servers on a simulated server")
	}
	h := newHomeEnv(t)
	ctx := context.Background()
	// From the version the catalog has to one with its last number one up,
	// as an app's next release has it.
	versions := map[string][2]string{}
	for _, id := range []string{"jellyfin", "immich"} {
		from := h.recipe(t, id).Version
		i := strings.LastIndexByte(from, '.') + 1
		n, err := strconv.Atoi(from[i:])
		if err != nil {
			t.Fatalf("%s's version %s doesn't end in a number", id, from)
		}
		versions[id] = [2]string{from, from[:i] + strconv.Itoa(n+1)}
	}
	installed := map[string]*homeInstallation{}
	before := map[string]map[string]*homeApp{}
	networks := map[string][]*homeNetwork{}
	for id := range versions {
		installed[id] = h.install(t, id, homeMore[id], false)
		before[id] = h.apps(t, installed[id])
		networks[id] = h.networks(t, installed[id])
	}
	if t.Failed() {
		return
	}
	files := h.Machine.Backend().Files
	settings := path.Join(before["jellyfin"]["app"].Spec.DataDir, "config", "system.xml")
	if err := files.WriteFile(ctx, settings, []byte("<ServerConfiguration/>"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(t.TempDir(), "catalog")
	if err := os.CopyFS(root, os.DirFS("..")); err != nil {
		t.Fatal(err)
	}
	for id, v := range versions {
		homeBump(t, root, id, v[0], v[1])
	}
	h.catalog.publish(t, root)
	h.sync(t)
	h.Machine.ResetCalls()
	for id, v := range versions {
		req, err := h.Services.Recipes.UpgradeRequest(ctx, installed[id].ID, recipes.UpgradeInput{})
		if err != nil {
			t.Fatalf("upgrading %s: %s", id, homeError(err))
		}
		h.apply(t, req)
		inst := h.installation(t, installed[id].ID)
		if inst.Status.Phase != store.PhaseReady || inst.Spec.Version != v[1] || inst.Status.Applied != v[1] {
			t.Errorf("%s's installation after the upgrade: %+v", id, inst.Status)
		}
		for _, hc := range inst.Status.Health {
			if !hc.OK {
				t.Errorf("%s's health check of %s: %s", id, hc.Target, hc.Message)
			}
		}
		for name, app := range h.apps(t, inst) {
			old := before[id][name]
			if old == nil || app.ID != old.ID {
				t.Errorf("upgrading %s replaced its %s", id, name)
				continue
			}
			if app.Spec.DataDir != old.Spec.DataDir || (app.Spec.Web == nil) != (old.Spec.Web == nil) ||
				app.Spec.Web != nil && app.Spec.Web.LocalPort != old.Spec.Web.LocalPort {
				t.Errorf("upgrading %s moved %s's data from %s to %s, or its web port from %+v to %+v", id, app.Spec.Name, old.Spec.DataDir, app.Spec.DataDir, old.Spec.Web, app.Spec.Web)
			}
			web := ""
			if app.Spec.Web != nil {
				web = h.host(t, id, app)
				if ref, err := system.ParseImageRef(app.Spec.Image); err != nil || homeRelease(ref.Tag) != v[1] {
					t.Errorf("%s %s is served from %s", id, v[1], app.Spec.Image)
				}
			}
			h.checkApp(t, app, web)
			// The secrets given at install are kept, not asked for again.
			oldc, newc := homeVars(h.mustContainerOf(t, old)), homeVars(h.mustContainerOf(t, app))
			for _, k := range app.Spec.SecretEnvNames {
				if newc[k] == "" || newc[k] != oldc[k] {
					t.Errorf("upgrading %s changed %s's %s", id, app.Spec.Name, k)
				}
			}
		}
		for _, n := range networks[id] {
			now, err := containers.NetworkKind.Get(ctx, h.Store, n.ID)
			if err != nil || now.Spec != n.Spec || now.Status.Phase != store.PhaseReady {
				t.Errorf("upgrading %s changed its network from %+v to %+v: %v", id, n.Spec, now, err)
			}
		}
		if id == "immich" {
			h.ownNetwork(t, h.apps(t, inst), "immich")
		}
	}
	if got, err := files.ReadFile(ctx, settings, 0); err != nil || string(got) != "<ServerConfiguration/>" {
		t.Errorf("Jellyfin's settings after the upgrade: %q, %v", got, err)
	}
	// Each app's data was snapshotted before its upgrade, labelled with
	// what it was upgraded from.
	for id, v := range versions {
		label := "/recipe_" + id + "_" + strings.ReplaceAll(v[0], ".", "_") + "_"
		if !slices.ContainsFunc(h.Machine.Calls(), func(c sim.Call) bool {
			return c.Area == "btrfs" && c.Op == "snapshot" && strings.Contains(c.Target, label)
		}) {
			t.Errorf("%s's data wasn't snapshotted before its upgrade: %v", id, h.Machine.Calls())
		}
	}
}

// mustContainerOf is the container an app had, as the engine had it when
// the app was read.
func (h *homeEnv) mustContainerOf(t *testing.T, app *homeApp) system.ContainerSpec {
	t.Helper()
	c, _ := h.container(t, app)
	return c
}

// homeBump moves an app to a new version in a copy of the catalog: its
// version, and the images tagged with it, pinned to new digests.
func homeBump(t *testing.T, root, id, from, to string) {
	t.Helper()
	file := filepath.Join(root, "apps", id, "recipe.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	bumped := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == `version: "`+from+`"`:
			lines[i] = strings.Replace(line, from, to, 1)
		case strings.HasPrefix(trimmed, "image: ") && (strings.HasSuffix(trimmed, ":"+from) || strings.HasSuffix(trimmed, ":v"+from)):
			lines[i] = strings.TrimSuffix(line, from) + to
			sum := sha256.Sum256([]byte(lines[i]))
			next := strings.Index(lines[i+1], "digest: ")
			if next < 0 {
				t.Fatalf("%s's image %s has no digest after it", id, trimmed)
			}
			lines[i+1] = lines[i+1][:next] + "digest: sha256:" + hex.EncodeToString(sum[:])
			bumped++
		}
	}
	if bumped == 0 {
		t.Fatalf("%s has no image tagged %s", id, from)
	}
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Each image the catalog's container apps run is pinned to a digest, which
// Renovate's manager for the catalog finds with the image's tag, as it
// finds the version an app is marked with, so a new release moves them
// together. Immich's PostgreSQL and Valkey are the ones the compose file of
// an Immich release pins, and are brought in by hand from it when a release
// needs newer ones.
func TestContainerAppImagesArePinned(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "renovate.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		CustomManagers []struct {
			ManagerFilePatterns []string `json:"managerFilePatterns"`
			MatchStrings        []string `json:"matchStrings"`
		} `json:"customManagers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	var matchers []*regexp.Regexp
	for _, m := range cfg.CustomManagers {
		if slices.Contains(m.ManagerFilePatterns, `/^catalog/.+/recipe\.yaml$/`) {
			for _, s := range m.MatchStrings {
				matchers = append(matchers, regexp.MustCompile(s))
			}
		}
	}
	if len(matchers) == 0 {
		t.Fatal("Renovate has no manager for the catalog's recipes")
	}
	cat, err := Load("..")
	if err != nil {
		t.Fatal(err)
	}
	byHand := map[string]bool{"immich database": true, "immich redis": true}
	var checked []string
	for _, it := range cat.Items {
		if !slices.ContainsFunc(it.Recipe.Resources, func(res recipes.Resource) bool { return res.Kind == containers.AppKind.Name() }) {
			continue
		}
		id := it.Recipe.ID
		checked = append(checked, id)
		text, err := os.ReadFile(filepath.Join("..", it.Dir, "recipe.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		// What Renovate finds: each image or version by name, value and
		// digest, and the mark on the item's own version.
		found := map[string]bool{}
		var version map[string]string
		for _, re := range matchers {
			for _, m := range re.FindAllStringSubmatch(string(text), -1) {
				dep := map[string]string{}
				for i, name := range re.SubexpNames() {
					dep[name] = m[i]
				}
				if dep["datasource"] != "docker" {
					t.Errorf("Renovate looks %s's %s up in %s", id, dep["depName"], dep["datasource"])
				}
				// Tags of a form of their own are only known by what the
				// mark says of them.
				if form, ok := strings.CutPrefix(dep["versioning"], "regex:"); ok && !regexp.MustCompile(form).MatchString(dep["currentValue"]) {
					t.Errorf("%s's %s of %s isn't of the form Renovate looks for, %s", id, dep["currentValue"], dep["depName"], form)
				}
				found[dep["depName"]+" "+dep["currentValue"]+" "+dep["currentDigest"]] = true
				if dep["currentDigest"] == "" && dep["currentValue"] == it.Recipe.Version {
					version = dep
				}
			}
		}
		served, tags := map[string]string{}, map[string]string{}
		for _, res := range it.Recipe.Resources {
			if res.Kind != containers.AppKind.Name() {
				continue
			}
			image, _ := res.Spec["image"].(string)
			digest, _ := res.Spec["digest"].(string)
			ref, err := system.ParseImageRef(image)
			if err != nil || ref.Tag == "" || !homeDigest.MatchString(digest) {
				t.Errorf("%s's %s runs %q pinned to %q", id, res.Name, image, digest)
				continue
			}
			name := strings.TrimSuffix(image, ":"+ref.Tag)
			marked := found[name+" "+ref.Tag+" "+digest]
			switch {
			case byHand[id+" "+res.Name] && marked:
				t.Errorf("Renovate moves %s's %s, which moves with %s's releases", id, image, it.Recipe.Name)
			case !byHand[id+" "+res.Name] && !marked:
				t.Errorf("Renovate doesn't find %s's %s pinned to %s", id, image, digest)
			}
			tags[name] = ref.Tag
			if _, web := res.Spec["web"]; web {
				served[name] = ref.Tag
			}
		}
		// The item's version moves with the image it is served from, or,
		// for an item without a web interface, with one of its images: it
		// is the image's tag, or the part of it the mark names.
		if len(served) > 0 {
			tags = served
		}
		tag, marked := tags[version["depName"]]
		switch release := version["extractVersion"]; {
		case !marked:
			t.Errorf("Renovate doesn't find %s's version %s as that of any of %v", id, it.Recipe.Version, tags)
		case release != "":
			re := regexp.MustCompile(release)
			if m := re.FindStringSubmatch(tag); m == nil || m[re.SubexpIndex("version")] != it.Recipe.Version {
				t.Errorf("Renovate finds the release %q in %s's tag %s with %s, not %s", m, id, tag, release, it.Recipe.Version)
			}
		case strings.TrimPrefix(tag, "v") != it.Recipe.Version:
			t.Errorf("%s's version %s isn't its image's, whose tag is %s", id, it.Recipe.Version, tag)
		}
	}
	for _, id := range homeAppIDs {
		if !slices.Contains(checked, id) {
			t.Errorf("the catalog has no container app %s", id)
		}
	}
}

// homeImageMakers are those whose images hold software of other projects,
// as their images name them and as a description does.
var homeImageMakers = map[string]string{"linuxserver": "LinuxServer", "jlesage": "jlesage", "itzg": "itzg"}

// An app whose project publishes no image runs one somebody else keeps, and
// its description says whose, since that is who its updates come from.
func TestHomeAppsSayWhoseImageTheyRun(t *testing.T) {
	cat, err := Load("..")
	if err != nil {
		t.Fatal(err)
	}
	said := map[string]bool{}
	for _, it := range cat.Items {
		for _, res := range it.Recipe.Resources {
			image, _ := res.Spec["image"].(string)
			for owner, name := range homeImageMakers {
				if !strings.Contains("/"+image, "/"+owner+"/") {
					continue
				}
				said[owner] = true
				if !strings.Contains(it.Recipe.Description, name) {
					t.Errorf("%s runs %s, and its description doesn't say the image is %s's", it.Recipe.ID, image, name)
				}
			}
		}
	}
	for owner := range homeImageMakers {
		if !said[owner] {
			t.Errorf("no app runs an image of %s", owner)
		}
	}
}

// homeImmichBackups checks what Immich says of its nightly database dumps.
// They go to the backups folder of its library, on the share, where every
// user of the share can read them, so the recipe says what they hold where
// it's described and where the share is chosen.
func homeImmichBackups(t *testing.T, h *homeEnv, c system.ContainerSpec) {
	t.Helper()
	if _, ok := homeMount(c, "/data/backups"); ok {
		t.Errorf("Immich's database backups go to a volume of its own rather than the share: %+v", c.Mounts)
	}
	r := h.recipe(t, "immich")
	i := slices.IndexFunc(r.Inputs, func(in recipes.Input) bool { return in.Name == "library" })
	if i < 0 {
		t.Fatal("Immich has no photo share input")
	}
	for where, text := range map[string]string{"description": r.Description, "photo share's input": r.Inputs[i].Description} {
		for _, held := range []string{"database backups", "password hash", "session", "API key"} {
			if !strings.Contains(text, held) {
				t.Errorf("Immich's %s doesn't say what its database backups on the share hold (%s): %q", where, held, text)
			}
		}
	}
}

// homeFirstVisits are the apps whose first visitor takes them over, and
// which are open to everyone from the start unless chosen otherwise: who
// first opens Plex's domain while it isn't claimed claims the server, and
// who first opens any of the others creates its administrator.
var homeFirstVisits = []string{
	"jellyfin", "immich", "home-assistant", "navidrome", "audiobookshelf", "plex",

	"emby", "gitea", "gogs", "komga", "matomo", "mattermost", "ombi", "piwigo", "seerr", "xwiki",
}

// Each app whose first visitor takes it over says so in its description
// and where who can open it is chosen, with what to do: open it yourself
// right after installing.
func TestHomeAppsWarnAboutTheirFirstVisit(t *testing.T) {
	cat, err := Load("..")
	if err != nil {
		t.Fatal(err)
	}
	const advice = "right after installing"
	for _, id := range homeFirstVisits {
		it, ok := cat.Item(id)
		if !ok {
			t.Errorf("the catalog has no %s", id)
			continue
		}
		r := it.Recipe
		if !strings.Contains(r.Description, advice) {
			t.Errorf("%s's description doesn't say to open it %s: %q", id, advice, r.Description)
		}
		i := slices.IndexFunc(r.Inputs, func(in recipes.Input) bool { return in.Name == "access" })
		if i < 0 || !strings.Contains(r.Inputs[i].Description, advice) {
			t.Errorf("%s doesn't warn where who can open it is chosen", id)
		}
	}
	// Plex sees visits to port 32400 as from outside its own network, the
	// engine's, so it can't be claimed there without a token.
	if plex, ok := cat.Item("plex"); ok {
		texts := []string{plex.Recipe.Description}
		for _, in := range plex.Recipe.Inputs {
			texts = append(texts, in.Description)
		}
		for _, text := range texts {
			if strings.Contains(text, ":32400/web") {
				t.Errorf("Plex is said to be claimed at its port: %q", text)
			}
		}
	}
}

// The catalog's container apps and stacks are checked for new images only
// when someone asks: a new version comes as the catalog's upgrade, with
// the images its release pins, rather than as whatever a tag points to
// between releases, which an update would move the app to off its pins.
func TestContainerAppsFollowTheCatalog(t *testing.T) {
	cat, err := Load("..")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, it := range cat.Items {
		for _, res := range it.Recipe.Resources {
			if res.Kind != containers.AppKind.Name() && res.Kind != containers.StackKind.Name() {
				continue
			}
			checked++
			updates, _ := res.Spec["updates"].(map[string]any)
			policy, _ := updates["policy"].(string)
			if policy == "" {
				policy = containers.UpdateNotify
			}
			if policy != containers.UpdateManual {
				t.Errorf("%s's %s has the update policy %s, which checks it on a schedule", it.Recipe.ID, res.Name, policy)
			}
		}
	}
	if checked == 0 {
		t.Fatal("the catalog has no container apps")
	}
}
