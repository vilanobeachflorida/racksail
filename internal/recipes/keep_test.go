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
	keepReferenced(resources, specs, kept)
	for name, want := range map[string]bool{"network": false, "database": false, "server": false, "cache": true, "models": true} {
		if kept[ids[name]] != want {
			t.Errorf("keeping the cache keeps the %s: %v", name, kept[ids[name]])
		}
	}
	kept = map[store.ID]bool{ids["server"]: true}
	keepReferenced(resources, specs, kept)
	for name := range ids {
		if !kept[ids[name]] {
			t.Errorf("keeping the server, which refers to the rest, doesn't keep the %s", name)
		}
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

// Uninstalling with the data keeps what holds data worth keeping, and
// what that refers to, and removes the rest, such as a resource of a kind
// that holds data that holds none now.
func TestUninstallKeepsWhatHoldsData(t *testing.T) {
	ctx := context.Background()
	c := newCatalogServer(t)
	c.add(wordpress+"health:\n  - {type: resource, target: site}\n", nil)
	for _, tc := range []struct {
		name               string
		holds              map[string]bool
		keepSite, keepData bool
	}{
		// The site refers to its database, which stays with it.
		{"the site holds data", map[string]bool{"web.site": true, "databases.database": false}, true, true},
		{"the database holds data", map[string]bool{"web.site": false, "databases.database": true}, false, true},
		{"neither holds any", map[string]bool{"web.site": false, "databases.database": false}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
// to, detached from the installation, and removes the rest.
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
	}{
		// The site refers to its database, which stays with it.
		{"the site holds data", map[string]bool{"web.site": true, "databases.database": true}, map[string]bool{"web.site": true}, true, true},
		{"the database holds data", map[string]bool{"web.site": true, "databases.database": true}, map[string]bool{"databases.database": true}, false, true},
		{"neither holds any now", map[string]bool{"web.site": true, "databases.database": true}, nil, false, false},
		{"sites hold none of their own", map[string]bool{"databases.database": true}, map[string]bool{"web.site": true, "databases.database": true}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCatalogServer(t)
			c.add(v1, nil)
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
