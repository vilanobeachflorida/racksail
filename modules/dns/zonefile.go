package dns

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"unicode"
)

// ZoneFile is everything a zone's file holds, ready to be written: the SOA
// and NS records Racksail keeps for the zone, the addresses of the zone's
// own name servers, delegations to zones below it, and the records people
// and modules keep in it.
type ZoneFile struct {
	Name string
	TTL  uint32
	SOA  SOA
	// Nameservers are the fully qualified names the apex NS records name.
	Nameservers []string
	// Records are the zone's records with relative names. ALIAS records
	// come with the addresses they were flattened to.
	Records []FileRecord
}

// SOA is the values of a zone's SOA record. The serial is Knot's to keep,
// so the file's never matters.
type SOA struct {
	// Primary is the fully qualified name of the primary name server.
	Primary string
	// Contact is the responsible person's address, as an email address.
	Contact string
	Refresh uint32
	Retry   uint32
	Expire  uint32
	// Minimum is how long resolvers keep a negative answer.
	Minimum uint32
}

// FileRecord is one record of a zone file.
type FileRecord struct {
	Name  string
	Type  RecordType
	TTL   uint32
	Value string
	// Addresses are what an ALIAS record was flattened to.
	Addresses []string
	// Comment explains a record Racksail keeps, such as a delegation.
	Comment string
}

// typeOrder sorts a name's records the way people read zone files.
var typeOrder = map[RecordType]int{
	TypeNS: 0, TypeDS: 1, TypeALIAS: 2, TypeA: 3, TypeAAAA: 4, TypeCNAME: 5, TypeMX: 6, TypeTXT: 7, TypeSRV: 8,
	TypeCAA: 9, TypeTLSA: 10, TypeHTTPS: 11, TypeSVCB: 12, TypePTR: 13,
}

// nameKey orders relative names: the apex first, then by their labels from
// the right, so a name is followed by the names below it.
func nameKey(name string) string {
	if name == Apex {
		return ""
	}
	labels := strings.Split(name, ".")
	slices.Reverse(labels)
	return "\x01" + strings.Join(labels, "\x00")
}

// SortRecords orders records as a zone file lists them.
func SortRecords(records []FileRecord) {
	slices.SortStableFunc(records, func(a, b FileRecord) int {
		return cmp.Or(
			strings.Compare(nameKey(a.Name), nameKey(b.Name)),
			cmp.Compare(typeOrder[a.Type], typeOrder[b.Type]),
			strings.Compare(a.Value, b.Value),
		)
	})
}

// contactName writes an email address as the mailbox name of an SOA
// record: hostmaster@example.com becomes hostmaster.example.com, with dots
// in the local part escaped.
func contactName(email string) string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok {
		return fqdn(cleanName(email))
	}
	return strings.ReplaceAll(local, ".", `\.`) + "." + fqdn(cleanName(domain))
}

// oneLine keeps a comment on its line: a line break in it would make
// the rest of it part of the file.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// Render writes the zone file. It is deterministic: the same zone always
// gives the same bytes, so writing it again changes nothing.
func (z ZoneFile) Render() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "; %s, written by Racksail from the zone's settings and records.\n", z.Name)
	b.WriteString("; Changes made here are replaced; Knot DNS keeps the serial it serves.\n")
	fmt.Fprintf(&b, "$ORIGIN %s.\n$TTL %d\n\n", z.Name, z.TTL)
	fmt.Fprintf(&b, "@\t%d\tIN\tSOA\t%s %s 1 %d %d %d %d\n", z.TTL, fqdn(z.SOA.Primary), contactName(z.SOA.Contact),
		z.SOA.Refresh, z.SOA.Retry, z.SOA.Expire, z.SOA.Minimum)
	for _, ns := range z.Nameservers {
		fmt.Fprintf(&b, "@\t%d\tIN\tNS\t%s\n", z.TTL, fqdn(ns))
	}
	records := slices.Clone(z.Records)
	SortRecords(records)
	last := ""
	for _, r := range records {
		if r.Name != last {
			b.WriteByte('\n')
			last = r.Name
		}
		ttl := r.TTL
		if ttl == 0 {
			ttl = z.TTL
		}
		if r.Comment != "" {
			fmt.Fprintf(&b, "; %s\n", oneLine(r.Comment))
		}
		if r.Type == TypeALIAS {
			fmt.Fprintf(&b, "; %s ALIAS %s\n", r.Name, oneLine(r.Value))
			var addrs []netip.Addr
			for _, a := range r.Addresses {
				if ip, err := netip.ParseAddr(a); err == nil && ip.Zone() == "" {
					addrs = append(addrs, ip)
				}
			}
			if len(addrs) == 0 {
				b.WriteString("; not resolved yet, so it has no addresses\n")
			}
			for _, ip := range addrs {
				t := TypeA
				if ip.Is6() && !ip.Is4In6() {
					t = TypeAAAA
				}
				fmt.Fprintf(&b, "%s\t%d\tIN\t%s\t%s\n", r.Name, ttl, t, ip.Unmap())
			}
			continue
		}
		fmt.Fprintf(&b, "%s\t%d\tIN\t%s\t%s\n", r.Name, ttl, r.Type, zoneData(r.Type, r.Value))
	}
	return []byte(b.String())
}
