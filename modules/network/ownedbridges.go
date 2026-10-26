package network

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Behind NAT and on an isolated bridge, whatever attaches reaches whatever
// else does, so such a bridge is shared only by what belongs to the same
// owner: one account's VMs and containers, or the server's own. A bridge on
// the local network bridges one of the server's interfaces, which everything
// on it shares anyway.

// sharesBridge reports whether an owner may join a NAT or isolated bridge
// with what is attached already: everything on it belongs where the owner
// does, and a bridge for an account's or a reseller's resources is one
// Racksail made for them, never one an admin made for the server's.
func sharesBridge(ctx context.Context, rd store.Reader, b *store.Object[BridgeSpec, BridgeStatus], owner capabilities.Owner) (bool, error) {
	if (owner.Scope.Level == store.ScopeAccount || owner.Scope.Level == store.ScopeReseller) && !b.Spec.Auto {
		return false, nil
	}
	for _, u := range b.Spec.Users {
		if u == owner.ID {
			continue
		}
		info, ok, err := ownerOf(ctx, rd, u)
		switch {
		case err != nil:
			return false, err
		case !ok:
			// What is gone isn't attached any more; the module takes it off.
			continue
		case info.Scope != owner.Scope:
			return false, nil
		}
	}
	return true, nil
}

// checkOwnersBridge holds a bridge change that stands only as made for what
// joins it, by someone who can't change the server's bridges themselves, to
// a bridge that what joins may share: a NAT or isolated bridge Racksail made
// for what belongs where it does. A bridge on the local network is shared by
// design.
func (m *Module) checkOwnersBridge(ctx context.Context, c *hooks.Context) error {
	change := c.Change
	svc := m.services()
	if change == nil || change.Kind != Bridge.Name() || change.Op == changeset.OpDelete || svc == nil || svc.Authorizer == nil || c.Actor == nil {
		return nil
	}
	perm := auth.Permission(Bridge.Name() + "." + string(change.Op))
	if svc.Authorizer.Authorize(ctx, c.Actor, perm, auth.Target{Scope: store.ServerScope(), Object: change.ID}) == nil {
		return nil
	}
	var before, after BridgeSpec
	if err := json.Unmarshal(change.After, &after); err != nil {
		return nil
	}
	if len(change.Before) > 0 {
		_ = json.Unmarshal(change.Before, &before)
	}
	if after.Mode == capabilities.BridgeLAN {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	for i, u := range after.Users {
		if slices.Contains(before.Users, u) {
			continue
		}
		info, known, err := ownerOf(ctx, rd, u)
		if err != nil {
			return err
		}
		b := &store.Object[BridgeSpec, BridgeStatus]{Spec: after}
		b.Spec.Users = slices.DeleteFunc(slices.Clone(after.Users), func(id store.ID) bool { return id == u })
		same := known
		if known {
			if same, err = sharesBridge(ctx, rd, b, capabilities.Owner{ID: u, Scope: info.Scope}); err != nil {
				return err
			}
		}
		if !same {
			return i18n.Invalid(ErrOwnerBridge.New("bridge", after.Name, "owner", string(u)).At("spec.users[" + strconv.Itoa(i) + "]"))
		}
	}
	return nil
}
