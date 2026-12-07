package performance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Settings are changed by their path in a resource's spec, such as
// php.workers or env.REDIS_HOST: the module reads specs as documents, so it
// changes another module's settings without knowing its types, and only
// the fields it names.

// settingPathPattern is what a setting's path may be: words joined by dots,
// the last of which may be an environment variable's name or an engine
// setting's.
var settingPathPattern = lazyregexp.New(`^[a-z][A-Za-z0-9]*(\.[A-Za-z0-9_]{1,64}){0,4}$`)

// decodeDoc reads a spec as a document, keeping numbers as they are
// written.
func decodeDoc(raw json.RawMessage) (map[string]any, error) {
	doc := map[string]any{}
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return doc, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// decodeValue reads one setting's value; an empty value is no value.
func decodeValue(raw json.RawMessage) (any, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || v == nil {
		return nil, false
	}
	return v, true
}

// getPath returns the value at a path of a document.
func getPath(doc map[string]any, p string) (any, bool) {
	parts := strings.Split(p, ".")
	var cur any = doc
	for _, part := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	return cur, cur != nil
}

// setPath sets the value at a path, making the objects on the way.
func setPath(doc map[string]any, p string, v any) {
	parts := strings.Split(p, ".")
	cur := doc
	for _, part := range parts[:len(parts)-1] {
		next, ok := cur[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[part] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = v
}

// unsetPath removes the value at a path, and the objects it leaves empty.
func unsetPath(doc map[string]any, p string) {
	parts := strings.Split(p, ".")
	var walk func(m map[string]any, i int)
	walk = func(m map[string]any, i int) {
		if i == len(parts)-1 {
			delete(m, parts[i])
			return
		}
		next, ok := m[parts[i]].(map[string]any)
		if !ok {
			return
		}
		walk(next, i+1)
		if len(next) == 0 {
			delete(m, parts[i])
		}
	}
	walk(doc, 0)
}

// rawOf encodes a value found at a path; nothing for no value.
func rawOf(v any, ok bool) json.RawMessage {
	if !ok {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

// sameValue says two encoded values are the same, however they are spaced
// or their objects ordered; no value equals null.
func sameValue(a, b json.RawMessage) bool {
	va, oka := decodeValue(a)
	vb, okb := decodeValue(b)
	if !oka || !okb {
		return oka == okb
	}
	ra, _ := json.Marshal(va)
	rb, _ := json.Marshal(vb)
	return bytes.Equal(ra, rb)
}

// patcher changes the settings of resources by path within one change
// set, so several changes to one resource become one update of it.
type patcher struct {
	rd    store.Reader
	docs  map[store.ID]*patchDoc
	order []store.ID
}

type patchDoc struct {
	res     *store.Resource
	doc     map[string]any
	changed bool
}

func newPatcher(rd store.Reader) *patcher {
	return &patcher{rd: rd, docs: map[store.ID]*patchDoc{}}
}

// doc reads a resource's settings, once.
func (p *patcher) doc(ctx context.Context, id store.ID) (*patchDoc, error) {
	if d, ok := p.docs[id]; ok {
		return d, nil
	}
	r, err := p.rd.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Deleted() {
		return nil, store.ErrNotFound.New("what", string(id))
	}
	doc, err := decodeDoc(r.Spec)
	if err != nil {
		return nil, fmt.Errorf("reading the settings of %s: %w", id, err)
	}
	d := &patchDoc{res: r, doc: doc}
	p.docs[id] = d
	p.order = append(p.order, id)
	return d, nil
}

// get returns a setting's value now, as the change set leaves it so far.
func (p *patcher) get(ctx context.Context, id store.ID, path string) (json.RawMessage, error) {
	d, err := p.doc(ctx, id)
	if err != nil {
		return nil, err
	}
	return rawOf(getPath(d.doc, path)), nil
}

// set gives a setting a value, or takes it away for an empty one, and
// returns what it was.
func (p *patcher) set(ctx context.Context, id store.ID, path string, value json.RawMessage) (json.RawMessage, error) {
	d, err := p.doc(ctx, id)
	if err != nil {
		return nil, err
	}
	before := rawOf(getPath(d.doc, path))
	if sameValue(before, value) {
		return before, nil
	}
	if v, ok := decodeValue(value); ok {
		setPath(d.doc, path, v)
	} else {
		unsetPath(d.doc, path)
	}
	d.changed = true
	return before, nil
}

// restore puts a setting back to before when it still holds after, and
// says whether it did.
func (p *patcher) restore(ctx context.Context, id store.ID, path string, before, after json.RawMessage) (bool, error) {
	cur, err := p.get(ctx, id, path)
	if err != nil {
		return false, err
	}
	if !sameValue(cur, after) {
		return false, nil
	}
	_, err = p.set(ctx, id, path, before)
	return true, err
}

// changes are the updates of every resource the patcher changed, each at
// the revision it was read at.
func (p *patcher) changes() ([]changeset.Change, error) {
	var out []changeset.Change
	for _, id := range p.order {
		d := p.docs[id]
		if !d.changed {
			continue
		}
		raw, err := json.Marshal(d.doc)
		if err != nil {
			return nil, err
		}
		out = append(out, changeset.Change{Op: changeset.OpUpdate, Kind: d.res.Kind, ID: d.res.ID, Revision: d.res.Revision, Spec: raw})
	}
	return out, nil
}

// comparisonFor starts the comparison of a change to a target, with the
// window, tolerance and rollback the target's profile asks for. params are
// what the title names, for the panel to say it in other languages.
func comparisonFor(target *store.Resource, profile *ProfileSpec, title, source, rule string, params map[string]string, changes []FieldChange, metrics []string) ComparisonSpec {
	c := ComparisonSpec{
		Target: target.ID, Title: truncateText(title, 200), Source: source, Rule: rule, Params: maps.Clone(params), Changes: changes,
		Metrics: metrics,
	}
	if len(c.Metrics) == 0 {
		c.Metrics = defaultMetrics(target.Kind)
	}
	if profile != nil {
		c.WindowMinutes = profile.Rollback.WindowMinutes
		c.TolerancePercent = profile.Rollback.TolerancePercent
		c.Rollback = profile.Rollback.Mode
	}
	return c
}

// defaultMetrics are what a change to a target of a kind is judged by.
func defaultMetrics(kind string) []string {
	if kind == kindServer {
		return []string{mBufferHitRate, mCacheHitRate, mQPS}
	}
	return []string{mTimeP95, mTimeP50, mErrors}
}

func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut]
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// mustJSON encodes what the module made itself.
func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

// profileOf reads the profile of a target, if it has one.
func profileOf(ctx context.Context, rd store.Reader, target store.ID) (*ProfileSpec, error) {
	list, err := listIndexed(ctx, rd, Profile, "target", string(target))
	if err != nil || len(list) == 0 {
		return nil, err
	}
	spec := list[0].Spec
	return &spec, nil
}

// suggestionRequest turns a suggestion into a change set: the settings it
// changes on its target, or what it makes, and the comparison that measures
// the change before and after.
func suggestionRequest(ctx context.Context, rd store.Reader, s Suggestion, source string) (changeset.Request, error) {
	if !s.Actionable() {
		return changeset.Request{}, ErrNothingToApply.New()
	}
	target, err := rd.Get(ctx, s.Target)
	if err != nil {
		return changeset.Request{}, err
	}
	if target.Deleted() {
		return changeset.Request{}, store.ErrNotFound.New("what", string(s.Target))
	}
	profile, err := profileOf(ctx, rd, target.ID)
	if err != nil {
		return changeset.Request{}, err
	}
	p := newPatcher(rd)
	var made []FieldChange
	for _, c := range s.Changes {
		if !settingPathPattern.MatchString(c.Path) {
			return changeset.Request{}, fmt.Errorf("the suggestion's setting %q isn't one Racksail changes", c.Path)
		}
		before, err := p.set(ctx, target.ID, c.Path, c.After)
		if err != nil {
			return changeset.Request{}, err
		}
		if !sameValue(before, c.After) {
			made = append(made, FieldChange{Path: c.Path, Before: before, After: c.After})
		}
	}
	changes, err := p.changes()
	if err != nil {
		return changeset.Request{}, err
	}
	var resources []store.ID
	if s.Create != nil {
		k := s.Create.Kind
		if k != ObjectCache.Name() {
			return changeset.Request{}, fmt.Errorf("a suggestion can't make a %s", k)
		}
		id := store.NewID(ObjectCache.Info().Prefix)
		changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: k, ID: id, Scope: target.Scope, Spec: s.Create.Spec})
		resources = append(resources, id)
	}
	if len(changes) == 0 {
		return changeset.Request{}, ErrNothingToApply.New()
	}
	cmp := comparisonFor(target, profile, s.Title, source, s.Rule, s.Params, made, s.Metrics)
	cmp.Resources = resources
	changes = append(changes, changeset.Change{
		Op: changeset.OpCreate, Kind: Comparison.Name(), ID: store.NewID(Comparison.Info().Prefix), Scope: target.Scope, Spec: mustJSON(cmp),
	})
	return changeset.Request{Title: truncateText(s.Title, 200), Changes: changes}, nil
}

// pageCacheFor are the page cache's settings that suit an app: the cookies
// that mark visitors who are signed in or have a cart, and the pages that
// are never the same for two visitors. The edge matches pages by path
// alone; requests such as WooCommerce's ?wc-ajax= calls are kept out by
// their answers, which say not to cache them.
func pageCacheFor(app string) PresetPageCache {
	switch app {
	case "wordpress":
		return PresetPageCache{Enabled: true, TTLSeconds: 600,
			BypassCookies: []string{"wordpress_logged_in_", "wp-postpass_", "comment_author_"},
			Exclude:       []string{"/wp-admin", "/wp-login.php", "/wp-json", "/xmlrpc.php"}}
	case "woocommerce":
		return PresetPageCache{Enabled: true, TTLSeconds: 600,
			BypassCookies: []string{"wordpress_logged_in_", "wp-postpass_", "comment_author_", "woocommerce_items_in_cart", "woocommerce_cart_hash", "wp_woocommerce_session_"},
			Exclude:       []string{"/wp-admin", "/wp-login.php", "/wp-json", "/xmlrpc.php", "/cart", "/checkout", "/my-account"}}
	case "magento":
		return PresetPageCache{Enabled: true, TTLSeconds: 900,
			BypassCookies: []string{"admin", "X-Magento-Vary", "mage-messages", "PHPSESSID"},
			Exclude:       []string{"/admin", "/checkout", "/customer", "/rest", "/graphql"}}
	case "laravel":
		return PresetPageCache{Enabled: true, TTLSeconds: 300,
			BypassCookies: []string{"laravel_session", "remember_web_"}}
	}
	return PresetPageCache{Enabled: true, TTLSeconds: 600}
}

// pageCacheChanges are the settings that turn a site's page cache on as an
// app wants it.
func pageCacheChanges(pc PresetPageCache) map[string]json.RawMessage {
	out := map[string]json.RawMessage{"rules.cache.enabled": mustJSON(true)}
	if pc.TTLSeconds > 0 {
		out["rules.cache.ttlSeconds"] = mustJSON(pc.TTLSeconds)
	}
	if len(pc.BypassCookies) > 0 {
		out["rules.cache.bypassCookies"] = mustJSON(pc.BypassCookies)
	}
	if len(pc.Exclude) > 0 {
		out["rules.cache.exclude"] = mustJSON(pc.Exclude)
	}
	return out
}

// pageCacheRequest turns a site's page cache on with the settings its app
// wants, measured before and after.
func pageCacheRequest(ctx context.Context, rd store.Reader, siteID store.ID) (changeset.Request, error) {
	s, err := readSite(ctx, rd, siteID)
	if err != nil {
		return changeset.Request{}, err
	}
	if s.pageCache() {
		return changeset.Request{}, ErrPageCacheOn.New("site", s.name())
	}
	profile, err := profileOf(ctx, rd, siteID)
	if err != nil {
		return changeset.Request{}, err
	}
	p := newPatcher(rd)
	settings := pageCacheChanges(pageCacheFor(s.app()))
	var made []FieldChange
	for _, path := range slices.Sorted(maps.Keys(settings)) {
		before, err := p.set(ctx, siteID, path, settings[path])
		if err != nil {
			return changeset.Request{}, err
		}
		made = append(made, FieldChange{Path: path, Before: before, After: settings[path]})
	}
	changes, err := p.changes()
	if err != nil {
		return changeset.Request{}, err
	}
	title := "Turn on the page cache of " + s.name()
	cmp := comparisonFor(s.res, profile, title, SourceOneClick, "page-cache", map[string]string{"site": s.name()}, made, []string{mTimeP95, mEdgeOffload, mPageHitRate})
	changes = append(changes, changeset.Change{
		Op: changeset.OpCreate, Kind: Comparison.Name(), ID: store.NewID(Comparison.Info().Prefix), Scope: s.res.Scope, Spec: mustJSON(cmp),
	})
	return changeset.Request{Title: title, Changes: changes}, nil
}

// objectCacheRequest gives a site an object cache, measured before and
// after. What the cache needs, its server and the site's settings, comes
// from the object cache's own hooks.
func objectCacheRequest(ctx context.Context, rd store.Reader, siteID store.ID, engine string, memoryMB int) (changeset.Request, error) {
	s, err := readSite(ctx, rd, siteID)
	if err != nil {
		return changeset.Request{}, err
	}
	existing, err := listIndexed(ctx, rd, ObjectCache, "site", string(siteID))
	if err != nil {
		return changeset.Request{}, err
	}
	if len(existing) > 0 {
		return changeset.Request{}, ErrObjectCacheTaken.New("value", s.name())
	}
	profile, err := profileOf(ctx, rd, siteID)
	if err != nil {
		return changeset.Request{}, err
	}
	id := store.NewID(ObjectCache.Info().Prefix)
	title := "Give " + s.name() + " an object cache"
	cmp := comparisonFor(s.res, profile, title, SourceOneClick, "object-cache", map[string]string{"site": s.name()}, nil, []string{mTimeP95, mTimeP50})
	cmp.Resources = []store.ID{id}
	return changeset.Request{Title: title, Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: ObjectCache.Name(), ID: id, Scope: s.res.Scope, Spec: mustJSON(ObjectCacheSpec{Site: siteID, Engine: engine, MemoryMB: memoryMB})},
		{Op: changeset.OpCreate, Kind: Comparison.Name(), ID: store.NewID(Comparison.Info().Prefix), Scope: s.res.Scope, Spec: mustJSON(cmp)},
	}}, nil
}

// imagesRequest sets image optimization up for a site, or changes how it
// runs, and runs it now.
func imagesRequest(ctx context.Context, rd store.Reader, siteID store.ID, spec ImageOptimizationSpec) (changeset.Request, error) {
	s, err := readSite(ctx, rd, siteID)
	if err != nil {
		return changeset.Request{}, err
	}
	spec.Site = siteID
	existing, err := listIndexed(ctx, rd, ImageOptimization, "site", string(siteID))
	if err != nil {
		return changeset.Request{}, err
	}
	title := "Optimize the images of " + s.name()
	if len(existing) > 0 {
		cur := existing[0]
		changes := []changeset.Change{}
		if !sameValue(mustJSON(cur.Spec), mustJSON(spec)) {
			changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: ImageOptimization.Name(), ID: cur.ID, Revision: cur.Revision, Spec: mustJSON(spec)})
		}
		changes = append(changes, changeset.Change{Op: changeset.OpAction, Kind: ImageOptimization.Name(), ID: cur.ID, Action: "run"})
		return changeset.Request{Title: title, Changes: changes}, nil
	}
	id := store.NewID(ImageOptimization.Info().Prefix)
	return changeset.Request{Title: title, Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: ImageOptimization.Name(), ID: id, Scope: s.res.Scope, Spec: mustJSON(spec)},
		{Op: changeset.OpAction, Kind: ImageOptimization.Name(), ID: id, Action: "run"},
	}}, nil
}

// rollBack works out what rolling a change back does: the settings that
// still hold the change's values go back to what they were, and what the
// change made goes, with what that put on the target. What it removes is
// only ever the target's own object cache or app preset; anything else a
// comparison names is left alone.
func rollBack(ctx context.Context, rd store.Reader, caps *capabilities.Registry, cmp *comparisonObj) ([]changeset.Change, RollBackOutput, error) {
	var out RollBackOutput
	p := newPatcher(rd)
	var removals []changeset.Change
	restored := map[string]bool{}
	for _, id := range cmp.Spec.Resources {
		r, err := rd.Get(ctx, id)
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return nil, out, err
		}
		if r.Deleted() || !removable(r, cmp) {
			continue
		}
		switch r.Kind {
		case ObjectCache.Name():
			obj, err := ObjectCache.Decode(r)
			if err != nil {
				return nil, out, err
			}
			changes, paths, err := objectCacheRemoval(ctx, rd, caps, p, obj)
			if err != nil {
				return nil, out, err
			}
			removals = append(removals, changeset.Change{Op: changeset.OpDelete, Kind: r.Kind, ID: r.ID})
			removals = append(removals, changes...)
			for _, path := range paths {
				restored[path] = true
			}
		case Preset.Name():
			obj, err := Preset.Decode(r)
			if err != nil {
				return nil, out, err
			}
			paths, err := presetRestore(ctx, p, obj)
			if err != nil {
				return nil, out, err
			}
			removals = append(removals, changeset.Change{Op: changeset.OpDelete, Kind: r.Kind, ID: r.ID})
			for _, path := range paths {
				restored[path] = true
			}
		}
		out.Removed = append(out.Removed, id)
	}
	for _, c := range cmp.Spec.Changes {
		if restored[c.Path] {
			out.Restored = append(out.Restored, c.Path)
			continue
		}
		if !settingPathPattern.MatchString(c.Path) {
			out.Kept = append(out.Kept, c.Path)
			continue
		}
		ok, err := p.restore(ctx, cmp.Spec.Target, c.Path, c.Before, c.After)
		if store.ErrNotFound.Is(err) {
			// The target is gone, and with it what the change set.
			break
		}
		if err != nil {
			return nil, out, err
		}
		if ok {
			out.Restored = append(out.Restored, c.Path)
		} else {
			out.Kept = append(out.Kept, c.Path)
		}
	}
	updates, err := p.changes()
	if err != nil {
		return nil, out, err
	}
	return append(updates, removals...), out, nil
}
