package addon

import (
	"encoding/json"
	"fmt"
	"time"
)

// Hook declares a hook as the add-on registers it: where it attaches and,
// for hooks the panel waits for, how long it may take and what a failure
// does to the change.
type Hook struct {
	// Point is where the hook attaches, such as web.site.deploy.validate.
	// In validate, modify and observe hooks, * stands for one part of the
	// name: web.site.*.validate.
	Point string
	// Priority orders the point's hooks, lower first.
	Priority int
	// Deadline is how long the panel waits for an answer; two seconds when
	// zero, ten at most.
	Deadline time.Duration
	// Failure is FailureAllow or FailureBlock; allow when empty, except for
	// security validate hooks, which block.
	Failure string
	// Security marks a validate hook as a security policy.
	Security bool
}

func (h Hook) decl(kind string) HookDecl {
	return HookDecl{Point: h.Point, Kind: kind, Priority: h.Priority, Deadline: formatDeadline(h.Deadline), FailureMode: h.Failure, Security: h.Security}
}

// Call is what every hook call carries.
type Call struct {
	// Point is the point the hook runs at, such as web.site.deploy.validate,
	// even when the hook was registered with a pattern.
	Point string
	// Actor is who makes the change, and through what.
	Actor *Actor
	// ChangeSet is the change set at points of the change pipeline, with
	// only what the add-on may read of each change.
	ChangeSet *ChangeSet
	// Data is what happened, at lifecycle and identity points such as
	// core.boot or backups.run.after.
	Data json.RawMessage
}

// DecodeData decodes what happened, at points outside the change pipeline,
// into v.
func (c *Call) DecodeData(v any) error {
	if len(c.Data) == 0 {
		return fmt.Errorf("the call to %s carries no data", c.Point)
	}
	return json.Unmarshal(c.Data, v)
}

// ValidateCall is a call to a validate hook: allow or refuse one change.
type ValidateCall struct {
	Call
	// Change is the change to decide on; nil at points outside the change
	// pipeline, such as auth.login.validate, which describe what is
	// checked in Data.
	Change *ResourceChange
}

// After decodes the change's settings after the change into v, as far as
// the add-on may read them.
func (c *ValidateCall) After(v any) error { return decodeSpec(c.Change, true, v) }

// Before decodes the change's settings before the change into v.
func (c *ValidateCall) Before(v any) error { return decodeSpec(c.Change, false, v) }

func decodeSpec(ch *ResourceChange, after bool, v any) error {
	if ch == nil {
		return fmt.Errorf("the call is about no change")
	}
	raw := ch.Before
	if after {
		raw = ch.After
	}
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	return json.Unmarshal(raw, v)
}

// ModifyCall is a call to a modify hook: add to or change the change set
// before it is previewed.
type ModifyCall struct {
	Call
	// Changes are the indexes in ChangeSet.Changes of the changes the point
	// is about, the only ones whose settings the hook may change.
	Changes []int
	sent    int
}

// Each calls fn with every change the point is about, in order, stopping at
// the first error.
func (c *ModifyCall) Each(fn func(ch *ResourceChange) error) error {
	for _, i := range c.Changes {
		if i < 0 || i >= len(c.ChangeSet.Changes) {
			return fmt.Errorf("the call names change %d of %d", i, len(c.ChangeSet.Changes))
		}
		if err := fn(&c.ChangeSet.Changes[i]); err != nil {
			return err
		}
	}
	return nil
}

// SetAfter replaces the settings a change makes with v. The panel only
// takes the fields the add-on may write, and refuses new settings for a
// resource being deleted.
func SetAfter(ch *ResourceChange, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ch.After = raw
	return nil
}

// Add adds a change to the change set, which the preview labels as the
// add-on's. An update or delete names the resource it is about; an
// update's settings are the resource as the add-on reads it, with its
// changes. The panel checks each against what the add-on may write.
func (c *ModifyCall) Add(ch ResourceChange) {
	if ch.Source.Type == "" {
		ch.Source = Source{Type: "addon"}
	}
	c.ChangeSet.Changes = append(c.ChangeSet.Changes, ch)
}

// AddEffect adds an effect to the change set, such as a call the add-on
// makes to an outside service once the change is applied, for the preview.
func (c *ModifyCall) AddEffect(e Effect) {
	c.ChangeSet.Effects = append(c.ChangeSet.Effects, e)
}

// ObserveCall is a call to an observe hook: something happened. The
// add-on answers at once and the hook runs in the background, so a slow
// reaction never counts as a failure.
type ObserveCall struct {
	Call
	// Changes are the indexes in ChangeSet.Changes of the changes the point
	// is about.
	Changes []int
}

// About returns the changes the point is about.
func (c *ObserveCall) About() []ResourceChange {
	if c.ChangeSet == nil {
		return nil
	}
	out := make([]ResourceChange, 0, len(c.Changes))
	for _, i := range c.Changes {
		if i >= 0 && i < len(c.ChangeSet.Changes) {
			out = append(out, c.ChangeSet.Changes[i])
		}
	}
	return out
}

// SystemCall is a call to a system hook: patch a service's generated
// configuration. The hook changes Config in place; the panel checks the
// result with the service's own configuration check before it's written.
type SystemCall struct {
	Point   string
	Service string
	Config  map[string]any
}
