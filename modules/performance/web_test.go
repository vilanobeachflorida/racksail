package performance

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// webEnv is a panel with web hosting itself, the module, and stand-ins for
// the rest, and an account set up on the server; it returns the module and
// the account's scope and slug.
func webEnv(t *testing.T) (*modulestest.Env, *Module, store.Scope, string) {
	t.Helper()
	ctx := context.Background()
	m := New()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())),
		modulestest.StandIn("databases", capabilities.Databases.Provide(capabilitiestest.NewDatabases())),
		modulestest.StandIn("hosting", capabilities.Plans.Provide(capabilitiestest.NewPlans())),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
		web.New(), m)
	for _, id := range []string{"network", "web", "databases", "hosting", "backups", moduleID} {
		e.TurnOn(t, id)
	}
	scope := e.Account(t)
	r, err := e.Store.Get(ctx, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	var acct account.AccountSpec
	if err := json.Unmarshal(r.Spec, &acct); err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(acct, system.AccountUIDMin+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	return e, m, scope, acct.Slug
}

// Every app preset the module ships, which the catalog's tuning presets
// are too, applies to web hosting's own sites, whose rules the edge checks:
// its page cache included, as it is without a plan that holds it back.
func TestShippedPresetsApplyToWebSites(t *testing.T) {
	ctx := context.Background()
	e, _, scope, _ := webEnv(t)

	presets, err := shippedPresets()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range presets {
		t.Run(p.ID, func(t *testing.T) {
			site := store.NewID("site")
			e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: kindSite, ID: site, Scope: scope,
				Spec: modulestest.JSON(t, map[string]any{"name": p.ID, "stack": "php", "domains": []map[string]any{{"name": p.ID + ".example.com"}}})}}})
			preset := store.NewID(Preset.Info().Prefix)
			e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Preset.Name(), ID: preset, Scope: scope,
				Spec: modulestest.JSON(t, PresetSpec{Site: site, App: p.App, PHP: p.PHP, PageCache: p.PageCache})}}})
			obj, err := web.Site.Get(ctx, e.Store, site)
			if err != nil {
				t.Fatal(err)
			}
			if obj.Spec.PHP.MemoryLimitMB != p.PHP.MemoryLimitMB || obj.Spec.PHP.OPcache.MemoryMB != p.PHP.OPcacheMB {
				t.Errorf("the site's PHP: %+v", obj.Spec.PHP)
			}
			cache := obj.Spec.Rules.Cache
			if !p.PageCache.Enabled {
				if cache != nil && cache.Enabled {
					t.Errorf("the page cache is on: %+v", cache)
				}
				return
			}
			if cache == nil || !cache.Enabled || !slices.Equal(cache.Exclude, p.PageCache.Exclude) || !slices.Equal(cache.BypassCookies, p.PageCache.BypassCookies) {
				t.Errorf("the site's page cache: %+v", cache)
			}
		})
	}
}

// What the edge refuses in a preset's page cache, a preset refuses too.
func TestPresetPageCacheHeldToTheEdge(t *testing.T) {
	var f fieldErrors
	checkPageCache(&f, "spec.pageCache", PresetPageCache{Enabled: true, TTLSeconds: 600,
		Exclude: []string{"/cart", "/?wc-ajax", "/shop/{id}", "/../etc"}, BypassCookies: []string{"wordpress_logged_in_", "has space", "a;b"}})
	var paths []string
	for _, e := range f {
		paths = append(paths, e.Path)
	}
	want := []string{"spec.pageCache.exclude[1]", "spec.pageCache.exclude[2]", "spec.pageCache.exclude[3]", "spec.pageCache.bypassCookies[1]", "spec.pageCache.bypassCookies[2]"}
	slices.Sort(paths)
	slices.Sort(want)
	if !slices.Equal(paths, want) {
		t.Errorf("refused %v, want %v", paths, want)
	}
	for _, p := range []PresetPageCache{pageCacheFor("wordpress"), pageCacheFor("woocommerce"), pageCacheFor("magento"), pageCacheFor("laravel")} {
		var f fieldErrors
		if checkPageCache(&f, "spec.pageCache", p); len(f) > 0 {
			t.Errorf("one click's own settings are refused: %+v", f)
		}
	}
}
