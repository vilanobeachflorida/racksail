package addontest

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// access is what the scopes naming a kind allow, added up as the panel
// adds them up.
type access struct {
	granted, whole bool
	fields         []string
	labels, delete bool
	actions        []string
}

func accessOf(scopes []addon.DataScope, kind string) access {
	var a access
	for _, s := range scopes {
		if s.Kind != kind {
			continue
		}
		a.granted = true
		if len(s.Fields) == 0 && !s.Labels && !s.Delete && len(s.Actions) == 0 {
			a.whole = true
			continue
		}
		a.fields = append(a.fields, s.Fields...)
		a.labels = a.labels || s.Labels
		a.delete = a.delete || s.Delete
		for _, act := range s.Actions {
			if !slices.Contains(a.actions, act) {
				a.actions = append(a.actions, act)
			}
		}
	}
	return a
}

// allowedFields returns the fields an access allows, nil meaning every one
// and an empty list none.
func (a access) allowedFields() []string {
	if a.whole {
		return nil
	}
	return append([]string{}, a.fields...)
}

func (a access) action(name string) bool { return a.whole || slices.Contains(a.actions, name) }
func (a access) deleting() bool          { return a.whole || a.delete }
func (a access) relabeling() bool        { return a.whole || a.labels }

// grants are what an add-on's manifest lets it read and change, held as
// the panel holds approved permissions.
type grants struct{ perms addon.Permissions }

func (g grants) writes(kind string) access { return accessOf(g.perms.Write, kind) }

// canRead returns the fields of a kind the add-on may read, nil for every
// one, and whether it may read the kind at all. What it may change, it may
// read.
func (g grants) canRead(kind string) ([]string, bool) {
	w, r := accessOf(g.perms.Write, kind), accessOf(g.perms.Read, kind)
	if w.whole || r.whole {
		return nil, true
	}
	return append(r.allowedFields(), w.fields...), r.granted || w.granted
}

// canWrite returns the fields of a kind the add-on may change, nil for
// every one, and whether it may change the kind at all.
func (g grants) canWrite(kind string) ([]string, bool) {
	a := g.writes(kind)
	return a.allowedFields(), a.granted
}

func (g grants) canReadLabels(kind string) bool {
	return accessOf(g.perms.Write, kind).relabeling() || accessOf(g.perms.Read, kind).relabeling()
}

// permits reports whether the add-on's token carries the permission for an
// operation on a kind, which the panel checks before anything else: create
// and update take fields to write, or labels for an update; delete and
// actions take scopes that name them.
func (g grants) permits(op, kind, action string) bool {
	a := g.writes(kind)
	switch op {
	case addon.OpCreate:
		return a.whole || len(a.fields) > 0
	case addon.OpUpdate:
		return a.whole || len(a.fields) > 0 || a.labels
	case addon.OpDelete:
		return a.deleting()
	}
	return a.action(action)
}

// PathAllowed reports whether a diff's path lies within fields, as the
// panel decides what an add-on may read and write; nil fields allow every
// path.
func PathAllowed(path string, fields []string) bool {
	if fields == nil {
		return true
	}
	for _, f := range fields {
		if path == f || strings.HasPrefix(path, f+".") || strings.HasPrefix(path, f+"[") {
			return true
		}
	}
	return false
}

// project keeps the fields of a document that fields name, by their dotted
// paths; nil fields keeps everything.
func project(doc json.RawMessage, fields []string) json.RawMessage {
	if fields == nil || len(doc) == 0 {
		return doc
	}
	var m map[string]any
	if json.Unmarshal(doc, &m) != nil {
		return nil
	}
	out := map[string]any{}
	for _, f := range fields {
		parts := strings.Split(f, ".")
		var cur any = m
		for _, p := range parts {
			obj, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = obj[p]
		}
		if cur == nil {
			continue
		}
		dst := out
		for _, p := range parts[:len(parts)-1] {
			next, ok := dst[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				dst[p] = next
			}
			dst = next
		}
		dst[parts[len(parts)-1]] = cur
	}
	raw, _ := json.Marshal(out)
	return raw
}

// filter leaves a change what the add-on may see of it: of a kind it may
// read, the fields it may read and the labels when it may see them; of any
// other kind, only what happens to which resource.
func (g grants) filter(ch addon.ResourceChange) addon.ResourceChange {
	fields, ok := g.canRead(ch.Kind)
	if !ok {
		ch.Before, ch.After, ch.Input, ch.Output, ch.Diff, ch.Steps, ch.Checks = nil, nil, nil, nil, nil, nil, nil
		ch.Labels, ch.LabelsBefore = nil, nil
		return ch
	}
	ch.Before, ch.After = project(ch.Before, fields), project(ch.After, fields)
	ch.Input, ch.Output = nil, nil
	if fields != nil {
		var kept []addon.FieldDiff
		for _, d := range ch.Diff {
			if PathAllowed(d.Path, fields) {
				kept = append(kept, d)
			}
		}
		ch.Diff = kept
	}
	if !g.canReadLabels(ch.Kind) {
		ch.Labels, ch.LabelsBefore = nil, nil
	}
	ch.Steps, ch.Checks = nil, nil
	return ch
}

// filterSet returns the copy of a change set the add-on is sent, with who
// acted but not where from.
func (g grants) filterSet(cs *addon.ChangeSet) *addon.ChangeSet {
	out := cloneSet(cs)
	if cs.Actor != nil {
		out.Actor = &addon.Actor{Type: cs.Actor.Type, ID: cs.Actor.ID, Name: cs.Actor.Name, User: cs.Actor.User, Source: cs.Actor.Source}
	}
	for i, ch := range out.Changes {
		out.Changes[i] = g.filter(ch)
	}
	return out
}

func cloneSet(cs *addon.ChangeSet) *addon.ChangeSet {
	raw, _ := json.Marshal(cs)
	var out addon.ChangeSet
	json.Unmarshal(raw, &out)
	return &out
}

var identPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// Diff returns how after differs from before, field by field, as the
// panel's change sets say it: paths with dots and indexes, such as
// domains[0] or labels["racksail.com/owner"], and whether each field was
// added, removed or replaced. A field added or removed whole is one diff.
func Diff(before, after json.RawMessage) ([]addon.FieldDiff, error) {
	var a, b any
	if len(before) > 0 {
		if err := json.Unmarshal(before, &a); err != nil {
			return nil, fmt.Errorf("decoding the old value: %w", err)
		}
	}
	if len(after) > 0 {
		if err := json.Unmarshal(after, &b); err != nil {
			return nil, fmt.Errorf("decoding the new value: %w", err)
		}
	}
	if _, ok := b.(map[string]any); ok && a == nil {
		a = map[string]any{}
	}
	if _, ok := a.(map[string]any); ok && b == nil {
		b = map[string]any{}
	}
	var out []addon.FieldDiff
	diffValue("", a, b, &out)
	return out, nil
}

func diffValue(path string, a, b any, out *[]addon.FieldDiff) {
	switch {
	case a == nil && b == nil:
		return
	case a == nil:
		*out = append(*out, addon.FieldDiff{Path: path, Op: "add", After: rawJSON(b)})
		return
	case b == nil:
		*out = append(*out, addon.FieldDiff{Path: path, Op: "remove", Before: rawJSON(a)})
		return
	}
	am, aIsMap := a.(map[string]any)
	bm, bIsMap := b.(map[string]any)
	if aIsMap && bIsMap {
		keys := slices.Sorted(maps.Keys(am))
		for k := range bm {
			if _, ok := am[k]; !ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			diffValue(joinPath(path, k), am[k], bm[k], out)
		}
		return
	}
	as, aIsSlice := a.([]any)
	bs, bIsSlice := b.([]any)
	if aIsSlice && bIsSlice {
		for i := range max(len(as), len(bs)) {
			var x, y any
			if i < len(as) {
				x = as[i]
			}
			if i < len(bs) {
				y = bs[i]
			}
			diffValue(path+"["+strconv.Itoa(i)+"]", x, y, out)
		}
		return
	}
	if !reflect.DeepEqual(a, b) {
		*out = append(*out, addon.FieldDiff{Path: path, Op: "replace", Before: rawJSON(a), After: rawJSON(b)})
	}
}

func joinPath(path, key string) string {
	if !identPattern.MatchString(key) {
		return path + "[" + strconv.Quote(key) + "]"
	}
	if path == "" {
		return key
	}
	return path + "." + key
}

func rawJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return string(a) == string(b)
	}
	return reflect.DeepEqual(x, y)
}

// applyDiffs takes the fields an add-on changed from its answer into the
// full spec, as the panel does: each changed path must lie within a field
// it may write, and that whole field is taken over.
func applyDiffs(full, returned json.RawMessage, diffs []addon.FieldDiff, fields []string) (json.RawMessage, error) {
	var doc, answer map[string]any
	if len(full) > 0 {
		if err := json.Unmarshal(full, &doc); err != nil {
			return nil, err
		}
	}
	if doc == nil {
		doc = map[string]any{}
	}
	if err := json.Unmarshal(returned, &answer); err != nil {
		return nil, fmt.Errorf("the add-on's spec isn't a JSON object: %w", err)
	}
	var roots []string
	for _, d := range diffs {
		root := ""
		if fields == nil {
			root = d.Path
			if i := strings.IndexAny(root, ".["); i >= 0 {
				root = root[:i]
			}
		} else {
			for _, f := range fields {
				if PathAllowed(d.Path, []string{f}) {
					root = f
					break
				}
			}
		}
		if root == "" {
			return nil, fmt.Errorf("the add-on changed %s, which it may not change", d.Path)
		}
		if !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	for _, root := range roots {
		value, present := lookupPath(answer, root)
		writePath(doc, root, value, present)
	}
	return json.Marshal(doc)
}

func lookupPath(doc map[string]any, path string) (any, bool) {
	var cur any = doc
	for _, p := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[p]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func writePath(doc map[string]any, path string, value any, present bool) {
	parts := strings.Split(path, ".")
	cur := doc
	for _, p := range parts[:len(parts)-1] {
		next, ok := cur[p].(map[string]any)
		if !ok {
			if !present {
				return
			}
			next = map[string]any{}
			cur[p] = next
		}
		cur = next
	}
	last := parts[len(parts)-1]
	if !present {
		delete(cur, last)
		return
	}
	cur[last] = value
}

// withDefaults fills in what a kind fills in by itself for the fields a
// spec leaves out.
func withDefaults(spec, defaults json.RawMessage) json.RawMessage {
	if len(defaults) == 0 {
		return spec
	}
	var s, d map[string]any
	json.Unmarshal(spec, &s)
	json.Unmarshal(defaults, &d)
	if s == nil {
		s = map[string]any{}
	}
	fillDefaults(s, d)
	out, _ := json.Marshal(s)
	return out
}

func fillDefaults(spec, defaults map[string]any) {
	for k, v := range defaults {
		have, ok := spec[k]
		if !ok || have == nil {
			spec[k] = v
			continue
		}
		hm, isMap := have.(map[string]any)
		dm, defaultMap := v.(map[string]any)
		if isMap && defaultMap {
			fillDefaults(hm, dm)
		}
	}
}

// relabels reports whether a change sets labels the resource didn't have.
func relabels(c addon.ResourceChange) bool {
	switch c.Op {
	case addon.OpCreate:
		return len(c.Labels) > 0
	case addon.OpUpdate, addon.OpAction:
		return !maps.Equal(c.Labels, c.LabelsBefore)
	}
	return false
}
