package migration

import (
	"context"
	"net/netip"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// oldAddresses are the addresses by which a zone's records point at the
// old server: the one the migration reaches it at, and the zone apex's.
func oldAddresses(z *capabilities.DNSZoneItem, reached []netip.Addr) []netip.Addr {
	out := slices.Clone(reached)
	for _, r := range z.Records {
		if a, err := netip.ParseAddr(r.Value); err == nil && r.Name == z.Name && isAddressRecord(r.Type) {
			out = append(out, a.Unmap())
		}
	}
	return out
}

func isAddressRecord(t capabilities.DNSRecordType) bool {
	return t == capabilities.DNSA || t == capabilities.DNSAAAA
}

// pointsAt reports whether r is an A or AAAA record of one of addrs.
func pointsAt(r capabilities.DNSRecord, addrs []netip.Addr) bool {
	a, err := netip.ParseAddr(r.Value)
	return err == nil && isAddressRecord(r.Type) && slices.Contains(addrs, a.Unmap())
}

// pointedHere is a zone with its A and AAAA records that pointed at the
// old server pointing at this server's addresses instead, one record for
// each address of the family; a family this server has no address of
// loses those records, which would lead to the old server. The other
// records stay as the source had them.
func pointedHere(z capabilities.DNSZoneItem, reached, here []netip.Addr) capabilities.DNSZoneItem {
	old := oldAddresses(&z, reached)
	var records []capabilities.DNSRecord
	for _, r := range z.Records {
		if !pointsAt(r, old) {
			records = append(records, r)
			continue
		}
		for _, a := range here {
			if (r.Type == capabilities.DNSA) == a.Unmap().Is4() {
				records = append(records, capabilities.DNSRecord{Name: r.Name, Type: r.Type, Value: a.Unmap().String(), TTL: r.TTL})
			}
		}
	}
	z.Records = records
	return z
}

// zonesPointedHere is items with their zones pointed here, so the zones
// this server serves after the import send the domains here once they
// are delegated to it. It changes nothing when no item is a zone.
func (m *Module) zonesPointedHere(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], items []capabilities.ArchiveItem) ([]capabilities.ArchiveItem, error) {
	if !slices.ContainsFunc(items, func(it capabilities.ArchiveItem) bool {
		return it.Type == capabilities.ItemDNSZone && it.DNSZone != nil
	}) {
		return items, nil
	}
	here, err := m.serverAddresses(ctx)
	if err != nil {
		return nil, err
	}
	var reached []netip.Addr
	if a, err := m.sourceAddress(ctx, mig); err == nil {
		reached = append(reached, a)
	}
	out := slices.Clone(items)
	for i, it := range out {
		if it.Type == capabilities.ItemDNSZone && it.DNSZone != nil {
			z := pointedHere(*it.DNSZone, reached, here)
			out[i].DNSZone = &z
		}
	}
	return out, nil
}
