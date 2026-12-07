package hooks

import (
	"context"
	"net/http"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ErrReservedLabel refuses a change from outside the panel's own code that
// sets, changes or removes one of the labels Racksail sets itself.
var ErrReservedLabel = i18n.Define("hooks.reserved_label", http.StatusForbidden,
	"Labels under racksail.com/ are set by Racksail itself, so a change can't set, change or remove {labels}. Leave them as they are.")

// FromPanel reports whether a change comes from the panel's own code: one a
// request asked for that the panel's code built, rather than one from
// outside it (store.OutsideChanges), or one a module's or the core's own
// hook added. Changes people, API tokens, add-ons and workflows' steps ask
// for, and those add-ons' and rules' hooks add, don't.
func FromPanel(ctx context.Context, c *changeset.ResourceChange) bool {
	if c == nil {
		return false
	}
	switch c.Source.Type {
	case changeset.RequestSource.Type:
		return !store.OutsideChanges(ctx)
	case OwnerModule, OwnerCore:
		return true
	}
	return false
}

// ReservedLabelHooks are the core's validate hooks that keep the labels
// Racksail sets itself (store.ReservedLabelPrefix) out of reach of what
// isn't the panel's own code. A person can't label a record of their zone
// as another account's site's, for that site's release to delete, nor an
// add-on's hook move what a recipe installed into another installation.
// Changes that leave those labels as they are pass, so an edit that sends
// a resource's labels back, reserved ones included, goes through.
func ReservedLabelHooks() []Registration {
	check := func(ctx context.Context, c *Context) error {
		ch := c.Change
		if ch == nil || FromPanel(ctx, ch) {
			return nil
		}
		before := ch.LabelsBefore
		if ch.Op == changeset.OpCreate {
			before = nil
		}
		if changed := store.ReservedLabelsChanged(before, ch.Labels); len(changed) > 0 {
			return ErrReservedLabel.New("labels", strings.Join(changed, ", "))
		}
		return nil
	}
	var out []Registration
	for _, op := range []changeset.Op{changeset.OpCreate, changeset.OpUpdate} {
		out = append(out, Registration{
			Point: Point("*.*." + string(op) + ".validate"), Kind: Validate, Owner: "core:labels", Label: "Racksail",
			Security: true, Failure: Block, OnValidate: check,
		})
	}
	return out
}
