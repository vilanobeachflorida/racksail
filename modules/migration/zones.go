package migration

import (
	"context"
	"net/netip"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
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
// loses those records, which would lead to the old server. Its SPF
// policy names this server's addresses where it named the old server's,
// so mail sent from here passes. The other records stay as the source had
// them.
func pointedHere(z capabilities.DNSZoneItem, reached, here []netip.Addr) capabilities.DNSZoneItem {
	old := oldAddresses(&z, reached)
	var records []capabilities.DNSRecord
	for _, r := range z.Records {
		if r.Type == capabilities.DNSTXT {
			r.Value, _ = source.SPFPointedAt(r.Value, old, here)
		}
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

// targetAt is where in a record's value of a type the name it leads to
// is, among the value's fields, or -1 for a type whose value names none.
func targetAt(t capabilities.DNSRecordType) int {
	switch t {
	case capabilities.DNSCNAME, capabilities.DNSALIAS, capabilities.DNSNS, capabilities.DNSPTR:
		return 0
	case capabilities.DNSMX, capabilities.DNSHTTPS, capabilities.DNSSVCB:
		return 1
	case capabilities.DNSSRV:
		return 3
	}
	return -1
}

// renamedTarget is a name in a record's value as it is called here, as it
// was when the selection renames no domain it is under.
func renamedTarget(spec MigrationSpec, name string) string {
	bare := strings.TrimSuffix(name, ".")
	to := renamed(spec, bare)
	if to == strings.ToLower(bare) {
		return name
	}
	return to + name[len(bare):]
}

// renamedValue is a record's value with the names it leads to that are
// under a domain the selection renames called as they are here, as the
// records' own names are: a www that was a CNAME of a renamed domain
// stays one of the domain under its new name. SPF policies' domains are
// renamed alike.
func renamedValue(spec MigrationSpec, r capabilities.DNSRecord) string {
	if len(spec.Selection.Domains) == 0 {
		return r.Value
	}
	rename := func(n string) string { return renamedTarget(spec, n) }
	if r.Type == capabilities.DNSTXT {
		v, _ := source.SPFRenamed(r.Value, rename)
		return v
	}
	fields := strings.Fields(r.Value)
	at := targetAt(r.Type)
	if at < 0 || at >= len(fields) || (at == 0 && len(fields) != 1) {
		return r.Value
	}
	to := rename(fields[at])
	if to == fields[at] {
		return r.Value
	}
	fields[at] = to
	return strings.Join(fields, " ")
}

// zonesPointedHere is items with their zones pointed here, so the zones
// this server serves after the import send the domains here once they
// are delegated to it, and with the names their records lead to renamed
// as the selection renames domains. It changes nothing when no item is a
// zone.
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
			for j := range z.Records {
				z.Records[j].Value = renamedValue(mig.Spec, z.Records[j])
			}
			out[i].DNSZone = &z
		}
	}
	return out, nil
}
