package marketplace

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// installNotes installs the notes app into an account through the
// catalog's own operation, as the install wizard does.
func (te *testEnv) installNotes(t *testing.T, account store.Scope) *store.Object[recipes.InstallationSpec, recipes.InstallationStatus] {
	t.Helper()
	in := recipes.InstallInput{
		Source: recipes.Source{Catalog: te.cat, Item: "notes"}, Scope: account,
		Inputs: map[string]any{"title": "Welcome", "owner": "ann@example.com", "password": "correct-horse-battery"},
	}
	var cs changeset.ChangeSet
	if code := te.call(t, http.MethodPost, "/api/v1/catalog/install", in, &cs); code != http.StatusAccepted {
		t.Fatalf("install = %d %+v", code, cs)
	}
	te.Settle(t)
	inst := te.installation(t, "notes")
	if inst == nil || inst.Status.Phase != store.PhaseReady {
		t.Fatalf("installation = %+v", inst)
	}
	return inst
}

// An app is installed, described as installed, upgraded when its catalog
// offers a new version, and uninstalled keeping what holds data.
func TestInstallingUpgradingAndUninstallingAnApp(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	account := te.Account(t)
	inst := te.installNotes(t, account)

	var item Item
	te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/notes", nil, &item)
	if len(item.Installed) != 1 || item.Installed[0].ID != inst.ID {
		t.Errorf("installed = %+v", item.Installed)
	}
	var view Installation
	if code := te.call(t, http.MethodGet, "/api/v1/marketplace/installations/"+string(inst.ID), nil, &view); code != http.StatusOK {
		t.Fatalf("installation = %d", code)
	}
	if view.Name != "Notes" || view.Version != "1.0.0" || !view.Listed || view.Strategy != "in-place" || !view.KeepData ||
		view.Inputs["password"] != nil || len(view.Resources) != 1 {
		t.Fatalf("view = %+v", view)
	}
	page := view.Resources[0]
	if page.Name != "page" || page.Kind != notePage.Name() || !page.Data || page.Phase != store.PhaseReady || page.Gone {
		t.Errorf("page = %+v", page)
	}
	obj, err := notePage.Get(ctx, te.Store, page.ID)
	if err != nil || obj.Spec.Title != "Welcome" || obj.Spec.Pages != 5 || !strings.HasPrefix(obj.Spec.Password, string(page.ID)+"/") {
		t.Errorf("page = %+v, %v", obj, err)
	}
	var list struct {
		Installations []Installation `json:"installations"`
	}
	te.call(t, http.MethodGet, "/api/v1/marketplace/installations?account="+string(account.ID), nil, &list)
	if len(list.Installations) != 1 {
		t.Errorf("the account's = %+v", list.Installations)
	}
	te.call(t, http.MethodGet, "/api/v1/marketplace/installations?account="+string(store.NewID("acct")), nil, &list)
	if len(list.Installations) != 0 {
		t.Errorf("another account's = %+v", list.Installations)
	}

	te.catalog.Edit("apps/notes/recipe.yaml", `version: "1.0.0"`, `version: "1.1.0"`)
	te.republish(t)
	var cs changeset.ChangeSet
	if code := te.call(t, http.MethodPost, "/api/v1/catalog/installations/"+string(inst.ID)+"/upgrade", recipes.UpgradeInput{}, &cs); code != http.StatusAccepted {
		t.Fatalf("upgrade = %d %+v", code, cs)
	}
	te.Settle(t)
	if inst = te.installation(t, "notes"); inst.Spec.Version != "1.1.0" {
		t.Fatalf("after the upgrade = %+v", inst.Spec)
	}
	if obj, _ := notePage.Get(ctx, te.Store, page.ID); !strings.HasPrefix(obj.Spec.Password, string(page.ID)+"/") {
		t.Errorf("the upgrade keeps the password given at install: %+v", obj.Spec)
	}

	if code := te.call(t, http.MethodPost, "/api/v1/catalog/installations/"+string(inst.ID)+"/uninstall", recipes.UninstallInput{}, &cs); code != http.StatusAccepted {
		t.Fatalf("uninstall = %d", code)
	}
	te.Settle(t)
	if te.installation(t, "notes") != nil {
		t.Error("the installation is still there")
	}
	kept, err := notePage.Get(ctx, te.Store, page.ID)
	if err != nil || kept.Labels["racksail.com/kept-from"] != "notes" {
		t.Errorf("the page holds data, so it stays: %+v, %v", kept, err)
	}
}

// Installing is refused, before anything changes, for software that isn't
// open source until its license is accepted, for what doesn't fit the
// server, memory, disk or hardware, and for what its catalog marks broken.
func TestInstallsThatAreRefused(t *testing.T) {
	te := newEnv(t)
	te.catalog.Broken = []string{"old-notes"}
	te.republish(t)
	account := te.Account(t)
	install := func(item string, accept bool, inputs map[string]any) (int, problem) {
		var p problem
		code := te.call(t, http.MethodPost, "/api/v1/catalog/install?dryRun=true", recipes.InstallInput{
			Source: recipes.Source{Catalog: te.cat, Item: item}, Scope: account, Inputs: inputs, AcceptLicense: accept,
		}, &p)
		return code, p
	}
	if code, p := install("shop", false, map[string]any{"title": "Shop"}); code != http.StatusConflict || p.Code != "recipes.license_notice" {
		t.Errorf("shop without its license = %d %+v", code, p)
	}
	if code, p := install("shop", true, map[string]any{"title": "Shop"}); code != http.StatusOK {
		t.Errorf("shop with its license = %d %+v", code, p)
	}
	if code, p := install("huge", false, nil); code != http.StatusConflict || p.Code != "recipes.doesnt_fit" {
		t.Errorf("huge = %d %+v", code, p)
	}
	// The recipe engine leaves free disk space to the marketplace, whose
	// hook checks it however the item is installed.
	if code, p := install("archive", false, nil); code != http.StatusForbidden || !p.denied("free disk space") {
		t.Errorf("archive = %d %+v", code, p)
	}
	if code, p := install("old-notes", false, nil); code != http.StatusConflict || p.Code != "recipes.broken" {
		t.Errorf("old-notes = %d %+v", code, p)
	}
	// What only the server can have doesn't go into an account.
	if code, p := install("notes-engine", false, nil); code < 400 {
		t.Errorf("notes-engine into an account = %d %+v", code, p)
	}
	if te.installation(t, "shop") != nil {
		t.Error("previews installed something")
	}
}

// Only the marketplace's own operations install add-ons, since what they
// may do must be approved; the catalog's operation, which installs any
// other item, refuses one.
func TestAddonsNeedTheirPermissionsApproved(t *testing.T) {
	te := newEnv(t)
	var p problem
	code := te.call(t, http.MethodPost, "/api/v1/catalog/install?dryRun=true", recipes.InstallInput{
		Source: recipes.Source{Catalog: te.cat, Item: "site-notes"}, Scope: store.ServerScope(),
	}, &p)
	if code != http.StatusForbidden || !p.denied("Install it from the marketplace") {
		t.Errorf("an add-on through the catalog's operation = %d %+v", code, p)
	}
	code = te.call(t, http.MethodPost, "/api/v1/marketplace/addons?dryRun=true", AddonInstallInput{
		Catalog: te.cat, Item: "site-notes", Scope: store.ServerScope(),
	}, &p)
	if code != http.StatusUnprocessableEntity || p.Code != "addons.not_approved" {
		t.Errorf("without approving anything = %d %+v", code, p)
	}
	code = te.call(t, http.MethodPost, "/api/v1/marketplace/addons?dryRun=true", AddonInstallInput{
		Catalog: te.cat, Item: "notes", Scope: store.ServerScope(),
	}, &p)
	if code != http.StatusUnprocessableEntity || p.Code != "recipes.not_addon" {
		t.Errorf("an app as an add-on = %d %+v", code, p)
	}
	if te.installation(t, "site-notes") != nil {
		t.Error("something was installed")
	}
}

// approved are the permissions an add-on's manifest asks for, as the
// permissions screen shows them for approval.
func (te *testEnv) approved(t *testing.T, item string) *Item {
	t.Helper()
	var it Item
	if code := te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/"+item, nil, &it); code != http.StatusOK || it.Addon == nil {
		t.Fatalf("%s = %d %+v", item, code, it)
	}
	return &it
}

// An add-on installed from the marketplace is installed with its
// installation in one change set, runs in the add-on runtime with the
// permissions approved, is upgraded with what its new version asks for
// approved again, and goes when it is uninstalled, whichever way.
func TestInstallingAnAddon(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	te.serveAddon(t, "site-notes")
	it := te.approved(t, "site-notes")

	var preview changeset.ChangeSet
	if code := te.call(t, http.MethodPost, "/api/v1/marketplace/addons?dryRun=true", AddonInstallInput{
		Catalog: te.cat, Item: "site-notes", Scope: store.ServerScope(), Approved: it.Addon.Permissions,
	}, &preview); code != http.StatusOK {
		t.Fatalf("preview = %d %+v", code, preview)
	}
	var kinds []string
	for _, c := range preview.Changes {
		kinds = append(kinds, c.Kind+" "+string(c.Op))
	}
	if !slices.Equal(kinds, []string{"core.server_installation create", "core.addon create", "core.server_installation action"}) {
		t.Errorf("the change set = %v", kinds)
	}
	var cs changeset.ChangeSet
	if code := te.call(t, http.MethodPost, "/api/v1/marketplace/addons", AddonInstallInput{
		Catalog: te.cat, Item: "site-notes", Scope: store.ServerScope(), Approved: it.Addon.Permissions,
	}, &cs); code != http.StatusAccepted {
		t.Fatalf("install = %d %+v", code, cs)
	}
	te.Settle(t)
	final, err := te.Pipeline.Get(ctx, cs.ID)
	if err != nil || final.State != changeset.StateApplied {
		t.Fatalf("change set = %+v, %v", final, err)
	}
	inst := te.installation(t, "site-notes")
	if inst == nil || inst.Status.Phase != store.PhaseReady {
		t.Fatalf("installation = %+v", inst)
	}
	var view Installation
	te.call(t, http.MethodGet, "/api/v1/marketplace/installations/"+string(inst.ID), nil, &view)
	if len(view.Resources) != 1 || view.Resources[0].Name != "site-notes" || view.Resources[0].Kind != "core.addon" || view.Resources[0].Phase != store.PhaseReady {
		t.Fatalf("what it made = %+v", view.Resources)
	}
	addonID := view.Resources[0].ID
	addon, err := installedAddon(ctx, te.Store, addonID)
	if err != nil || addon.Spec.Catalog != string(te.cat) || addon.Spec.Item != "site-notes" || !addon.Spec.Enabled ||
		!strings.HasSuffix(addon.Spec.Package.URL, "linux-amd64.tar.gz") || addon.Status.State != "running" || addon.Status.Health != "ok" {
		t.Fatalf("add-on = %+v, %v", addon, err)
	}
	te.RequireUnit(t, "racksail-addon@site-notes.socket", "active")

	// The new version also wants to change pages' titles.
	te.catalog.Edit("addons/site-notes/addon.yaml", "version: 1.0.0", "version: 1.1.0")
	te.catalog.Edit("addons/site-notes/addon.yaml", "  read:\n", "  write:\n    - {kind: notes.page, fields: [title]}\n  read:\n")
	te.catalog.Edit("addons/site-notes/recipe.yaml", "version: 1.0.0", "version: 1.1.0")
	te.catalog.Edit("addons/site-notes/recipe.yaml", "site-notes-1.0.0-linux-amd64", "site-notes-1.1.0-linux-amd64")
	te.republish(t)
	var p problem
	code := te.call(t, http.MethodPost, "/api/v1/catalog/installations/"+string(inst.ID)+"/upgrade?dryRun=true", recipes.UpgradeInput{}, &p)
	if code != http.StatusForbidden || !p.denied("Upgrade Site notes from the marketplace") {
		t.Errorf("upgrading only the installation = %d %+v", code, p)
	}
	code = te.call(t, http.MethodPost, "/api/v1/marketplace/addons/"+string(addonID)+"/upgrade?dryRun=true", AddonUpgradeInput{}, &p)
	if code != http.StatusConflict || p.Code != "marketplace.new_permissions" || !strings.Contains(p.Detail, "changing notes.page") {
		t.Errorf("upgrading without approving what is new = %d %+v", code, p)
	}
	newer := te.approved(t, "site-notes")
	if code := te.call(t, http.MethodPost, "/api/v1/marketplace/addons/"+string(addonID)+"/upgrade", AddonUpgradeInput{Approved: &newer.Addon.Permissions}, &cs); code != http.StatusAccepted {
		t.Fatalf("upgrade = %d %+v", code, cs)
	}
	te.Settle(t)
	addon, _ = installedAddon(ctx, te.Store, addonID)
	inst = te.installation(t, "site-notes")
	if inst.Spec.Version != "1.1.0" || addon.Status.Version != "1.1.0" || len(addon.Spec.Approved.Write) != 1 ||
		!strings.Contains(addon.Spec.Package.URL, "1.1.0") || inst.Status.Phase != store.PhaseReady ||
		len(inst.Spec.Resources) != 1 || inst.Spec.Resources[0].ID != addonID {
		t.Fatalf("after the upgrade: installation %+v, add-on %+v", inst.Spec, addon)
	}

	// Uninstalling the installation through the catalog's operation takes
	// the add-on with it, and undoing that brings both back.
	if code := te.call(t, http.MethodPost, "/api/v1/catalog/installations/"+string(inst.ID)+"/uninstall", recipes.UninstallInput{}, &cs); code != http.StatusAccepted {
		t.Fatalf("uninstall = %d", code)
	}
	te.Settle(t)
	if _, err := te.Store.Get(ctx, addonID); !store.ErrNotFound.Is(err) {
		t.Fatalf("the add-on is still there: %v", err)
	}
	te.RequireUnit(t, "racksail-addon@site-notes.socket", "inactive")
	undo, err := te.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: te.Admin, ChangeSet: cs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := te.Queue.Wait(ctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	te.Settle(t)
	if te.installation(t, "site-notes") == nil {
		t.Error("undoing the uninstall brings the installation back")
	}
	if addon, err := installedAddon(ctx, te.Store, addonID); err != nil || addon.Status.State != "running" {
		t.Errorf("and the add-on: %+v, %v", addon, err)
	}
}

// An account's owner installs an add-on for their account, which only
// ever takes part in its changes; one that serves the whole server, or
// asks for what only a server admin may approve, isn't for accounts.
func TestInstallingAnAddonForAnAccount(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	account := te.Account(t)
	te.places[account.ID] = addonsPlacement("acme")
	who := accountOwner(account)
	te.serveAddon(t, addons.Instance(addons.AccountAddon.Name(), "site-notes", account))

	it := te.approved(t, "site-notes")
	req, err := installAddonRequest(ctx, te.Services, AddonInstallInput{Catalog: "test", Item: "site-notes", Scope: account, Approved: it.Addon.Permissions})
	if err != nil {
		t.Fatal(err)
	}
	cs := te.apply(t, who, req)
	if cs.Changes[1].Kind != "core.account_addon" || cs.Changes[0].Kind != "core.installation" || cs.Changes[1].Scope != account {
		t.Fatalf("changes = %+v", cs.Changes)
	}
	addon, err := installedAddon(ctx, te.Store, cs.Changes[1].ID)
	if err != nil || addon.Status.Slice != "racksail-accounts-acme.slice" {
		t.Errorf("the account's add-on runs in its slice: %+v, %v", addon, err)
	}

	mirror := te.approved(t, "note-mirror")
	_, err = installAddonRequest(ctx, te.Services, AddonInstallInput{Catalog: te.cat, Item: "note-mirror", Scope: account, Approved: mirror.Addon.Permissions})
	if !ErrAccountAddon.Is(err) {
		t.Errorf("an add-on that serves the whole server for an account = %v", err)
	}
}

// What only a server admin may approve, such as reading secrets, they
// approve in person; installed by one, such an add-on runs.
func TestAdminOnlyPermissions(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	te.serveAddon(t, "note-mirror")
	it := te.approved(t, "note-mirror")
	req, err := installAddonRequest(ctx, te.Services, AddonInstallInput{Catalog: te.cat, Item: "note-mirror", Scope: store.ServerScope(), Approved: it.Addon.Permissions})
	if err != nil {
		t.Fatal(err)
	}
	// An API token of an admin is no admin in person.
	token := te.Admin.Clone()
	token.Type, token.Source = auth.ActorToken, auth.SourceAPI
	req.Actor = token
	if _, err := te.Pipeline.Submit(ctx, req); err == nil || !strings.Contains(err.Error(), "secrets.read") {
		t.Errorf("approved by a token = %v", err)
	}
	cs := te.apply(t, nil, req)
	addon, err := installedAddon(ctx, te.Store, cs.Changes[1].ID)
	if err != nil || !addon.Spec.Approved.Secrets || addon.Status.State != "running" {
		t.Errorf("add-on = %+v, %v", addon, err)
	}
}

// A theme installed from a catalog becomes the server's theme, keeping the
// brand name and custom CSS there were; upgrading it follows its new
// version, and uninstalling it puts back Racksail's own.
func TestInstallingATheme(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	install := recipes.InstallInput{Source: recipes.Source{Catalog: te.cat, Item: "sunrise"}, Scope: store.ServerScope()}
	var p problem
	account := te.Account(t)
	if code := te.call(t, http.MethodPost, "/api/v1/catalog/install?dryRun=true", recipes.InstallInput{Source: install.Source, Scope: account}, &p); code != http.StatusForbidden || !p.denied("Install it onto the server") {
		t.Errorf("a theme into an account = %d %+v", code, p)
	}

	var cs changeset.ChangeSet
	if code := te.call(t, http.MethodPost, "/api/v1/catalog/install", install, &cs); code != http.StatusAccepted {
		t.Fatalf("install = %d %+v", code, cs)
	}
	te.Settle(t)
	if len(cs.Contributions) != 1 || cs.Contributions[0].Source.Name != ID {
		t.Errorf("the theme is the marketplace's contribution: %+v", cs.Contributions)
	}
	server, err := serverTheme(ctx, te)
	if err != nil || themeOf(server.Spec) != "sunrise" || server.Spec.Files["logos/mark.svg"] == "" || server.Labels[LabelInstallation] == "" {
		t.Fatalf("the server's theme = %+v, %v", server, err)
	}
	if _, _, err := te.Services.Themes.File(ctx, server.Spec, "logos/mark.svg"); err != nil {
		t.Errorf("the theme's logo is kept: %v", err)
	}
	inst := te.installation(t, "sunrise")
	if inst.Status.Phase != store.PhaseReady {
		t.Errorf("installation = %+v", inst.Status)
	}

	// An admin names the brand, which upgrading and uninstalling keep.
	spec := server.Spec
	spec.BrandName = "Acme hosting"
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: "core.theme", ID: server.ID, Spec: modulestest.JSON(t, spec)}}})

	te.catalog.Edit("themes/sunrise/theme.yaml", "version: 1.0.0", "version: 1.1.0")
	te.catalog.Edit("themes/sunrise/recipe.yaml", "version: 1.0.0", "version: 1.1.0")
	te.republish(t)
	if code := te.call(t, http.MethodPost, "/api/v1/catalog/installations/"+string(inst.ID)+"/upgrade", recipes.UpgradeInput{}, &cs); code != http.StatusAccepted {
		t.Fatalf("upgrade = %d %+v", code, cs)
	}
	te.Settle(t)
	server, _ = serverTheme(ctx, te)
	var doc struct {
		Version string `json:"version"`
	}
	json.Unmarshal(server.Spec.Theme, &doc)
	if doc.Version != "1.1.0" || server.Spec.BrandName != "Acme hosting" {
		t.Errorf("after the upgrade = %s %q", doc.Version, server.Spec.BrandName)
	}

	if code := te.call(t, http.MethodPost, "/api/v1/catalog/installations/"+string(inst.ID)+"/uninstall", recipes.UninstallInput{}, &cs); code != http.StatusAccepted {
		t.Fatalf("uninstall = %d", code)
	}
	te.Settle(t)
	server, err = serverTheme(ctx, te)
	if err != nil || themeOf(server.Spec) != "racksail" || server.Spec.BrandName != "Acme hosting" || server.Labels[LabelInstallation] != "" {
		t.Errorf("after uninstalling, Racksail's theme with the brand name = %+v, %v", server, err)
	}
}

// Without a brand name or custom CSS of the admin's own, uninstalling a
// theme leaves the server without one, as it was.
func TestUninstallingAThemeRemovesTheServersTheme(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	var cs changeset.ChangeSet
	if code := te.call(t, http.MethodPost, "/api/v1/catalog/install", recipes.InstallInput{Source: recipes.Source{Catalog: te.cat, Item: "sunrise"}, Scope: store.ServerScope()}, &cs); code != http.StatusAccepted {
		t.Fatalf("install = %d", code)
	}
	te.Settle(t)
	inst := te.installation(t, "sunrise")
	te.call(t, http.MethodPost, "/api/v1/catalog/installations/"+string(inst.ID)+"/uninstall", recipes.UninstallInput{}, &cs)
	te.Settle(t)
	if server, err := serverTheme(ctx, te); err != nil || server != nil {
		t.Errorf("the server's theme = %+v, %v", server, err)
	}
}
