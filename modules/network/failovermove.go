package network

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The cluster module moves failover addresses between its servers through
// network.addresses rather than through this module's kinds, so a change
// to how an address keeps its provider stays here.

var _ capabilities.AddressFailover = (*addressAllocation)(nil)

// failoverAddress returns a failover address, refusing one no provider
// routes.
func failoverAddress(ctx context.Context, rd store.Reader, address store.ID) (*store.Object[AddressSpec, AddressStatus], error) {
	a, err := Address.Get(ctx, rd, address)
	if err != nil {
		return nil, err
	}
	if a.Deleted() || a.Spec.Failover == nil {
		return nil, ErrNotFailover.New("address", a.Spec.Address)
	}
	return a, nil
}

// FailoverProvider implements capabilities.AddressFailover.
func (a *addressAllocation) FailoverProvider(ctx context.Context, rd store.Reader, address store.ID) (store.ID, bool, error) {
	addr, err := Address.Get(ctx, rd, address)
	if err != nil {
		return "", false, err
	}
	if addr.Deleted() || addr.Spec.Failover == nil {
		return "", false, nil
	}
	return addr.Spec.Failover.Provider, true, nil
}

// Route implements capabilities.AddressFailover.
func (a *addressAllocation) Route(ctx context.Context, rd store.Reader, address, provider store.ID) ([]changeset.Change, error) {
	addr, err := failoverAddress(ctx, rd, address)
	if err != nil {
		return nil, err
	}
	if addr.Spec.Failover.Provider == provider {
		return nil, nil
	}
	if _, err := FailoverProvider.Get(ctx, rd, provider); err != nil {
		return nil, err
	}
	spec := addr.Spec
	failover := *spec.Failover
	failover.Provider = provider
	spec.Failover = &failover
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Address.Name(), ID: addr.ID, Scope: addr.Scope, Revision: addr.Revision, Spec: raw, Labels: addr.Labels,
	}}, nil
}

// TakeOver implements capabilities.AddressFailover.
func (a *addressAllocation) TakeOver(ctx context.Context, rd store.Reader, address store.ID) ([]changeset.Change, error) {
	addr, err := failoverAddress(ctx, rd, address)
	if err != nil {
		return nil, err
	}
	return []changeset.Change{{Op: changeset.OpAction, Kind: Address.Name(), ID: addr.ID, Action: ActionTakeOver}}, nil
}
