package databases

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/recipes/recipestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The official catalog has a service item for every engine version this
// module runs, catalog/services/<engine>-<version>, whose recipe makes a
// shared server of it. The items are written from the engines table, so a
// version added there is a new item and a version dropped goes: go test
// -update rewrites them.

const catalogServices = "../../catalog/services"

// serviceHeader starts every item the engines table writes, which tells
// them from items kept in catalog/services by hand.
const serviceHeader = "# Written from the databases module's engines by go test ./modules/databases -update; edit those instead.\n"

// serviceEnds are the days upstream stops fixing engine versions, from
// each project's published lifecycle, by item: the items name the day, or
// say it came. A version upstream gives no day for says nothing of one.
// Percona matches the upstream MySQL version's day, Valkey's is the last
// of its security fixes, and Debian's package of a version takes
// upstream's fixes, so it has upstream's day too.
var serviceEnds = map[string]string{
	"mariadb-10-11":      "2028-02-16",
	"mariadb-11-4":       "2029-05-29",
	"mariadb-11-8":       "2028-06-04",
	"mysql-8-0":          "2026-04-30",
	"mysql-8-4":          "2032-04-30",
	"percona-server-8-0": "2026-04-30",
	"percona-server-8-4": "2032-04-30",
	"postgresql-14":      "2026-11-12",
	"postgresql-15":      "2027-11-11",
	"postgresql-16":      "2028-11-09",
	"postgresql-17":      "2029-11-08",
	"postgresql-18":      "2030-11-14",
	"valkey-8-1":         "2030-03-31",
}

// serviceItem says what the catalog tells of an engine beyond the table.
type serviceItem struct {
	// Slug starts the ids of the engine's items.
	Slug     string
	Source   string
	Category string
	// What it is, for the summary and the description.
	What string
	Icon string
	// Ends says upstream publishes the end of life of every version, so
	// each of the engine's versions has its day in serviceEnds.
	Ends bool
}

var serviceItems = map[string]serviceItem{
	engineMariaDB: {
		Slug: "mariadb", Ends: true, Source: "https://github.com/MariaDB/server", Category: "mysql",
		What: "the community fork of MySQL, compatible with what MySQL clients and apps expect", Icon: serviceIcon("#C0765A"),
	},
	engineMySQL: {
		Slug: "mysql", Ends: true, Source: "https://github.com/mysql/mysql-server", Category: "mysql",
		What: "Oracle's MySQL Community Server", Icon: serviceIcon("#00758F"),
	},
	enginePercona: {
		Slug: "percona-server", Ends: true, Source: "https://github.com/percona/percona-server", Category: "mysql",
		What: "Percona's build of MySQL with its own instrumentation and performance features, a drop-in replacement for MySQL", Icon: serviceIcon("#E2622C"),
	},
	enginePostgreSQL: {
		Slug: "postgresql", Ends: true, Source: "https://github.com/postgres/postgres", Category: "postgresql",
		What: "the open source relational database", Icon: serviceIcon("#336791"),
	},
	engineValkey: {
		Slug: "valkey", Ends: true, Source: "https://github.com/valkey-io/valkey", Category: "caches",
		What: "the in-memory key-value store that speaks Redis's protocol, for object caches, sessions and queues", Icon: cacheIcon("#6983FF"),
	},
	engineMemcached: {
		Slug: "memcached", Source: "https://github.com/memcached/memcached", Category: "caches",
		What: "the in-memory object cache", Icon: cacheIcon("#139A6B"),
	},
}

// serviceIcon is a database's: a stack of disks in the engine's color.
func serviceIcon(color string) string {
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <rect width="24" height="24" rx="5" fill="#0A1626"/>
  <path d="M5.5 7v10c0 1.66 2.91 3 6.5 3s6.5-1.34 6.5-3V7" fill="` + color + `"/>
  <ellipse cx="12" cy="7" rx="6.5" ry="3" fill="#F7F9FC"/>
  <path d="M5.5 10.5c0 1.66 2.91 3 6.5 3s6.5-1.34 6.5-3M5.5 14c0 1.66 2.91 3 6.5 3s6.5-1.34 6.5-3" fill="none" stroke="#F7F9FC" stroke-width="1.25" stroke-linecap="round"/>
</svg>
`
}

// cacheIcon is a cache's: a chip of memory with a bolt in the engine's
// color.
func cacheIcon(color string) string {
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <rect width="24" height="24" rx="5" fill="#0A1626"/>
  <path d="M8 4.5v2M12 4.5v2M16 4.5v2M8 17.5v2M12 17.5v2M16 17.5v2" stroke="#9FB0C4" stroke-width="1.25" stroke-linecap="round"/>
  <rect x="4.5" y="6.5" width="15" height="11" rx="2" fill="#F7F9FC"/>
  <path d="M13 8 9 12.5h3l-1 3.5 4-4.5h-3z" fill="` + color + `" stroke="` + color + `" stroke-width=".75" stroke-linejoin="round"/>
</svg>
`
}

// serviceID is the id of an engine version's item, such as postgresql-17.
func serviceID(e engine, v engineVersion) string {
	return serviceItems[e.ID].Slug + "-" + strings.ReplaceAll(v.Version, ".", "-")
}

// serviceOrigin says where an engine version's software comes from and how
// it is checked.
func serviceOrigin(e engine, v engineVersion) string {
	r := v.Release
	switch {
	case r != nil && r.Verify == verifySignature:
		return fmt.Sprintf("Racksail installs %s %s from the vendor's archives the first time a server of the version is made, "+
			"after checking the archive's signature with the vendor's release key, whose fingerprint it pins.", e.Title, r.Version)
	case r != nil:
		return fmt.Sprintf("Racksail installs %s %s from the vendor's archives the first time a server of the version is made, "+
			"after checking the archive against the SHA-256 it pins for it.", e.Title, r.Version)
	case e.Source == sourcePGDG:
		return fmt.Sprintf("Racksail installs %s %s from the PostgreSQL project's repository for Debian, whose signing key it pins, "+
			"the first time a server of the version is made; versions run side by side.", e.Title, v.Version)
	}
	return fmt.Sprintf("Racksail installs Debian 13's %s %s the first time a server of the engine is made, and keeps the service the "+
		"package starts stopped, since each server is a unit of its own.", e.Title, v.Version)
}

// debianPackage reports whether an engine version installs Debian 13's own
// package rather than one from upstream's archives or repository.
func debianPackage(e engine, v engineVersion) bool {
	return v.Release == nil && e.Source != sourcePGDG
}

func renderServiceItem(t *testing.T, e engine, v engineVersion) string {
	t.Helper()
	item, ok := serviceItems[e.ID]
	if !ok {
		t.Fatalf("the catalog says nothing of %s; add it to serviceItems", e.ID)
	}
	var up *struct{ license, homepage string }
	for _, u := range New().Manifest().Upstream {
		if u.ID == e.Upstream {
			up = &struct{ license, homepage string }{u.License, u.Homepage}
		}
	}
	if up == nil {
		t.Fatalf("%s names %s, which the manifest doesn't list", e.ID, e.Upstream)
	}
	id := serviceID(e, v)
	name := e.Title + " " + v.Version
	archs := v.architectures()

	// What an item says of its version's end of life holds whatever the
	// day: it is judged as of recipestest.ItemsAsOf, and a day still to
	// come is named, which stays true past it.
	ended, end := false, ""
	if eol, ok := serviceEnds[id]; ok {
		var err error
		if ended, err = recipestest.Ended(eol); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if end, err = recipestest.Day(eol); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}

	summary := fmt.Sprintf("%s as a database server the server's accounts share.", name)
	switch {
	case !e.sql() && ended:
		summary = fmt.Sprintf("%s, at its end of life, as a cache for the sites that still need it.", name)
	case !e.sql():
		summary = fmt.Sprintf("%s as a cache the server's sites share.", name)
	case ended:
		summary = fmt.Sprintf("%s, at its end of life, as a database server for the databases that still need it.", name)
	}
	desc := fmt.Sprintf("%s, %s. ", name, item.What) + serviceOrigin(e, v)
	if len(archs) < len(machineArchitectures) {
		desc += fmt.Sprintf(" The vendor builds it for %s alone, so it installs on %s servers.", strings.Join(archs, " and "), strings.Join(archs, " and "))
	}
	if e.sql() {
		desc += fmt.Sprintf(" The item makes a server of it that every account on this server can keep databases on, as a sandboxed "+
			"systemd unit listening on the next free port from %d; databases, users and grants are then made on it in the panel.", e.Port)
		desc += fmt.Sprintf(" The server stays on %s: upgrading the item brings a new revision of its recipe, which leaves the "+
			"server's version and its databases as they are, and uninstalling it keeps the server and its databases until you delete them.", name)
	} else {
		desc += fmt.Sprintf(" The item makes a server of it that the sites on this server can use, as a sandboxed systemd unit listening "+
			"on the next free port from %d and on its socket.", e.Port)
		if e.ID == engineValkey {
			desc += " It keeps nothing on disk unless you choose snapshots or a log of every write; clients sign in with a password Racksail makes."
			desc += fmt.Sprintf(" The server stays on %s: upgrading the item brings a new revision of its recipe, which leaves what "+
				"the server keeps as it is, and uninstalling it keeps the server until you delete it.", name)
		} else {
			desc += " It keeps everything in memory, so uninstalling it removes the server too."
		}
	}
	if v.Default {
		desc += fmt.Sprintf(" %s is the version new %s servers get.", v.Version, e.Title)
	}
	// What moves off a version at its end: a database server's databases,
	// or the sites that use a cache.
	users, them := "the databases that can't leave it yet", "its databases"
	if !e.sql() {
		users, them = "the sites that still use it", "the sites that use it"
	}
	switch {
	case ended:
		desc += fmt.Sprintf(" %s reached its end of life on %s: upstream no longer fixes it, even for security. It stays available "+
			"for %s; move them to a newer version's server when you can.", name, end, users)
	case end != "" && debianPackage(e, v):
		desc += fmt.Sprintf(" Upstream fixes %s until its end of life on %s, and Debian 13's package follows upstream's fixes; "+
			"plan to move %s to a newer version's server by then.", name, end, them)
	case end != "":
		desc += fmt.Sprintf(" Upstream fixes %s until its end of life on %s; plan to move %s to a newer version's server by then.", name, end, them)
	}

	var b strings.Builder
	b.WriteString(serviceHeader)
	b.WriteString("format: 1\nkind: service\n")
	fmt.Fprintf(&b, "id: %s\nname: %s\nversion: %q\n", id, name, v.Version)
	fmt.Fprintf(&b, "summary: %s\n", summary)
	b.WriteString("description: >-\n" + recipestest.Fold(desc, "  ", 110))
	fmt.Fprintf(&b, "license: %s\nlicenseClass: open-source\nhomepage: %s\nsource: %s\n", up.license, up.homepage, item.Source)
	category := "databases"
	if !e.sql() {
		category = "caches"
	}
	cats := []string{category}
	if item.Category != category {
		cats = append(cats, item.Category)
	}
	fmt.Fprintf(&b, "icon: icon.svg\ncategories: [%s]\n", strings.Join(cats, ", "))
	b.WriteString("maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]\n")
	memory, disk := 512, 300
	switch {
	case !e.sql():
		memory, disk = 128, 50
	case v.Release != nil:
		// While an archive is unpacked, it and its files are both on the
		// disk the databases need room on, too.
		for _, u := range New().Manifest().Upstream {
			if u.ID == v.Release.Upstream {
				disk += u.DownloadMB + u.DiskMB
			}
		}
		disk = (disk + 99) / 100 * 100
	}
	fmt.Fprintf(&b, "requires:\n  modules: [databases]\n  memoryMB: %d\n  diskMB: %d\n", memory, disk)
	if len(archs) < len(machineArchitectures) {
		fmt.Fprintf(&b, "  arch: [%s]\n", strings.Join(archs, ", "))
	}

	defaultMemory := defaultMemoryMB
	if !e.sql() {
		defaultMemory = defaultCacheMB
	}
	family := "MySQL-family"
	switch e.Family {
	case capabilities.DatabasePostgreSQL:
		family = "PostgreSQL"
	case capabilities.DatabaseKeyValue:
		family = "cache"
	}
	b.WriteString("inputs:\n")
	fmt.Fprintf(&b, "  - name: name\n    type: string\n    label: Server name\n    description: Names the server's unit and directories; lowercase letters, digits and hyphens.\n"+
		"    default: %s\n    required: true\n    pattern: \"[a-z][a-z0-9-]{1,19}\"\n", id)
	fmt.Fprintf(&b, "  - name: memoryMB\n    type: integer\n    label: Memory\n    description: Memory for the server's caches and buffers, in MB.\n"+
		"    default: %d\n    min: 64\n    max: 1048576\n", defaultMemory)
	fmt.Fprintf(&b, "  - name: default\n    type: boolean\n    label: Default server\n    description: New %s databases go to this server when they name none.\n"+
		"    default: false\n", family)
	if e.ID == engineValkey {
		b.WriteString("  - name: persistence\n    type: select\n    label: Persistence\n    description: What the server keeps on disk.\n    default: none\n" +
			"    options:\n      - {value: none, label: Nothing}\n      - {value: snapshot, label: Snapshots}\n      - {value: log, label: A log of every write}\n")
	}
	b.WriteString("resources:\n  - name: server\n    kind: databases.server\n    spec:\n")
	fmt.Fprintf(&b, "      name: ${inputs.name}\n      engine: %s\n      version: %q\n", e.ID, v.Version)
	b.WriteString("      memoryMB: ${inputs.memoryMB}\n      default: ${inputs.default}\n")
	if e.ID == engineValkey {
		b.WriteString("      persistence: ${inputs.persistence}\n")
	}
	b.WriteString("health:\n  - {type: unit, target: \"racksail-db-${inputs.name}.service\"}\n  - {type: resource, target: server}\n")
	keeps := e.sql() || e.ID == engineValkey
	if keeps {
		// The strategy guards a change of version, which an upgrade of an
		// item for one version never makes.
		fmt.Fprintf(&b, "upgrade:\n  strategy: snapshot-then-replace\n  notes: The server stays on %s; an upgrade changes only what the recipe sets and leaves what it holds as it is.\n", name)
		b.WriteString("uninstall:\n  keepData: true\n  notes: The server and what it holds stay until you delete the server itself.\n")
	} else {
		b.WriteString("upgrade:\n  strategy: in-place\n  notes: A cache keeps nothing on disk, so it changes in place.\n")
		b.WriteString("uninstall:\n  keepData: false\n  notes: A cache keeps nothing worth keeping, so the server goes with the item.\n")
	}
	timeout := 600
	if v.Release != nil {
		timeout = 1800
	}
	fmt.Fprintf(&b, "tests:\n  inputs: {name: %s}\n  timeoutSeconds: %d\n", id, timeout)
	return b.String()
}

// TestTheCatalogHasEveryEngineVersion writes or checks the catalog's
// service items, one per engine version, and removes, or reports, an item
// of a version the module no longer runs, which would install nothing that
// works.
func TestTheCatalogHasEveryEngineVersion(t *testing.T) {
	var items []recipestest.Item
	ids := map[string]bool{}
	for _, e := range engines {
		for _, v := range e.Versions {
			id := serviceID(e, v)
			ids[id] = true
			if _, ok := serviceEnds[id]; !ok && serviceItems[e.ID].Ends {
				t.Errorf("%s names no end of life, though upstream publishes one for every %s version; add its day to serviceEnds", id, e.Title)
			}
			text := renderServiceItem(t, e, v)
			r, err := recipes.Parse([]byte(text))
			if err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			if len(r.Resources) != 1 || r.Resources[0].Kind != Server.Name() {
				t.Fatalf("%s: resources %+v", id, r.Resources)
			}
			items = append(items, recipestest.Item{ID: id, Recipe: text, Icon: serviceItems[e.ID].Icon})
		}
	}
	for id := range serviceEnds {
		if !ids[id] {
			t.Errorf("serviceEnds has an end of life for %s, which is no engine version the module runs", id)
		}
	}
	recipestest.Writer{Dir: catalogServices, Header: serviceHeader, Command: "go test ./modules/databases -update", Update: *update}.Sync(t, items)
}

// An item past its version's end of life says so in its summary as well
// as its description, and stays for what still uses the version: a
// cache's for its sites, a database server's for its databases.
func TestServiceItemsPastTheirEnd(t *testing.T) {
	saved := serviceEnds
	t.Cleanup(func() { serviceEnds = saved })
	serviceEnds = maps.Clone(saved)
	seen := map[bool]bool{}
	for _, e := range engines {
		for _, v := range e.Versions {
			id := serviceID(e, v)
			if _, ok := saved[id]; !ok {
				continue
			}
			serviceEnds[id] = "2020-01-31"
			r, err := recipes.Parse([]byte(renderServiceItem(t, e, v)))
			if err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			still := "the databases that can't leave it yet"
			if !e.sql() {
				still = "the sites that still use it"
			}
			if !strings.Contains(r.Summary, "at its end of life") {
				t.Errorf("%s past its end of life sums itself up as %q", id, r.Summary)
			}
			if !strings.Contains(r.Description, "reached its end of life on 31 January 2020") || !strings.Contains(r.Description, "available for "+still) {
				t.Errorf("%s past its end of life says:\n%s", id, r.Description)
			}
			seen[e.sql()] = true
		}
	}
	if !seen[true] || !seen[false] {
		t.Errorf("no database server and cache both name an end of life to judge: %v", seen)
	}
}

// Every service item installs on a fresh server as its install test does:
// its server comes up as a unit of its own, its health checks pass, and
// what it holds is kept as the catalog's rules ask.
func TestCatalogServicesInstall(t *testing.T) {
	for _, e := range engines {
		for _, v := range e.Versions {
			id := serviceID(e, v)
			t.Run(id, func(t *testing.T) {
				t.Parallel()
				data, err := os.ReadFile(filepath.Join(catalogServices, id, "recipe.yaml"))
				if err != nil {
					t.Fatal(err)
				}
				r, err := recipes.Parse(data)
				if err != nil {
					t.Fatal(err)
				}
				keeps := e.sql() || e.ID == engineValkey
				if keeps != (r.Upgrade.Strategy == "snapshot-then-replace") || keeps != r.Uninstall.Keeps() {
					t.Errorf("upgrade %+v, uninstall keeps data %v", r.Upgrade, r.Uninstall.Keeps())
				}
				if r.Tests.TimeoutSeconds == 0 || !slices.ContainsFunc(r.Health, func(h recipes.HealthCheck) bool { return h.Type == reconcile.CheckUnit }) {
					t.Errorf("tests %+v, health %+v", r.Tests, r.Health)
				}
				te := newEnv(t)
				ctx := context.Background()
				values, err := r.Values(r.Tests.Inputs)
				if err != nil {
					t.Fatal(err)
				}
				req, err := r.Request(values, store.ServerScope(), te.Kinds)
				if err != nil {
					t.Fatal(err)
				}
				cs := te.MustApply(t, req)
				srv := te.serverObj(t, cs.Changes[0].ID)
				if srv.Status.Phase != store.PhaseReady || srv.Spec.Engine != e.ID || srv.Spec.Version != v.Version || srv.Spec.Default {
					t.Fatalf("the server: %+v %+v", srv.Spec, srv.Status.Status)
				}
				if srv.Labels["racksail.com/recipe"] != id {
					t.Errorf("the server's labels: %v", srv.Labels)
				}
				for _, hc := range r.Health {
					switch hc.Type {
					case reconcile.CheckUnit:
						target := strings.ReplaceAll(hc.Target, "${inputs.name}", fmt.Sprint(values["name"]))
						err := reconcile.AgentChecker{Agent: te.Agent, Interval: 10 * time.Millisecond}.Check(ctx, "",
							reconcile.HealthCheck{Name: id, Type: hc.Type, Target: target, Expect: hc.Expect, Timeout: 5 * time.Second})
						if err != nil {
							t.Errorf("the unit check: %v", err)
						}
					case recipes.HealthResource:
						if hc.Target != "server" {
							t.Errorf("a resource check of %s", hc.Target)
						}
					default:
						t.Errorf("a %s check, which a fresh server can't pass without a client", hc.Type)
					}
				}
			})
		}
	}
}

// Upgrading a service item, to a new revision of its recipe, keeps the
// server as it was made, on its version, port and password, and keeps
// what it holds, whether or not the item keeps data.
func TestServiceItemUpgradesKeepTheServer(t *testing.T) {
	for _, id := range []string{"mariadb-11-8", "valkey-8-1", "memcached-1-6"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			data, err := os.ReadFile(filepath.Join(catalogServices, id, "recipe.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			r, err := recipes.Parse(data)
			if err != nil {
				t.Fatal(err)
			}
			files := fstest.MapFS{id + ".yaml": {Data: data}}
			var engine *recipes.Engine
			te := newEnvWith(t, modulestest.Options{
				Kinds: []store.Kind{recipes.InstallationKind, recipes.ServerInstallationKind},
				Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
					engine = recipes.NewEngine(recipes.EngineOptions{
						Store: svc.Store, Kinds: svc.Kinds, Logger: slog.New(slog.DiscardHandler),
						ModuleRecipes: func(m string) (fs.FS, bool) { return files, m == "databases" },
						ModuleOn:      func(m string) bool { return svc.Modules.State(m).IsOn() },
					})
					return engine.Reconcilers()
				},
			})
			req, err := engine.InstallRequest(ctx, recipes.InstallInput{Source: recipes.Source{Module: "databases", Item: id}, Scope: store.ServerScope(), Inputs: r.Tests.Inputs})
			if err != nil {
				t.Fatal(err)
			}
			if req.Title != "Install "+r.Name {
				t.Errorf("the install is called %q", req.Title)
			}
			te.MustApply(t, req)
			inst := req.Changes[0].ID
			obj, err := engine.Installation(ctx, inst)
			if err != nil {
				t.Fatal(err)
			}
			srv := obj.Spec.Resources[0].ID
			before := te.serverObj(t, srv)

			files[id+".yaml"] = &fstest.MapFile{Data: recipestest.NextRevision(t, data)}
			req, err = engine.UpgradeRequest(ctx, inst, recipes.UpgradeInput{})
			if err != nil {
				t.Fatal(err)
			}
			if req.Title != "Upgrade "+r.Name {
				t.Errorf("the upgrade is called %q", req.Title)
			}
			te.MustApply(t, req)
			after := te.serverObj(t, srv)
			if after.Status.Phase != store.PhaseReady || !reflect.DeepEqual(after.Spec, before.Spec) {
				t.Fatalf("after the upgrade the server is %s with %+v, not %+v", after.Status.Phase, after.Spec, before.Spec)
			}
			if obj, err := engine.Installation(ctx, inst); err != nil || obj.Spec.Revision != r.Revision+1 || obj.Spec.Version != r.Version {
				t.Fatalf("the installation after the upgrade: %+v, %v", obj, err)
			}
		})
	}
}
