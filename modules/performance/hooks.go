package performance

import (
	"context"
	"encoding/json"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Hooks implements modules.HookProvider. The module's own kinds bring what
// they change on other modules' resources into the same change set, so one
// preview shows it and one undo takes it back: a preset its site's
// settings, an object cache its server and the site's settings, a rollback
// the target's settings. New sites and database servers get the measured
// defaults, what the module keeps of a site or a server goes once it is
// deleted, and PHP sites' pools write the access log slow requests are
// read from.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	modify := func(kind, op string, fn func(context.Context, *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Performance", OnModify: fn,
		}
	}
	observe := func(kind, op string, fn func(context.Context, *hooks.Context)) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StageApplied), Kind: hooks.Observe, Owner: owner, Label: "Performance", OnObserve: fn,
		}
	}
	regs := []hooks.Registration{
		modify(Preset.Name(), "create", m.applyPreset),
		modify(Preset.Name(), "update", m.applyPreset),
		modify(Preset.Name(), "delete", m.removePreset),
		modify(ObjectCache.Name(), "create", m.applyObjectCache),
		modify(ObjectCache.Name(), "update", m.applyObjectCache),
		modify(ObjectCache.Name(), "delete", m.removeObjectCache),
		modify(Comparison.Name(), "create", m.recordMaker),
		modify(Comparison.Name(), "roll_back", m.addRollback),
		{
			Point: hooks.KindPoint(ObjectCache.Name(), "create", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Performance", OnValidate: m.checkObjectCachePlan,
		},
		{
			Point: hooks.KindPoint(Comparison.Name(), "create", changeset.StageValidate), Kind: hooks.Validate, Owner: owner, Security: true,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Performance", OnValidate: m.checkMaker,
		},
		{
			Point: hooks.KindPoint(Comparison.Name(), "update", changeset.StageValidate), Kind: hooks.Validate, Owner: owner, Security: true,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Performance", OnValidate: checkOutcomeUpdate,
		},
	}
	regs = append(regs, m.poolHooks(svc)...)
	if svc == nil || svc.Kinds == nil {
		return regs
	}
	if _, ok := svc.Kinds.Get(kindSite); ok {
		regs = append(regs,
			modify(kindSite, "create", m.siteDefaults),
			observe(kindSite, "delete", m.targetDeleted),
		)
	}
	if _, ok := svc.Kinds.Get(kindServer); ok {
		regs = append(regs,
			modify(kindServer, "create", m.serverDefaults),
			observe(kindServer, "delete", m.targetDeleted),
		)
	}
	return regs
}

// addRollback is the modify hook of a comparison's roll_back: it adds what
// puts the target back as it was before the change, and removes what the
// change made.
func (m *Module) addRollback(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var added []changeset.Change
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if ch.Kind != Comparison.Name() || ch.Op != changeset.OpAction || ch.Action != "roll_back" {
			continue
		}
		cmp, err := Comparison.Get(ctx, rd, ch.ID)
		if err != nil {
			return err
		}
		changes, _, err := rollBack(ctx, rd, m.services().Capabilities, cmp)
		if err != nil {
			return err
		}
		added = append(added, changes...)
	}
	return capabilities.Contribute(c.ChangeSet, added)
}

// checkOutcomeUpdate is the validate hook of a comparison's update: only
// its roll_back and keep actions say a change was rolled back or kept, and
// who did it. An update may only take that back, as undoing the action
// does.
func checkOutcomeUpdate(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Comparison.Name() || ch.Op != changeset.OpUpdate {
		return nil
	}
	var before, after ComparisonSpec
	if err := json.Unmarshal(ch.Before, &before); err != nil {
		return err
	}
	if err := json.Unmarshal(ch.After, &after); err != nil {
		return err
	}
	if after.RolledBack != nil && (before.RolledBack == nil || *after.RolledBack != *before.RolledBack) {
		return i18n.Invalid(i18n.Field("spec.rolledBack", i18n.ErrBadValue, "reason", "roll the change back with its roll_back action"))
	}
	if after.Kept && !before.Kept {
		return i18n.Invalid(i18n.Field("spec.kept", i18n.ErrBadValue, "reason", "keep the change with its keep action"))
	}
	return nil
}

// siteDefaults is the modify hook of a site's create: a PHP site that
// leaves its workers or its OPcache's memory out gets what the server was
// measured to have room for, rather than fixed numbers. An account's site
// gets no more than its share of the account's memory and processes holds,
// as auto-tune and presets give it. The module's manualDefaults setting
// leaves them to web hosting.
func (m *Module) siteDefaults(ctx context.Context, c *hooks.Context) error {
	if !m.onFor(c.ChangeSet) || m.settings(ctx).ManualDefaults {
		return nil
	}
	d := m.currentDefaults(ctx)
	if d.Workers == 0 {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	for _, i := range c.Changes {
		ch := &c.ChangeSet.Changes[i]
		if ch.Kind != kindSite || ch.Op != changeset.OpCreate {
			continue
		}
		doc, err := decodeDoc(ch.After)
		if err != nil {
			return err
		}
		s := &site{res: &store.Resource{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}}}
		if err := json.Unmarshal(ch.After, &s.spec); err != nil {
			return err
		}
		if !s.php() {
			continue
		}
		workers, opcache := d.Workers, d.OPcacheMB
		if rd != nil {
			if workers, opcache, err = siteShare(ctx, rd, s, d); err != nil {
				return err
			}
		}
		changed := false
		if _, ok := getPath(doc, "php.workers"); !ok {
			setPath(doc, "php.workers", workers)
			changed = true
		}
		if _, ok := getPath(doc, "php.opcache.memoryMB"); !ok && !s.spec.PHP.OPcache.Disabled {
			setPath(doc, "php.opcache.memoryMB", opcache)
			changed = true
		}
		if changed {
			ch.After = mustJSON(doc)
		}
	}
	return nil
}

// minDefaultOPcacheMB is the least OPcache memory a new site of a small
// account gets, below which the OPcache would hold too little to help.
const minDefaultOPcacheMB = 16

// siteShare is what a new PHP site gets of the measured defaults: no more
// workers than its own memory limit holds, nor than its share of its
// account's memory and processes, which it splits with the account's other
// PHP sites as the change set leaves them, and an OPcache within a quarter
// of its share of the account's memory.
func siteShare(ctx context.Context, rd store.Reader, s *site, d Defaults) (workers, opcache int, err error) {
	limits, err := accountLimits(ctx, rd, s.res.Scope)
	if err != nil {
		return 0, 0, err
	}
	workers, opcache = d.Workers, d.OPcacheMB
	if limits.MemoryMax == 0 && limits.Tasks == 0 && s.spec.Limits.MemoryMB == 0 {
		return workers, opcache, nil
	}
	sites, err := accountPHPSites(ctx, rd, s.res.Scope)
	if err != nil {
		return 0, 0, err
	}
	f := &ruleFacts{t: target{site: s}, limits: limits, sites: sites, defaults: d}
	workers = min(workers, f.maxWorkers(false))
	if mem := f.accountMemoryMB(); mem > 0 {
		opcache = min(opcache, max(mem/sites/4, minDefaultOPcacheMB))
	}
	return workers, opcache, nil
}

// serverDefaults is the modify hook of a database server's create: a
// server that leaves its memory or its connections out gets the measured
// defaults. An object cache's server, which the databases module sizes
// itself, says its memory and is left alone.
func (m *Module) serverDefaults(ctx context.Context, c *hooks.Context) error {
	if !m.onFor(c.ChangeSet) {
		return nil
	}
	d := m.currentDefaults(ctx)
	if d.DatabaseMemoryMB == 0 {
		return nil
	}
	for _, i := range c.Changes {
		ch := &c.ChangeSet.Changes[i]
		if ch.Kind != kindServer || ch.Op != changeset.OpCreate {
			continue
		}
		doc, err := decodeDoc(ch.After)
		if err != nil {
			return err
		}
		s := &server{res: &store.Resource{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}}}
		if err := json.Unmarshal(ch.After, &s.spec); err != nil {
			return err
		}
		memory, conns := d.DatabaseMemoryMB, d.DatabaseConnections
		if s.cache() {
			memory, conns = d.CacheMemoryMB, 0
		}
		if ch.Scope.Level == store.ScopeAccount {
			// A server of an account's own counts towards the account's
			// memory, so it takes a share of it rather than the machine's.
			if rd, ok := store.ReaderFrom(ctx); ok {
				if limits, err := accountLimits(ctx, rd, ch.Scope); err == nil && limits.MemoryMax > 0 {
					memory = min(memory, max(int(limits.MemoryMax>>20)/4, 64))
				}
			}
		}
		changed := false
		if _, ok := getPath(doc, "memoryMB"); !ok {
			doc["memoryMB"] = memory
			changed = true
		}
		if _, ok := getPath(doc, "maxConnections"); !ok && conns > 0 && s.spec.Engine != engineValkey && s.spec.Engine != engineMemcached {
			doc["maxConnections"] = conns
			changed = true
		}
		if changed {
			ch.After = mustJSON(doc)
		}
	}
	return nil
}

// targetDeleted is the observe hook of a site's or a database server's
// delete: what the module keeps of it goes, in a change set of its own, as
// soon as the delete is applied. A round removes what is left of targets
// that are gone, should this one not get to it.
func (m *Module) targetDeleted(ctx context.Context, c *hooks.Context) {
	if !m.onFor(c.ChangeSet) {
		return
	}
	gone := map[store.ID]bool{}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if ch.Op == changeset.OpDelete && (ch.Kind == kindSite || ch.Kind == kindServer) {
			gone[ch.ID] = true
		}
	}
	if err := m.removeLeftovers(ctx, gone); err != nil {
		m.log().Warn("removing what performance kept of a deleted target", "error", err)
	}
}

// removeLeftovers removes, in a change set for each scope, the module's
// resources about targets that are gone: profiles, presets, comparisons,
// capacity tests, image optimizations and object caches with their
// servers.
func (m *Module) removeLeftovers(ctx context.Context, gone map[store.ID]bool) error {
	svc := m.services()
	if svc == nil || len(gone) == 0 {
		return nil
	}
	var changes []changeset.Change
	add := func(kind string, id store.ID) {
		changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: kind, ID: id})
	}
	about := func(_ string, id store.ID) bool { return gone[id] }
	profiles, err := listAll(ctx, svc.Store, Profile)
	if err != nil {
		return err
	}
	for _, p := range profiles {
		if about(Profile.Name(), p.Spec.Target) {
			add(Profile.Name(), p.ID)
		}
	}
	comparisons, err := listAll(ctx, svc.Store, Comparison)
	if err != nil {
		return err
	}
	for _, c := range comparisons {
		if about(Comparison.Name(), c.Spec.Target) {
			add(Comparison.Name(), c.ID)
		}
	}
	presets, err := listAll(ctx, svc.Store, Preset)
	if err != nil {
		return err
	}
	for _, p := range presets {
		if about(Preset.Name(), p.Spec.Site) {
			add(Preset.Name(), p.ID)
		}
	}
	tests, err := listAll(ctx, svc.Store, CapacityTest)
	if err != nil {
		return err
	}
	for _, t := range tests {
		if about(CapacityTest.Name(), t.Spec.Site) {
			add(CapacityTest.Name(), t.ID)
		}
	}
	images, err := listAll(ctx, svc.Store, ImageOptimization)
	if err != nil {
		return err
	}
	for _, img := range images {
		if about(ImageOptimization.Name(), img.Spec.Site) {
			add(ImageOptimization.Name(), img.ID)
		}
	}
	caches, err := listAll(ctx, svc.Store, ObjectCache)
	if err != nil {
		return err
	}
	for _, c := range caches {
		if about(ObjectCache.Name(), c.Spec.Site) {
			add(ObjectCache.Name(), c.ID)
		}
	}
	return m.submitWithin(ctx, "performance", "Remove what performance kept of what was deleted", changes)
}
