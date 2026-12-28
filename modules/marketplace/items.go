package marketplace

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Trust tiers: Racksail's own catalog, whose items are reviewed and tested
// on every release, and everyone else's.
const (
	TrustOfficial   = "official"
	TrustThirdParty = "third-party"
)

// Item is a catalog item as the marketplace shows it before it is
// installed: the item and its recipe, how far it is trusted, where it can
// go, whether it fits this server, what installing it means, and where it
// is installed already.
type Item struct {
	recipes.ListedItem
	// Recipe is the recipe as recipe.schema.json describes it.
	Recipe json.RawMessage `json:"recipe" doc:"The item's recipe, as spec/schemas/recipe.schema.json describes it: the inputs the install wizard asks for, the downloads it checks and its health checks"`
	Trust  string          `json:"trust" enum:"official,third-party" doc:"official for Racksail's own catalog, whose items are reviewed and tested on every release; third-party for every other catalog"`
	// License is the software's license, which the listing leaves out.
	License     string       `json:"license" doc:"The software's license, as an SPDX expression"`
	Maintainers []Maintainer `json:"maintainers" doc:"Who looks after the item"`
	// Places are where it can be installed, by what its recipe creates.
	Places []store.ScopeLevel `json:"places" doc:"Where it can be installed: account, into an account, or server, onto the server; empty when what it creates can't belong to either"`
	// Place is where Fit was checked for.
	Place store.ScopeLevel `json:"place,omitempty" enum:"account,server" doc:"Where the fit was checked for"`
	Fit   Fit              `json:"fit" doc:"Whether it can be installed on this server, check by check"`
	// TemporaryNames says what a domain that is left empty comes to.
	TemporaryNames bool `json:"temporaryNames" doc:"Whether an app installed without a domain gets a temporary name under the server's; while the panel has no full host name, it gets a port of the server instead"`
	// Notice is shown before installing software that isn't open source.
	Notice string        `json:"notice,omitempty" doc:"What installing it means, for software that isn't open source"`
	Addon  *AddonInfo    `json:"addon,omitempty" doc:"For an add-on: what it is and everything it asks to see and do, for the permissions screen"`
	Theme  *ThemePreview `json:"theme,omitempty" doc:"For a theme: its colors, to preview before it is installed"`
	// Installed are its installations the caller may see.
	Installed []Installation `json:"installed" doc:"Where it is installed already, as far as you may see"`
}

// Maintainer looks after an item.
type Maintainer struct {
	Name   string `json:"name" doc:"The maintainer's name"`
	GitHub string `json:"github,omitempty" doc:"Their GitHub account"`
}

// placesOf says where an item can be installed: add-ons onto the server,
// or into an account when their manifest allows it, themes onto the
// server, and other items wherever every kind their recipe creates may
// belong, onto the server when it creates nothing.
func placesOf(r *recipes.Recipe, kinds *store.KindRegistry, addon *AddonInfo) []store.ScopeLevel {
	switch r.Kind {
	case recipes.KindAddon:
		if addon != nil && addon.Accounts {
			return []store.ScopeLevel{store.ScopeAccount, store.ScopeServer}
		}
		return []store.ScopeLevel{store.ScopeServer}
	case recipes.KindTheme:
		return []store.ScopeLevel{store.ScopeServer}
	}
	if len(r.Resources) == 0 {
		return []store.ScopeLevel{store.ScopeServer}
	}
	out := []store.ScopeLevel{}
	for _, level := range []store.ScopeLevel{store.ScopeAccount, store.ScopeServer} {
		fits := true
		for _, res := range r.Resources {
			k, ok := kinds.Get(res.Kind)
			if !ok || !k.Info().OwnedAt(level) {
				fits = false
				break
			}
		}
		if fits {
			out = append(out, level)
		}
	}
	return out
}

// notice is what installing software that isn't open source means, as the
// recipe engine words it when it refuses one without the license accepted.
func notice(r *recipes.Recipe) string {
	if r.LicenseClass == recipes.OpenSource {
		return ""
	}
	return i18n.From(recipes.ErrLicenseNotice.New("name", r.Name, "class", strings.ReplaceAll(string(r.LicenseClass), "-", " "), "license", r.License)).Message
}

// itemDetail describes an item for the caller, checking its fit for place,
// or for the first place it can go.
func itemDetail(ctx context.Context, svc *modules.Services, catalog store.ID, item string, place store.ScopeLevel) (*Item, error) {
	if svc.Catalogs == nil {
		return nil, i18n.ErrUnavailable.New("what", "The catalog")
	}
	r, _, it, err := svc.Catalogs.Recipe(ctx, catalog, item)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	out := &Item{
		ListedItem: *it, Recipe: raw, Trust: TrustThirdParty, License: r.License, Maintainers: []Maintainer{},
		Notice: notice(r), Installed: []Installation{}, TemporaryNames: publishing.FullHostname(svc.Config.Panel.Hostname),
	}
	if it.Official {
		out.Trust = TrustOfficial
	}
	for _, mt := range r.Maintainers {
		out.Maintainers = append(out.Maintainers, Maintainer{Name: mt.Name, GitHub: mt.GitHub})
	}
	switch r.Kind {
	case recipes.KindAddon:
		a, err := svc.Catalogs.AddonItem(ctx, string(it.Catalog), it.ID)
		if err != nil {
			return nil, err
		}
		server, err := arch(ctx, svc)
		if err != nil {
			return nil, err
		}
		if out.Addon, err = addonInfo(a, server); err != nil {
			return nil, err
		}
	case recipes.KindTheme:
		_, pkg, err := themeFiles(ctx, svc.Catalogs, it.Catalog, it.ID)
		if err != nil {
			return nil, err
		}
		if out.Theme, err = previewOf(pkg); err != nil {
			return nil, err
		}
	}
	out.Places = placesOf(r, svc.Kinds, out.Addon)
	if !slices.Contains(out.Places, place) && len(out.Places) > 0 {
		place = out.Places[0]
	}
	out.Place = place
	if place == "" {
		place = store.ScopeServer
	}
	if out.Fit, err = fit(ctx, svc, r.Requires, place, ""); err != nil {
		return nil, err
	}
	if out.Installed, err = installedOf(ctx, svc, it.Catalog, it.ID); err != nil {
		return nil, err
	}
	return out, nil
}

// installedOf lists the installations of an item from a catalog that the
// caller may see.
func installedOf(ctx context.Context, svc *modules.Services, catalog store.ID, item string) ([]Installation, error) {
	var found []*store.Resource
	for _, k := range installationKinds {
		page, err := svc.Store.List(ctx, store.Query{Kind: k.Name(), Index: map[string]string{"item": item, "catalog": string(catalog)}, Limit: store.MaxLimit})
		if err != nil {
			return nil, err
		}
		found = append(found, page.Items...)
	}
	readable, err := api.Readable(ctx, svc.Authorizer, found)
	if err != nil {
		return nil, err
	}
	v := newViewer(svc)
	out := []Installation{}
	for _, r := range readable {
		if r.Deleted() {
			continue
		}
		inst, err := installationOf(ctx, svc.Store, r.ID)
		if err != nil {
			continue
		}
		out = append(out, v.view(ctx, svc.Store, inst))
	}
	return out, nil
}
