package recipes

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An upgrade replaces a spec whole, so what the kind filled in when the
// resource was made, and what neither version of the recipe sets, is
// carried into it; what the new version sets wins, and what the old one
// set and the new one dropped goes.
func TestCarryKeepsWhatTheRecipesDontSet(t *testing.T) {
	doc := map[string]any{
		"name":    "films",
		"web":     map[string]any{"port": 8097, "publish": true},
		"volumes": []any{map[string]any{"name": "config"}},
	}
	cur := map[string]any{
		"name":    "films",
		"dataDir": "/srv/racksail/containers/films",
		"web":     map[string]any{"port": 8096, "publish": true, "localPort": 20001},
		"volumes": []any{map[string]any{"name": "config"}, map[string]any{"name": "cache"}},
		"env":     map[string]any{"JELLYFIN_CACHE": "/cache"},
		"labels":  map[string]any{"owner": "family"},
	}
	set := map[string]any{
		"name":    "${inputs.name}",
		"web":     map[string]any{"port": 8096, "publish": true},
		"volumes": []any{},
		"env":     map[string]any{"JELLYFIN_CACHE": "/cache"},
	}
	carry(doc, cur, set)
	want := map[string]any{
		"name":    "films",
		"dataDir": "/srv/racksail/containers/films",
		"web":     map[string]any{"port": 8097, "publish": true, "localPort": 20001},
		"volumes": []any{map[string]any{"name": "config"}},
		"labels":  map[string]any{"owner": "family"},
	}
	if !reflect.DeepEqual(doc, want) {
		t.Errorf("carried = %v\nwant %v", doc, want)
	}
}

// Uninstalling keeps what a kept resource refers to, however far down,
// and nothing else.
func TestKeepReferenced(t *testing.T) {
	ids := map[string]store.ID{}
	var resources []InstalledResource
	for _, name := range []string{"network", "database", "server", "cache", "models"} {
		ids[name] = store.NewID("res")
		resources = append(resources, InstalledResource{Name: name, Kind: "test." + name, ID: ids[name]})
	}
	specs := map[store.ID][]byte{
		ids["network"]:  []byte(`{"name":"photos"}`),
		ids["database"]: []byte(`{"network":"` + string(ids["network"]) + `"}`),
		ids["server"]:   []byte(`{"database":"` + string(ids["database"]) + `","cache":"` + string(ids["cache"]) + `"}`),
		ids["cache"]:    []byte(`{"models":"` + string(ids["models"]) + `"}`),
		ids["models"]:   []byte(`{}`),
	}
	kept := map[store.ID]bool{ids["cache"]: true}
	keepReferenced(resources, specs, nil, kept)
	for name, want := range map[string]bool{"network": false, "database": false, "server": false, "cache": true, "models": true} {
		if kept[ids[name]] != want {
			t.Errorf("keeping the cache keeps the %s: %v", name, kept[ids[name]])
		}
	}
	kept = map[store.ID]bool{ids["server"]: true}
	keepReferenced(resources, specs, nil, kept)
	for name := range ids {
		if !kept[ids[name]] {
			t.Errorf("keeping the server, which refers to the rest, doesn't keep the %s", name)
		}
	}
	// What a kept resource needs is kept too, though its spec doesn't
	// name it, and so is what that refers to.
	kept = map[store.ID]bool{ids["models"]: true}
	keepReferenced(resources, specs, map[store.ID][]store.ID{ids["models"]: {ids["database"]}}, kept)
	for name, want := range map[string]bool{"network": true, "database": true, "server": false, "cache": false, "models": true} {
		if kept[ids[name]] != want {
			t.Errorf("keeping the models, which need the database, keeps the %s: %v", name, kept[ids[name]])
		}
	}
}

// A kept resource needs what its recipe says it depends on that holds no
// data worth keeping, whatever its kind, such as the user a site connects
// to its database as or a worker whose volumes are all caches; what holds
// data worth keeping is asked on its own whether it stays.
func TestNeeds(t *testing.T) {
	r, err := Parse([]byte(`format: 1
kind: app
id: shop
name: Shop
version: "1.0"
summary: A shop.
description: A shop and its database.
license: MIT
licenseClass: open-source
homepage: https://example.com/
source: https://example.com/shop
maintainers: [{name: Maintainers, github: example}]
resources:
  - {name: database, kind: test.database, spec: {}}
  - {name: user, kind: test.user, spec: {database: "${resources.database.id}"}, dependsOn: [database]}
  - {name: worker, kind: test.app, spec: {}}
  - {name: site, kind: test.site, spec: {database: "${resources.database.id}"}, dependsOn: [user, worker]}
`))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]store.ID{}
	var resources []InstalledResource
	for _, res := range r.Resources {
		ids[res.Name] = store.NewID("res")
		resources = append(resources, InstalledResource{Name: res.Name, Kind: res.Kind, ID: ids[res.Name]})
	}
	// The database and the site hold data worth keeping; the user is of a
	// kind that holds none, and the worker of one that does but holds
	// none now.
	holds := map[store.ID]bool{ids["database"]: true, ids["site"]: true}
	got := needs(r, resources, holds)
	if want := []store.ID{ids["user"], ids["worker"]}; !slices.Equal(got[ids["site"]], want) || len(got[ids["user"]]) != 0 {
		t.Errorf("the site needs %v, the user %v; want %v", got[ids["site"]], got[ids["user"]], want)
	}
	holds[ids["worker"]] = true
	if got := needs(r, resources, holds); !slices.Equal(got[ids["site"]], []store.ID{ids["user"]}) {
		t.Errorf("the site needs %v though its worker holds data of its own; want only the user, %s", got[ids["site"]], ids["user"])
	}
	if needs(nil, resources, holds) != nil {
		t.Error("an installation whose recipe can't be read needs something")
	}
}

func TestHasFeature(t *testing.T) {
	v2 := []string{"fpu", "sse2", "cx16", "lahf_lm", "pni", "popcnt", "sse4_1", "sse4_2", "ssse3"}
	for _, c := range []struct {
		name    string
		facts   system.MachineFacts
		feature string
		want    bool
	}{
		{"an x86-64-v2 processor", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: v2}}, "x86-64-v2", true},
		{"a first x86-64 processor", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: []string{"fpu", "sse2", "cx16", "lahf_lm"}}}, "x86-64-v2", false},
		{"a processor without SSE3", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: slices.DeleteFunc(slices.Clone(v2), func(f string) bool { return f == "pni" })}}, "x86-64-v2", false},
		{"an ARM processor", system.MachineFacts{Arch: "arm64", CPU: system.CPUInfo{Flags: []string{"fp", "asimd"}}}, "x86-64-v2", true},
		{"a processor flag", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: v2}}, "sse4_2", true},
		{"a missing processor flag", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: v2}}, "avx2", false},
		{"KVM", system.MachineFacts{Arch: "amd64", KVM: true}, "kvm", true},
		{"no IOMMU", system.MachineFacts{Arch: "amd64", KVM: true}, "iommu", false},
	} {
		if got := HasFeature(c.facts, c.feature); got != c.want {
			t.Errorf("%s has %s: %v, want %v", c.name, c.feature, got, c.want)
		}
	}
}

// An upgrade that keeps a password given at install doesn't check the
// placeholder standing in for it against the input's pattern.
func TestUpgradeKeepsPasswordsWithAPattern(t *testing.T) {
	ctx := context.Background()
	recipe := strings.Replace(wordpress, "{name: dbPassword, type: password, label: Database password, required: true}",
		`{name: dbPassword, type: password, label: Database password, required: true, pattern: "[a-z ]{12,64}"}`, 1) +
		"health:\n  - {type: resource, target: site}\n"
	c := newCatalogServer(t)
	c.add(recipe, nil)
	p := newPanel(t, nil)
	cat := p.addCatalog(t, c, c.srv.URL)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	req, err := p.recipes.InstallRequest(ctx, InstallInput{
		Source: Source{Catalog: cat, Item: "wordpress"}, Scope: p.newAccount(t),
		Inputs: map[string]any{"domain": "blog.example.com", "dbPassword": "correct horse"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cs := p.submit(t, req); cs.State != changeset.StateApplied {
		t.Fatalf("install: %s %s", cs.State, cs.Error)
	}
	id := req.Changes[0].ID
	c.add(strings.Replace(recipe, `version: "6.8.3"`, `version: "6.9.0"`, 1), nil)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	// A password given again is still held to the pattern.
	if _, err := p.recipes.UpgradeRequest(ctx, id, UpgradeInput{Inputs: map[string]any{"dbPassword": "short"}}); !ErrBadInput.Is(err) {
		t.Errorf("a password given again that doesn't match: %v", err)
	}
	up, err := p.recipes.UpgradeRequest(ctx, id, UpgradeInput{})
	if err != nil {
		t.Fatalf("upgrading without the password again: %v", err)
	}
	if cs := p.submit(t, up); cs.State != changeset.StateApplied {
		t.Fatalf("upgrade: %s %s", cs.State, cs.Error)
	}
}

// A new version may take away a choice, as one that doesn't run on PHP 8.3
// any more does. Its default goes for whoever had chosen that, and what it
// still offers stays chosen.
func TestUpgradeReplacesAChoiceThatIsGone(t *testing.T) {
	ctx := context.Background()
	recipe := wordpress + "health:\n  - {type: resource, target: site}\n"
	newer := strings.Replace(recipe, `version: "6.8.3"`, `version: "7.0.0"`, 1)
	newer = strings.Replace(newer, `default: "8.4", options: [{value: "8.3", label: PHP 8.3}, {value: "8.4", label: PHP 8.4}]`,
		`default: "8.5", options: [{value: "8.4", label: PHP 8.4}, {value: "8.5", label: PHP 8.5}]`, 1)
	for chosen, want := range map[string]string{"8.3": "8.5", "8.4": "8.4"} {
		c := newCatalogServer(t)
		c.add(recipe, nil)
		p := newPanel(t, nil)
		cat := p.addCatalog(t, c, c.srv.URL)
		if _, err := p.catalogs.Sync(ctx, cat); err != nil {
			t.Fatal(err)
		}
		req, err := p.recipes.InstallRequest(ctx, InstallInput{
			Source: Source{Catalog: cat, Item: "wordpress"}, Scope: p.newAccount(t),
			Inputs: map[string]any{"domain": "blog.example.com", "dbPassword": "correct horse", "php": chosen},
		})
		if err != nil {
			t.Fatal(err)
		}
		if cs := p.submit(t, req); cs.State != changeset.StateApplied {
			t.Fatalf("install: %s %s", cs.State, cs.Error)
		}
		id := req.Changes[0].ID
		c.add(newer, nil)
		if _, err := p.catalogs.Sync(ctx, cat); err != nil {
			t.Fatal(err)
		}
		// One given with the upgrade has to be there.
		if _, err := p.recipes.UpgradeRequest(ctx, id, UpgradeInput{Inputs: map[string]any{"php": "8.3"}}); !ErrBadInput.Is(err) {
			t.Errorf("a choice that is gone, given again: %v", err)
		}
		up, err := p.recipes.UpgradeRequest(ctx, id, UpgradeInput{})
		if err != nil {
			t.Fatalf("upgrading from PHP %s: %v", chosen, err)
		}
		if cs := p.submit(t, up); cs.State != changeset.StateApplied {
			t.Fatalf("upgrade: %s %s", cs.State, cs.Error)
		}
		inst, err := InstallationKind.Get(ctx, p.store, id)
		if err != nil {
			t.Fatal(err)
		}
		if got := inst.Spec.Inputs["php"]; got != want {
			t.Errorf("chosen PHP %s becomes %v, want %s", chosen, got, want)
		}
		for _, res := range inst.Spec.Resources {
			if res.Name != "site" {
				continue
			}
			site, err := p.store.Get(ctx, res.ID)
			if err != nil || !strings.Contains(string(site.Spec), `"php":"`+want+`"`) {
				t.Errorf("the site's spec after the upgrade from PHP %s: %s, %v", chosen, site.Spec, err)
			}
		}
	}
}

// Uninstalling with the data keeps what holds data worth keeping, and
// what that refers to or its entry in the recipe depends on, and removes
// the rest, such as a resource of a kind that holds data that holds none
// now and that nothing kept needs.
func TestUninstallKeepsWhatHoldsData(t *testing.T) {
	ctx := context.Background()
	recipe := wordpress + "health:\n  - {type: resource, target: site}\n"
	for _, tc := range []struct {
		name               string
		holds              map[string]bool
		keepSite, keepData bool
		// byName installs a site that gives its database's name rather
		// than its ID, as an app reaches its broker by its host name, so
		// only the site's entry in the recipe ties them.
		byName bool
	}{
		// The site refers to its database, which stays with it.
		{"the site holds data", map[string]bool{"web.site": true, "databases.database": false}, true, true, false},
		{"the database holds data", map[string]bool{"web.site": false, "databases.database": true}, false, true, false},
		{"neither holds any", map[string]bool{"web.site": false, "databases.database": false}, false, false, false},
		// The site depends on its database, which holds nothing worth
		// keeping but which the site can't do without.
		{"the site needs a database that holds none", map[string]bool{"web.site": true, "databases.database": false}, true, true, true},
		{"the database holds data, the site none", map[string]bool{"web.site": false, "databases.database": true}, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCatalogServer(t)
			if tc.byName {
				c.add(strings.Replace(recipe, `database: "${resources.db.id}"`, "database: wordpress", 1), nil)
			} else {
				c.add(recipe, nil)
			}
			p := newPanel(t, func(o *EngineOptions) {
				o.DataKinds = func(kind string) bool { return kind == "web.site" || kind == "databases.database" }
				o.HoldsData = func(ctx context.Context, r *store.Resource) (bool, error) { return tc.holds[r.Kind], nil }
			})
			cat := p.addCatalog(t, c, c.srv.URL)
			if _, err := p.catalogs.Sync(ctx, cat); err != nil {
				t.Fatal(err)
			}
			req, err := p.recipes.InstallRequest(ctx, InstallInput{
				Source: Source{Catalog: cat, Item: "wordpress"}, Scope: p.newAccount(t),
				Inputs: map[string]any{"domain": "blog.example.com", "dbPassword": "correct horse"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if cs := p.submit(t, req); cs.State != changeset.StateApplied {
				t.Fatalf("install: %s %s", cs.State, cs.Error)
			}
			inst, err := InstallationKind.Get(ctx, p.store, req.Changes[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			un, err := p.recipes.UninstallRequest(ctx, inst.ID, UninstallInput{})
			if err != nil {
				t.Fatal(err)
			}
			if cs := p.submit(t, un); cs.State != changeset.StateApplied {
				t.Fatalf("uninstall: %s %s", cs.State, cs.Error)
			}
			for _, res := range inst.Spec.Resources {
				want := tc.keepSite
				if res.Kind == "databases.database" {
					want = tc.keepData
				}
				r, err := p.store.Get(ctx, res.ID)
				kept := err == nil && !r.Deleted() && r.Labels["racksail.com/kept-from"] == "wordpress"
				if kept != want {
					t.Errorf("the %s is kept: %v, want %v", res.Name, kept, want)
				}
			}
		})
	}
}

// An upgrade to a version that drops resources keeps those that hold data
// worth keeping, as uninstalling with the data does, and what they refer
// to or need, detached from the installation, and removes the rest.
func TestUpgradeKeepsWhatItDropsThatHoldsData(t *testing.T) {
	ctx := context.Background()
	v1 := wordpress + "health:\n  - {type: resource, target: wordpress}\n"
	// 6.9.0 keeps the posts in a database of its own and serves no site,
	// so the site and the database 6.8.3 made are dropped.
	v2 := strings.Replace(v1[:strings.Index(v1, "resources:\n")], `version: "6.8.3"`, `version: "6.9.0"`, 1) +
		"resources:\n  - name: posts\n    kind: databases.database\n    spec: {name: posts, owner: {password: \"${inputs.dbPassword}\"}}\n" +
		"health:\n  - {type: resource, target: posts}\n"
	for _, tc := range []struct {
		name                   string
		dataKinds, holds       map[string]bool
		keepSite, keepDatabase bool
		// byName installs a 6.8.3 whose site gives its database's name
		// rather than its ID, so only its entry in the recipe ties them.
		byName bool
	}{
		// The site refers to its database, which stays with it.
		{"the site holds data", map[string]bool{"web.site": true, "databases.database": true}, map[string]bool{"web.site": true}, true, true, false},
		{"the database holds data", map[string]bool{"web.site": true, "databases.database": true}, map[string]bool{"databases.database": true}, false, true, false},
		{"neither holds any now", map[string]bool{"web.site": true, "databases.database": true}, nil, false, false, false},
		{"sites hold none of their own", map[string]bool{"databases.database": true}, map[string]bool{"web.site": true, "databases.database": true}, false, true, false},
		// What the kept site's entry in 6.8.3 depends on stays with it,
		// whether its kind holds no data or it holds none worth keeping.
		{"the site needs a database that holds none", map[string]bool{"web.site": true}, map[string]bool{"web.site": true}, true, true, true},
		{"the site needs a database that holds none now", map[string]bool{"web.site": true, "databases.database": true}, map[string]bool{"web.site": true}, true, true, true},
		{"the database holds data of its own", map[string]bool{"web.site": true, "databases.database": true}, map[string]bool{"databases.database": true}, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCatalogServer(t)
			installed := v1
			if tc.byName {
				installed = strings.Replace(v1, `database: "${resources.db.id}"`, "database: wordpress", 1)
			}
			c.add(installed, nil)
			p := newPanel(t, func(o *EngineOptions) {
				o.DataKinds = func(kind string) bool { return tc.dataKinds[kind] }
				o.HoldsData = func(ctx context.Context, r *store.Resource) (bool, error) { return tc.holds[r.Kind], nil }
			})
			cat := p.addCatalog(t, c, c.srv.URL)
			if _, err := p.catalogs.Sync(ctx, cat); err != nil {
				t.Fatal(err)
			}
			req, err := p.recipes.InstallRequest(ctx, InstallInput{
				Source: Source{Catalog: cat, Item: "wordpress"}, Scope: p.newAccount(t),
				Inputs: map[string]any{"domain": "blog.example.com", "dbPassword": "correct horse"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if cs := p.submit(t, req); cs.State != changeset.StateApplied {
				t.Fatalf("install: %s %s", cs.State, cs.Error)
			}
			before, err := InstallationKind.Get(ctx, p.store, req.Changes[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			c.add(v2, nil)
			if _, err := p.catalogs.Sync(ctx, cat); err != nil {
				t.Fatal(err)
			}
			up, err := p.recipes.UpgradeRequest(ctx, before.ID, UpgradeInput{Inputs: map[string]any{"dbPassword": "correct horse"}})
			if err != nil {
				t.Fatal(err)
			}
			if cs := p.submit(t, up); cs.State != changeset.StateApplied {
				t.Fatalf("upgrade: %s %s", cs.State, cs.Error)
			}
			after, err := InstallationKind.Get(ctx, p.store, before.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(after.Spec.Resources) != 1 || after.Spec.Resources[0].Name != "posts" {
				t.Errorf("after the upgrade the installation has %+v", after.Spec.Resources)
			}
			for _, res := range before.Spec.Resources {
				want := tc.keepSite
				if res.Kind == "databases.database" {
					want = tc.keepDatabase
				}
				r, err := p.store.Get(ctx, res.ID)
				kept := err == nil && !r.Deleted() && r.Labels["racksail.com/kept-from"] == "wordpress"
				if gone := store.ErrNotFound.Is(err) || err == nil && r.Deleted(); kept != want || !kept && !gone {
					t.Errorf("the %s is kept: %v, want %v (%v)", res.Name, kept, want, err)
				}
			}
		})
	}
}

// Uninstalling, or an upgrade that drops a resource, leaves what something
// else still uses in place, detached, as it does what holds data, with
// what it refers to; the engine asks with its store in the context.
func TestWhatIsStillUsedStays(t *testing.T) {
	ctx := context.Background()
	v1 := wordpress + "health:\n  - {type: resource, target: wordpress}\n"
	v2 := strings.Replace(v1[:strings.Index(v1, "resources:\n")], `version: "6.8.3"`, `version: "6.9.0"`, 1) +
		"resources:\n  - name: posts\n    kind: databases.database\n    spec: {name: posts, owner: {password: \"${inputs.dbPassword}\"}}\n" +
		"health:\n  - {type: resource, target: posts}\n"
	for _, tc := range []struct {
		name               string
		used               string
		upgrade            bool
		keepSite, keepData bool
	}{
		{"uninstalling, the database used", "databases.database", false, false, true},
		// The site refers to its database, which stays with it.
		{"uninstalling, the site used", "web.site", false, true, true},
		{"uninstalling, nothing used", "", false, false, false},
		{"upgrading, the database used", "databases.database", true, false, true},
		{"upgrading, nothing used", "", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCatalogServer(t)
			c.add(v1, nil)
			var asked []string
			p := newPanel(t, func(o *EngineOptions) {
				o.DataKinds = func(string) bool { return false }
				o.InUse = func(ctx context.Context, r *store.Resource) (bool, error) {
					if _, ok := store.ReaderFrom(ctx); !ok {
						t.Error("the engine asks without its store")
					}
					asked = append(asked, r.Kind)
					return r.Kind == tc.used, nil
				}
			})
			cat := p.addCatalog(t, c, c.srv.URL)
			if _, err := p.catalogs.Sync(ctx, cat); err != nil {
				t.Fatal(err)
			}
			req, err := p.recipes.InstallRequest(ctx, InstallInput{Source: Source{Catalog: cat, Item: "wordpress"}, Scope: p.newAccount(t),
				Inputs: map[string]any{"domain": "blog.example.com", "dbPassword": "correct horse"}})
			if err != nil {
				t.Fatal(err)
			}
			if cs := p.submit(t, req); cs.State != changeset.StateApplied {
				t.Fatalf("install: %s %s", cs.State, cs.Error)
			}
			inst, err := InstallationKind.Get(ctx, p.store, req.Changes[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			var next changeset.Request
			if tc.upgrade {
				c.add(v2, nil)
				if _, err := p.catalogs.Sync(ctx, cat); err != nil {
					t.Fatal(err)
				}
				next, err = p.recipes.UpgradeRequest(ctx, inst.ID, UpgradeInput{Inputs: map[string]any{"dbPassword": "correct horse"}})
			} else {
				next, err = p.recipes.UninstallRequest(ctx, inst.ID, UninstallInput{})
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(asked, "web.site") || !slices.Contains(asked, "databases.database") {
				t.Errorf("the engine asked about %v", asked)
			}
			if cs := p.submit(t, next); cs.State != changeset.StateApplied {
				t.Fatalf("%s: %s %s", next.Title, cs.State, cs.Error)
			}
			for _, res := range inst.Spec.Resources {
				want := tc.keepSite
				if res.Kind == "databases.database" {
					want = tc.keepData
				}
				r, err := p.store.Get(ctx, res.ID)
				kept := err == nil && !r.Deleted() && r.Labels["racksail.com/kept-from"] == "wordpress"
				if gone := store.ErrNotFound.Is(err) || err == nil && r.Deleted(); kept != want || !kept && !gone {
					t.Errorf("the %s is kept: %v, want %v (%v)", res.Name, kept, want, err)
				}
			}
		})
	}
}
