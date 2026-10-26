package hosting

import (
	"context"
	"encoding/json"
	"net/netip"
	"sort"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// billingPoint is where billing add-ons provide billing systems.
const billingPoint = hooks.ProvideBilling

// sortedStrings sorts a list in place and returns it.
func sortedStrings(list []string) []string {
	sort.Strings(list)
	return list
}

// updateStatus changes part of a resource's status in one transaction,
// leaving the rest as the reconciler last wrote it.
func updateStatus(ctx context.Context, st store.Store, id store.ID, fn func(raw json.RawMessage) (json.RawMessage, error)) error {
	return st.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		raw, err := fn(r.Status)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
}

// updateStatusOf changes a typed status in one transaction.
func updateStatusOf[T any](ctx context.Context, st store.Store, id store.ID, fn func(*T)) error {
	return updateStatus(ctx, st, id, func(raw json.RawMessage) (json.RawMessage, error) {
		var status T
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &status); err != nil {
				return nil, err
			}
		}
		fn(&status)
		return json.Marshal(status)
	})
}

// nameserverAddresses are the addresses a reseller's name servers answer
// on: the server's name server addresses, or else the reseller's own or
// the shared ones, as the network module says.
func nameserverAddresses(ctx context.Context, caps *capabilities.Registry, rd store.Reader, reseller *store.Object[ResellerSpec, ResellerStatus]) ([]netip.Addr, error) {
	addrs, err := capabilities.Addresses.Get(caps)
	if err != nil {
		return nil, err
	}
	list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{Role: capabilities.AddressNameserver})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		list, err = addrs.For(ctx, rd, capabilities.Owner{ID: reseller.ID, Kind: Reseller.Name(), Scope: reseller.Scope})
		if err != nil {
			return nil, err
		}
	}
	seen := map[netip.Addr]bool{}
	var out []netip.Addr
	for _, a := range list {
		ip := a.Reached()
		if ip.IsValid() && !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Less(out[j]) })
	return out, nil
}
