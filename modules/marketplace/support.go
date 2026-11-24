package marketplace

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// staleAfter is how long a catalog may go without a good fetch, which the
// panel tries daily, before the health check says so.
const staleAfter = 48 * time.Hour

// staleCatalogs lists the catalogs that are on and that haven't been
// fetched for longer than staleAfter because fetching them fails, with why.
func staleCatalogs(ctx context.Context, rd store.Reader, now time.Time) ([]string, error) {
	cats, _, err := recipes.CatalogKind.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, cat := range cats {
		if cat.Deleted() || cat.Spec.Disabled || cat.Status.SyncError == "" {
			continue
		}
		since := cat.CreatedAt
		if cat.Status.SyncedAt != nil {
			since = *cat.Status.SyncedAt
		}
		if now.Sub(since) > staleAfter {
			out = append(out, cat.Spec.Title+" ("+strings.TrimSuffix(cat.Status.SyncError, ".")+")")
		}
	}
	sort.Strings(out)
	return out, nil
}

// HealthChecks implements modules.HealthProvider: while the marketplace is
// on, every catalog that is on keeps being fetched, so what it offers and
// the upgrades it names stay current.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{{
		Name: "catalogs",
		Check: func(ctx context.Context, svc *modules.Services) error {
			stale, err := staleCatalogs(ctx, svc.Store, time.Now())
			if err != nil {
				return err
			}
			if len(stale) > 0 {
				return fmt.Errorf("catalogs not fetched for over two days: %s", strings.Join(stale, ", "))
			}
			return nil
		},
	}}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Description: "The marketplace installs apps, runtimes, services, stacks, DNS templates, automations, tuning presets, models, themes and add-ons " +
			"from catalogs. listCatalogItems finds items; getMarketplaceItem says whether one fits this server, where it can go, what its license " +
			"means and, for an add-on, everything it asks for. Install with installCatalogItem, or installMarketplaceAddon for add-ons, whose " +
			"permissions the person must approve. Every install, upgrade and uninstall is a change set to preview first.",
			Examples: []string{"Is there a wiki app I can install?", "Will Nextcloud fit on this server?", "What is installed in the acme account?"}},
		{Kind: recipes.CatalogKind.Name(), Description: "A catalog offers items to install. Racksail's own is official; others are added by an admin " +
			"from a URL with the public key that signs their index, which is a high-risk change. disabled stops offering a catalog's items without forgetting it.",
			Examples: []string{"Add the catalog at https://catalog.example.com", "Why can't the acme catalog be fetched?", "Fetch the official catalog now"}},
		{Kind: recipes.CatalogKind.Name(), Action: "sync", Description: "Fetches a catalog's signed index again now, as the panel does daily while the marketplace is on.",
			Examples: []string{"Fetch the official catalog now"}},
		{Kind: recipes.InstallationKind.Name(), Description: "Something installed into an account from a recipe. Upgrade it with upgradeInstallation, " +
			"or upgradeMarketplaceAddon for an add-on, and uninstall it with uninstallInstallation, which keeps what holds data unless keepData is false. " +
			"listMarketplaceInstallations says which have upgrades and which their catalog now marks broken or unmaintained.",
			Examples: []string{"Which apps have upgrades?", "Upgrade WordPress on blog.example.com", "Uninstall Ghost but keep its database"}},
		{Kind: recipes.ServerInstallationKind.Name(), Description: "Something installed onto the server from a recipe, such as a runtime, a model, a theme or an add-on. " +
			"Uninstalling a theme puts back Racksail's own, keeping the brand name and custom CSS.",
			Examples: []string{"Which runtimes are installed?", "Go back to Racksail's theme"}},
		{Kind: recipes.InstallationKind.Name(), Action: "check", Description: "Runs the installed item's health checks now, as the panel does every five minutes.",
			Examples: []string{"Check whether the wiki still works"}},
	}
}

// InboxSources implements modules.InboxProvider: upgrades catalogs offer
// for what is installed, installed items their catalogs now flag, and
// catalogs that can't be fetched.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.use(svc)
	return []inbox.Registration{{
		Name:   "marketplace",
		Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) { return inboxItems(ctx, svc, q.Now) }),
	}}
}

// inboxItems are what needs people about what is installed and the
// catalogs it comes from.
func inboxItems(ctx context.Context, svc *modules.Services, now time.Time) ([]inbox.Item, error) {
	if now.IsZero() {
		now = time.Now()
	}
	var out []inbox.Item
	v := newViewer(svc)
	err := eachInstallation(ctx, svc.Store, func(inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) {
		meta := inst.Meta
		view := v.view(ctx, svc.Store, inst)
		open := []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open it", Target: string(inst.ID)}}
		if view.Upgrade != "" {
			item := inbox.Item{
				ID: "marketplace.upgrade." + string(inst.ID), Category: inbox.CategoryUpdate, Severity: events.SeverityInfo,
				Code:    "upgrade_available",
				Params:  map[string]string{"name": inst.Spec.Name, "version": inst.Spec.Version, "upgrade": view.Upgrade},
				Title:   inst.Spec.Name + " " + view.Upgrade + " is available",
				Message: inst.Spec.Version + " is installed. The upgrade is previewed before it changes anything, and can be undone.",
				Time:    now, Subject: inst.ID, Kind: inst.Kind, Scope: inst.Scope, Actions: open,
				Version: view.Upgrade, Access: inbox.Access{Resource: &meta},
			}
			if view.revisionOnly() {
				revision := strconv.Itoa(view.UpgradeRevision)
				item.Code, item.Version = "revision_available", view.Upgrade+" revision "+revision
				item.Params = map[string]string{"name": inst.Spec.Name, "version": inst.Spec.Version, "revision": revision}
				item.Title = "A new revision of " + inst.Spec.Name + " is available"
				item.Message = "Its catalog changed its recipe, which keeps " + inst.Spec.Version + ". The upgrade is previewed before it changes anything, and can be undone."
			}
			out = append(out, item)
		}
		switch view.flag() {
		case "broken":
			out = append(out, inbox.Item{
				ID: "marketplace.broken." + string(inst.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
				Code:    "item_broken",
				Params:  map[string]string{"name": inst.Spec.Name, "catalog": catalogLabel(view)},
				Title:   "Its catalog marks " + inst.Spec.Name + " broken",
				Message: "Its install test fails at the moment, so it can't be installed again until it's fixed. What is installed keeps running; check that it still works.",
				Time:    now, Subject: inst.ID, Kind: inst.Kind, Scope: inst.Scope, Actions: open,
				Version: "broken " + inst.Spec.Version, Access: inbox.Access{Resource: &meta},
			})
		case "unmaintained":
			out = append(out, inbox.Item{
				ID: "marketplace.unmaintained." + string(inst.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
				Code:    "item_unmaintained",
				Params:  map[string]string{"name": inst.Spec.Name, "catalog": catalogLabel(view)},
				Title:   "Nobody looks after " + inst.Spec.Name + " any more",
				Message: "Its catalog marks it unmaintained, so it gets no upgrades and will be dropped from the catalog. Plan to move to something else.",
				Time:    now, Subject: inst.ID, Kind: inst.Kind, Scope: inst.Scope, Actions: open,
				Version: "unmaintained " + inst.Spec.Version, Access: inbox.Access{Resource: &meta},
			})
		}
	})
	if err != nil {
		return nil, err
	}
	cats, _, err := recipes.CatalogKind.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	for _, cat := range cats {
		if cat.Deleted() || cat.Spec.Disabled || cat.Status.SyncError == "" {
			continue
		}
		meta := cat.Meta
		out = append(out, inbox.Item{
			ID: "marketplace.catalog." + string(cat.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
			Code:    "catalog_unreachable",
			Params:  map[string]string{"catalog": cat.Spec.Title, "reason": cat.Status.SyncError},
			Title:   "The " + cat.Spec.Title + " catalog can't be fetched",
			Message: cat.Status.SyncError + " The marketplace offers what it fetched last, and tries again daily or when you choose Fetch now.",
			Time:    now, Subject: cat.ID, Kind: cat.Kind, Scope: cat.Scope,
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the catalog", Target: string(cat.ID)}},
			Version: cat.Status.SyncError, Access: inbox.Access{Resource: &meta},
		})
	}
	return out, nil
}

// catalogLabel names an installation's catalog for messages.
func catalogLabel(i Installation) string {
	if i.CatalogName != "" {
		return i.CatalogName
	}
	return i.Module
}

// monitoring gives the monitoring module the marketplace's metrics. It runs
// nothing on the server of its own, so it has no targets.
type monitoring struct {
	m *Module
}

func (*monitoring) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	return []capabilities.MonitoringTarget{}, nil
}

// Collect returns what the catalogs hold and how fresh they are, and what
// is installed, by kind of item and phase, with how many have upgrades.
func (mon *monitoring) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := mon.m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	return collect(ctx, svc, time.Now())
}

func collect(ctx context.Context, svc *modules.Services, now time.Time) ([]capabilities.MetricSample, error) {
	var out []capabilities.MetricSample
	cats, _, err := recipes.CatalogKind.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	for _, cat := range cats {
		if cat.Deleted() || cat.Spec.Disabled {
			continue
		}
		labels := map[string]string{"catalog": cat.Spec.Name}
		ok := 0.0
		if cat.Status.SyncError == "" && cat.Status.SyncedAt != nil {
			ok = 1
		}
		out = append(out,
			capabilities.MetricSample{Name: "racksail_marketplace_catalog_items", Help: "How many items a catalog's index lists.", Labels: labels, Value: float64(cat.Status.Items), Resource: cat.ID},
			capabilities.MetricSample{Name: "racksail_marketplace_catalog_fetch_ok", Help: "Whether a catalog's last fetch worked: 1 when it did.", Labels: labels, Value: ok, Resource: cat.ID},
		)
		if cat.Status.SyncedAt != nil {
			out = append(out, capabilities.MetricSample{
				Name: "racksail_marketplace_catalog_age_seconds", Help: "How long ago a catalog's index was last fetched, in seconds.",
				Labels: labels, Value: now.Sub(*cat.Status.SyncedAt).Seconds(), Resource: cat.ID,
			})
		}
	}
	counts := map[[2]string]int{}
	upgrades := 0
	err = eachInstallation(ctx, svc.Store, func(inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) {
		phase := inst.Status.Phase
		if phase == "" {
			phase = store.PhasePending
		}
		counts[[2]string{string(inst.Spec.ItemKind), string(phase)}]++
		if inst.Status.Upgrade != "" {
			upgrades++
		}
	})
	if err != nil {
		return nil, err
	}
	keys := make([][2]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i][0]+keys[i][1] < keys[j][0]+keys[j][1] })
	for _, k := range keys {
		out = append(out, capabilities.MetricSample{
			Name: "racksail_marketplace_installations", Help: "How many items are installed, by kind of item and phase.",
			Labels: map[string]string{"item_kind": k[0], "phase": k[1]}, Value: float64(counts[k]),
		})
	}
	out = append(out, capabilities.MetricSample{
		Name: "racksail_marketplace_upgrades_available", Help: "How many installed items have a newer version in their catalog.", Value: float64(upgrades),
	})
	return out, nil
}
