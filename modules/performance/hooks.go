package performance

import (
	"context"
	"encoding/json"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Hooks implements modules.HookProvider. The module's own kinds bring what
// they change on other modules' resources into the same change set, so one
// preview shows it and one undo takes it back: a preset its site's
// settings, an object cache its server and the site's settings, a rollback
// the target's settings. New sites and database servers get the measured
// defaults, and what the module keeps of a site or a server goes with it.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	modify := func(kind, op string, fn func(context.Context, *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Performance", OnModify: fn,
		}
	}
	regs := []hooks.Registration{
		modify(Preset.Name(), "create", m.applyPreset),
		modify(Preset.Name(), "update", m.applyPreset),
		modify(Preset.Name(), "delete", m.removePreset),
		modify(ObjectCache.Name(), "create", m.applyObjectCache),
		modify(ObjectCache.Name(), "update", m.applyObjectCache),
		modify(ObjectCache.Name(), "delete", m.removeObjectCache),
		modify(Comparison.Name(), "roll_back", m.addRollback),
		{
			Point: hooks.KindPoint(ObjectCache.Name(), "create", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Performance", OnValidate: m.checkObjectCachePlan,
		},
		{
			Point: hooks.KindPoint(Comparison.Name(), "roll_back", changeset.StageApplied), Kind: hooks.Observe, Owner: owner,
			Label: "Performance", OnObserve: m.rolledBack,
		},
	}
	if svc == nil || svc.Kinds == nil {
		return regs
	}
	if _, ok := svc.Kinds.Get(kindSite); ok {
		regs = append(regs,
			modify(kindSite, "create", m.siteDefaults),
			modify(kindSite, "delete", m.targetGone),
		)
	}
	if _, ok := svc.Kinds.Get(kindServer); ok {
		regs = append(regs,
			modify(kindServer, "create", m.serverDefaults),
			modify(kindServer, "delete", m.targetGone),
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

// rolledBack records who rolled a change back: Racksail on its own, or the
// person who did.
func (m *Module) rolledBack(ctx context.Context, c *hooks.Context) {
	by := "Racksail"
	if c.Actor != nil && c.Actor.Type != auth.ActorSystem {
		by = c.Actor.Name
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if ch.Kind != Comparison.Name() {
			continue
		}
		if err := m.updateStatus(ctx, ch.ID, func(r *store.Resource) error {
			obj, err := Comparison.Decode(r)
			if err != nil {
				return err
			}
			obj.Status.RolledBackBy, obj.Status.Waiting = by, false
			if obj.Status.RolledBackAt == nil {
				now := m.now()
				obj.Status.RolledBackAt = &now
			}
			return encodeStatus(r, obj.Status)
		}); err != nil {
			m.log().Warn("recording who rolled a change back", "comparison", ch.ID, "error", err)
		}
	}
}

// siteDefaults is the modify hook of a site's create: a PHP site that
// leaves its workers or its OPcache's memory out gets what the server was
// measured to have room for, rather than fixed numbers. The module's
// manualDefaults setting leaves them to web hosting.
func (m *Module) siteDefaults(ctx context.Context, c *hooks.Context) error {
	if !m.on() || m.settings(ctx).ManualDefaults {
		return nil
	}
	d := m.currentDefaults(ctx)
	if d.Workers == 0 {
		return nil
	}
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
		changed := false
		if _, ok := getPath(doc, "php.workers"); !ok {
			setPath(doc, "php.workers", d.Workers)
			changed = true
		}
		if _, ok := getPath(doc, "php.opcache.memoryMB"); !ok && !s.spec.PHP.OPcache.Disabled {
			setPath(doc, "php.opcache.memoryMB", d.OPcacheMB)
			changed = true
		}
		if changed {
			ch.After = mustJSON(doc)
		}
	}
	return nil
}

// serverDefaults is the modify hook of a database server's create: a
// server that leaves its memory or its connections out gets the measured
// defaults. An object cache's server, which the databases module sizes
// itself, says its memory and is left alone.
func (m *Module) serverDefaults(ctx context.Context, c *hooks.Context) error {
	if !m.on() {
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

// targetGone is the modify hook of a site's or a database server's
// delete: what the module keeps of it goes in the same change set, so
// undoing the delete brings it back.
func (m *Module) targetGone(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var added []changeset.Change
	gone := map[store.ID]bool{}
	for _, ch := range c.ChangeSet.Changes {
		if ch.Op == changeset.OpDelete {
			gone[ch.ID] = true
		}
	}
	add := func(kind string, id store.ID) {
		if !gone[id] {
			gone[id] = true
			added = append(added, changeset.Change{Op: changeset.OpDelete, Kind: kind, ID: id})
		}
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if ch.Op != changeset.OpDelete || (ch.Kind != kindSite && ch.Kind != kindServer) {
			continue
		}
		profiles, err := listIndexed(ctx, rd, Profile, "target", string(ch.ID))
		if err != nil {
			return err
		}
		for _, p := range profiles {
			add(Profile.Name(), p.ID)
		}
		comparisons, err := listIndexed(ctx, rd, Comparison, "target", string(ch.ID))
		if err != nil {
			return err
		}
		for _, cmp := range comparisons {
			add(Comparison.Name(), cmp.ID)
		}
		if ch.Kind != kindSite {
			continue
		}
		presets, err := listIndexed(ctx, rd, Preset, "site", string(ch.ID))
		if err != nil {
			return err
		}
		for _, p := range presets {
			add(Preset.Name(), p.ID)
		}
		tests, err := listIndexed(ctx, rd, CapacityTest, "site", string(ch.ID))
		if err != nil {
			return err
		}
		for _, t := range tests {
			add(CapacityTest.Name(), t.ID)
		}
		images, err := listIndexed(ctx, rd, ImageOptimization, "site", string(ch.ID))
		if err != nil {
			return err
		}
		for _, img := range images {
			add(ImageOptimization.Name(), img.ID)
		}
		caches, err := listIndexed(ctx, rd, ObjectCache, "site", string(ch.ID))
		if err != nil {
			return err
		}
		for _, cache := range caches {
			add(ObjectCache.Name(), cache.ID)
			if provider, err := capabilities.Databases.Get(m.services().Capabilities); err == nil {
				released, err := provider.Release(ctx, rd, cache.ID)
				if err != nil {
					return err
				}
				for _, r := range released {
					add(r.Kind, r.ID)
				}
			}
		}
	}
	return capabilities.Contribute(c.ChangeSet, added)
}
