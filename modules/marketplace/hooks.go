package marketplace

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// owner is how the module's hooks are named.
const owner = "module:" + ID

// Hooks implements modules.HookProvider. Installations are the core's, so
// whichever way an item is installed, upgraded or uninstalled, through the
// marketplace, the API, an automation or the assistant, these hooks keep
// what the marketplace installs from an item's own files with it: an
// add-on goes only with the permissions someone approved, a theme becomes
// the server's, and uninstalling takes both away. They also hold every
// install and upgrade to the free disk space its recipe needs.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	validate := func(kind, op string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Label: "Marketplace", Failure: hooks.Block, Deadline: 5 * time.Second, OnValidate: fn,
		}
	}
	modify := func(kind, op string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		// Fetching a theme's files from its catalog takes a moment.
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Label: "Marketplace", Failure: hooks.Block, Deadline: hooks.MaxDeadline, OnModify: fn,
		}
	}
	// Installations are the core's kinds, which every panel has; a panel
	// made for a test without them gets none of these hooks.
	has := func(kind string) bool {
		if svc == nil || svc.Kinds == nil {
			return false
		}
		_, ok := svc.Kinds.Get(kind)
		return ok
	}
	// Catalogs added while the module was off are fetched as soon as it is
	// on, rather than at the next hourly look.
	regs := []hooks.Registration{{Point: hooks.ModuleOn(ID), Kind: hooks.Observe, Owner: owner, Label: "Marketplace", OnObserve: m.fetchCatalogs}}
	for _, k := range installationKinds {
		if !has(k.Name()) {
			continue
		}
		regs = append(regs,
			validate(k.Name(), "create", m.checkInstall),
			validate(k.Name(), "update", m.checkUpgrade),
			validate(k.Name(), "check", m.checkAddon),
			modify(k.Name(), "delete", m.uninstallItem),
		)
	}
	if has(recipes.ServerInstallationKind.Name()) && has(themes.Kind.Name()) {
		regs = append(regs,
			modify(recipes.ServerInstallationKind.Name(), "create", m.installTheme),
			modify(recipes.ServerInstallationKind.Name(), "update", m.upgradeTheme),
		)
	}
	return regs
}

// fetchCatalogs has the catalogs that are due fetched once the module is
// on, when they may be.
func (m *Module) fetchCatalogs(context.Context, *hooks.Context) {
	if svc := m.services(); svc != nil && svc.Catalogs != nil {
		svc.Catalogs.FetchDue()
	}
}

// installationChange reads the installation a hook's change is about.
func installationChange(ch *changeset.ResourceChange) (after, before recipes.InstallationSpec, ok bool) {
	if json.Unmarshal(ch.After, &after) != nil {
		return after, before, false
	}
	if len(ch.Before) > 0 && json.Unmarshal(ch.Before, &before) != nil {
		before = recipes.InstallationSpec{}
	}
	return after, before, true
}

// madeFor reports whether a change set creates or changes a resource of
// one of kinds for an installation, as its label says.
func madeFor(cs *changeset.ChangeSet, installation store.ID, kinds ...string) bool {
	return slices.ContainsFunc(cs.Changes, func(rc changeset.ResourceChange) bool {
		return (rc.Op == changeset.OpCreate || rc.Op == changeset.OpUpdate) && slices.Contains(kinds, rc.Kind) &&
			rc.Labels[LabelInstallation] == string(installation)
	})
}

// addonKinds are the kinds of installed add-ons.
var addonKinds = []string{addons.Addon.Name(), addons.AccountAddon.Name()}

// checkInstall holds a new installation to what the marketplace needs of
// it: a theme's is the server's, and what its recipe installs fits the
// free disk space where its data goes.
func (m *Module) checkInstall(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil {
		return nil
	}
	spec, _, ok := installationChange(ch)
	if !ok {
		// The kind's own validation says what is wrong with the spec.
		return nil
	}
	if spec.ItemKind == recipes.KindTheme && ch.Scope.Level != store.ScopeServer {
		return ErrThemeScope.New("name", spec.Name)
	}
	return m.checkDisk(ctx, spec, ch)
}

// checkUpgrade holds an installation moving to another version to the free
// disk space the new version needs.
func (m *Module) checkUpgrade(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil {
		return nil
	}
	after, before, ok := installationChange(ch)
	if !ok || after.RecipeSHA256 == before.RecipeSHA256 {
		return nil
	}
	return m.checkDisk(ctx, after, ch)
}

// checkAddon holds the install or upgrade of an add-on item to installing
// or moving the add-on itself, with the permissions someone approved for
// it, which only the marketplace's own operations ask for. It decides at
// the health checks, which installs and upgrades end with, since only
// then is every change of the request in the change set.
func (m *Module) checkAddon(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || c.ChangeSet == nil {
		return nil
	}
	for _, rc := range c.ChangeSet.Changes {
		if rc.ID != ch.ID || (rc.Op != changeset.OpCreate && rc.Op != changeset.OpUpdate) {
			continue
		}
		after, before, ok := installationChange(&rc)
		if !ok || after.ItemKind != recipes.KindAddon || after.RecipeSHA256 == before.RecipeSHA256 {
			continue
		}
		if madeFor(c.ChangeSet, ch.ID, addonKinds...) {
			continue
		}
		if rc.Op == changeset.OpCreate {
			return ErrAddonFromMarketplace.New("name", after.Name)
		}
		return ErrAddonUpgrade.New("name", after.Name, "version", after.Version)
	}
	return nil
}

// checkDisk refuses an install or upgrade whose recipe needs more free disk
// space than there is where its data goes, on the server it goes on. The
// recipe engine checks the rest of what a recipe needs; free space changes
// too often to check once for a while.
func (m *Module) checkDisk(ctx context.Context, spec recipes.InstallationSpec, ch *changeset.ResourceChange) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	r, err := recipes.Parse([]byte(spec.Recipe))
	if err != nil || r.Requires.DiskMB == 0 {
		return nil
	}
	f, err := fit(ctx, svc, recipes.Requirements{DiskMB: r.Requires.DiskMB}, ch.Scope.Level, installServer(ctx, svc, ch))
	if err != nil {
		return err
	}
	if problem := f.Problem(); problem != "" {
		return recipes.ErrDoesntFit.New("name", spec.Name, "reason", oneLine(problem))
	}
	return nil
}

// installServer is the server an installation's data goes on: the one its
// change places it on, or else, for an account's, the account's.
func installServer(ctx context.Context, svc *modules.Services, ch *changeset.ResourceChange) store.ID {
	if ch.Server != "" || ch.Scope.Level != store.ScopeAccount {
		return ch.Server
	}
	rd, _ := store.ReaderFrom(ctx)
	if rd == nil {
		rd = svc.Store
	}
	if acct, err := rd.Get(ctx, ch.Scope.ID); err == nil {
		return acct.Server
	}
	return ""
}

// installTheme makes a theme item's installation set the server's theme:
// its package comes from the catalog, checked against the signed index and
// as an uploaded package is, and the server's theme takes it, keeping its
// brand name and custom CSS.
func (m *Module) installTheme(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	if rd == nil {
		rd = svc.Store
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		spec, _, ok := installationChange(&ch)
		if !ok || spec.ItemKind != recipes.KindTheme || spec.Source != recipes.SourceCatalog || madeFor(c.ChangeSet, ch.ID, themes.Kind.Name()) {
			continue
		}
		up, err := keepTheme(ctx, svc, spec.Catalog, spec.Item)
		if err != nil {
			return err
		}
		current, err := themes.Of(ctx, rd, store.ServerScope())
		if err != nil {
			return err
		}
		set, err := setThemeChange(current, up, ch.ID, spec.Item)
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, []changeset.Change{set}); err != nil {
			return err
		}
	}
	return nil
}

// upgradeTheme moves the server's theme to a theme item's new version,
// while it is still the theme the installation set.
func (m *Module) upgradeTheme(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	if rd == nil {
		rd = svc.Store
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		after, before, ok := installationChange(&ch)
		if !ok || after.ItemKind != recipes.KindTheme || after.Source != recipes.SourceCatalog || after.RecipeSHA256 == before.RecipeSHA256 ||
			madeFor(c.ChangeSet, ch.ID, themes.Kind.Name()) {
			continue
		}
		current, err := installedTheme(ctx, rd, ch.ID, after.Item)
		if err != nil {
			return err
		}
		if current == nil {
			// Someone set another theme since; the upgrade leaves it.
			continue
		}
		up, err := keepTheme(ctx, svc, after.Catalog, after.Item)
		if err != nil {
			return err
		}
		set, err := setThemeChange(current, up, ch.ID, after.Item)
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, []changeset.Change{set}); err != nil {
			return err
		}
	}
	return nil
}

// uninstallItem takes away with an installation what the marketplace
// installed for it: its add-on, and the server's theme while that is still
// the installation's.
func (m *Module) uninstallItem(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	if rd == nil {
		rd = svc.Store
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec recipes.InstallationSpec
		if json.Unmarshal(ch.Before, &spec) != nil {
			continue
		}
		var add []changeset.Change
		switch spec.ItemKind {
		case recipes.KindAddon:
			inst := &store.Object[recipes.InstallationSpec, recipes.InstallationStatus]{Spec: spec}
			inst.ID, inst.Kind, inst.Scope = ch.ID, ch.Kind, ch.Scope
			for _, r := range ownedBy(ctx, rd, inst) {
				if !deletes(c.ChangeSet, r.ID) {
					add = append(add, changeset.Change{Op: changeset.OpDelete, Kind: r.Kind, ID: r.ID})
				}
			}
		case recipes.KindTheme:
			current, err := installedTheme(ctx, rd, ch.ID, spec.Item)
			if err != nil {
				return err
			}
			if current != nil && !deletes(c.ChangeSet, current.ID) && !madeFor(c.ChangeSet, ch.ID, themes.Kind.Name()) {
				reset, err := resetThemeChange(current)
				if err != nil {
					return err
				}
				add = append(add, reset)
			}
		}
		if len(add) > 0 {
			if err := capabilities.Contribute(c.ChangeSet, add); err != nil {
				return err
			}
		}
	}
	return nil
}

// deletes reports whether a change set deletes a resource already.
func deletes(cs *changeset.ChangeSet, id store.ID) bool {
	return slices.ContainsFunc(cs.Changes, func(rc changeset.ResourceChange) bool { return rc.Op == changeset.OpDelete && rc.ID == id })
}
