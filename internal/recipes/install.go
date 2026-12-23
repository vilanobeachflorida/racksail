package recipes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// InstalledResource is a resource an installation created.
type InstalledResource struct {
	// Name is the resource's name in the recipe.
	Name string   `json:"name" doc:"The resource's name in the recipe, such as db"`
	Kind string   `json:"kind" doc:"The resource's kind, such as databases.database"`
	ID   store.ID `json:"id" doc:"The resource's ID"`
}

// Sources of a recipe.
const (
	SourceCatalog = "catalog"
	SourceModule  = "module"
)

// InstallationSpec is an installed recipe and where it came from: the
// recipe as it was installed, the catalog and index that offered it, and
// the resources it created.
type InstallationSpec struct {
	Source string `json:"source" enum:"catalog,module" doc:"Where the recipe came from"`
	// Catalog, CatalogName and Official say which catalog offered it.
	Catalog     store.ID `json:"catalog,omitempty" doc:"The ID of the catalog that offered the recipe"`
	CatalogName string   `json:"catalogName,omitempty" doc:"That catalog's name, such as official"`
	Official    bool     `json:"official,omitempty" doc:"Whether it came from Racksail's own catalog"`
	// Module is the module that ships the recipe.
	Module       string       `json:"module,omitempty" doc:"The module that ships the recipe, when it didn't come from a catalog"`
	Item         string       `json:"item" doc:"The item's id"`
	ItemKind     ItemKind     `json:"itemKind" enum:"app,runtime,service,stack,dns-template,automation,tuning-preset,model,theme,addon" doc:"What sort of item it is"`
	Name         string       `json:"name" doc:"The item's name"`
	Version      string       `json:"version" doc:"The version installed"`
	Revision     int          `json:"revision,omitempty" doc:"The revision of the recipe itself, which goes up when the recipe changes without a new version of the software"`
	License      string       `json:"license" doc:"The software's license, as an SPDX expression"`
	LicenseClass LicenseClass `json:"licenseClass" enum:"open-source,free-to-use,proprietary" doc:"Whether the software is open source, free to use or proprietary"`
	// RecipeSHA256 and IndexSHA256 pin exactly what was installed.
	RecipeSHA256 string `json:"recipeSha256" doc:"The SHA-256 of the recipe installed"`
	IndexSHA256  string `json:"indexSha256,omitempty" doc:"The SHA-256 of the catalog index that listed it"`
	// Recipe is the recipe as installed, so upgrading and uninstalling
	// need nothing from the catalog.
	Recipe string `json:"recipe" maxLength:"262144" doc:"The recipe as installed, so upgrading and uninstalling need nothing from the catalog"`
	// Inputs are the values given, without passwords and secrets.
	Inputs    map[string]any      `json:"inputs,omitempty" doc:"The values given for the recipe's inputs, without passwords and secrets"`
	Resources []InstalledResource `json:"resources" doc:"The resources the installation created"`
}

// HealthResult is how one health check went.
type HealthResult struct {
	Type      string    `json:"type" doc:"How the check works: http, tcp, tls, dns, unit or resource"`
	Target    string    `json:"target" doc:"What it checks: a URL, host and port, name, unit or resource"`
	OK        bool      `json:"ok" doc:"Whether it passed"`
	Pending   bool      `json:"pending,omitempty" doc:"Whether it didn't pass only because what it checks is still being made, such as a model still downloading"`
	Message   string    `json:"message,omitempty" doc:"Why it didn't pass"`
	CheckedAt time.Time `json:"checkedAt" doc:"When it ran"`
}

// InstallationStatus is what the panel last found of an installation.
type InstallationStatus struct {
	store.Status
	// Applied is the version the installation was last applied at. Its
	// resources follow in the same change set, and its check action, last
	// in that change set, confirms they work.
	Applied   string             `json:"applied,omitempty" doc:"The version the installation was last applied at"`
	Downloads []VerifiedDownload `json:"downloads,omitempty" doc:"Upstream files checked against the recipe"`
	Health    []HealthResult     `json:"health,omitempty" doc:"How the recipe's health checks went the last time they ran"`
	CheckedAt *time.Time         `json:"checkedAt,omitempty" doc:"When the health checks last ran"`
	// Upgrade is a newer version the catalog offers, or the version
	// installed when the catalog offers a newer revision of its recipe,
	// UpgradeRevision, as for an item whose version is a runtime's line.
	Upgrade         string `json:"upgrade,omitempty" doc:"A newer version the catalog offers, or the version installed when it offers a newer revision of the recipe"`
	UpgradeRevision int    `json:"upgradeRevision,omitempty" doc:"The revision of the recipe the catalog offers at that version"`
}

// InstallationHealth is how the health checks went.
type InstallationHealth struct {
	Healthy bool           `json:"healthy" doc:"Whether every health check passed"`
	Health  []HealthResult `json:"health" doc:"How each health check went"`
}

// CheckInput says how an installation's health is checked.
type CheckInput struct {
	// Wait gives every check its whole timeout to pass, and fails when one
	// doesn't, as installs and upgrades do. One that only waits for what is
	// still being made doesn't fail.
	Wait bool `json:"wait,omitempty" doc:"Wait for the checks to pass, up to each one's timeout, and fail when one doesn't, as installs and upgrades do. One that only waits for something still being made doesn't fail"`
}

// Validate implements the check every action input gets.
func (CheckInput) Validate() error { return nil }

// confirm is the last change of an install or an upgrade, after what hooks
// add to it too: the installation's health checks, waited for, so the
// change set fails when what it installed doesn't work.
func confirm(kind store.Kind, id store.ID) changeset.Change {
	input, _ := json.Marshal(CheckInput{Wait: true})
	return changeset.Change{Op: changeset.OpAction, Kind: kind.Info().Name, ID: id, Action: "check", Input: input}
}

func installationInfo(name, prefix, plural string, scope store.ScopeLevel, title string) store.KindInfo {
	return store.KindInfo{
		Name: name, Prefix: prefix, Scope: scope, Title: title, Plural: plural,
		Description: "Something installed from a recipe: what it is, where the recipe came from and which resources it created. " +
			"Install, upgrade and uninstall it through the catalog; deleting it only forgets it and leaves what it created.",
		Actions: []store.Action{{
			Name: "check", Title: "Check health", ChangeTitle: "Check the health of what a recipe installed", Summary: "Run the recipe's health checks now",
			Description: "Runs the health checks the recipe declares, as the panel does every few minutes, and records how they went. " +
				"Installs and upgrades end with it, waiting for the checks to pass, so a change set that applies is one that works. " +
				"What is still being made by then, such as a runtime the server compiles, doesn't fail them: the installation says that it waits for it.",
			Risk: store.RiskRead, Input: CheckInput{}, Output: InstallationHealth{}, Confirms: true,
		}},
		Indexes: []store.Index{{Name: "item", Path: "item"}, {Name: "catalog", Path: "catalog"}},
		Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskLow},
		UI: store.UIHints{
			Icon: "package", TitleField: "name", SubtitleField: "version",
			Columns: []store.Column{{Field: "spec.version"}, {Field: "spec.catalogName", Format: "badge"}, {Field: "status.phase", Format: "status"}, {Field: "status.upgrade"}},
			Fields:  map[string]store.FieldHint{"recipe": {Widget: "code", Advanced: true}},
		},
		// What it created keeps its own data, which its kinds' modules contribute.
		Backup: store.Backup{SettingsOnly: true},
		// What an install or an upgrade makes waits for the installation
		// (Engine.Gate), undoing it included.
		Leads: true,
	}
}

// InstallationKind is core.installation, for what is installed into an
// account, such as an app; ServerInstallationKind is for what belongs to
// the server, such as a runtime, a service or a model. Their specs are
// checked against the recipe they carry here, and against the catalog or
// module it came from by the engine's hooks.
var (
	InstallationKind = store.Define[InstallationSpec, InstallationStatus](installationInfo("core.installation", "inst", "installations", store.ScopeAccount, "Installed app")).
				WithValidator(validateInstallation)
	ServerInstallationKind = store.Define[InstallationSpec, InstallationStatus](installationInfo("core.server_installation", "sinst", "server-installations", store.ScopeServer, "Installed item")).
				WithValidator(validateInstallation)
)

func init() {
	store.RegisterKind(CatalogKind)
	store.RegisterKind(InstallationKind)
	store.RegisterKind(ServerInstallationKind)
}

// InstallationKindFor returns the kind of what is installed into scope:
// core.installation for an account, core.server_installation for the
// server.
func InstallationKindFor(scope store.Scope) (store.Kind, error) { return installationKind(scope) }

// installationKind returns the kind an installation in scope is.
func installationKind(scope store.Scope) (store.Kind, error) {
	switch scope.Level {
	case store.ScopeAccount:
		return InstallationKind, nil
	case store.ScopeServer:
		return ServerInstallationKind, nil
	}
	return nil, ErrScope.New()
}

// Errors of installs.
var (
	ErrScope          = i18n.Define("recipes.scope", http.StatusUnprocessableEntity, "Install into an account or onto the server.")
	ErrLicenseNotice  = i18n.Define("recipes.license_notice", http.StatusConflict, "{name} isn't open source: it is {class}, under {license}. Accept its license to install it.")
	ErrModuleOff      = i18n.Define("recipes.module_off", http.StatusConflict, "{name} needs the {module} module. Turn it on first.")
	ErrDoesntFit      = i18n.Define("recipes.doesnt_fit", http.StatusConflict, "{name} doesn't fit this server: {reason}.")
	ErrManualUpgrade  = i18n.Define("recipes.manual_upgrade", http.StatusConflict, "{name} is upgraded by hand: {notes}")
	ErrNoUpgrade      = i18n.Define("recipes.no_upgrade", http.StatusConflict, "{name} {version} is the newest version its catalog offers.")
	ErrNoRecipeSource = i18n.Define("recipes.no_source", http.StatusUnprocessableEntity, "Name a catalog or a module to install from.")
	ErrBroken         = i18n.Define("recipes.broken", http.StatusConflict, "{name} is marked broken in its catalog: {reason}.")
	// ErrUpstream refuses an install or an upgrade whose upstream files
	// can't be fetched, or aren't the ones its recipe pins.
	ErrUpstream = i18n.Define("recipes.upstream_failed", http.StatusBadGateway, "Nothing of {name} {version} was installed: {reason}.")
	// ErrNotApplied holds back an installation and what it makes while its
	// install or upgrade didn't go through (Engine.Gate).
	ErrNotApplied = i18n.Define("recipes.not_applied", http.StatusConflict, "{name} {version} isn't in place: its install or upgrade didn't go through. Retry that change or undo it.")
)

// EngineOptions configure the recipe engine.
type EngineOptions struct {
	Store    store.Store
	Kinds    *store.KindRegistry
	Catalogs *Catalogs
	// Checker runs health checks between the panel's own checks.
	Checker reconcile.Checker
	// Verifier checks upstream downloads; nil skips them.
	Verifier *Verifier
	// ModuleRecipes returns the recipes a module ships.
	ModuleRecipes func(module string) (fs.FS, bool)
	// ModuleOn says whether a module is on.
	ModuleOn func(id string) bool
	// OnDemand says a module that is off turns itself on now when a recipe
	// needs it, for the person ctx carries, as the builder does for a
	// custom build while the modules it needs are on and they may turn it
	// on, and TurnOn returns the changes that turn it on, which go first in
	// the recipe's change set. Without them, a recipe that needs a module
	// that is off waits for it to be turned on.
	OnDemand func(ctx context.Context, id string) bool
	TurnOn   func(ctx context.Context, id string) (changeset.Request, error)
	// DataKinds says whether resources of a kind hold data, which
	// uninstalling may keep; DataPaths says where, for snapshots.
	DataKinds func(kind string) bool
	DataPaths func(ctx context.Context, r *store.Resource) ([]string, error)
	// HoldsData says whether a resource of a kind that holds data holds
	// any worth keeping now, which an app whose volumes are all caches
	// doesn't; without it, every one does.
	HoldsData func(ctx context.Context, r *store.Resource) (bool, error)
	// InUse says whether something besides the installation uses a
	// resource it made, as sites use the runtime a runtime item installed.
	// Uninstalling, or an upgrade that drops the resource, leaves such a
	// resource in place, detached, for its module to remove once nothing
	// uses it; without InUse, nothing does. The reader the engine plans
	// against is in ctx (store.ReaderFrom).
	InUse  func(ctx context.Context, r *store.Resource) (bool, error)
	Facts  func(ctx context.Context) (system.MachineFacts, error)
	Logger *slog.Logger
	Now    func() time.Time
}

// Engine installs, upgrades and uninstalls recipes, each as one change set.
type Engine struct {
	opts EngineOptions
}

// NewEngine builds the recipe engine.
func NewEngine(opts EngineOptions) *Engine {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Engine{opts: opts}
}

// Source names where a recipe comes from.
type Source struct {
	Catalog store.ID `json:"catalog,omitempty" doc:"The catalog the item is from, by its ID or its name, such as official"`
	Module  string   `json:"module,omitempty" doc:"Or the module that ships its recipe"`
	Item    string   `json:"item" doc:"The item's id"`
}

// provenance is where a fetched recipe came from.
type provenance struct {
	spec InstallationSpec
	item *ListedItem
}

// Recipe fetches a recipe from its catalog, checked against the signed
// index, or from the module that ships it.
func (e *Engine) Recipe(ctx context.Context, src Source) (*Recipe, *provenance, error) {
	switch {
	case src.Catalog != "":
		if e.opts.Catalogs == nil {
			return nil, nil, ErrNoRecipeSource.New()
		}
		r, data, it, err := e.opts.Catalogs.Recipe(ctx, src.Catalog, src.Item)
		if err != nil {
			return nil, nil, err
		}
		cat, err := CatalogKind.Get(ctx, e.opts.Store, it.Catalog)
		if err != nil {
			return nil, nil, err
		}
		p := &provenance{item: it, spec: InstallationSpec{
			Source: SourceCatalog, Catalog: it.Catalog, CatalogName: it.CatalogName, Official: it.Official,
			RecipeSHA256: hashOf(data), IndexSHA256: cat.Status.IndexSHA256, Recipe: string(data),
		}}
		return r, p, nil
	case src.Module != "":
		if e.opts.ModuleRecipes == nil {
			return nil, nil, ErrNoRecipeSource.New()
		}
		fsys, ok := e.opts.ModuleRecipes(src.Module)
		if !ok {
			return nil, nil, i18n.ErrUnknownName.New("what", "module", "name", src.Module)
		}
		data, err := fs.ReadFile(fsys, src.Item+".yaml")
		if err != nil {
			return nil, nil, ErrNoItem.New("catalog", src.Module, "item", src.Item)
		}
		r, err := Parse(data)
		if err != nil {
			return nil, nil, err
		}
		return r, &provenance{spec: InstallationSpec{Source: SourceModule, Module: src.Module, Official: true, RecipeSHA256: hashOf(data), Recipe: string(data)}}, nil
	}
	return nil, nil, ErrNoRecipeSource.New()
}

// Fit checks a recipe's requirements against the server: the modules it
// needs, of which one that is off must turn itself on for the person ctx
// carries, memory, architecture and hardware features.
func (e *Engine) Fit(ctx context.Context, r *Recipe) error {
	for _, m := range r.Requires.Modules {
		if e.opts.ModuleOn != nil && !e.opts.ModuleOn(m) && !e.onDemand(ctx, m) {
			return ErrModuleOff.New("name", r.Name, "module", m)
		}
	}
	if e.opts.Facts == nil {
		return nil
	}
	facts, err := e.opts.Facts(ctx)
	if err != nil {
		return err
	}
	switch {
	case r.Requires.MemoryMB > 0 && facts.MemoryBytes > 0 && int64(r.Requires.MemoryMB)<<20 > facts.MemoryBytes:
		return ErrDoesntFit.New("name", r.Name, "reason", fmt.Sprintf("it needs %d MiB of memory and the server has %d", r.Requires.MemoryMB, facts.MemoryBytes>>20))
	case len(r.Requires.Arch) > 0 && facts.Arch != "" && !slices.Contains(r.Requires.Arch, facts.Arch):
		return ErrDoesntFit.New("name", r.Name, "reason", "it runs on "+strings.Join(r.Requires.Arch, " or ")+", not "+facts.Arch)
	}
	for _, f := range r.Requires.Features {
		if !HasFeature(facts, f) {
			return ErrDoesntFit.New("name", r.Name, "reason", "it needs "+f)
		}
	}
	return nil
}

// HasFeature reports whether a server has a hardware feature a recipe
// needs: kvm, iommu, tpm, virtualization, x86-64-v2 or a processor flag.
func HasFeature(facts system.MachineFacts, f string) bool {
	switch f {
	case "kvm":
		return facts.KVM
	case "iommu":
		return facts.IOMMU
	case "tpm":
		return facts.TPM
	case "virtualization":
		return facts.CPU.Virtualization
	case "x86-64-v2":
		// Software built for that level of the instruction set needs it
		// on Intel and AMD processors alone.
		return facts.Arch != "amd64" || !slices.ContainsFunc(x8664v2, func(flag string) bool { return !facts.CPU.HasFlag(flag) })
	}
	return facts.CPU.HasFlag(f)
}

// x8664v2 are the processor flags the x86-64-v2 level adds to the first
// x86-64 processors, as /proc/cpuinfo names them: CMPXCHG16B, LAHF and
// SAHF, POPCNT, SSE3 (pni), SSE4.1, SSE4.2 and SSSE3.
var x8664v2 = []string{"cx16", "lahf_lm", "pni", "popcnt", "sse4_1", "sse4_2", "ssse3"}

// onDemand reports whether a module turns itself on for a recipe the
// person ctx carries asks for.
func (e *Engine) onDemand(ctx context.Context, id string) bool {
	return e.opts.OnDemand != nil && e.opts.TurnOn != nil && e.opts.OnDemand(ctx, id)
}

// turnOn returns the changes that turn on the modules a recipe needs that
// are off and turn themselves on, with what they need, each once.
func (e *Engine) turnOn(ctx context.Context, r *Recipe) ([]changeset.Change, error) {
	var out []changeset.Change
	for _, m := range r.Requires.Modules {
		if e.opts.ModuleOn == nil || e.opts.ModuleOn(m) || !e.onDemand(ctx, m) {
			continue
		}
		req, err := e.opts.TurnOn(ctx, m)
		if err != nil {
			return nil, err
		}
		for _, c := range req.Changes {
			if !slices.ContainsFunc(out, func(o changeset.Change) bool { return o.ID == c.ID && o.Kind == c.Kind }) {
				out = append(out, c)
			}
		}
	}
	return out, nil
}

// InstallInput asks for an item to be installed.
type InstallInput struct {
	Source
	// Scope is the account to install into, or the server.
	Scope  store.Scope    `json:"scope" doc:"The account to install into, or the server"`
	Inputs map[string]any `json:"inputs,omitempty" doc:"Values for the recipe's inputs"`
	// AcceptLicense confirms the notice about software that isn't open
	// source.
	AcceptLicense bool `json:"acceptLicense,omitempty" doc:"Accept the license of software that isn't open source"`
}

// publicInputs drops passwords and secrets from input values.
func publicInputs(r *Recipe, values map[string]any) map[string]any {
	out := map[string]any{}
	for _, in := range r.Inputs {
		if in.Type == "password" || in.Type == "secret" {
			continue
		}
		if v, ok := values[in.Name]; ok {
			out[in.Name] = v
		}
	}
	return out
}

func (e *Engine) admit(r *Recipe, p *provenance, accept bool) error {
	if p.item != nil && p.item.Broken {
		return ErrBroken.New("name", r.Name, "reason", "its install test fails")
	}
	if r.LicenseClass != OpenSource && !accept {
		return ErrLicenseNotice.New("name", r.Name, "class", strings.ReplaceAll(string(r.LicenseClass), "-", " "), "license", r.License)
	}
	return nil
}

// InstallRequest builds the change set that installs an item: first the
// installation that records it, whose applying checks the upstream files
// the recipe pins before anything else is applied, then its resources in
// dependency order, and last its health checks, which confirm it works.
func (e *Engine) InstallRequest(ctx context.Context, in InstallInput) (changeset.Request, error) {
	kind, err := installationKind(in.Scope)
	if err != nil {
		return changeset.Request{}, err
	}
	r, p, err := e.Recipe(ctx, in.Source)
	if err != nil {
		return changeset.Request{}, err
	}
	if err := e.admit(r, p, in.AcceptLicense); err != nil {
		return changeset.Request{}, err
	}
	if err := e.Fit(ctx, r); err != nil {
		return changeset.Request{}, err
	}
	values, err := r.Values(in.Inputs)
	if err != nil {
		return changeset.Request{}, err
	}
	req, err := r.Request(values, in.Scope, e.opts.Kinds)
	if err != nil {
		return changeset.Request{}, err
	}
	if err := e.adopt(ctx, req.Changes); err != nil {
		return changeset.Request{}, err
	}
	instID := store.NewID(kind.Info().Prefix)
	spec := p.spec
	spec.Item, spec.ItemKind, spec.Name, spec.Version, spec.Revision = r.ID, r.Kind, r.Name, r.Version, r.Revision
	spec.License, spec.LicenseClass, spec.Inputs = r.License, r.LicenseClass, publicInputs(r, values)
	ordered, _ := r.Order()
	for i, ch := range req.Changes {
		ch.Labels["racksail.com/installation"] = string(instID)
		req.Changes[i] = ch
		spec.Resources = append(spec.Resources, InstalledResource{Name: ordered[i].Name, Kind: ch.Kind, ID: ch.ID})
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Request{}, err
	}
	installation := changeset.Change{
		Op: changeset.OpCreate, Kind: kind.Info().Name, ID: instID, Scope: in.Scope, Spec: raw,
		Labels: map[string]string{"racksail.com/recipe": r.ID},
	}
	on, err := e.turnOn(ctx, r)
	if err != nil {
		return changeset.Request{}, err
	}
	req.Changes = append(append(append(on, installation), req.Changes...), confirm(kind, instID))
	req.Title = "Install " + named(r.Name, r.Version)
	return req, nil
}

// named names an item at a version for a change set's title: by its name
// and the version, by its name alone when that ends with the version, as
// the name of an item for one line of a runtime, such as PHP 8.4, does,
// and with the version in place of the line its name ends with, such as
// PHP 5.4.45 for PHP 5.4.
func named(name, version string) string {
	if version == "" || strings.HasSuffix(name, " "+version) {
		return name
	}
	if i := strings.LastIndexByte(name, ' '); i >= 0 && strings.HasPrefix(version, name[i+1:]+".") {
		return name[:i+1] + version
	}
	return name + " " + version
}

// Installation returns an installation of either kind, for callers that
// authorize what is done with it.
func (e *Engine) Installation(ctx context.Context, id store.ID) (*store.Object[InstallationSpec, InstallationStatus], error) {
	inst, _, err := e.installation(ctx, id)
	return inst, err
}

// installation returns an installation of either kind.
func (e *Engine) installation(ctx context.Context, id store.ID) (*store.Object[InstallationSpec, InstallationStatus], store.Kind, error) {
	switch id.Prefix() {
	case InstallationKind.Info().Prefix:
		obj, err := InstallationKind.Get(ctx, e.opts.Store, id)
		return obj, InstallationKind, err
	case ServerInstallationKind.Info().Prefix:
		obj, err := ServerInstallationKind.Get(ctx, e.opts.Store, id)
		return obj, ServerInstallationKind, err
	}
	return nil, nil, i18n.ErrNotFound.New("what", string(id))
}

// UpgradeInput asks for an installation to move to the newest version its
// source offers.
type UpgradeInput struct {
	// Inputs replace values given at install; passwords and secrets the
	// new version asks for anew must be given here.
	Inputs        map[string]any `json:"inputs,omitempty" doc:"Values for inputs the new version adds or that should change"`
	AcceptLicense bool           `json:"acceptLicense,omitempty" doc:"Accept the license of software that isn't open source"`
}

// UpgradeRequest builds the change set that upgrades an installation: the
// installation first, which checks the new version's upstream files and
// snapshots the data when the recipe asks, then updates of the resources
// both versions have, new ones, the removal of those the new version
// dropped that hold no data worth keeping and that nothing kept or else
// uses, and last the health checks.
func (e *Engine) UpgradeRequest(ctx context.Context, id store.ID, in UpgradeInput) (changeset.Request, error) {
	inst, kind, err := e.installation(ctx, id)
	if err != nil {
		return changeset.Request{}, err
	}
	src := Source{Catalog: inst.Spec.Catalog, Module: inst.Spec.Module, Item: inst.Spec.Item}
	r, p, err := e.Recipe(ctx, src)
	if err != nil {
		return changeset.Request{}, err
	}
	if p.spec.RecipeSHA256 == inst.Spec.RecipeSHA256 || r.Version == inst.Spec.Version && r.Revision <= inst.Spec.Revision {
		return changeset.Request{}, ErrNoUpgrade.New("name", inst.Spec.Name, "version", inst.Spec.Version)
	}
	if r.Upgrade.Strategy == "manual" {
		return changeset.Request{}, ErrManualUpgrade.New("name", r.Name, "notes", r.Upgrade.Notes)
	}
	if err := e.admit(r, p, in.AcceptLicense || r.LicenseClass == inst.Spec.LicenseClass); err != nil {
		return changeset.Request{}, err
	}
	if err := e.Fit(ctx, r); err != nil {
		return changeset.Request{}, err
	}
	given := map[string]any{}
	for _, input := range r.Inputs {
		v, ok := inst.Spec.Inputs[input.Name]
		// The new version may no longer offer what was chosen at install,
		// such as a PHP version it doesn't run on. Its default goes then.
		if ok && (input.Type != "select" || checkValue(input, v) == nil) {
			given[input.Name] = v
		}
	}
	for k, v := range in.Inputs {
		given[k] = v
	}
	// Passwords given at install aren't kept; resources keep theirs.
	keep := map[string]bool{}
	for _, input := range r.Inputs {
		if (input.Type == "password" || input.Type == "secret") && given[input.Name] == nil {
			keep[input.Name] = true
			if input.Required {
				given[input.Name] = "kept"
			}
		}
	}
	// What is kept was checked against its pattern when it was given; the
	// placeholder that stands in for it isn't.
	checked := *r
	checked.Inputs = slices.Clone(r.Inputs)
	for i := range checked.Inputs {
		if keep[checked.Inputs[i].Name] {
			checked.Inputs[i].Pattern = ""
		}
	}
	values, err := checked.Values(given)
	if err != nil {
		return changeset.Request{}, err
	}
	fresh, err := r.Request(values, inst.Scope, e.opts.Kinds)
	if err != nil {
		return changeset.Request{}, err
	}
	ordered, _ := r.Order()
	existing := map[string]InstalledResource{}
	for _, res := range inst.Spec.Resources {
		existing[res.Name] = res
	}
	ids := map[store.ID]store.ID{}
	var changes []changeset.Change
	var resources []InstalledResource
	for i, ch := range fresh.Changes {
		name := ordered[i].Name
		if old, ok := existing[name]; ok && old.Kind == ch.Kind {
			ids[ch.ID] = old.ID
			ch.ID, ch.Op, ch.Scope = old.ID, changeset.OpUpdate, store.Scope{}
			for path := range ch.Secrets {
				if secretInput(ordered[i], path, keep) != "" {
					delete(ch.Secrets, path)
				}
			}
			delete(existing, name)
		} else {
			// A new resource has no secret to keep, so it needs the value.
			for path := range ch.Secrets {
				if input := secretInput(ordered[i], path, keep); input != "" {
					return changeset.Request{}, ErrMissingInput.New("input", input)
				}
			}
		}
		ch.Labels["racksail.com/installation"] = string(inst.ID)
		resources = append(resources, InstalledResource{Name: name, Kind: ch.Kind, ID: ch.ID})
		changes = append(changes, ch)
	}
	// References to resources that existed before point at them.
	for i := range changes {
		changes[i].Spec = replaceIDs(changes[i].Spec, ids)
	}
	before, err := Parse([]byte(inst.Spec.Recipe))
	if err != nil {
		return changeset.Request{}, err
	}
	if err := e.keepFilled(ctx, changes, ordered, before); err != nil {
		return changeset.Request{}, err
	}
	if len(keep) > 0 {
		if err := e.keepSecrets(ctx, changes, ordered, keep); err != nil {
			return changeset.Request{}, err
		}
	}
	// What the new version drops is kept, detached, when it holds data
	// worth keeping, as uninstalling with the data decides, when something
	// else uses it, or when what stays refers to it, with what it refers to
	// or its entry in the installed recipe depends on; the rest goes, the
	// resources made last first.
	var gone []InstalledResource
	specs := map[store.ID][]byte{}
	kept, holds := map[store.ID]bool{}, map[store.ID]bool{}
	for _, ch := range changes {
		specs[ch.ID], kept[ch.ID] = ch.Spec, true
	}
	for _, res := range inst.Spec.Resources {
		if _, dropped := existing[res.Name]; !dropped {
			continue
		}
		// What the item is installed as stays; whoever installed it from the
		// item's files moves it to the new version.
		if IsItemResource(r, res) {
			resources = append(resources, res)
			continue
		}
		cur, err := e.opts.Store.Get(ctx, res.ID)
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return changeset.Request{}, err
		}
		specs[res.ID] = cur.Spec
		if holds[res.ID], err = e.keeps(ctx, cur, true); err != nil {
			return changeset.Request{}, err
		}
		kept[res.ID] = holds[res.ID]
		if !kept[res.ID] {
			if kept[res.ID], err = e.inUse(ctx, cur); err != nil {
				return changeset.Request{}, err
			}
		}
		gone = append(gone, res)
	}
	keepReferenced(gone, specs, needs(before, gone, holds), kept)
	var dropped []changeset.Change
	for i := len(gone) - 1; i >= 0; i-- {
		res := gone[i]
		if kept[res.ID] {
			dropped = append(dropped, changeset.Change{Op: changeset.OpUpdate, Kind: res.Kind, ID: res.ID, Labels: map[string]string{"racksail.com/kept-from": inst.Spec.Item}})
			continue
		}
		dropped = append(dropped, changeset.Change{Op: changeset.OpDelete, Kind: res.Kind, ID: res.ID})
	}
	spec := inst.Spec
	spec.Version, spec.Revision, spec.Name, spec.ItemKind = r.Version, r.Revision, r.Name, r.Kind
	spec.License, spec.LicenseClass = r.License, r.LicenseClass
	spec.RecipeSHA256, spec.IndexSHA256, spec.Recipe = p.spec.RecipeSHA256, p.spec.IndexSHA256, p.spec.Recipe
	spec.Inputs = publicInputs(r, values)
	spec.Resources = resources
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Request{}, err
	}
	on, err := e.turnOn(ctx, r)
	if err != nil {
		return changeset.Request{}, err
	}
	title := "Upgrade " + r.Name + " to " + r.Version
	if r.Version == inst.Spec.Version {
		// A new revision of the recipe keeps the version.
		title = "Upgrade " + named(r.Name, r.Version)
	}
	req := changeset.Request{Title: title, Changes: on}
	req.Changes = append(req.Changes, changeset.Change{Op: changeset.OpUpdate, Kind: kind.Info().Name, ID: inst.ID, Spec: raw})
	req.Changes = append(req.Changes, changes...)
	req.Changes = append(req.Changes, dropped...)
	req.Changes = append(req.Changes, confirm(kind, inst.ID))
	return req, nil
}

// secretInput returns which of the inputs whose value is kept a
// resource's secret field takes, if any.
func secretInput(res Resource, path string, keep map[string]bool) string {
	parts := strings.Split(path, ".")
	var v any = res.Spec
	for _, p := range parts {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = m[p]
	}
	s, _ := v.(string)
	for _, m := range refPattern.FindAllStringSubmatch(s, -1) {
		if m[1] == "inputs" && keep[m[2]] {
			return m[2]
		}
	}
	return ""
}

// keepFilled carries into each updated spec what the resource has now and
// neither version of the recipe sets, as the kind filled it in when the
// resource was made (such as an app's data directory and the port the
// edge reaches it at, which can't change) or as it was changed since, and
// then fills in the kind's defaults, as creating the resource did, since
// an update replaces the spec whole.
func (e *Engine) keepFilled(ctx context.Context, changes []changeset.Change, ordered []Resource, before *Recipe) error {
	set := map[string]map[string]any{}
	for _, res := range before.Resources {
		set[res.Name] = res.Spec
	}
	ctx = store.WithReader(ctx, e.opts.Store)
	for i, ch := range changes {
		if ch.Op != changeset.OpUpdate {
			continue
		}
		k, ok := e.opts.Kinds.Get(ch.Kind)
		if !ok {
			continue
		}
		current, err := e.opts.Store.Get(ctx, ch.ID)
		if err != nil {
			return err
		}
		var doc, cur map[string]any
		if err := json.Unmarshal(ch.Spec, &doc); err != nil || doc == nil {
			continue
		}
		json.Unmarshal(current.Spec, &cur)
		carry(doc, cur, set[ordered[i].Name])
		next := current.Clone()
		if next.Spec, err = json.Marshal(doc); err != nil {
			return err
		}
		if err := k.Default(ctx, next); err != nil {
			return err
		}
		changes[i].Spec = next.Spec
	}
	return nil
}

// adopt turns the creates of a recipe's resources into updates of the
// resources that stand for them already, where their kind's unique index
// says so (store.Index.Adopt): a runtime item takes over the runtime of
// its line a site installed first rather than fail on it. What the
// resource has that the recipe doesn't set stays, as through an upgrade,
// and references to the resource the recipe would have made point at the
// one it takes over. The update is made at the revision the resource has
// now, so of two installs taking it over at once, the second fails with a
// conflict rather than take it from the first. A resource another
// installation holds, or one of another owner, isn't taken, so the install
// fails on its unique value as before.
func (e *Engine) adopt(ctx context.Context, changes []changeset.Change) error {
	ctx = store.WithReader(ctx, e.opts.Store)
	ids := map[store.ID]store.ID{}
	for i, ch := range changes {
		if ch.Op != changeset.OpCreate {
			continue
		}
		k, ok := e.opts.Kinds.Get(ch.Kind)
		if !ok {
			continue
		}
		found, err := e.adoptable(ctx, k, ch)
		if err != nil {
			return err
		}
		if found == nil {
			continue
		}
		var doc, cur map[string]any
		if err := json.Unmarshal(ch.Spec, &doc); err != nil || doc == nil {
			continue
		}
		json.Unmarshal(found.Spec, &cur)
		carry(doc, cur, nil)
		next := found.Clone()
		if next.Spec, err = json.Marshal(doc); err != nil {
			return err
		}
		if err := k.Default(ctx, next); err != nil {
			return err
		}
		ids[ch.ID] = found.ID
		changes[i].ID, changes[i].Op, changes[i].Scope, changes[i].Spec = found.ID, changeset.OpUpdate, store.Scope{}, next.Spec
		changes[i].Revision = found.Revision
	}
	for i := range changes {
		changes[i].Spec = replaceIDs(changes[i].Spec, ids)
	}
	return nil
}

// adoptable returns the resource a create would take over: one of its
// kind and owner holding a value of an adopting unique index the created
// resource would hold, which no installation that is still there holds.
// An index unique within each owner is looked up in the create's alone.
func (e *Engine) adoptable(ctx context.Context, k store.Kind, ch changeset.Change) (*store.Resource, error) {
	info := k.Info()
	var planned *store.Resource
	for _, ix := range info.Indexes {
		if !ix.Unique || !ix.Adopt {
			continue
		}
		if planned == nil {
			planned = &store.Resource{Meta: store.Meta{ID: ch.ID, Kind: info.Name, Scope: ch.Scope}, Spec: bytes.Clone(ch.Spec)}
			if err := k.Default(ctx, planned); err != nil {
				return nil, err
			}
		}
		values, err := store.UniqueValues(info, ix.Name, planned)
		if err != nil {
			return nil, err
		}
		for _, v := range values {
			q := store.Query{Kind: info.Name, Index: map[string]string{ix.Name: v}, Limit: 1}
			if ix.PerScope {
				q.Scope = &ch.Scope
			}
			page, err := e.opts.Store.List(ctx, q)
			if err != nil {
				return nil, err
			}
			if len(page.Items) == 0 || page.Items[0].Deleted() || page.Items[0].Scope != ch.Scope {
				continue
			}
			held, err := e.held(ctx, page.Items[0])
			if err != nil || held {
				return nil, err
			}
			return page.Items[0], nil
		}
	}
	return nil, nil
}

// held reports whether an installation that is still there holds a
// resource, by the label it put on it.
func (e *Engine) held(ctx context.Context, r *store.Resource) (bool, error) {
	id := r.Labels["racksail.com/installation"]
	if id == "" {
		return false, nil
	}
	inst, err := e.opts.Store.Get(ctx, store.ID(id))
	if store.ErrNotFound.Is(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !inst.Deleted(), nil
}

// carry copies into doc the fields cur has that neither doc nor set, the
// recipe's spec before, has, going into the objects doc and cur both have.
// Lists are taken whole from doc.
func carry(doc, cur, set map[string]any) {
	for k, v := range cur {
		now, inDoc := doc[k]
		was, inSet := set[k]
		switch {
		case !inDoc && !inSet:
			doc[k] = v
		case inDoc:
			to, ok := now.(map[string]any)
			from, isMap := v.(map[string]any)
			if ok && isMap {
				prev, _ := was.(map[string]any)
				carry(to, from, prev)
			}
		}
	}
}

// keepSecrets puts the existing secret references back into updated specs
// for the fields whose input wasn't given again.
func (e *Engine) keepSecrets(ctx context.Context, changes []changeset.Change, ordered []Resource, keep map[string]bool) error {
	for i, ch := range changes {
		if ch.Op != changeset.OpUpdate {
			continue
		}
		k, ok := e.opts.Kinds.Get(ch.Kind)
		if !ok {
			continue
		}
		current, err := e.opts.Store.Get(ctx, ch.ID)
		if err != nil {
			return err
		}
		var doc, cur map[string]any
		if err := json.Unmarshal(ch.Spec, &doc); err != nil || doc == nil {
			continue
		}
		json.Unmarshal(current.Spec, &cur)
		for _, path := range store.SensitiveFields(k.Info()) {
			if secretInput(ordered[i], path, keep) == "" {
				continue
			}
			if v, ok := lookup(cur, path); ok {
				set(doc, path, v)
			}
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		changes[i].Spec = raw
	}
	return nil
}

func lookup(doc map[string]any, path string) (any, bool) {
	var v any = doc
	for _, p := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[p]; !ok {
			return nil, false
		}
	}
	return v, true
}

func set(doc map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		child, ok := doc[p].(map[string]any)
		if !ok {
			child = map[string]any{}
			doc[p] = child
		}
		doc = child
	}
	doc[parts[len(parts)-1]] = v
}

// replaceIDs points references to new resources at the ones they stand
// for.
func replaceIDs(spec []byte, ids map[store.ID]store.ID) []byte {
	s := string(spec)
	for from, to := range ids {
		s = strings.ReplaceAll(s, string(from), string(to))
	}
	return []byte(s)
}

// UninstallInput says what uninstalling keeps.
type UninstallInput struct {
	// KeepData keeps the resources that hold data, such as databases,
	// detached from the installation; the recipe's default when nil.
	KeepData *bool `json:"keepData,omitempty" doc:"Keep what holds data, such as databases and site files; the recipe decides when left out"`
}

// UninstallRequest builds the change set that uninstalls an installation:
// its resources in reverse order, except those that hold data when they
// are kept and those something else still uses, and the installation
// itself.
func (e *Engine) UninstallRequest(ctx context.Context, id store.ID, in UninstallInput) (changeset.Request, error) {
	inst, kind, err := e.installation(ctx, id)
	if err != nil {
		return changeset.Request{}, err
	}
	keepData := true
	recipe, err := Parse([]byte(inst.Spec.Recipe))
	if err == nil {
		keepData = recipe.Uninstall.Keeps()
	}
	if in.KeepData != nil {
		keepData = *in.KeepData
	}
	gone := map[store.ID]bool{}
	specs := map[store.ID][]byte{}
	kept, holds := map[store.ID]bool{}, map[store.ID]bool{}
	for _, res := range inst.Spec.Resources {
		r, err := e.opts.Store.Get(ctx, res.ID)
		if store.ErrNotFound.Is(err) {
			gone[res.ID] = true
			continue
		}
		if err != nil {
			return changeset.Request{}, err
		}
		specs[res.ID] = r.Spec
		if holds[res.ID], err = e.keeps(ctx, r, true); err != nil {
			return changeset.Request{}, err
		}
		kept[res.ID] = keepData && holds[res.ID]
		if !kept[res.ID] {
			if kept[res.ID], err = e.inUse(ctx, r); err != nil {
				return changeset.Request{}, err
			}
		}
	}
	keepReferenced(inst.Spec.Resources, specs, needs(recipe, inst.Spec.Resources, holds), kept)
	req := changeset.Request{Title: "Uninstall " + inst.Spec.Name}
	for i := len(inst.Spec.Resources) - 1; i >= 0; i-- {
		res := inst.Spec.Resources[i]
		if gone[res.ID] {
			continue
		}
		if kept[res.ID] {
			req.Changes = append(req.Changes, changeset.Change{Op: changeset.OpUpdate, Kind: res.Kind, ID: res.ID, Labels: map[string]string{"racksail.com/kept-from": inst.Spec.Item}})
			continue
		}
		req.Changes = append(req.Changes, changeset.Change{Op: changeset.OpDelete, Kind: res.Kind, ID: res.ID})
	}
	req.Changes = append(req.Changes, changeset.Change{Op: changeset.OpDelete, Kind: kind.Info().Name, ID: inst.ID})
	return req, nil
}

// inUse reports whether something besides the installation uses a
// resource it made, which uninstalling it, or an upgrade that drops the
// resource, then leaves to what uses it.
func (e *Engine) inUse(ctx context.Context, r *store.Resource) (bool, error) {
	if e.opts.InUse == nil {
		return false, nil
	}
	return e.opts.InUse(store.WithReader(ctx, e.opts.Store), r)
}

// keeps reports whether uninstalling, or an upgrade that drops a resource,
// keeps it when it keeps the data: one of a kind that holds data, unless
// it holds none worth keeping.
func (e *Engine) keeps(ctx context.Context, r *store.Resource, keepData bool) (bool, error) {
	if !keepData || e.opts.DataKinds == nil || !e.opts.DataKinds(r.Kind) {
		return false, nil
	}
	if e.opts.HoldsData == nil {
		return true, nil
	}
	return e.opts.HoldsData(ctx, r)
}

// needs maps each of the resources given to those of them its entry in
// the recipe depends on that hold no data worth keeping, holds saying
// which do, whatever their kind: the database user a site connects as,
// which its spec doesn't name, or the broker an app reaches by its host
// name, whose queue holds nothing worth keeping. Whether a resource that
// holds data worth keeping stays was asked of it alone.
func needs(r *Recipe, resources []InstalledResource, holds map[store.ID]bool) map[store.ID][]store.ID {
	if r == nil {
		return nil
	}
	installed := map[string]InstalledResource{}
	for _, res := range resources {
		installed[res.Name] = res
	}
	out := map[store.ID][]store.ID{}
	for _, res := range r.Resources {
		from, ok := installed[res.Name]
		if !ok {
			continue
		}
		for _, name := range res.DependsOn {
			if dep, ok := installed[name]; ok && !holds[dep.ID] {
				out[from.ID] = append(out[from.ID], dep.ID)
			}
		}
	}
	return out
}

// keepReferenced keeps, of the resources given, those a kept one refers
// to or needs, such as the network a kept app joins or the database user
// a kept site connects as: removing them would break what stays, or be
// refused while it is used.
func keepReferenced(resources []InstalledResource, specs map[store.ID][]byte, needs map[store.ID][]store.ID, kept map[store.ID]bool) {
	for more := true; more; {
		more = false
		for _, res := range resources {
			if kept[res.ID] {
				continue
			}
			for id, k := range kept {
				if k && (bytes.Contains(specs[id], []byte(res.ID)) || slices.Contains(needs[id], res.ID)) {
					kept[res.ID], more = true, true
					break
				}
			}
		}
	}
}

// checks are an installation's health checks with its inputs filled in.
func checks(inst *store.Object[InstallationSpec, InstallationStatus]) ([]HealthCheck, error) {
	r, err := Parse([]byte(inst.Spec.Recipe))
	if err != nil {
		return nil, err
	}
	ids := map[string]store.ID{}
	for _, res := range inst.Spec.Resources {
		ids[res.Name] = res.ID
	}
	var out []HealthCheck
	for _, hc := range r.Health {
		target, err := substitute(hc.Target, inst.Spec.Inputs, ids, fields{})
		if err != nil {
			return nil, err
		}
		hc.Target = asText(target)
		out = append(out, hc)
	}
	return out, nil
}

func checkTimeout(hc HealthCheck) time.Duration {
	if hc.TimeoutSeconds > 0 {
		return time.Duration(hc.TimeoutSeconds) * time.Second
	}
	return reconcile.DefaultCheckTimeout
}

// stillApplying is a resource that isn't ready only because it is still
// being applied, as a model is while it downloads.
type stillApplying struct{ msg string }

func (e stillApplying) Error() string { return e.msg }

// resourceReady checks a resource check: a resource of the installation,
// or all of them when the target is the recipe's id. Only resources where
// the installation is, and of the kind it lists, count as its own; nothing
// of another account is ever read for it. A resource still being applied
// gives a stillApplying, unless another one fails, which says more.
func resourceReady(ctx context.Context, rd store.Reader, inst *store.Object[InstallationSpec, InstallationStatus], target string) error {
	var waiting error
	for _, res := range inst.Spec.Resources {
		if target != inst.Spec.Item && res.Name != target {
			continue
		}
		r, err := rd.Get(ctx, res.ID)
		if err == nil && (r.Scope != inst.Scope || r.Kind != res.Kind) {
			return fmt.Errorf("%s isn't one of this installation's resources", res.Name)
		}
		if err != nil {
			return fmt.Errorf("%s: %s", res.Name, reasonOf(err))
		}
		var st store.Status
		json.Unmarshal(r.Status, &st)
		if st.Phase == store.PhaseReady {
			continue
		}
		phase := st.Phase
		if phase == "" {
			phase = store.PhasePending
		}
		msg := fmt.Sprintf("%s is %s", res.Name, phase)
		if st.Message != "" {
			msg += ": " + st.Message
		}
		if phase != store.PhasePending && phase != store.PhaseApplying {
			return errors.New(msg)
		}
		if waiting == nil {
			waiting = stillApplying{msg}
		}
	}
	return waiting
}

// Check runs an installation's health checks once, records how they went
// and returns that.
func (e *Engine) Check(ctx context.Context, id store.ID) (InstallationHealth, error) {
	return e.check(ctx, id, false)
}

// periodicTimeout bounds each check the panel runs every few minutes.
const periodicTimeout = 30 * time.Second

// check runs an installation's health checks and records how they went.
// Waiting, as when an install or an upgrade is confirmed, gives each check
// its whole timeout to pass, and resource checks wait for their resources
// to be ready; otherwise each check has at most thirty seconds.
func (e *Engine) check(ctx context.Context, id store.ID, wait bool) (InstallationHealth, error) {
	inst, kind, err := e.installation(ctx, id)
	if err != nil {
		return InstallationHealth{}, err
	}
	list, err := checks(inst)
	if err != nil {
		return InstallationHealth{}, err
	}
	out := InstallationHealth{Healthy: true}
	for i, hc := range list {
		timeout := checkTimeout(hc)
		if !wait {
			timeout = min(timeout, periodicTimeout)
		}
		var err error
		if hc.Type == HealthResource {
			err = e.waitReady(ctx, inst, hc.Target, wait, timeout)
		} else if e.opts.Checker != nil {
			cctx, cancel := context.WithTimeout(ctx, timeout)
			err = e.opts.Checker.Check(cctx, inst.Server, reconcile.HealthCheck{Name: checkName(inst, i), Type: hc.Type, Target: hc.Target, Expect: hc.Expect, Timeout: timeout})
			cancel()
		}
		res := HealthResult{Type: hc.Type, Target: hc.Target, OK: true, CheckedAt: e.opts.Now().UTC()}
		if err != nil {
			res.OK, res.Message = false, reasonOf(err)
			res.Pending = errors.As(err, new(stillApplying))
			out.Healthy = false
		}
		out.Health = append(out.Health, res)
	}
	now := e.opts.Now().UTC()
	e.record(ctx, kind, inst.ID, func(st *InstallationStatus) {
		st.Health, st.CheckedAt = out.Health, &now
		if st.ObservedGeneration < inst.Generation {
			return
		}
		switch {
		case out.Healthy:
			st.Phase, st.Message = store.PhaseReady, ""
		case !slices.ContainsFunc(out.Health, func(r HealthResult) bool { return !r.OK && !r.Pending }):
			// What it made is still being made, as a model is while it
			// downloads: it isn't ready yet, but nothing is wrong with it.
			st.Phase, st.Message = store.PhaseApplying, "Waiting for what it made to be ready."
		default:
			st.Phase, st.Message = store.PhaseDegraded, "A health check doesn't pass."
		}
	})
	return out, nil
}

func (e *Engine) record(ctx context.Context, kind store.Kind, id store.ID, change func(st *InstallationStatus)) {
	err := e.opts.Store.Write(ctx, store.WriteMeta{Actor: "system:recipes"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		var st InstallationStatus
		if len(r.Status) > 0 {
			if err := json.Unmarshal(r.Status, &st); err != nil {
				return err
			}
		}
		change(&st)
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
	if err != nil && !store.ErrNotFound.Is(err) {
		e.opts.Logger.Warn("recording an installation's health", "installation", id, "error", err)
	}
}

func checkName(inst *store.Object[InstallationSpec, InstallationStatus], i int) string {
	return fmt.Sprintf("%s check %d", inst.Spec.Name, i+1)
}

// waitReady checks a resource check, and when wait is set keeps checking
// until it passes or timeout runs out.
func (e *Engine) waitReady(ctx context.Context, inst *store.Object[InstallationSpec, InstallationStatus], target string, wait bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		err := resourceReady(ctx, e.opts.Store, inst, target)
		if err == nil || !wait || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// labelChars are what snapshot labels can't hold.
var labelChars = lazyregexp.New(`[^a-z0-9]+`)

// labelUpgrade starts the labels of the snapshots taken before upgrades.
const labelUpgrade = "recipe_"

// Snapshots are the snapshots taken before upgrades, by how their labels
// start: how long each is kept.
var Snapshots = map[string]time.Duration{labelUpgrade: 7 * 24 * time.Hour}

// upgradeLabel labels the snapshot of an installation's data before an
// upgrade: the item and the version it leaves, which people read, and what
// tells this upgrade from another. A snapshot whose label is there already
// is taken for the one asked for, so an upgrade that shared its label with
// that of another installation, or with an earlier one that was undone,
// would go without a snapshot of its own.
func upgradeLabel(obj *store.Object[InstallationSpec, InstallationStatus]) string {
	name := labelChars.ReplaceAllString(strings.ToLower(labelUpgrade+obj.Spec.Item+"_"+obj.Status.Applied), "_")
	sum := sha256.Sum256([]byte(string(obj.ID) + "\x00" + strconv.FormatInt(obj.Generation, 10)))
	return strings.Trim(name[:min(len(name), 55)], "_") + "_" + hex.EncodeToString(sum[:4])
}

// checkEvery is how often installations are checked.
const checkEvery = 5 * time.Minute

// Run checks every installation's health every few minutes, and looks for
// newer versions in their catalogs, until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for _, k := range []store.Kind{InstallationKind, ServerInstallationKind} {
			cursor := ""
			for {
				page, err := e.opts.Store.List(ctx, store.Query{Kind: k.Info().Name, Cursor: cursor, Limit: store.MaxLimit})
				if err != nil {
					e.opts.Logger.Warn("listing installations", "error", err)
					break
				}
				for _, r := range page.Items {
					if r.Deleted() {
						continue
					}
					if _, err := e.Check(ctx, r.ID); err != nil && ctx.Err() == nil {
						e.opts.Logger.Warn("checking an installation", "installation", r.ID, "error", err)
					}
					e.findUpgrade(ctx, k, r.ID)
				}
				if page.Next == "" {
					break
				}
				cursor = page.Next
			}
		}
	}
}

// findUpgrade records a newer version the installation's catalog offers,
// or a newer revision of its recipe at the version installed.
func (e *Engine) findUpgrade(ctx context.Context, kind store.Kind, id store.ID) {
	inst, _, err := e.installation(ctx, id)
	if err != nil || inst.Spec.Catalog == "" || e.opts.Catalogs == nil {
		return
	}
	it, err := e.opts.Catalogs.Item(ctx, inst.Spec.Catalog, inst.Spec.Item)
	if err != nil {
		return
	}
	upgrade, revision := offered(inst.Spec, it.IndexItem)
	if inst.Status.Upgrade != upgrade || inst.Status.UpgradeRevision != revision {
		e.record(ctx, kind, id, func(st *InstallationStatus) { st.Upgrade, st.UpgradeRevision = upgrade, revision })
	}
}

// offered is the upgrade an index item offers an installation, as
// UpgradeRequest would make it: another version, or a newer revision of
// another recipe at the same version, which is how items whose version is
// a line, such as a runtime's, change. Nothing is offered when neither.
func offered(s InstallationSpec, it IndexItem) (version string, revision int) {
	switch {
	case it.Version != s.Version:
		return it.Version, it.Revision
	case it.Revision > s.Revision && it.SHA256 != s.RecipeSHA256:
		return it.Version, it.Revision
	}
	return "", 0
}

// Reconcilers returns the reconcilers of the installation kinds.
func (e *Engine) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(InstallationKind, installationReconciler{e: e}),
		reconcile.Typed(ServerInstallationKind, installationReconciler{e: e}),
	}
}

// Gate holds back what an install or an upgrade makes, creates and
// updates as well as what the upgrade drops, until its installation is in
// place at its latest settings: the recipe's upstream files checked and
// the snapshots an upgrade takes first taken. The installation waits too,
// for its own change: carried on by anything else, the resync included,
// it would check the files again and an install that was refused would go
// ahead on its own, while its change set says nothing was installed. So
// once an installation refuses an install or an upgrade, only retrying its
// change set carries it out, and undoing it takes it back. The panel adds
// it to its reconcilers' gates.
func (e *Engine) Gate(ctx context.Context, read store.Reader, res *store.Resource) error {
	if installationKindName(res.Kind) {
		if res.Deleted() {
			return nil
		}
		inst, err := installationOf(res)
		if err != nil {
			return err
		}
		if id, op, ok := changeset.Applying(ctx); inPlace(inst) || (ok && id == res.ID && (op == changeset.OpCreate || op == changeset.OpUpdate)) {
			return nil
		}
		return ErrNotApplied.New("name", inst.Spec.Name, "version", inst.Spec.Version)
	}
	id := res.Labels["racksail.com/installation"]
	if id == "" {
		return nil
	}
	r, err := read.Get(ctx, store.ID(id))
	if store.ErrNotFound.Is(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.Deleted() || !installationKindName(r.Kind) {
		return nil
	}
	inst, err := installationOf(r)
	if err != nil {
		return err
	}
	// Removing what the installation still lists is no part of its change,
	// such as someone deleting what a refused install made.
	listed := slices.ContainsFunc(inst.Spec.Resources, func(x InstalledResource) bool { return x.ID == res.ID })
	if inPlace(inst) || (res.Deleted() && listed) {
		return nil
	}
	return ErrNotApplied.New("name", inst.Spec.Name, "version", inst.Spec.Version)
}

func installationKindName(kind string) bool {
	return kind == InstallationKind.Name() || kind == ServerInstallationKind.Name()
}

// installationOf decodes a resource of either installation kind.
func installationOf(r *store.Resource) (*store.Object[InstallationSpec, InstallationStatus], error) {
	if r.Kind == ServerInstallationKind.Name() {
		return ServerInstallationKind.Decode(r)
	}
	return InstallationKind.Decode(r)
}

// inPlace reports whether an installation was applied at its latest
// settings: its version, once its files checked out and the snapshots it
// takes first were taken.
func inPlace(inst *store.Object[InstallationSpec, InstallationStatus]) bool {
	return inst.Status.ObservedGeneration >= inst.Generation && inst.Status.Applied == inst.Spec.Version
}

type installationReconciler struct {
	e *Engine
}

// Plan snapshots the data of an installation upgraded to another version
// with the snapshot-then-replace strategy, before its resources change,
// and lists the upstream files applying it checks. A new revision at the
// version installed takes no snapshot: the data stays as that version
// keeps it.
func (r installationReconciler) Plan(ctx context.Context, obj *store.Object[InstallationSpec, InstallationStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	recipe, err := Parse([]byte(obj.Spec.Recipe))
	if err != nil {
		return reconcile.Plan{}, err
	}
	var plan reconcile.Plan
	if r.e.opts.Verifier != nil {
		for _, d := range unverified(recipe, obj.Status) {
			plan.Effects = append(plan.Effects, system.Effect{
				Type: system.EffectDownload, Action: "verify", Target: path.Base(d.URL), Source: d.URL, DownloadBytes: d.Size,
				Detail: "checked against the SHA-256 the recipe pins" + signatureDetail(d) + " before anything is installed",
			})
		}
	}
	upgrading := obj.Status.Applied != "" && obj.Status.Applied != obj.Spec.Version
	if upgrading && recipe.Upgrade.Strategy == "snapshot-then-replace" && r.e.opts.DataPaths != nil {
		var paths []string
		for _, res := range obj.Spec.Resources {
			if r.e.opts.DataKinds == nil || !r.e.opts.DataKinds(res.Kind) {
				continue
			}
			rr, err := req.Read.Get(ctx, res.ID)
			if err != nil {
				continue
			}
			p, err := r.e.opts.DataPaths(ctx, rr)
			if err != nil {
				return reconcile.Plan{}, err
			}
			paths = append(paths, p...)
		}
		if len(paths) > 0 {
			plan.Steps = append(plan.Steps, agent.SnapshotPaths.Titled("Snapshot "+obj.Spec.Name+"'s data before the upgrade", agent.SnapshotPathsInput{Paths: paths, Label: upgradeLabel(obj)}))
		}
	}
	return plan, nil
}

// signatureDetail says what signature a download is checked against too.
func signatureDetail(d Download) string {
	if d.Signature == nil {
		return ""
	}
	return " and its " + d.Signature.Type + " signature"
}

// unverified lists the recipe's downloads that weren't checked yet, as
// they are pinned now.
func unverified(r *Recipe, st InstallationStatus) []Download {
	// A model's files are gigabytes that its ai.model resource downloads
	// in the background, picking up after interruptions, and checks
	// against these same pins before the model is used; fetching them
	// here first would download each twice, the first time in one go.
	if r.Kind == KindModel {
		return nil
	}
	var out []Download
	for _, d := range r.Downloads {
		if !slices.ContainsFunc(st.Downloads, func(v VerifiedDownload) bool { return v.URL == d.URL && v.SHA256 == d.SHA256 && v.Size == d.Size }) {
			out = append(out, d)
		}
	}
	return out
}

// Apply checks the upstream files the recipe pins, before any of the
// installation's resources, which come after it in the change set, are
// applied: a file that doesn't match refuses the install or the upgrade
// while nothing of it is on the server yet. Then it takes the snapshots
// an upgrade asks for and records the version applied.
func (r installationReconciler) Apply(ctx context.Context, obj *store.Object[InstallationSpec, InstallationStatus], plan reconcile.Plan, ex reconcile.Executor) (InstallationStatus, error) {
	st := obj.Status
	if obj.Deleted() {
		return st, nil
	}
	recipe, err := Parse([]byte(obj.Spec.Recipe))
	if err != nil {
		return st, err
	}
	if missing := unverified(recipe, st); r.e.opts.Verifier != nil && len(missing) > 0 {
		var verified []VerifiedDownload
		for _, d := range recipe.Downloads {
			v, err := r.e.opts.Verifier.Verify(ctx, d)
			if err != nil {
				err = ErrUpstream.Wrap(err, "name", obj.Spec.Name, "version", obj.Spec.Version, "reason", strings.TrimSuffix(reasonOf(err), "."))
				e := i18n.From(err)
				st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
				return st, err
			}
			verified = append(verified, v)
		}
		st.Downloads = verified
	}
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.e.opts.Now()); err != nil {
		return st, err
	}
	st.Applied = obj.Spec.Version
	if st.Upgrade == obj.Spec.Version && st.UpgradeRevision <= obj.Spec.Revision {
		st.Upgrade, st.UpgradeRevision = "", 0
	}
	return st, nil
}

// Notify names what the installation lists once it is in place where it
// wasn't, as when an upgrade it refused is retried or undone: the gate
// held them back meanwhile, saying so in their status, and those its
// change set doesn't carry out after the installation, such as what the
// upgrade left as it was, would go on saying so until the resync.
func (installationReconciler) Notify(ctx context.Context, before *store.Resource, applied json.RawMessage) []reconcile.Dependent {
	if before.Deleted() {
		return nil
	}
	inst, err := installationOf(before)
	if err != nil || inPlace(inst) {
		return nil
	}
	var st InstallationStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil
	}
	if inst.Status = st; !inPlace(inst) {
		return nil
	}
	var out []reconcile.Dependent
	for _, res := range inst.Spec.Resources {
		if !changeset.AppliesLater(ctx, res.ID) {
			out = append(out, reconcile.Dependent{ID: res.ID, Reason: "its installation is in place"})
		}
	}
	return out
}

func (installationReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return reconcile.ActionPlan{}, nil
}

// ApplyAction runs the health checks. Waiting, as the last change of an
// install or an upgrade does, a check that doesn't pass fails the change
// set, unless it only waits for what is still being made. A runtime that the
// server compiles takes up to an hour, and waiting that long would keep
// other jobs, such as the build itself, from running: the installation is
// applying until then, and the checks every few minutes say how it went.
func (r installationReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "check" {
		return nil, fmt.Errorf("recipes: installations have no action called %q", req.Action)
	}
	var in CheckInput
	if len(req.Input) > 0 {
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return nil, i18n.ErrBadRequest.Wrap(err, "reason", err.Error())
		}
	}
	out, err := r.e.check(ctx, req.Resource.ID, in.Wait)
	if err != nil {
		return nil, err
	}
	if in.Wait {
		for i, h := range out.Health {
			if !h.OK && !h.Pending {
				inst, _, err := r.e.installation(ctx, req.Resource.ID)
				if err != nil {
					return nil, err
				}
				return out, reconcile.ErrCheckFailed.New("check", checkName(inst, i), "reason", h.Message)
			}
		}
	}
	return out, nil
}
