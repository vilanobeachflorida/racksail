package storage

import (
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A server that runs from a USB stick (decision R6) keeps its own data on
// one of its pools, which nothing may take away from it, and its stick and
// the one it may have run from before are no disks to make a pool of.

var _ capabilities.ServerDataPools = (*allocation)(nil)

// ServerDataPools implements capabilities.ServerDataPools.
func (a *allocation) ServerDataPools(ctx context.Context, rd store.Reader, disks []system.DiskFact) ([]capabilities.ServerDataPool, error) {
	pools, err := serverPools(ctx, rd)
	if err != nil {
		return nil, err
	}
	out := make([]capabilities.ServerDataPool, 0, len(pools))
	for _, p := range pools {
		dp := capabilities.ServerDataPool{StoragePool: storagePool(p)}
		dp.Place, dp.Refused = serverDataPlace(p)
		dp.Rotational = slices.ContainsFunc(disks, func(d system.DiskFact) bool {
			return d.Rotational && slices.ContainsFunc(p.Spec.Disks, func(pd PoolDisk) bool { return pd.Serial == d.Serial })
		})
		out = append(out, dp)
	}
	return out, nil
}

// serverDataPlace returns the name of the file system a server's own data
// goes on in a pool, or why it can't go there. The server opens that file
// system before the panel runs, so it can't be one that only the panel has
// the key of, nor one that is put together from others.
func serverDataPlace(p *store.Object[PoolSpec, PoolStatus]) (string, error) {
	s := p.Spec
	place := s.Name
	if s.Type == TypeParity {
		if len(s.Disks) != 1 {
			return "", ErrDataJoined.New("pool", s.Name)
		}
		place = memberMountName(s.Name, s.Disks[0].Slot)
	}
	switch {
	case slices.ContainsFunc(s.Disks, func(d PoolDisk) bool { return d.Encrypted }):
		return "", ErrDataEncrypted.New("pool", s.Name)
	case !p.Status.Mounted || p.Status.Health == HealthDegraded || p.Status.Health == HealthFailing:
		return "", ErrDataUnhealthy.New("pool", s.Name)
	}
	return place, nil
}

// leaveSticks keeps the sticks servers start from out of the disks a pool
// can be made of.
func leaveSticks(disks []InventoryDisk) {
	for i, d := range disks {
		if slices.ContainsFunc(d.Partitions, func(p InventoryPartition) bool {
			return p.Label == system.StickLabel || p.Label == system.UnraidStickLabel
		}) ||
			d.Label == system.UnraidStickLabel {
			disks[i].Available = false
		}
	}
}
