package containers

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An account's hosting plan, which the hosting module says through
// hosting.plans, decides whether the account runs container images at all.
// A change is held only to what it turns on: making an app or a stack, or
// starting one that was stopped. What runs from before the account moved
// to a smaller plan keeps running, and its settings can still change,
// until someone stops it. Without the hosting module, or for an account
// without hosting, no plan holds an app back.

// running is what of an app's or a stack's settings says whether it runs.
type running struct {
	Stopped bool `json:"stopped"`
}

// startsContainers reports whether a change has an app or a stack run
// containers it didn't, and the field that asks for it: making one, which
// pulls its images, or starting it again once it was stopped.
func startsContainers(ch *changeset.ResourceChange) (string, bool, error) {
	if ch.Op == changeset.OpCreate {
		if ch.Kind == StackKind.Name() {
			return "spec.compose", true, nil
		}
		return "spec.image", true, nil
	}
	var before, after running
	if err := json.Unmarshal(ch.After, &after); err != nil {
		return "", false, err
	}
	if len(ch.Before) > 0 {
		if err := json.Unmarshal(ch.Before, &before); err != nil {
			return "", false, err
		}
	}
	return "spec.stopped", before.Stopped && !after.Stopped, nil
}

// checkPlan refuses a change that has an account's app or stack run
// containers when the account's plan doesn't include container images.
func (m *Module) checkPlan(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op == changeset.OpDelete || ch.Scope.Level != store.ScopeAccount || len(ch.After) == 0 {
		return nil
	}
	path, starts, err := startsContainers(ch)
	if err != nil || !starts {
		return err
	}
	svc := m.services()
	if svc == nil {
		return nil
	}
	plans, err := capabilities.Plans.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	plan, has, err := plans.Plan(ctx, rd, ch.Scope.ID)
	if err != nil || !has || plan.Has(capabilities.FeatureContainers) {
		return err
	}
	refusal := plan.NotInPlan(capabilities.FeatureContainers)
	return refusal.WithFields(refusal.At(path))
}
