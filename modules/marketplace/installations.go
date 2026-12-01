package marketplace

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// Made is a resource an installation made: one its recipe creates, or the
// add-on or theme the marketplace installed for it.
type Made struct {
	// Name is the resource's name in the recipe; an add-on is listed under
	// its item's id, and the server's theme a theme set is called theme.
	Name  string      `json:"name" doc:"The resource's name in the recipe; the item's id for the add-on an add-on item is installed as, and theme for the server's theme a theme item set"`
	Kind  string      `json:"kind" doc:"The resource's kind"`
	ID    store.ID    `json:"id" doc:"The resource's ID"`
	Phase store.Phase `json:"phase,omitempty" doc:"How the resource is: ready, pending, degraded or failed; empty when it is gone"`
	// Data says uninstalling keeps it unless asked not to.
	Data bool `json:"data,omitempty" doc:"Whether it holds data, which uninstalling keeps unless asked not to"`
	Gone bool `json:"gone,omitempty" doc:"Whether it is gone, as when someone deleted it"`
}

// Installation is something installed from a recipe, as the marketplace
// shows it: what it is and where it came from, how it is, what its catalog
// says of it now, and what it made.
type Installation struct {
	ID           store.ID             `json:"id" doc:"The installation's ID"`
	Kind         string               `json:"kind" enum:"core.installation,core.server_installation" doc:"core.installation for what is installed into an account, core.server_installation for what the server has"`
	Scope        store.Scope          `json:"scope" doc:"The account it is installed into, or the server"`
	Item         string               `json:"item" doc:"The item's id"`
	ItemKind     recipes.ItemKind     `json:"itemKind" doc:"What sort of item it is"`
	Name         string               `json:"name" doc:"The item's name"`
	Version      string               `json:"version" doc:"The version installed"`
	Catalog      store.ID             `json:"catalog,omitempty" doc:"The catalog it came from"`
	CatalogName  string               `json:"catalogName,omitempty" doc:"That catalog's name"`
	Module       string               `json:"module,omitempty" doc:"The module that ships its recipe, when it didn't come from a catalog"`
	Official     bool                 `json:"official" doc:"Whether it came from Racksail's own catalog or a module"`
	License      string               `json:"license" doc:"The software's license, as an SPDX expression"`
	LicenseClass recipes.LicenseClass `json:"licenseClass" doc:"Whether the software is open source, free to use or proprietary"`
	// RecipeSHA256 and IndexSHA256 pin exactly what was installed.
	RecipeSHA256 string                 `json:"recipeSha256" doc:"The SHA-256 of the recipe installed"`
	IndexSHA256  string                 `json:"indexSha256,omitempty" doc:"The SHA-256 of the catalog index that listed it"`
	Phase        store.Phase            `json:"phase" doc:"How it is: ready while its health checks pass"`
	Message      string                 `json:"message,omitempty" doc:"Why it isn't ready, when it isn't, in English"`
	Code         i18n.Code              `json:"code,omitempty" doc:"The error code that translates the message"`
	Params       map[string]any         `json:"params,omitempty" doc:"The values the code's message names"`
	Health       []recipes.HealthResult `json:"health,omitempty" doc:"How its health checks went the last time they ran"`
	CheckedAt    *time.Time             `json:"checkedAt,omitempty" doc:"When they last ran"`
	// Upgrade is the newer version its catalog offers, or the version
	// installed when it offers a newer revision of the recipe alone.
	Upgrade         string `json:"upgrade,omitempty" doc:"A newer version its catalog offers, or the version installed when it offers a newer revision of the recipe"`
	UpgradeRevision int    `json:"upgradeRevision,omitempty" doc:"The revision of the recipe its catalog offers at that version"`
	// Listed, Broken and Unmaintained are what its catalog says of the item
	// now, from the index the panel checked last.
	Listed       bool `json:"listed" doc:"Whether its catalog still lists the item"`
	Broken       bool `json:"broken,omitempty" doc:"Whether its catalog marks the item broken now"`
	Unmaintained bool `json:"unmaintained,omitempty" doc:"Whether its catalog marks the item unmaintained now"`
	// Strategy and Notes are how its recipe says it is upgraded.
	Strategy string `json:"strategy,omitempty" enum:"in-place,snapshot-then-replace,manual" doc:"How the recipe installed says it is upgraded: in place, with a snapshot of its data first, or by hand"`
	Notes    string `json:"notes,omitempty" doc:"What the recipe says about upgrading it"`
	// KeepData is what uninstalling does with data unless told otherwise.
	KeepData       bool           `json:"keepData" doc:"Whether uninstalling keeps what holds data, unless told otherwise"`
	UninstallNotes string         `json:"uninstallNotes,omitempty" doc:"What the recipe says about uninstalling it"`
	Inputs         map[string]any `json:"inputs,omitempty" doc:"The values given at install, without passwords and secrets"`
	Resources      []Made         `json:"resources" doc:"What the installation made"`
	CreatedAt      time.Time      `json:"createdAt" doc:"When it was installed"`
	UpdatedAt      time.Time      `json:"updatedAt" doc:"When it was last installed, upgraded or changed"`
}

// installationKinds are the kinds of installations.
var installationKinds = []*store.KindOf[recipes.InstallationSpec, recipes.InstallationStatus]{recipes.InstallationKind, recipes.ServerInstallationKind}

// installationOf reads an installation of either kind.
func installationOf(ctx context.Context, rd store.Reader, id store.ID) (*store.Object[recipes.InstallationSpec, recipes.InstallationStatus], error) {
	for _, k := range installationKinds {
		if id.Prefix() == k.Info().Prefix {
			return k.Get(ctx, rd, id)
		}
	}
	return nil, store.ErrNotFound.New("what", string(id))
}

// viewer works out what the marketplace shows of installations, reading
// each catalog's index once.
type viewer struct {
	svc     *modules.Services
	data    capabilities.DataContributions
	indexes map[store.ID]*recipes.Index
}

func newViewer(svc *modules.Services) *viewer {
	v := &viewer{svc: svc, indexes: map[store.ID]*recipes.Index{}}
	if svc.Capabilities != nil {
		v.data, _ = capabilities.Data.Get(svc.Capabilities)
	}
	return v
}

// index is a catalog's index as the panel checked it last, or nil.
func (v *viewer) index(ctx context.Context, catalog store.ID) *recipes.Index {
	if idx, ok := v.indexes[catalog]; ok {
		return idx
	}
	var idx *recipes.Index
	if v.svc.Catalogs != nil && catalog != "" {
		idx, _ = v.svc.Catalogs.Index(ctx, catalog)
	}
	v.indexes[catalog] = idx
	return idx
}

// listed finds an item in its catalog's index.
func (v *viewer) listed(ctx context.Context, catalog store.ID, item string) (recipes.IndexItem, bool) {
	idx := v.index(ctx, catalog)
	if idx == nil {
		return recipes.IndexItem{}, false
	}
	i := slices.IndexFunc(idx.Items, func(it recipes.IndexItem) bool { return it.ID == item })
	if i < 0 {
		return recipes.IndexItem{}, false
	}
	return idx.Items[i], true
}

// holdsData reports whether resources of a kind hold data.
func (v *viewer) holdsData(kind string) bool {
	if v.data == nil {
		return false
	}
	_, ok := v.data.Backup(kind)
	return ok
}

// made lists what an installation made: what its spec lists, and what the
// marketplace installed for it, labelled with it.
func (v *viewer) made(ctx context.Context, rd store.Reader, inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) []Made {
	out := []Made{}
	add := func(name, kind string, id store.ID) {
		m := Made{Name: name, Kind: kind, ID: id, Data: v.holdsData(kind)}
		if r, err := rd.Get(ctx, id); err == nil && r.Kind == kind && !r.Deleted() {
			var st store.Status
			json.Unmarshal(r.Status, &st)
			m.Phase = st.Phase
			if m.Phase == "" {
				m.Phase = store.PhasePending
			}
		} else {
			m.Gone = true
		}
		out = append(out, m)
	}
	for _, res := range inst.Spec.Resources {
		add(res.Name, res.Kind, res.ID)
	}
	for _, r := range ownedBy(ctx, rd, inst) {
		if slices.ContainsFunc(out, func(m Made) bool { return m.ID == r.ID }) {
			continue
		}
		name := "addon"
		if r.Kind == themes.Kind.Name() {
			name = "theme"
		}
		add(name, r.Kind, r.ID)
	}
	return out
}

// ownedBy lists the add-ons and the theme the marketplace installed for an
// installation: those labelled with it, where it is installed.
func ownedBy(ctx context.Context, rd store.Reader, inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) []*store.Resource {
	var kinds []string
	switch inst.Spec.ItemKind {
	case recipes.KindAddon:
		kinds = []string{addons.Addon.Name(), addons.AccountAddon.Name()}
	case recipes.KindTheme:
		kinds = []string{themes.Kind.Name()}
	default:
		return nil
	}
	var out []*store.Resource
	for _, kind := range kinds {
		scope := inst.Scope
		page, err := rd.List(ctx, store.Query{Kind: kind, Scope: &scope, Labels: map[string]string{LabelInstallation: string(inst.ID)}, Limit: 10})
		if err != nil {
			continue
		}
		for _, r := range page.Items {
			if !r.Deleted() {
				out = append(out, r)
			}
		}
	}
	return out
}

// view describes an installation.
func (v *viewer) view(ctx context.Context, rd store.Reader, inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) Installation {
	s, st := inst.Spec, inst.Status
	out := Installation{
		ID: inst.ID, Kind: inst.Kind, Scope: inst.Scope, Item: s.Item, ItemKind: s.ItemKind, Name: s.Name, Version: s.Version,
		Catalog: s.Catalog, CatalogName: s.CatalogName, Module: s.Module, Official: s.Official, License: s.License,
		RecipeSHA256: s.RecipeSHA256, IndexSHA256: s.IndexSHA256,
		LicenseClass: s.LicenseClass, Phase: st.Phase, Message: st.Message, Code: st.Code, Params: st.Params, Health: st.Health, CheckedAt: st.CheckedAt,
		Upgrade: st.Upgrade, UpgradeRevision: st.UpgradeRevision, Inputs: s.Inputs, CreatedAt: inst.CreatedAt, UpdatedAt: inst.UpdatedAt, KeepData: true,
	}
	if out.Phase == "" {
		out.Phase = store.PhasePending
	}
	if r, err := recipes.Parse([]byte(s.Recipe)); err == nil {
		out.Strategy, out.Notes = r.Upgrade.Strategy, r.Upgrade.Notes
		out.KeepData, out.UninstallNotes = r.Uninstall.Keeps(), r.Uninstall.Notes
	}
	switch s.Source {
	case recipes.SourceModule:
		out.Listed = true
	case recipes.SourceCatalog:
		if it, ok := v.listed(ctx, s.Catalog, s.Item); ok {
			out.Listed, out.Broken, out.Unmaintained = true, it.Broken, it.Unmaintained
		}
	}
	out.Resources = v.made(ctx, rd, inst)
	return out
}

// revisionOnly reports whether the upgrade its catalog offers is a newer
// revision of the recipe that keeps the version installed, as for an item
// whose version is a runtime's line.
func (i Installation) revisionOnly() bool { return i.Upgrade != "" && i.Upgrade == i.Version }

// flag is what an installed item's catalog says against it now: broken,
// unmaintained, or nothing.
func (i Installation) flag() string {
	switch {
	case i.Broken:
		return "broken"
	case i.Unmaintained:
		return "unmaintained"
	}
	return ""
}

// eachInstallation calls fn with every installation of both kinds that
// isn't being removed.
func eachInstallation(ctx context.Context, rd store.Reader, fn func(*store.Object[recipes.InstallationSpec, recipes.InstallationStatus])) error {
	for _, k := range installationKinds {
		cursor := ""
		for {
			list, next, err := k.List(ctx, rd, store.Query{Cursor: cursor, Limit: store.MaxLimit})
			if err != nil {
				return err
			}
			for _, inst := range list {
				if !inst.Deleted() {
					fn(inst)
				}
			}
			if next == "" {
				break
			}
			cursor = next
		}
	}
	return nil
}

// title is how an installation is named in sentences: its name and
// version.
func title(inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) string {
	return strings.TrimSpace(inst.Spec.Name + " " + inst.Spec.Version)
}
