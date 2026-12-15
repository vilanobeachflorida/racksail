package recipes

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

const hello = `
format: 1
kind: app
id: hello
name: Hello
version: "1.0.0"
summary: A site that says hello.
license: MIT
licenseClass: open-source
maintainers: [{name: Racksail maintainers}]
requires: {modules: [web]}
inputs:
  - {name: domain, type: domain, label: Domain, required: true}
resources:
  - name: site
    kind: web.site
    spec: {domains: ["${inputs.domain}"], php: "8.4", workers: 1, database: ""}
health:
  - {type: resource, target: site}
`

// write previews one change to an installation made by hand.
func (p *panel) write(t *testing.T, kind store.Kind, op changeset.Op, id store.ID, scope store.Scope, s InstallationSpec) error {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	ch := changeset.Change{Op: op, Kind: kind.Info().Name, ID: id, Spec: raw}
	if op == changeset.OpCreate {
		ch.Scope = scope
	}
	_, err = p.engine.Submit(context.Background(), changeset.Request{Actor: p.admin, DryRun: true, Changes: []changeset.Change{ch}})
	return err
}

// An installation is only what the engine builds: a recipe its catalog's
// signed index or its module offers, listing its own resources. One written
// by hand that says anything else is refused, through whatever change it
// comes, while putting back what an installation was, as an undo does,
// isn't.
func TestInstallationsAreWhatTheirSourceOffers(t *testing.T) {
	ctx := context.Background()
	srv := healthServer(t)
	c := newCatalogServer(t)
	c.add(checkedRecipe(srv), nil)
	shipped := fstest.MapFS{"hello.yaml": {Data: []byte(hello)}}
	p := newPanel(t, func(o *EngineOptions) {
		o.ModuleRecipes = func(id string) (fs.FS, bool) { return shipped, id == "web" }
	})
	cat := p.addCatalog(t, c, c.srv.URL)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	mine, theirs := p.newAccount(t), p.newAccount(t)
	req, err := p.recipes.InstallRequest(ctx, InstallInput{
		Source: Source{Catalog: cat, Item: "wordpress"}, Scope: mine, Inputs: map[string]any{"domain": "blog.example.com", "dbPassword": "correct horse"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cs := p.submit(t, req); cs.State != changeset.StateApplied {
		t.Fatalf("what the engine builds installs: %s %s", cs.State, cs.Error)
	}
	inst, err := InstallationKind.Get(ctx, p.store, req.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}

	// A recipe of one's own, with the checksum to match, isn't the one the
	// catalog signed.
	forged := inst.Spec
	forged.Recipe = strings.Replace(inst.Spec.Recipe, srv.URL, "https://attacker.example", 1)
	forged.RecipeSHA256 = hashOf([]byte(forged.Recipe))
	forged.Resources = nil
	if err := p.write(t, InstallationKind, changeset.OpCreate, "", theirs, forged); !errors.Is(err, ErrNotFromSource) || !strings.Contains(i18n.From(err).Message, "lists another recipe") {
		t.Errorf("a recipe the catalog didn't sign: %v", err)
	}
	// Nor is a recipe whose checksum is some other recipe's.
	lie := forged
	lie.RecipeSHA256 = inst.Spec.RecipeSHA256
	if err := p.write(t, InstallationKind, changeset.OpCreate, "", theirs, lie); !errors.Is(err, i18n.ErrInvalid) {
		t.Errorf("a checksum that isn't the recipe's: %v", err)
	}
	// Nor is saying it comes from somewhere it doesn't: Racksail's own
	// catalog, another index, another catalog or a module.
	for name, change := range map[string]func(*InstallationSpec){
		"official":      func(s *InstallationSpec) { s.Official = true },
		"another index": func(s *InstallationSpec) { s.IndexSHA256 = strings.Repeat("0", 64) },
		"another name":  func(s *InstallationSpec) { s.CatalogName = "official" },
		"no catalog":    func(s *InstallationSpec) { s.Catalog = store.NewID("cat") },
		"a module": func(s *InstallationSpec) {
			s.Source, s.Catalog, s.CatalogName, s.IndexSHA256, s.Module = SourceModule, "", "", "", "web"
		},
	} {
		s := inst.Spec
		s.Resources = nil
		change(&s)
		if err := p.write(t, InstallationKind, changeset.OpCreate, "", theirs, s); !errors.Is(err, ErrNotFromSource) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A recipe the recipe schema refuses is said to be so in the catalog's
	// words, at the fields of the recipe, never the validator's own.
	broken := inst.Spec
	broken.Resources = nil
	broken.Recipe = "check: true\nformat: 1\n"
	broken.RecipeSHA256 = hashOf([]byte(broken.Recipe))
	err = p.write(t, InstallationKind, changeset.OpCreate, "", theirs, broken)
	fields := i18n.From(err).Fields
	if !errors.Is(err, i18n.ErrInvalid) || len(fields) == 0 {
		t.Fatalf("a recipe the schema refuses: %v", err)
	}
	found := map[string]bool{}
	for _, f := range fields {
		found[f.Path+" "+string(f.Code)] = true
		if strings.Contains(f.Message, "jsonschema") || strings.Contains(f.Message, "doesn't match the") || strings.Contains(f.Message, "\n") {
			t.Errorf("the validator's own words reached the field %s: %q", f.Path, f.Message)
		}
	}
	for _, want := range []string{"spec.recipe.kind core.required", "spec.recipe.check core.unknown_name"} {
		if !found[want] {
			t.Errorf("the fields of a broken recipe = %v, want %s among them", fields, want)
		}
	}

	// Nor anything the recipe it carries doesn't say.
	for name, change := range map[string]func(*InstallationSpec){
		"another version": func(s *InstallationSpec) { s.Version = "9.9.9" },
		"another license": func(s *InstallationSpec) { s.LicenseClass = Proprietary },
		"a password":      func(s *InstallationSpec) { s.Inputs = map[string]any{"dbPassword": "kept"} },
		"another input":   func(s *InstallationSpec) { s.Inputs = map[string]any{"shell": "rm -rf /"} },
		"a bad input":     func(s *InstallationSpec) { s.Inputs = map[string]any{"domain": "not a domain"} },
		"another kind": func(s *InstallationSpec) {
			s.Resources = []InstalledResource{{Name: "site", Kind: "databases.database", ID: store.NewID("db")}}
		},
		"an unknown one": func(s *InstallationSpec) {
			s.Resources = []InstalledResource{{Name: "cache", Kind: "web.site", ID: store.NewID("site")}}
		},
	} {
		s := inst.Spec
		s.Resources = nil
		change(&s)
		if err := p.write(t, InstallationKind, changeset.OpCreate, "", theirs, s); !errors.Is(err, i18n.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The catalog's own recipe, in another account, can't claim this one's
	// database and site, whose status its health checks would read.
	if err := p.write(t, InstallationKind, changeset.OpCreate, "", theirs, inst.Spec); !errors.Is(err, ErrForeignResource) {
		t.Errorf("another account's resources: %v", err)
	}
	stolen := inst.Spec
	stolen.Resources = []InstalledResource{{Name: "site", Kind: "web.site", ID: inst.Spec.Resources[0].ID}}
	if err := p.write(t, InstallationKind, changeset.OpCreate, "", mine, stolen); !errors.Is(err, ErrForeignResource) {
		t.Errorf("a database listed as a site: %v", err)
	}
	// Changing the installation by hand is held to the same.
	changed := inst.Spec
	changed.Recipe, changed.RecipeSHA256 = forged.Recipe, forged.RecipeSHA256
	if err := p.write(t, InstallationKind, changeset.OpUpdate, inst.ID, store.Scope{}, changed); !errors.Is(err, ErrNotFromSource) {
		t.Errorf("an update to a recipe of one's own: %v", err)
	}
	moved := inst.Spec
	moved.Item = "ghost"
	if err := p.write(t, InstallationKind, changeset.OpUpdate, inst.ID, store.Scope{}, moved); !errors.Is(err, i18n.ErrInvalid) {
		t.Errorf("moving it to another item: %v", err)
	}
	// Writing what it already is changes nothing about where it came from.
	if err := p.write(t, InstallationKind, changeset.OpUpdate, inst.ID, store.Scope{}, inst.Spec); err != nil {
		t.Errorf("writing it unchanged: %v", err)
	}

	// A module's recipe is the one it ships.
	req, err = p.recipes.InstallRequest(ctx, InstallInput{Source: Source{Module: "web", Item: "hello"}, Scope: mine, Inputs: map[string]any{"domain": "hello.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if cs := p.submit(t, req); cs.State != changeset.StateApplied {
		t.Fatalf("installing from a module: %s %s", cs.State, cs.Error)
	}
	fromModule, _ := InstallationKind.Get(ctx, p.store, req.Changes[0].ID)
	other := fromModule.Spec
	other.Recipe = strings.Replace(hello, "says hello", "says something else", 1)
	other.RecipeSHA256, other.Resources = hashOf([]byte(other.Recipe)), nil
	if err := p.write(t, InstallationKind, changeset.OpCreate, "", mine, other); !errors.Is(err, ErrNotFromSource) || !strings.Contains(i18n.From(err).Message, "web module") {
		t.Errorf("a recipe the module doesn't ship: %v", err)
	}
	other = fromModule.Spec
	other.Official, other.Resources = false, nil
	if err := p.write(t, InstallationKind, changeset.OpCreate, "", mine, other); !errors.Is(err, ErrNotFromSource) {
		t.Errorf("a module's recipe that isn't official: %v", err)
	}
	other = fromModule.Spec
	other.Resources = nil
	if err := p.write(t, ServerInstallationKind, changeset.OpCreate, "", store.ServerScope(), other); err != nil {
		t.Errorf("the module's recipe, on the server: %v", err)
	}

	// Once the catalog moved on, the first version isn't offered any more,
	// yet undoing the upgrade puts it back.
	c.add(strings.Replace(checkedRecipe(srv), `version: "6.8.3"`, `version: "6.9.0"`, 1), nil)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	up, err := p.recipes.UpgradeRequest(ctx, inst.ID, UpgradeInput{})
	if err != nil {
		t.Fatal(err)
	}
	upgraded := p.submit(t, up)
	if upgraded.State != changeset.StateApplied {
		t.Fatalf("upgrade: %s %s", upgraded.State, upgraded.Error)
	}
	if err := p.write(t, InstallationKind, changeset.OpCreate, "", p.newAccount(t), func() InstallationSpec {
		s := inst.Spec
		s.Resources = nil
		return s
	}()); !errors.Is(err, ErrNotFromSource) {
		t.Errorf("a version the catalog no longer offers, installed anew: %v", err)
	}
	if undo := p.undo(t, upgraded); undo.State != changeset.StateApplied {
		t.Errorf("undoing the upgrade: %s %s", undo.State, undo.Error)
	}
	if back, _ := InstallationKind.Get(ctx, p.store, inst.ID); back.Spec.Version != "6.8.3" || back.Spec.RecipeSHA256 != inst.Spec.RecipeSHA256 || back.Status.Applied != "6.8.3" {
		t.Errorf("after the undo = %s %s, %+v", back.Spec.Version, back.Spec.RecipeSHA256, back.Status)
	}
}

// An installation kept from before these checks, or written to the store
// directly, still can't read another account's resources: a check of one
// that isn't where the installation is fails, saying so, and reveals
// nothing of it.
func TestHealthChecksReadOnlyTheirOwnResources(t *testing.T) {
	ctx := context.Background()
	p := newPanel(t, nil)
	theirs, mine := p.newAccount(t), p.newAccount(t)
	site := store.NewID("site")
	inst := store.NewID(InstallationKind.Info().Prefix)
	spec, _ := json.Marshal(InstallationSpec{
		Source: SourceModule, Module: "web", Item: "hello", ItemKind: KindApp, Name: "Hello", Version: "1.0.0", License: "MIT",
		LicenseClass: OpenSource, Recipe: hello, RecipeSHA256: hashOf([]byte(hello)), Official: true,
		Resources: []InstalledResource{{Name: "site", Kind: "web.site", ID: site}},
	})
	status, _ := json.Marshal(store.Status{Phase: store.PhaseFailed, Message: "their secret troubles"})
	if err := p.store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		if err := tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: site, Kind: "web.site", Scope: theirs}, Spec: json.RawMessage(`{"domains":["theirs.example"]}`)}); err != nil {
			return err
		}
		if err := tx.UpdateStatus(ctx, site, status); err != nil {
			return err
		}
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: inst, Kind: InstallationKind.Name(), Scope: mine}, Spec: spec})
	}); err != nil {
		t.Fatal(err)
	}
	out, err := p.recipes.Check(ctx, inst)
	if err != nil {
		t.Fatal(err)
	}
	if out.Healthy || len(out.Health) != 1 || !strings.Contains(out.Health[0].Message, "isn't one of this installation's resources") || strings.Contains(out.Health[0].Message, "secret") {
		t.Errorf("health = %+v", out)
	}
}

// While what an installation made is still being made, as a model is
// while it downloads, its health checks wait rather than fail: the
// installation is applying, not degraded, so nothing says it works only
// in part. Once the resource fails the installation is degraded, and once
// it's ready, so is the installation.
func TestHealthChecksWaitForWhatIsStillBeingMade(t *testing.T) {
	ctx := context.Background()
	p := newPanel(t, nil)
	mine := p.newAccount(t)
	site := store.NewID("site")
	inst := store.NewID(InstallationKind.Info().Prefix)
	spec, _ := json.Marshal(InstallationSpec{
		Source: SourceModule, Module: "web", Item: "hello", ItemKind: KindApp, Name: "Hello", Version: "1.0.0", License: "MIT",
		LicenseClass: OpenSource, Recipe: hello, RecipeSHA256: hashOf([]byte(hello)), Official: true,
		Resources: []InstalledResource{{Name: "site", Kind: "web.site", ID: site}},
	})
	write := func(id store.ID, status any) {
		t.Helper()
		data, _ := json.Marshal(status)
		if err := p.store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.UpdateStatus(ctx, id, data) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		if err := tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: site, Kind: "web.site", Scope: mine}, Spec: json.RawMessage(`{"domains":["mine.example"]}`)}); err != nil {
			return err
		}
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: inst, Kind: InstallationKind.Name(), Scope: mine}, Spec: spec})
	}); err != nil {
		t.Fatal(err)
	}
	// The installation was applied, so its status is of its spec.
	obj, err := InstallationKind.Get(ctx, p.store, inst)
	if err != nil {
		t.Fatal(err)
	}
	write(inst, InstallationStatus{Status: store.Status{Phase: store.PhaseReady, ObservedGeneration: obj.Generation}})
	check := func(phase store.Phase, pending bool) {
		t.Helper()
		out, err := p.recipes.Check(ctx, inst)
		if err != nil {
			t.Fatal(err)
		}
		got, err := InstallationKind.Get(ctx, p.store, inst)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status.Phase != phase || len(out.Health) != 1 || out.Health[0].Pending != pending || out.Health[0].OK != (phase == store.PhaseReady) {
			t.Errorf("want %s, pending %v: got %s %q, health %+v", phase, pending, got.Status.Phase, got.Status.Message, out.Health)
		}
	}
	write(site, store.Status{Phase: store.PhaseApplying, Message: "Downloading."})
	check(store.PhaseApplying, true)
	// Not reconciled yet at all is waiting too.
	write(site, store.Status{})
	check(store.PhaseApplying, true)
	write(site, store.Status{Phase: store.PhaseFailed, Message: "Its checksum didn't match."})
	check(store.PhaseDegraded, false)
	write(site, store.Status{Phase: store.PhaseReady})
	check(store.PhaseReady, false)
}

const addonItem = `
format: 1
kind: addon
id: guard
name: Guard
version: "1.0.0"
summary: Guards sites.
license: MIT
licenseClass: open-source
maintainers: [{name: Racksail maintainers}]
health:
  - {type: resource, target: guard}
`

// An add-on's recipe creates nothing: the add-on is installed from its
// manifest, and its installation lists it under the recipe's id, as what
// the item is installed as, which no other recipe's installation may.
func TestInstallationsListWhatAnAddonIsInstalledAs(t *testing.T) {
	ctx := context.Background()
	spec := func(recipe string, res ...InstalledResource) *store.Object[InstallationSpec, InstallationStatus] {
		r, err := Parse([]byte(recipe))
		if err != nil {
			t.Fatal(err)
		}
		return &store.Object[InstallationSpec, InstallationStatus]{Spec: InstallationSpec{
			Source: SourceModule, Module: "web", Official: true, Item: r.ID, ItemKind: r.Kind, Name: r.Name, Version: r.Version,
			License: r.License, LicenseClass: r.LicenseClass, Recipe: recipe, RecipeSHA256: hashOf([]byte(recipe)), Resources: res,
		}}
	}
	for _, tc := range []struct {
		name   string
		obj    *store.Object[InstallationSpec, InstallationStatus]
		refuse bool
	}{
		{"the add-on", spec(addonItem, InstalledResource{Name: "guard", Kind: "core.addon", ID: store.NewID("addon")}), false},
		{"an account's add-on", spec(addonItem, InstalledResource{Name: "guard", Kind: "core.account_addon", ID: store.NewID("acaddon")}), false},
		{"under another name", spec(addonItem, InstalledResource{Name: "other", Kind: "core.addon", ID: store.NewID("addon")}), true},
		{"of another kind", spec(addonItem, InstalledResource{Name: "guard", Kind: "web.site", ID: store.NewID("site")}), true},
		{"twice", spec(addonItem, InstalledResource{Name: "guard", Kind: "core.addon", ID: store.NewID("addon")}, InstalledResource{Name: "guard", Kind: "core.addon", ID: store.NewID("addon")}), true},
		{"for an app", spec(hello, InstalledResource{Name: "hello", Kind: "core.addon", ID: store.NewID("addon")}), true},
	} {
		err := validateInstallation(ctx, tc.obj, nil)
		if (err != nil) != tc.refuse {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
