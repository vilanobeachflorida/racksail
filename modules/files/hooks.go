package files

import (
	"context"
	"encoding/json"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// hookOwner owns the module's hooks.
const hookOwner = "module:files"

// Hooks implements modules.HookProvider: the account's plan decides
// whether it gets shell access and SSH keys; an account the hosting module
// holds back loses its open sessions and its logins lock; and the shells
// that list someone follow their keys and grants.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	if svc != nil && svc.Hooks != nil {
		declareConfig(svc.Hooks.Registry)
	}
	var regs []hooks.Registration
	for _, kind := range []string{kindShell, kindSFTPUser} {
		for _, op := range []string{"create", "update"} {
			regs = append(regs, hooks.Registration{
				Point: hooks.KindPoint(kind, op, changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
				Failure: hooks.Block, Deadline: 5 * time.Second, OnValidate: m.checkPlan,
			})
		}
	}
	// The hosting module's customers and the panel's users are kinds of
	// their own, whose points are there whenever their packages are,
	// whichever modules are on.
	declared := func(p hooks.Point) bool {
		return svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil && len(svc.Hooks.Registry.Matching(p)) > 0
	}
	if p := hooks.Point("hosting.customer.*.applied"); declared(p) {
		regs = append(regs, hooks.Registration{Point: p, Kind: hooks.Observe, Owner: hookOwner, OnObserve: m.customerChanged})
	}
	if p := hooks.Point("core.user.*.applied"); declared(p) {
		regs = append(regs, hooks.Registration{
			Point: p, Kind: hooks.Observe, Owner: hookOwner,
			OnObserve: func(ctx context.Context, c *hooks.Context) {
				for _, i := range c.Changes {
					m.requeuePerson(ctx, c.ChangeSet.Changes[i].ID)
				}
			},
		})
	}
	return regs
}

// checkPlan refuses a change that turns on what the account's plan leaves
// out: shell access, which a new shell is, and SSH keys, which a shell's
// SSH sign-ins and an SFTP user's keys are. A change is held only to what
// it turns on, so what an account had before it moved to a smaller plan
// keeps working until someone turns it off. Without the hosting module, or
// for an account without hosting, no plan holds anything back.
func (m *Module) checkPlan(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op == changeset.OpDelete || ch.Scope.Level != store.ScopeAccount || len(ch.After) == 0 {
		return nil
	}
	plans, err := capabilities.Plans.Get(m.caps())
	if err != nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	turnsOn, err := planUses(ch.Kind, ch.Op, ch.Before, ch.After)
	if err != nil || len(turnsOn) == 0 {
		return err
	}
	plan, has, err := plans.Plan(ctx, rd, ch.Scope.ID)
	if err != nil || !has {
		return err
	}
	var refusals []*i18n.Error
	var fields []i18n.FieldError
	for _, u := range turnsOn {
		allowed := plan.Has(u.feature)
		if u.feature == capabilities.PlanShell {
			allowed = plan.Shell
		}
		if !allowed {
			e := plan.NotInPlan(u.feature)
			refusals = append(refusals, e)
			fields = append(fields, e.At(u.path))
		}
	}
	if len(refusals) == 0 {
		return nil
	}
	first := refusals[0]
	first.Fields = fields
	return first
}

// planUse is what a plan decides that a change asks for, and where.
type planUse struct {
	feature, path string
}

// planUses lists what a change of the module's kinds turns on that a plan
// decides: what the new settings use and the old ones didn't.
func planUses(kind string, op changeset.Op, before, after json.RawMessage) ([]planUse, error) {
	switch kind {
	case kindShell:
		var a, b ShellSpec
		if err := decodeSpecs(before, after, &b, &a); err != nil {
			return nil, err
		}
		var out []planUse
		if op == changeset.OpCreate {
			out = append(out, planUse{capabilities.PlanShell, "spec"})
		}
		if a.SSH && (op == changeset.OpCreate || !b.SSH) {
			out = append(out, planUse{capabilities.FeatureSSHKeys, "spec.ssh"})
		}
		return out, nil
	case kindSFTPUser:
		var a, b SFTPUserSpec
		if err := decodeSpecs(before, after, &b, &a); err != nil {
			return nil, err
		}
		if len(a.SSHKeys) > 0 && (op == changeset.OpCreate || len(b.SSHKeys) == 0) {
			return []planUse{{capabilities.FeatureSSHKeys, "spec.sshKeys"}}, nil
		}
	}
	return nil, nil
}

func decodeSpecs(before, after json.RawMessage, b, a any) error {
	if err := json.Unmarshal(after, a); err != nil {
		return err
	}
	if len(before) > 0 {
		return json.Unmarshal(before, b)
	}
	return nil
}

// customerChanged follows the hosting module's customers: an account it
// now holds back loses what it has open and its logins lock, and one it
// lets back in gets them back.
func (m *Module) customerChanged(ctx context.Context, c *hooks.Context) {
	s, err := capabilities.Suspensions.Get(m.caps())
	if err != nil {
		return
	}
	svc := m.services()
	if svc == nil {
		return
	}
	seen := map[store.ID]bool{}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if ch.Scope.Level != store.ScopeAccount || seen[ch.Scope.ID] {
			continue
		}
		seen[ch.Scope.ID] = true
		held, ok, err := s.Suspension(ctx, svc.Store, ch.Scope.ID)
		if err != nil {
			continue
		}
		if ok {
			m.held(ctx, ch.Scope.ID, held.State)
			continue
		}
		m.requeueAccount(ctx, ch.Scope.ID, "the account is back")
	}
}
