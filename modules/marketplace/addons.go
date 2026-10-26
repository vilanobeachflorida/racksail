package marketplace

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Labels Racksail sets on what an installation made.
const (
	LabelInstallation = "racksail.com/installation"
	LabelRecipe       = "racksail.com/recipe"
)

// Program is an add-on's program for this server: the archive its
// catalog's recipe pins.
type Program struct {
	URL    string `json:"url" doc:"Where the archive is downloaded from"`
	SHA256 string `json:"sha256" doc:"The SHA-256 the archive must have"`
	Size   int64  `json:"size" doc:"The archive's size in bytes"`
}

// AddonInfo is what the permissions screen shows of an add-on before it is
// installed: what it is, what it attaches to and what it may see and do.
type AddonInfo struct {
	ID          string `json:"id" doc:"The add-on's id, as in its manifest"`
	Name        string `json:"name" doc:"The add-on's name"`
	Version     string `json:"version" doc:"The version the catalog offers"`
	Author      string `json:"author,omitempty" doc:"Who made it"`
	Source      string `json:"source,omitempty" doc:"Where its source code is"`
	Description string `json:"description,omitempty" doc:"What it does, in its own words"`
	// Permissions are what it asks for, all of which have to be approved.
	Permissions hooks.Permissions `json:"permissions" doc:"Everything the add-on asks for, which installing it approves"`
	// AdminOnly are those of them only a server admin may approve.
	AdminOnly []string    `json:"adminOnly,omitempty" doc:"What it asks for that only a server admin may approve: core.override, secrets.read and system hooks"`
	Hooks     []AddonHook `json:"hooks,omitempty" doc:"The hook points it attaches to"`
	Provides  []string    `json:"provides,omitempty" doc:"The capabilities it provides, such as auth-provider"`
	// UI are the entries it adds to the panel's screens.
	UI     []hooks.UIExtension `json:"ui,omitempty" doc:"What it adds to the panel's screens"`
	Routes []AddonRoute        `json:"routes,omitempty" doc:"The API routes it serves under /api/v1/addons/<id>/"`
	Kinds  []string            `json:"kinds,omitempty" doc:"The kinds of resources it adds"`
	// Accounts says an account's owner may install it for their account,
	// and AccountsReason why not.
	Accounts       bool   `json:"accounts" doc:"Whether an account's owner may install it for their account"`
	AccountsReason string `json:"accountsReason,omitempty" doc:"Why it can only be installed for the whole server"`
	// Program is what is downloaded for this server; nil when the catalog
	// has none for its architecture.
	Program *Program `json:"program,omitempty" doc:"The program downloaded for this server's architecture; missing when the catalog has none for it"`
}

// AddonHook is a hook point an add-on attaches to.
type AddonHook struct {
	Point string     `json:"point" doc:"The hook point, such as web.site.create.validate"`
	Kind  hooks.Kind `json:"kind" doc:"What the hook does there: observe, validate, modify, system, provide or extend"`
	// Security marks a validate hook that enforces a security policy.
	Security bool `json:"security,omitempty" doc:"Whether it enforces a security policy, so a change it can't decide on is refused"`
}

// AddonRoute is an API route an add-on serves.
type AddonRoute struct {
	Method  string `json:"method" doc:"The route's HTTP method"`
	Path    string `json:"path" doc:"Its path under /api/v1/addons/<id>/"`
	Summary string `json:"summary" doc:"What it does"`
}

// adminOnly lists the permissions only a server admin may approve, as the
// add-on runtime holds them.
func adminOnly(p hooks.Permissions) []string {
	var out []string
	if p.Override {
		out = append(out, string(auth.PermOverride))
	}
	if p.Secrets {
		out = append(out, string(auth.PermSecretsRead))
	}
	if slices.Contains(p.Hooks, hooks.System) {
		out = append(out, "system hooks")
	}
	return out
}

// archFormats are the archive formats add-on programs come in, by the
// end of their file names.
var archFormats = []struct{ suffix, format string }{
	{".tar.gz", "tar.gz"}, {".tgz", "tar.gz"}, {".tar.xz", "tar.xz"}, {".txz", "tar.xz"},
	{".tar.zst", "tar.zst"}, {".tzst", "tar.zst"}, {".zip", "zip"},
}

// archNames are what file names call an architecture.
var archNames = map[string][]string{
	"amd64": {"amd64", "x86_64", "x86-64"},
	"arm64": {"arm64", "aarch64"},
}

// formatOf is an archive's format from its URL, or "" when it isn't one an
// add-on comes in.
func formatOf(url string) string {
	base := strings.ToLower(path.Base(url))
	for _, f := range archFormats {
		if strings.HasSuffix(base, f.suffix) {
			return f.format
		}
	}
	return ""
}

// names reports whether a file name names an architecture.
func names(base, arch string) bool {
	for _, n := range archNames[arch] {
		if strings.Contains(base, n) {
			return true
		}
	}
	return false
}

// programFor picks an add-on's program for a server's architecture from
// the downloads its recipe pins: the archive named for the architecture,
// as <id>-<version>-linux-<arch>.tar.gz, or the only archive there is when
// its name says nothing of architectures.
func programFor(r *recipes.Recipe, arch string) (addons.Package, bool) {
	var archives []recipes.Download
	for _, d := range r.Downloads {
		if formatOf(d.URL) != "" {
			archives = append(archives, d)
		}
	}
	pick := func(d recipes.Download) addons.Package {
		return addons.Package{URL: d.URL, SHA256: d.SHA256, Size: d.Size, Format: formatOf(d.URL)}
	}
	for _, d := range archives {
		if names(strings.ToLower(path.Base(d.URL)), arch) {
			return pick(d), true
		}
	}
	if len(archives) == 1 {
		base := strings.ToLower(path.Base(archives[0].URL))
		for other := range archNames {
			if names(base, other) {
				return addons.Package{}, false
			}
		}
		return pick(archives[0]), true
	}
	return addons.Package{}, false
}

// addonInfo describes an add-on item for the permissions screen.
func addonInfo(it *recipes.AddonItem, arch string) (*AddonInfo, error) {
	man, err := hooks.ParseAddonManifest(it.Manifest)
	if err != nil {
		return nil, addons.ErrManifest.Wrap(err, "reason", err.Error())
	}
	info := &AddonInfo{
		ID: man.ID, Name: man.Name, Version: man.Version, Author: man.Author, Source: man.Source, Description: man.Description,
		Permissions: man.Permissions, AdminOnly: adminOnly(man.Permissions), Provides: man.Provides, UI: man.UI, Accounts: true,
	}
	for _, h := range man.Hooks {
		info.Hooks = append(info.Hooks, AddonHook{Point: h.Point, Kind: h.Kind, Security: h.Security})
	}
	for _, rt := range man.Routes {
		info.Routes = append(info.Routes, AddonRoute{Method: rt.Method, Path: rt.Path, Summary: rt.Summary})
	}
	for _, k := range man.Kinds {
		info.Kinds = append(info.Kinds, k.Name)
	}
	if err := man.AccountInstalled(); err != nil {
		info.Accounts, info.AccountsReason = false, err.Error()
	}
	if pkg, ok := programFor(it.Recipe, arch); ok {
		info.Program = &Program{URL: pkg.URL, SHA256: pkg.SHA256, Size: pkg.Size}
	}
	return info, nil
}

// addonKindFor is the kind an add-on installed into scope is: the
// server's, or an account's.
func addonKindFor(scope store.Scope) (*store.KindOf[addons.AddonSpec, addons.AddonStatus], error) {
	switch scope.Level {
	case store.ScopeServer:
		return addons.Addon, nil
	case store.ScopeAccount:
		return addons.AccountAddon, nil
	}
	return nil, recipes.ErrScope.New()
}

// addonSpec is the add-on an item installs, with the permissions the
// person installing it approved.
func addonSpec(it *recipes.AddonItem, man *hooks.AddonManifest, pkg addons.Package, approved hooks.Permissions) addons.AddonSpec {
	return addons.AddonSpec{
		ID: man.ID, Manifest: string(it.Manifest), Package: pkg, Catalog: string(it.Catalog), Item: it.ID,
		Approved: approved, Enabled: true,
	}
}

// arch is the server's processor architecture.
func arch(ctx context.Context, svc *modules.Services) (string, error) {
	if svc.Agent == nil {
		return "", i18n.ErrUnavailable.New("what", "The server's agent")
	}
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return "", err
	}
	return facts.Arch, nil
}

// AddonInstallInput asks for an add-on to be installed from a catalog.
type AddonInstallInput struct {
	Catalog store.ID `json:"catalog" doc:"The catalog the add-on is from, by its ID or its name, such as official"`
	Item    string   `json:"item" minLength:"1" maxLength:"64" doc:"The add-on's item id"`
	// Scope is the server, for an add-on that works across it, or an
	// account, for one that only ever sees and changes the account's
	// things.
	Scope store.Scope `json:"scope" doc:"The server, for an add-on that works across it, or an account, for one that only ever sees and changes what belongs to the account"`
	// Approved are the permissions the person approves, as the permissions
	// screen showed them; they must cover all the manifest asks for.
	Approved      hooks.Permissions `json:"approved" doc:"The permissions you approve, as the permissions screen showed them; they must cover everything the add-on asks for"`
	AcceptLicense bool              `json:"acceptLicense,omitempty" doc:"Accept the license of an add-on that isn't open source"`
}

// insertBefore puts a change in front of the last one of a request, the
// installation's health checks, so they check what it made.
func insertBefore(req *changeset.Request, ch changeset.Change) {
	n := len(req.Changes)
	req.Changes = append(req.Changes[:n-1:n-1], ch, req.Changes[n-1])
}

// installAddonRequest builds the change set that installs an add-on: the
// installation that records the item, the add-on with the permissions
// approved for it, labelled with the installation, and last the item's
// health checks.
func installAddonRequest(ctx context.Context, svc *modules.Services, in AddonInstallInput) (changeset.Request, error) {
	if svc.Catalogs == nil || svc.Recipes == nil {
		return changeset.Request{}, i18n.ErrUnavailable.New("what", "The catalog")
	}
	kind, err := addonKindFor(in.Scope)
	if err != nil {
		return changeset.Request{}, err
	}
	it, err := svc.Catalogs.AddonItem(ctx, string(in.Catalog), in.Item)
	if err != nil {
		return changeset.Request{}, err
	}
	man, err := hooks.ParseAddonManifest(it.Manifest)
	if err != nil {
		return changeset.Request{}, addons.ErrManifest.Wrap(err, "reason", err.Error())
	}
	if in.Scope.Level == store.ScopeAccount {
		if err := man.AccountInstalled(); err != nil {
			return changeset.Request{}, ErrAccountAddon.New("name", man.Name, "reason", strings.TrimSuffix(err.Error(), "."))
		}
	}
	if missing := addons.Missing(man.Permissions, in.Approved); missing != "" {
		return changeset.Request{}, addons.ErrNotApproved.New("addon", man.Name, "permission", missing)
	}
	server, err := arch(ctx, svc)
	if err != nil {
		return changeset.Request{}, err
	}
	pkg, ok := programFor(it.Recipe, server)
	if !ok {
		return changeset.Request{}, ErrNoProgram.New("name", man.Name, "version", man.Version, "arch", server)
	}
	req, err := svc.Recipes.InstallRequest(ctx, recipes.InstallInput{
		Source: recipes.Source{Catalog: it.Catalog, Item: it.ID}, Scope: in.Scope, AcceptLicense: in.AcceptLicense,
	})
	if err != nil {
		return changeset.Request{}, err
	}
	inst := &req.Changes[0]
	addonID := store.NewID(kind.Info().Prefix)
	// The installation lists the add-on as what the item is installed as,
	// so the recipe's resource checks wait for it and uninstalling removes
	// it.
	var instSpec recipes.InstallationSpec
	if err := json.Unmarshal(inst.Spec, &instSpec); err != nil {
		return changeset.Request{}, err
	}
	instSpec.Resources = append(instSpec.Resources, recipes.InstalledResource{Name: it.ID, Kind: kind.Name(), ID: addonID})
	if inst.Spec, err = json.Marshal(instSpec); err != nil {
		return changeset.Request{}, err
	}
	spec, err := json.Marshal(addonSpec(it, man, pkg, in.Approved))
	if err != nil {
		return changeset.Request{}, err
	}
	labels := map[string]string{LabelInstallation: string(inst.ID), LabelRecipe: it.ID}
	insertBefore(&req, changeset.Change{Op: changeset.OpCreate, Kind: kind.Name(), ID: addonID, Scope: in.Scope, Spec: spec, Labels: labels})
	return req, nil
}

// AddonUpgradeInput asks for an add-on to move to the version its catalog
// offers now.
type AddonUpgradeInput struct {
	// Approved replaces the permissions approved before; left out, those
	// stay, which is enough when the new version asks for no more.
	Approved      *hooks.Permissions `json:"approved,omitempty" doc:"The permissions you approve for the new version, which must cover all it asks for; left out, those approved before stay, which only works when it asks for no more"`
	AcceptLicense bool               `json:"acceptLicense,omitempty" doc:"Accept the license of a new version that isn't open source"`
}

// installedAddon is an add-on resource of either kind.
func installedAddon(ctx context.Context, rd store.Reader, id store.ID) (*store.Object[addons.AddonSpec, addons.AddonStatus], error) {
	switch id.Prefix() {
	case addons.Addon.Info().Prefix:
		return addons.Addon.Get(ctx, rd, id)
	case addons.AccountAddon.Info().Prefix:
		return addons.AccountAddon.Get(ctx, rd, id)
	}
	return nil, i18n.ErrNotFound.New("what", string(id))
}

// upgradeAddonRequest builds the change set that moves an add-on to the
// version its catalog offers now: the installation's upgrade, the add-on's
// new manifest and program with the permissions approved for them, and the
// health checks.
func upgradeAddonRequest(ctx context.Context, svc *modules.Services, addon *store.Object[addons.AddonSpec, addons.AddonStatus], in AddonUpgradeInput) (changeset.Request, error) {
	if svc.Catalogs == nil || svc.Recipes == nil {
		return changeset.Request{}, i18n.ErrUnavailable.New("what", "The catalog")
	}
	name := addon.Spec.ID
	if man, err := hooks.ParseAddonManifest([]byte(addon.Spec.Manifest)); err == nil {
		name = man.Name
	}
	instID := store.ID(addon.Labels[LabelInstallation])
	if addon.Spec.Catalog == "" || !instID.Valid() {
		return changeset.Request{}, ErrNotFromCatalog.New("name", name)
	}
	it, err := svc.Catalogs.AddonItem(ctx, addon.Spec.Catalog, addon.Spec.Item)
	if err != nil {
		return changeset.Request{}, err
	}
	man, err := hooks.ParseAddonManifest(it.Manifest)
	if err != nil {
		return changeset.Request{}, addons.ErrManifest.Wrap(err, "reason", err.Error())
	}
	approved := addon.Spec.Approved
	if in.Approved != nil {
		approved = *in.Approved
	}
	if missing := addons.Missing(man.Permissions, approved); missing != "" {
		return changeset.Request{}, ErrNewPermissions.New("name", man.Name, "version", man.Version, "permission", missing)
	}
	server, err := arch(ctx, svc)
	if err != nil {
		return changeset.Request{}, err
	}
	pkg, ok := programFor(it.Recipe, server)
	if !ok {
		return changeset.Request{}, ErrNoProgram.New("name", man.Name, "version", man.Version, "arch", server)
	}
	req, err := svc.Recipes.UpgradeRequest(ctx, instID, recipes.UpgradeInput{AcceptLicense: in.AcceptLicense})
	if err != nil {
		return changeset.Request{}, err
	}
	spec := addonSpec(it, man, pkg, approved)
	spec.Enabled, spec.Catalog = addon.Spec.Enabled, addon.Spec.Catalog
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Request{}, err
	}
	insertBefore(&req, changeset.Change{Op: changeset.OpUpdate, Kind: addon.Kind, ID: addon.ID, Spec: raw, Revision: addon.Revision})
	return req, nil
}
