package store

import (
	"context"
	"slices"
	"strings"
)

// Overlay is a Reader that shows changes which are planned but not written
// yet on top of another Reader. The change pipeline plans the changes of a
// change set against one, so each change sees the resources the earlier
// ones create, update or delete, and nothing is written until the whole
// change set is applied.
type Overlay struct {
	base  Reader
	kinds *KindRegistry
	items map[ID]*Resource
	// byKind and byValue find planned resources by kind and by the values
	// of their kind's indexes, so a list looks only at those that can
	// match: a change set of thousands of resources whose validation
	// lists others would otherwise read every planned spec each time.
	byKind  map[string]map[ID]bool
	byValue map[overlayKey]map[ID]bool
}

type overlayKey struct{ kind, index, value string }

// NewOverlay returns an overlay with nothing planned on top of base. kinds
// resolves the indexes that list queries filter on.
func NewOverlay(base Reader, kinds *KindRegistry) *Overlay {
	return &Overlay{base: base, kinds: kinds, items: map[ID]*Resource{},
		byKind: map[string]map[ID]bool{}, byValue: map[overlayKey]map[ID]bool{}}
}

// Put records the planned state of a resource, replacing what the base or
// an earlier Put holds for its ID. A resource marked as deleted stays
// readable with Get and drops out of lists, as it does in a Store.
func (o *Overlay) Put(r *Resource) {
	if old, ok := o.items[r.ID]; ok {
		o.index(old, false)
	}
	c := r.Clone()
	o.items[r.ID] = c
	o.index(c, true)
}

// index adds a planned resource to the lookups, or takes it out.
func (o *Overlay) index(r *Resource, add bool) {
	set := func(m map[ID]bool) map[ID]bool {
		if m == nil {
			m = map[ID]bool{}
		}
		if add {
			m[r.ID] = true
		} else {
			delete(m, r.ID)
		}
		return m
	}
	o.byKind[r.Kind] = set(o.byKind[r.Kind])
	if o.kinds == nil {
		return
	}
	k, ok := o.kinds.Get(r.Kind)
	if !ok {
		return
	}
	info := k.Info()
	for i := range info.Indexes {
		values, err := indexValues(r.Spec, &info.Indexes[i])
		if err != nil {
			continue
		}
		for _, v := range values {
			key := overlayKey{r.Kind, info.Indexes[i].Name, v}
			o.byValue[key] = set(o.byValue[key])
		}
	}
}

// candidates returns the planned resources a query can match: those with
// every index value it asks for, or else every one of its kind.
func (o *Overlay) candidates(info *KindInfo, q Query) []*Resource {
	ids := o.byKind[q.Kind]
	var sets []map[ID]bool
	for name, value := range q.Index {
		if ix := findIndex(info, name); ix != nil && ix.Fold {
			value = strings.ToLower(value)
		}
		sets = append(sets, o.byValue[overlayKey{q.Kind, name, value}])
	}
	if len(sets) > 0 {
		slices.SortFunc(sets, func(a, b map[ID]bool) int { return len(a) - len(b) })
		ids = sets[0]
	}
	out := make([]*Resource, 0, len(ids))
	for id := range ids {
		if slices.ContainsFunc(sets, func(m map[ID]bool) bool { return !m[id] }) {
			continue
		}
		out = append(out, o.items[id])
	}
	return out
}

// Planned reports whether a resource has a planned state in the overlay.
func (o *Overlay) Planned(id ID) bool {
	_, ok := o.items[id]
	return ok
}

// Get implements Reader.
func (o *Overlay) Get(ctx context.Context, id ID) (*Resource, error) {
	if r, ok := o.items[id]; ok {
		return r.Clone(), nil
	}
	return o.base.Get(ctx, id)
}

// List implements Reader. Planned resources replace their stored versions
// and new ones are merged in where the query's order puts them, so pages and
// cursors work as they do on the base.
func (o *Overlay) List(ctx context.Context, q Query) (*Page, error) {
	page, err := o.base.List(ctx, q)
	if err != nil || len(o.items) == 0 {
		return page, err
	}
	info, s, err := checkQuery(o.kinds, q)
	if err != nil {
		return nil, err
	}
	var after *position
	if q.Cursor != "" {
		p, err := s.decode(q.Cursor)
		if err != nil {
			return nil, err
		}
		after = &p
	}
	// When the base has more pages, planned resources sorting after its last
	// item belong to those pages.
	var last *position
	if page.Next != "" && len(page.Items) > 0 {
		p := s.positionOf(info, page.Items[len(page.Items)-1])
		last = &p
	}
	merged := make([]*Resource, 0, len(page.Items)+len(o.items))
	for _, r := range page.Items {
		if _, planned := o.items[r.ID]; !planned {
			merged = append(merged, r)
		}
	}
	for _, r := range o.candidates(info, q) {
		p := s.positionOf(info, r)
		if (after != nil && !s.before(*after, p)) || (last != nil && s.before(*last, p)) || !queryMatches(info, r, q) {
			continue
		}
		merged = append(merged, r)
	}
	// The cursor has been applied already.
	q.Cursor = ""
	out, err := pageOf(info, s, merged, q)
	if err != nil {
		return nil, err
	}
	if out.Next == "" {
		out.Next = page.Next
	}
	return out, nil
}
