package addontest

import (
	"encoding/json"
	"slices"
	"strings"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// grants are what an add-on's manifest lets it read and change, held as
// the panel holds them.
type grants struct{ perms addon.Permissions }

// scope returns the scope of a kind in a list of scopes.
func scope(list []addon.DataScope, kind string) (addon.DataScope, bool) {
	for _, s := range list {
		if s.Kind == kind {
			return s, true
		}
	}
	return addon.DataScope{}, false
}

func whole(s addon.DataScope) bool {
	return len(s.Fields) == 0 && !s.Labels && !s.Delete && len(s.Actions) == 0
}

// canRead returns the fields of a kind the add-on may read, nil for all of
// them, and whether it may read the kind at all. What it may change, it may
// read.
func (g grants) canRead(kind string) ([]string, bool) {
	r, readOK := scope(g.perms.Read, kind)
	w, writeOK := scope(g.perms.Write, kind)
	switch {
	case !readOK && !writeOK:
		return nil, false
	case readOK && whole(r) || writeOK && whole(w):
		return nil, true
	}
	return append(append([]string{}, r.Fields...), w.Fields...), true
}

func (g grants) canReadLabels(kind string) bool {
	r, readOK := scope(g.perms.Read, kind)
	w, writeOK := scope(g.perms.Write, kind)
	return readOK && (whole(r) || r.Labels) || writeOK && (whole(w) || w.Labels)
}

// canWrite returns the fields of a kind the add-on may change, nil for all
// of them, and whether it may change the kind at all.
func (g grants) canWrite(kind string) (addon.DataScope, bool) {
	return scope(g.perms.Write, kind)
}

// pathAllowed reports whether a dotted path lies within one of fields.
func pathAllowed(p string, fields []string) bool {
	if fields == nil {
		return true
	}
	for _, f := range fields {
		if p == f || strings.HasPrefix(p, f+".") || strings.HasPrefix(p, f+"[") {
			return true
		}
	}
	return false
}

// project leaves only the fields of a spec the add-on may read.
func project(raw json.RawMessage, fields []string) json.RawMessage {
	if fields == nil || len(raw) == 0 {
		return raw
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := map[string]any{}
	for _, f := range fields {
		copyPath(doc, out, strings.Split(f, "."))
	}
	b, _ := json.Marshal(out)
	return b
}

func copyPath(from, to map[string]any, parts []string) {
	v, ok := from[parts[0]]
	if !ok {
		return
	}
	if len(parts) == 1 {
		to[parts[0]] = v
		return
	}
	sub, ok := v.(map[string]any)
	if !ok {
		return
	}
	next, _ := to[parts[0]].(map[string]any)
	if next == nil {
		next = map[string]any{}
		to[parts[0]] = next
	}
	copyPath(sub, next, parts[1:])
}

// filter leaves a change what the add-on may see of it.
func (g grants) filter(ch addon.ResourceChange) addon.ResourceChange {
	fields, ok := g.canRead(ch.Kind)
	if !ok {
		return addon.ResourceChange{Op: ch.Op, Kind: ch.Kind, ID: ch.ID, Scope: ch.Scope, Server: ch.Server, Action: ch.Action, Revision: ch.Revision, Source: ch.Source, State: ch.State}
	}
	ch.Before, ch.After = project(ch.Before, fields), project(ch.After, fields)
	ch.Input, ch.Output = nil, nil
	if fields != nil {
		var kept []addon.FieldDiff
		for _, d := range ch.Diff {
			if pathAllowed(d.Path, fields) {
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

// changedFields lists the top-level fields whose values differ between two
// specs.
func changedFields(before, after json.RawMessage) []string {
	var a, b map[string]any
	json.Unmarshal(before, &a)
	json.Unmarshal(after, &b)
	var out []string
	for k, v := range b {
		if !jsonEqual(a[k], v) {
			out = append(out, k)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func jsonEqual(x, y any) bool {
	a, _ := json.Marshal(x)
	b, _ := json.Marshal(y)
	return string(a) == string(b)
}

// fieldWritable reports whether a top-level field may be changed under a
// write scope.
func fieldWritable(s addon.DataScope, field string) bool {
	if len(s.Fields) == 0 && whole(s) {
		return true
	}
	for _, f := range s.Fields {
		root, _, _ := strings.Cut(f, ".")
		if root == field {
			return true
		}
	}
	return false
}
