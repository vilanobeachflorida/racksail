package performance

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An object cache is a key-value server of the site's own, which the
// databases module makes and runs through its provisioning capability,
// with the site's settings telling its app where it is: environment
// variables that Laravel reads as they are and WordPress's object cache
// plugins read once wp-config.php defines them from the environment, and
// the PHP extension that speaks to it.

// cacheName is what the module asks the databases module to call a site's
// cache, unique for the cache that asks.
const cacheName = "objectcache"

// cacheSettings are what a site's settings say of its cache, by path.
func cacheSettings(engine string, conn capabilities.DatabaseConnection, s *site) map[string]json.RawMessage {
	where := conn.Socket
	port := "0"
	if where == "" {
		where = conn.Host
		port = itoa(conn.Port)
	}
	env := map[string]string{}
	ext := "redis"
	switch engine {
	case engineMemcached:
		ext = "memcached"
		env["MEMCACHED_HOST"], env["MEMCACHED_PORT"] = where, port
		env["CACHE_STORE"], env["CACHE_DRIVER"] = "memcached", "memcached"
	default:
		env["REDIS_CLIENT"], env["REDIS_HOST"], env["REDIS_PORT"] = "phpredis", where, port
		env["CACHE_STORE"], env["CACHE_DRIVER"] = "redis", "redis"
		if conn.Socket != "" {
			env["WP_REDIS_SCHEME"], env["WP_REDIS_PATH"] = "unix", conn.Socket
		} else {
			env["WP_REDIS_HOST"], env["WP_REDIS_PORT"] = conn.Host, port
		}
		// Sites sharing nothing else still get keys of their own.
		env["WP_CACHE_KEY_SALT"] = s.stem() + ":"
	}
	out := map[string]json.RawMessage{}
	for k, v := range env {
		out["env."+k] = mustJSON(v)
	}
	if s.php() && !slices.Contains(s.spec.PHP.Extensions, ext) {
		out["php.extensions"] = mustJSON(append(slices.Clone(s.spec.PHP.Extensions), ext))
	}
	return out
}

// cacheSetsPath says whether an object cache sets a site's setting at
// path, for either engine and wherever its server is: the only settings
// removing a cache puts back.
func cacheSetsPath(path string) bool {
	if path == "php.extensions" {
		return true
	}
	for _, engine := range []string{engineValkey, engineMemcached} {
		for _, conn := range []capabilities.DatabaseConnection{{Socket: "/run/cache.sock"}, {Host: "127.0.0.1", Port: 6379}} {
			if _, ok := cacheSettings(engine, conn, &site{})[path]; ok {
				return true
			}
		}
	}
	return false
}

// recordedPrevious makes what a change of a preset or an object cache says
// its site had before it what Racksail recorded, whatever the request
// says: nothing for one being made, and what the stored one holds for one
// being changed. Removing either puts that back on the site, so what a
// request said there would change the site for someone who may change
// only its performance, or have whoever removes it later change it.
func recordedPrevious(ch *changeset.ResourceChange) error {
	var after map[string]json.RawMessage
	if err := json.Unmarshal(ch.After, &after); err != nil {
		return err
	}
	if after == nil {
		after = map[string]json.RawMessage{}
	}
	delete(after, "previous")
	if ch.Op == changeset.OpUpdate && len(ch.Before) > 0 {
		var before map[string]json.RawMessage
		if err := json.Unmarshal(ch.Before, &before); err != nil {
			return err
		}
		if p, ok := before["previous"]; ok {
			after["previous"] = p
		}
	}
	raw, err := json.Marshal(after)
	if err != nil {
		return err
	}
	ch.After = raw
	return nil
}

// cacheMemoryOf is the memory a cache is given: its own, or the measured
// default. It is 0 when the cache leaves it out and the server's defaults
// couldn't be measured, which leaves the server's memory to the databases
// module.
func (m *Module) cacheMemoryOf(ctx context.Context, spec ObjectCacheSpec) int {
	if spec.MemoryMB > 0 {
		return spec.MemoryMB
	}
	return m.currentDefaults(ctx).CacheMemoryMB
}

// applyObjectCache is the modify hook of an object cache's create and
// update: it asks the databases module for the cache server, gives it the
// cache's memory, and tells the site where the cache is, recording what
// the site had before. What a cache records is Racksail's alone, whether
// or not the module acts on the change.
func (m *Module) applyObjectCache(ctx context.Context, c *hooks.Context) error {
	cs := c.ChangeSet
	for _, i := range c.Changes {
		ch := &cs.Changes[i]
		if ch.Kind != ObjectCache.Name() || (ch.Op != changeset.OpCreate && ch.Op != changeset.OpUpdate) {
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
	p := newPatcher(rd)
	for _, i := range c.Changes {
		ch := &cs.Changes[i]
		if ch.Kind != ObjectCache.Name() || (ch.Op != changeset.OpCreate && ch.Op != changeset.OpUpdate) {
			continue
		}
		var spec ObjectCacheSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		provider, err := capabilities.Databases.Get(m.services().Capabilities)
		if err != nil {
			return err
		}
		s, err := readSite(ctx, rd, spec.Site)
		if err != nil {
			return err
		}
		plan, err := provider.Provision(ctx, rd, capabilities.DatabaseRequest{
			Owner: capabilities.Owner{ID: ch.ID, Kind: ObjectCache.Name(), Scope: ch.Scope}, Name: cacheName, Engine: spec.engine(),
		})
		if err != nil {
			return err
		}
		memory := m.cacheMemoryOf(ctx, spec)
		madeServer := false
		for j, sc := range plan.Changes {
			if sc.Kind != kindServer || sc.Op != changeset.OpCreate {
				continue
			}
			doc, err := decodeDoc(sc.Spec)
			if err != nil {
				return err
			}
			if memory > 0 {
				doc["memoryMB"] = memory
			}
			plan.Changes[j].Spec = mustJSON(doc)
			madeServer = true
		}
		added = append(added, plan.Changes...)
		if !madeServer && plan.Database != "" && memory > 0 {
			// The server is there already: its memory follows the cache's.
			if _, err := p.set(ctx, plan.Database, "memoryMB", mustJSON(memory)); err != nil && !store.ErrNotFound.Is(err) {
				return err
			}
		}
		spec.Server = plan.Database
		previous := maps.Clone(spec.Previous)
		if ch.Op == changeset.OpCreate || previous == nil {
			previous = map[string]json.RawMessage{}
		}
		// A record written before Racksail kept to what a cache sets loses
		// the rest, which removing the cache leaves alone anyway.
		maps.DeleteFunc(previous, func(path string, _ json.RawMessage) bool { return !cacheSetsPath(path) })
		settings := cacheSettings(spec.engine(), plan.Connection, s)
		for _, path := range slices.Sorted(maps.Keys(settings)) {
			before, err := p.set(ctx, s.res.ID, path, settings[path])
			if err != nil {
				return err
			}
			if _, kept := previous[path]; !kept && !sameValue(before, settings[path]) {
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
	}
	updates, err := p.changes()
	if err != nil {
		return err
	}
	return capabilities.Contribute(cs, append(added, updates...))
}

// removeObjectCache is the modify hook of an object cache's delete: its
// server goes, and the site's settings go back to what they were.
func (m *Module) removeObjectCache(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	cs := c.ChangeSet
	p := newPatcher(rd)
	var added []changeset.Change
	for _, i := range c.Changes {
		ch := cs.Changes[i]
		if ch.Kind != ObjectCache.Name() || ch.Op != changeset.OpDelete || len(ch.Before) == 0 {
			continue
		}
		obj := &objectCacheObj{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}}
		if err := json.Unmarshal(ch.Before, &obj.Spec); err != nil {
			return err
		}
		changes, _, err := objectCacheRemoval(ctx, rd, m.services().Capabilities, p, obj)
		if err != nil {
			return err
		}
		added = append(added, changes...)
	}
	updates, err := p.changes()
	if err != nil {
		return err
	}
	return capabilities.Contribute(cs, append(updates, added...))
}

// objectCacheRemoval returns what removing an object cache takes besides
// the cache itself: its server's release, and the site's settings put back
// where they still say where the cache is, which it makes on p. It returns
// the paths put back.
func objectCacheRemoval(ctx context.Context, rd store.Reader, caps *capabilities.Registry, p *patcher, obj *objectCacheObj) ([]changeset.Change, []string, error) {
	var changes []changeset.Change
	conn := capabilities.DatabaseConnection{}
	provider, err := capabilities.Databases.Get(caps)
	switch {
	case err == nil:
		if obj.Spec.Server != "" {
			if c, err := provider.Connection(ctx, rd, obj.Spec.Server); err == nil {
				conn = c
			}
		}
		released, err := provider.Release(ctx, rd, obj.ID)
		if err != nil {
			return nil, nil, err
		}
		changes = append(changes, released...)
	case obj.Spec.Server != "":
		// Without the databases module its servers stay as they are,
		// stopped with it; the first round once it is on again releases
		// the cache's server (releaseCacheServers).
	}
	s, err := readSite(ctx, rd, obj.Spec.Site)
	if store.ErrNotFound.Is(err) {
		return changes, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	now := cacheSettings(obj.Spec.engine(), conn, s)
	var restored []string
	for _, path := range slices.Sorted(maps.Keys(obj.Spec.Previous)) {
		if !cacheSetsPath(path) {
			// Only what a cache sets is put back: anything else a record
			// written before Racksail checked holds stays as the site has
			// it.
			continue
		}
		before := obj.Spec.Previous[path]
		if string(before) == "null" {
			before = nil
		}
		if path == "php.extensions" {
			// The extension list may have changed since; only the
			// extension the cache added goes.
			ok, err := dropExtension(ctx, p, s, obj.Spec.engine(), before)
			if err != nil {
				return nil, nil, err
			}
			if ok {
				restored = append(restored, path)
			}
			continue
		}
		after, ok := now[path]
		if !ok || conn.Socket == "" && conn.Host == "" {
			// Where the cache was isn't known any more: what the site holds
			// is put back unless someone changed it to something else.
			cur, err := p.get(ctx, s.res.ID, path)
			if err != nil {
				return nil, nil, err
			}
			after = cur
		}
		done, err := p.restore(ctx, s.res.ID, path, before, after)
		if err != nil {
			return nil, nil, err
		}
		if done {
			restored = append(restored, path)
		}
	}
	return changes, restored, nil
}

// dropExtension takes the cache's PHP extension off a site's list when the
// site didn't have it before the cache.
func dropExtension(ctx context.Context, p *patcher, s *site, engine string, before json.RawMessage) (bool, error) {
	ext := "redis"
	if engine == engineMemcached {
		ext = "memcached"
	}
	var had []string
	if len(before) > 0 {
		_ = json.Unmarshal(before, &had)
	}
	if slices.Contains(had, ext) {
		return false, nil
	}
	raw, err := p.get(ctx, s.res.ID, "php.extensions")
	if err != nil {
		return false, err
	}
	var cur []string
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	if !slices.Contains(cur, ext) {
		return false, nil
	}
	cur = slices.DeleteFunc(cur, func(e string) bool { return e == ext })
	var value json.RawMessage
	if len(cur) > 0 {
		value = mustJSON(cur)
	}
	_, err = p.set(ctx, s.res.ID, "php.extensions", value)
	return err == nil, err
}

// checkObjectCachePlan is the validate hook that holds a new object cache
// to the plan of the site's account: the plan must include the object
// cache. A cache an account had before it moved to a plan without it
// keeps working until someone removes it.
func (m *Module) checkObjectCachePlan(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != ObjectCache.Name() || ch.Op != changeset.OpCreate || ch.Scope.Level != store.ScopeAccount {
		return nil
	}
	plans, err := capabilities.Plans.Get(m.services().Capabilities)
	if err != nil {
		// Without the hosting module no plan holds anything back.
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	plan, has, err := plans.Plan(ctx, rd, ch.Scope.ID)
	if err != nil || !has {
		return err
	}
	if plan.Has(capabilities.FeatureObjectCache) {
		return nil
	}
	refusal := plan.NotInPlan(capabilities.FeatureObjectCache)
	refusal.Fields = append(refusal.Fields, plan.NotInPlan(capabilities.FeatureObjectCache).At("spec.site"))
	return refusal
}

// releaseCacheServers releases the servers of object caches that are gone,
// which those removed while the databases module was off leave, since only
// it can remove them: a round does it once the module is on again. A
// cache's server carries the cache as its owner.
func (m *Module) releaseCacheServers(ctx context.Context, w *world) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	prefix := ObjectCache.Info().Prefix
	var changes []changeset.Change
	released := map[store.ID]bool{}
	for _, srv := range w.servers {
		owner := store.ID(srv.res.Labels[capabilities.OwnerLabel])
		if owner == "" || owner.Prefix() != prefix || released[owner] {
			continue
		}
		switch r, err := svc.Store.Get(ctx, owner); {
		case err == nil && !r.Deleted():
			continue
		case err != nil && !store.ErrNotFound.Is(err):
			return err
		}
		released[owner] = true
		deletes, err := provider.Release(ctx, svc.Store, owner)
		if err != nil {
			return err
		}
		changes = append(changes, deletes...)
	}
	return m.submitWithin(ctx, "performance", "Remove the servers of object caches that are gone", changes)
}
