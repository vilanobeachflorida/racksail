package marketplace

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var tags = []string{"Marketplace"}

type itemInput struct {
	Catalog store.ID `path:"catalog" doc:"The catalog's ID, or its name, such as official"`
	Item    string   `path:"item" doc:"The item's id"`
	// Place is where the fit is checked for.
	Place store.ScopeLevel `query:"place" enum:"account,server" doc:"Check the fit for installing it into an account or onto the server; the first place it can go when left out"`
}

type itemOutput struct {
	Body *Item
}

type installationsInput struct {
	Account store.ID `query:"account" doc:"Only what is installed into this account"`
	Item    string   `query:"item" maxLength:"64" doc:"Only installations of this item"`
}

type installationsOutput struct {
	Body struct {
		Installations []Installation `json:"installations" doc:"What is installed that you may see, by name"`
	}
}

type installationInput struct {
	ID store.ID `path:"id" doc:"The installation's ID"`
}

type installationOutput struct {
	Body Installation
}

type installAddonInput struct {
	api.ChangeParams
	Body AddonInstallInput
}

type upgradeAddonInput struct {
	ID store.ID `path:"id" doc:"The add-on's ID"`
	api.ChangeParams
	Body AddonUpgradeInput
}

func operation(id, method, path, summary, description string) huma.Operation {
	return huma.Operation{
		OperationID: id, Method: method, Path: api.Prefix + "/" + ID + path, Tags: tags, Security: api.Protected,
		Summary: summary, Description: description,
	}
}

// ready returns the panel's services once they hold what the marketplace
// works with.
func (m *Module) ready() (*modules.Services, error) {
	svc := m.services()
	if svc == nil || svc.Catalogs == nil || svc.Recipes == nil {
		return nil, i18n.ErrUnavailable.New("what", "The marketplace")
	}
	return svc, nil
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)

	op := operation("getMarketplaceItem", http.MethodGet, "/items/{catalog}/{item}",
		"Describe an item before installing it",
		"An item with its recipe, checked against its catalog's signed index, and what the panel finds about installing it here: "+
			"whether its catalog is Racksail's own, where it can be installed, every requirement checked against this server (modules, "+
			"memory, free disk space, architecture and hardware), the notice for software that isn't open source, everything an add-on "+
			"asks to see and do, a theme's colors, and where it is installed already, as far as you may see.")
	api.Describe(&op, api.Info{Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *itemInput) (*itemOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		if _, err := api.Actor(ctx); err != nil {
			return nil, err
		}
		item, err := itemDetail(ctx, svc, in.Catalog, in.Item, in.Place)
		if err != nil {
			return nil, err
		}
		return &itemOutput{Body: item}, nil
	})

	op = operation("listMarketplaceInstallations", http.MethodGet, "/installations",
		"List what is installed",
		"Everything installed from catalogs and modules' recipes that you may see, into accounts and onto the server, each with how "+
			"its health checks went, a newer version its catalog offers, what its catalog says of it now, such as broken or "+
			"unmaintained, and what it made.")
	api.Describe(&op, api.Info{Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *installationsInput) (*installationsOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		if _, err := api.Actor(ctx); err != nil {
			return nil, err
		}
		list, err := visibleInstallations(ctx, svc, in.Account, in.Item)
		if err != nil {
			return nil, err
		}
		out := &installationsOutput{}
		out.Body.Installations = list
		return out, nil
	})

	op = operation("getMarketplaceInstallation", http.MethodGet, "/installations/{id}",
		"Describe something installed",
		"An installation with how its health checks went, a newer version its catalog offers, how its recipe says it is upgraded "+
			"and uninstalled, what its catalog says of it now and what it made, with whether each holds data that uninstalling keeps.")
	api.Describe(&op, api.Info{Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *installationInput) (*installationOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		inst, err := installationOf(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, inst.Meta); err != nil {
			return nil, err
		}
		if inst.Deleted() {
			return nil, store.ErrNotFound.New("what", string(in.ID))
		}
		return &installationOutput{Body: newViewer(svc).view(ctx, svc.Store, inst)}, nil
	})

	op = operation("installMarketplaceAddon", http.MethodPost, "/addons",
		"Install an add-on",
		"Installs an add-on from a catalog, onto the server or into an account, as one change set: the installation that records "+
			"where it came from, and the add-on with the permissions you approve, which must cover everything its manifest asks for, "+
			"as getMarketplaceItem lists them. Its program is the one the catalog's recipe pins for this server's architecture. "+
			"Only a server admin may approve core.override, secrets.read and system hooks, and an account's add-on never gets them.")
	op.Responses = api.ChangeSetResponses(a, "The change set, applied to the settings; its job installs and starts the add-on")
	api.Describe(&op, api.Info{Kind: addons.Addon.Name(), Operation: "install", Risk: store.RiskHigh, DryRun: true, Long: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *installAddonInput) (*api.ChangeSetOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			// Who may install there is settled before the item is read.
			if err := mayInstallAddon(ctx, svc, in.Body.Scope); err != nil {
				return changeset.Request{}, err
			}
			return installAddonRequest(ctx, svc, in.Body)
		})
	})

	op = operation("upgradeMarketplaceAddon", http.MethodPost, "/addons/{id}/upgrade",
		"Upgrade an add-on",
		"Moves an add-on installed from a catalog to the version its catalog offers now, as one change set: its installation's "+
			"upgrade, and the add-on's new manifest and program. A new version that asks for more than was approved needs its "+
			"permissions approved again, in approved; one that asks for no more keeps what was approved.")
	op.Responses = api.ChangeSetResponses(a, "The change set, applied to the settings; its job installs the new program and restarts the add-on")
	api.Describe(&op, api.Info{Kind: addons.Addon.Name(), Operation: "upgrade", Risk: store.RiskHigh, DryRun: true, Long: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *upgradeAddonInput) (*api.ChangeSetOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		// A retry gets the first change set before the add-on is read: by
		// then it is at the newest version already.
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			addon, err := mayUpgradeAddon(ctx, svc, in.ID)
			if err != nil {
				return changeset.Request{}, err
			}
			return upgradeAddonRequest(ctx, svc, addon, in.Body)
		})
	})
}

// mayInstallAddon authorizes installing an add-on into scope: creating its
// installation and the add-on there.
func mayInstallAddon(ctx context.Context, svc *modules.Services, scope store.Scope) error {
	inst, err := recipes.InstallationKindFor(scope)
	if err != nil {
		return err
	}
	kind, err := addonKindFor(scope)
	if err != nil {
		return err
	}
	for _, name := range []string{inst.Info().Name, kind.Name()} {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(name, "create"), auth.Target{Scope: scope}); err != nil {
			return err
		}
	}
	return nil
}

// mayUpgradeAddon reads an add-on for an upgrade the actor may make:
// changing the add-on and its installation. One the actor may not see
// answers as if it didn't exist.
func mayUpgradeAddon(ctx context.Context, svc *modules.Services, id store.ID) (*store.Object[addons.AddonSpec, addons.AddonStatus], error) {
	addon, err := installedAddon(ctx, svc.Store, id)
	if err != nil {
		return nil, err
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, addon.Meta); err != nil {
		return nil, err
	}
	if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(addon.Kind, "update"), auth.Target{Scope: addon.Scope, Object: addon.ID}); err != nil {
		return nil, err
	}
	if inst := store.ID(addon.Labels[LabelInstallation]); inst.Valid() {
		obj, err := installationOf(ctx, svc.Store, inst)
		if err == nil {
			if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(obj.Kind, "update"), auth.Target{Scope: obj.Scope, Object: obj.ID}); err != nil {
				return nil, err
			}
		}
	}
	return addon, nil
}

// visibleInstallations lists the installations the actor may read, of an
// account or of an item when asked, sorted by name.
func visibleInstallations(ctx context.Context, svc *modules.Services, account store.ID, item string) ([]Installation, error) {
	var found []*store.Resource
	for _, k := range installationKinds {
		q := store.Query{Kind: k.Name(), Limit: store.MaxLimit}
		if account != "" {
			if k == recipes.ServerInstallationKind {
				continue
			}
			scope := store.AccountScope(account)
			q.Scope = &scope
		}
		if item != "" {
			q.Index = map[string]string{"item": item}
		}
		for {
			page, err := svc.Store.List(ctx, q)
			if err != nil {
				return nil, err
			}
			readable, err := api.Readable(ctx, svc.Authorizer, page.Items)
			if err != nil {
				return nil, err
			}
			found = append(found, readable...)
			if page.Next == "" {
				break
			}
			q.Cursor = page.Next
		}
	}
	v := newViewer(svc)
	out := []Installation{}
	for _, r := range found {
		if r.Deleted() {
			continue
		}
		inst, err := installationOf(ctx, svc.Store, r.ID)
		if err != nil {
			continue
		}
		out = append(out, v.view(ctx, svc.Store, inst))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name); a != b {
			return a < b
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
