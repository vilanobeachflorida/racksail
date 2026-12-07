package store

import (
	"context"
	"maps"
	"slices"
	"strings"
)

// ReservedLabelPrefix is the namespace of the labels Racksail sets itself
// (decision D7): racksail.com/owner on what a capability makes for a
// resource, which releasing the resource finds by it, racksail.com/recipe
// and racksail.com/installation on what a recipe installed, and the like.
// What relies on them must be able to trust them, so changes from outside
// the panel's own code, those people, API tokens and add-ons send, can't
// set, change or remove them; validation refuses such changes.
const ReservedLabelPrefix = "racksail.com/"

// ReservedLabel reports whether a label key is one Racksail sets itself.
func ReservedLabel(key string) bool { return strings.HasPrefix(key, ReservedLabelPrefix) }

// ReservedLabelsChanged lists, sorted, the reserved labels a change from
// before to after sets, changes or removes.
func ReservedLabelsChanged(before, after map[string]string) []string {
	var out []string
	for k, v := range after {
		if ReservedLabel(k) {
			if was, ok := before[k]; !ok || was != v {
				out = append(out, k)
			}
		}
	}
	for k := range before {
		if _, kept := after[k]; ReservedLabel(k) && !kept {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// UnreservedLabels returns labels without the reserved ones, as a copy: what
// an importer may take over from an archive, whose reserved labels were
// set on another server and name its resources.
func UnreservedLabels(labels map[string]string) map[string]string {
	out := maps.Clone(labels)
	maps.DeleteFunc(out, func(k, _ string) bool { return ReservedLabel(k) })
	return out
}

type outsideKey struct{}

// WithOutsideChanges marks ctx as the context of a request whose changes
// come from outside the panel's own code, as the API's operations that take
// changes in their body receive them from people, API tokens and add-ons,
// and as workflows' action steps make the changes their authors wrote.
// Validation holds the changes such a request asks for to what those may
// set: never a reserved label, nor resources only modules make. What
// modules' hooks add to the request is the panel's own, and isn't held to
// it.
func WithOutsideChanges(ctx context.Context) context.Context {
	return context.WithValue(ctx, outsideKey{}, true)
}

// OutsideChanges reports whether ctx is that of a request whose changes
// come from outside the panel's own code (WithOutsideChanges).
func OutsideChanges(ctx context.Context) bool {
	v, _ := ctx.Value(outsideKey{}).(bool)
	return v
}
