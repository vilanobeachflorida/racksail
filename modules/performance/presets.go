package performance

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed recipes/*.yaml
var shippedRecipes embed.FS

// Recipes implements modules.RecipeProvider: the app presets, which the
// module offers whether or not the marketplace is on.
func (m *Module) Recipes() fs.FS {
	sub, err := fs.Sub(shippedRecipes, "recipes")
	if err != nil {
		panic(err)
	}
	return sub
}

// ShippedPreset is an app preset the module ships as a recipe.
type ShippedPreset struct {
	// ID is the recipe's id, which installing it names.
	ID      string `json:"id" doc:"The recipe's id, which installing it from the module names" example:"wordpress"`
	Name    string `json:"name" doc:"What the preset is called"`
	Version string `json:"version" doc:"The recipe's version"`
	Summary string `json:"summary" doc:"What it does, in a sentence"`
	// Description says why its values are what they are.
	Description string `json:"description,omitempty" doc:"Why its settings are what they are"`
	App         string `json:"app" enum:"wordpress,woocommerce,laravel,magento" doc:"The app it was measured for"`
	// Settings are what the preset asks of a site.
	PHP       PresetPHP       `json:"php" doc:"The PHP settings it gives a site"`
	PageCache PresetPageCache `json:"pageCache" doc:"The page cache settings it gives a site"`
}

// shippedPresets reads the presets the module ships.
func shippedPresets() ([]ShippedPreset, error) {
	sub, err := fs.Sub(shippedRecipes, "recipes")
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(sub, ".")
	if err != nil {
		return nil, err
	}
	var out []ShippedPreset
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		data, err := fs.ReadFile(sub, e.Name())
		if err != nil {
			return nil, err
		}
		r, err := recipes.Parse(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		p := ShippedPreset{ID: r.ID, Name: r.Name, Version: r.Version, Summary: r.Summary, Description: r.Description}
		for _, res := range r.Resources {
			if res.Kind != Preset.Name() {
				continue
			}
			raw, err := json.Marshal(res.Spec)
			if err != nil {
				return nil, err
			}
			var spec PresetSpec
			if err := json.Unmarshal(raw, &spec); err != nil {
				return nil, fmt.Errorf("%s: %w", e.Name(), err)
			}
			p.App, p.PHP, p.PageCache = spec.App, spec.PHP, spec.PageCache
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// presetWants are the settings a preset asks of its site, by path, as the
// preset says them.
func presetWants(spec PresetSpec, phpSite bool) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	if phpSite {
		p := spec.PHP
		set := func(path string, v int) {
			if v > 0 {
				out[path] = mustJSON(v)
			}
		}
		set("php.workers", p.Workers)
		set("php.memoryLimitMB", p.MemoryLimitMB)
		set("php.maxExecutionSeconds", p.MaxExecutionS)
		set("php.maxInputVars", p.MaxInputVars)
		set("php.uploadMaxMB", p.UploadMaxMB)
		set("php.opcache.memoryMB", p.OPcacheMB)
		set("php.opcache.maxFiles", p.OPcacheMaxFiles)
		if p.OPcacheCheckFiles != nil {
			out["php.opcache.checkFiles"] = mustJSON(*p.OPcacheCheckFiles)
		}
		if p.JIT {
			out["php.opcache.jit"] = mustJSON(true)
		}
	}
	if spec.PageCache.Enabled {
		maps.Copy(out, pageCacheChanges(spec.PageCache))
	}
	return out
}

// presetSettings are the settings a preset gives its site: what it asks
// for, within the account's memory and processes, which the site shares
// with the account's other PHP sites, and the features of its plan. What
// it asks for that the site can't have is held back, by path, rather than
// raising a limit.
func presetSettings(s *site, sites int, spec PresetSpec, plan *capabilities.AccountPlan, d Defaults) (map[string]json.RawMessage, []string) {
	wants := presetWants(spec, s.php())
	f := &ruleFacts{t: target{site: s}, limits: s.limits, sites: sites, defaults: d}
	var held []string
	if v, ok := wants["php.workers"]; ok {
		var n int
		_ = json.Unmarshal(v, &n)
		if bound := f.maxWorkers(false); n > bound {
			held = append(held, "php.workers")
			if bound > s.workers() {
				wants["php.workers"] = mustJSON(bound)
			} else {
				delete(wants, "php.workers")
			}
		}
	}
	workers := s.workers()
	if v, ok := wants["php.workers"]; ok {
		_ = json.Unmarshal(v, &workers)
	}
	if mem := f.accountMemoryMB(); mem > 0 {
		perSite := mem / max(sites, 1)
		if v, ok := wants["php.memoryLimitMB"]; ok {
			var limit int
			_ = json.Unmarshal(v, &limit)
			// A request may take all of what one is given, so the limit
			// times the workers stays within the site's share.
			if limit*workers > perSite {
				held = append(held, "php.memoryLimitMB")
				delete(wants, "php.memoryLimitMB")
			}
		}
		if v, ok := wants["php.opcache.memoryMB"]; ok {
			var opc int
			_ = json.Unmarshal(v, &opc)
			if opc > perSite/4 {
				held = append(held, "php.opcache.memoryMB")
				delete(wants, "php.opcache.memoryMB")
			}
		}
	}
	if spec.PageCache.Enabled && plan != nil && !plan.Has(capabilities.FeaturePageCache) {
		held = append(held, "rules.cache")
		for k := range wants {
			if strings.HasPrefix(k, "rules.cache.") {
				delete(wants, k)
			}
		}
	}
	slices.Sort(held)
	return wants, held
}

// accountPHPSites counts an account's PHP sites as the change set leaves
// them.
func accountPHPSites(ctx context.Context, rd store.Reader, scope store.Scope) (int, error) {
	if scope.Level != store.ScopeAccount {
		return 1, nil
	}
	n := 0
	q := store.Query{Kind: kindSite, Scope: &scope, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return 0, err
		}
		for _, r := range page.Items {
			if r.Deleted() {
				continue
			}
			s := &site{res: r}
			if decodeJSON(r.Spec, &s.spec) == nil && s.php() {
				n++
			}
		}
		if page.Next == "" {
			return max(n, 1), nil
		}
		q.Cursor = page.Next
	}
}

// applyPreset is the modify hook of a preset's create and update: it gives
// the site what the preset asks for within its account, records what the
// site had before in the preset, and measures the change.
func (m *Module) applyPreset(ctx context.Context, c *hooks.Context) error {
	cs := c.ChangeSet
	// What a preset records is Racksail's alone, whether or not the module
	// acts on the change.
	for _, i := range c.Changes {
		ch := &cs.Changes[i]
		if ch.Kind != Preset.Name() || (ch.Op != changeset.OpCreate && ch.Op != changeset.OpUpdate) {
			continue
		}
		if err := recordedPrevious(ch); err != nil {
			return err
		}
	}
	if !m.onFor(cs) {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var added []changeset.Change
	for _, i := range c.Changes {
		ch := &cs.Changes[i]
		if ch.Kind != Preset.Name() || (ch.Op != changeset.OpCreate && ch.Op != changeset.OpUpdate) {
			continue
		}
		var spec, old PresetSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		if ch.Op == changeset.OpUpdate && len(ch.Before) > 0 {
			if err := json.Unmarshal(ch.Before, &old); err != nil {
				return err
			}
		}
		s, err := readSite(ctx, rd, spec.Site)
		if err != nil {
			return err
		}
		sites, err := accountPHPSites(ctx, rd, s.res.Scope)
		if err != nil {
			return err
		}
		wants, _ := presetSettings(s, sites, spec, m.planOf(ctx, rd, s.res.Scope), m.currentDefaults(ctx))
		// Only Racksail fills in what the site had: on a create it starts
		// empty, and an update keeps what the first application found.
		previous := map[string]json.RawMessage{}
		if ch.Op == changeset.OpUpdate {
			previous = maps.Clone(old.Previous)
			if previous == nil {
				previous = map[string]json.RawMessage{}
			}
		}
		p := newPatcher(rd)
		var made []FieldChange
		// What the old preset set that the new one leaves alone goes back
		// to what the site had, where the site still holds it.
		if ch.Op == changeset.OpUpdate {
			oldWants := presetWants(old, s.php())
			for _, path := range slices.Sorted(maps.Keys(previous)) {
				if _, still := wants[path]; still {
					continue
				}
				if after, ok := oldWants[path]; ok {
					if _, err := p.restore(ctx, s.res.ID, path, previous[path], after); err != nil {
						return err
					}
				}
				delete(previous, path)
			}
		}
		for _, path := range slices.Sorted(maps.Keys(wants)) {
			before, err := p.set(ctx, s.res.ID, path, wants[path])
			if err != nil {
				return err
			}
			if sameValue(before, wants[path]) {
				continue
			}
			made = append(made, FieldChange{Path: path, Before: before, After: wants[path]})
			if _, kept := previous[path]; !kept {
				if before == nil {
					before = json.RawMessage("null")
				}
				previous[path] = before
			}
		}
		if len(previous) == 0 {
			previous = nil
		}
		spec.Previous = previous
		ch.After = mustJSON(spec)
		updates, err := p.changes()
		if err != nil {
			return err
		}
		added = append(added, updates...)
		if len(made) > 0 {
			profile, err := profileOf(ctx, rd, s.res.ID)
			if err != nil {
				return err
			}
			title := "Apply the " + appTitle(spec.App) + " preset to " + s.name()
			cmp := comparisonFor(s.res, profile, title, SourcePreset, "", map[string]string{"app": spec.App, "site": s.name()}, made, nil)
			if spec.Rollback != "" {
				cmp.Rollback = spec.Rollback
			}
			// A hook's changes don't pass through the comparison's own
			// hooks, so the preset records who made it here.
			cmp.MadeBy = makerOf(c.Actor)
			if ch.Op == changeset.OpCreate {
				cmp.Resources = []store.ID{ch.ID}
			}
			added = append(added, changeset.Change{
				Op: changeset.OpCreate, Kind: Comparison.Name(), ID: store.NewID(Comparison.Info().Prefix), Scope: s.res.Scope, Spec: mustJSON(cmp),
			})
		}
	}
	return capabilities.Contribute(cs, added)
}

// removePreset is the modify hook of a preset's delete: the site's
// settings the preset still holds go back to what they were.
func (m *Module) removePreset(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	cs := c.ChangeSet
	p := newPatcher(rd)
	for _, i := range c.Changes {
		ch := cs.Changes[i]
		if ch.Kind != Preset.Name() || ch.Op != changeset.OpDelete || len(ch.Before) == 0 {
			continue
		}
		obj := &presetObj{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}}
		if err := json.Unmarshal(ch.Before, &obj.Spec); err != nil {
			return err
		}
		if cur, err := Preset.Get(ctx, m.services().Store, ch.ID); err == nil {
			obj.Status = cur.Status
		}
		if _, err := presetRestore(ctx, p, obj); err != nil && !store.ErrNotFound.Is(err) {
			return err
		}
	}
	updates, err := p.changes()
	if err != nil {
		return err
	}
	return capabilities.Contribute(cs, updates)
}

// presetRestore puts back what a preset replaced on its site, where the
// site still holds what the preset gave it, and returns the paths it put
// back.
func presetRestore(ctx context.Context, p *patcher, obj *presetObj) ([]string, error) {
	var restored []string
	wants := presetWants(obj.Spec, true)
	for _, path := range slices.Sorted(maps.Keys(obj.Spec.Previous)) {
		after, ok := obj.Status.Applied[path]
		if !ok {
			after, ok = wants[path]
		}
		if !ok {
			continue
		}
		before := obj.Spec.Previous[path]
		if string(before) == "null" {
			before = nil
		}
		done, err := p.restore(ctx, obj.Spec.Site, path, before, after)
		if err != nil {
			return restored, err
		}
		if done {
			restored = append(restored, path)
		}
	}
	return restored, nil
}

// appTitle names an app in titles.
func appTitle(app string) string {
	switch app {
	case "wordpress":
		return "WordPress"
	case "woocommerce":
		return "WooCommerce"
	case "laravel":
		return "Laravel"
	case "magento":
		return "Magento"
	}
	return app
}
