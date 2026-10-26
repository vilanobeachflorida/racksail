package network

import (
	"context"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// MeterDedicated counts the addresses an account has of its own, which
// plans limit as the dedicated IP they give.
const MeterDedicated = "network.dedicated_addresses"

// usage implements hosting.usage for what the network gives accounts:
// addresses dedicated to them, whoever asked for them, so what a module's
// hook dedicates to an account's site counts against the account's plan as
// what the account asked for itself does.
type usage struct{ m *Module }

var _ capabilities.UsageReporter = (*usage)(nil)

// Meters implements capabilities.UsageReporter.
func (u *usage) Meters() []capabilities.UsageMeter {
	return []capabilities.UsageMeter{{
		Name: MeterDedicated, Title: "Dedicated IP addresses", Unit: capabilities.UsageCount,
		Description: "Addresses dedicated to the account or to one of its sites, apps or VMs, its own outgoing mail address included.",
	}}
}

// Usage implements capabilities.UsageReporter.
func (u *usage) Usage(ctx context.Context, rd store.Reader, account store.ID) ([]capabilities.UsageMeasurement, error) {
	list, err := listAll(ctx, rd, Address)
	if err != nil {
		return nil, err
	}
	var n int64
	owners := map[store.ID]bool{}
	for _, a := range list {
		if a.Spec.Owner == "" || (a.Spec.Role != capabilities.AddressDedicated && a.Spec.Role != capabilities.AddressMail) {
			continue
		}
		mine, ok := owners[a.Spec.Owner]
		if !ok {
			mine = a.Spec.Owner == account
			if !mine {
				r, err := rd.Get(ctx, a.Spec.Owner)
				switch {
				case err == nil:
					mine = !r.Deleted() && r.Scope.Level == store.ScopeAccount && r.Scope.ID == account
				case !store.ErrNotFound.Is(err):
					return nil, err
				}
			}
			owners[a.Spec.Owner] = mine
		}
		if mine {
			n++
		}
	}
	return []capabilities.UsageMeasurement{{Meter: MeterDedicated, Value: n, At: time.Now().UTC()}}, nil
}
