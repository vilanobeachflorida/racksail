package source

import (
	"bytes"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/miekg/dns"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

// maxZone bounds a zone file read on a source.
const maxZone = 4 << 20

// Zone is a zone file read on a source.
type Zone struct {
	Item *capabilities.DNSZoneItem
	// Serial is its SOA's serial, which a cutover that changes the zone on
	// the source moves on from.
	Serial uint32
	// Warnings are the records left out, and why.
	Warnings []string
}

// ParseZone reads a zone file of name, as BIND keeps them, into an
// archive's zone item. Its SOA and the name servers of its apex are left
// out, since the server that serves it makes its own; records of types
// archives don't carry, and those of names outside the zone, are left out
// with a warning. $INCLUDE isn't followed: a source's include could name
// any file.
func ParseZone(name string, data []byte) (*Zone, error) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if !capabilities.ValidDNSName(name) || strings.HasPrefix(name, "*.") {
		return nil, fmt.Errorf("%q isn't a zone's name", name)
	}
	if len(data) > maxZone {
		return nil, fmt.Errorf("the zone file of %s is larger than 4 MiB", name)
	}
	zp := dns.NewZoneParser(bytes.NewReader(data), dns.Fqdn(name), "")
	zp.SetIncludeAllowed(false)
	out := &Zone{Item: &capabilities.DNSZoneItem{Name: name}}
	var minTTL uint32
	for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
		hdr := rr.Header()
		owner := strings.TrimSuffix(strings.ToLower(hdr.Name), ".")
		if owner != name && !strings.HasSuffix(owner, "."+name) {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s isn't in the zone %s", owner, name))
			continue
		}
		if soa, ok := rr.(*dns.SOA); ok {
			out.Serial = soa.Serial
			out.Item.TTL = min(soa.Minttl, hdr.Ttl)
			continue
		}
		if _, ok := rr.(*dns.NS); ok && owner == name {
			continue
		}
		rec, err := record(rr, owner)
		if err != nil {
			out.Warnings = append(out.Warnings, err.Error())
			continue
		}
		if hdr.Ttl > 0 && (minTTL == 0 || hdr.Ttl < minTTL) {
			minTTL = hdr.Ttl
		}
		if err := rec.Validate(); err != nil {
			out.Warnings = append(out.Warnings, err.Error())
			continue
		}
		out.Item.Records = append(out.Item.Records, rec)
	}
	if err := zp.Err(); err != nil {
		return nil, fmt.Errorf("the zone file of %s can't be read: %w", name, err)
	}
	if out.Item.TTL == 0 {
		out.Item.TTL = minTTL
	}
	if out.Item.TTL > 2147483647 {
		out.Item.TTL = 3600
	}
	if err := out.Item.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

func trimName(n string) string { return strings.TrimSuffix(strings.ToLower(n), ".") }

// record turns a resource record into an archive's record, its value as a
// zone file writes it with names without their final dot.
func record(rr dns.RR, owner string) (capabilities.DNSRecord, error) {
	r := capabilities.DNSRecord{Name: owner, TTL: rr.Header().Ttl}
	switch v := rr.(type) {
	case *dns.A:
		r.Type, r.Value = capabilities.DNSRecordType("A"), v.A.String()
	case *dns.AAAA:
		r.Type, r.Value = capabilities.DNSRecordType("AAAA"), v.AAAA.String()
	case *dns.CNAME:
		r.Type, r.Value = capabilities.DNSRecordType("CNAME"), trimName(v.Target)
	case *dns.NS:
		r.Type, r.Value = capabilities.DNSRecordType("NS"), trimName(v.Ns)
	case *dns.PTR:
		r.Type, r.Value = capabilities.DNSRecordType("PTR"), trimName(v.Ptr)
	case *dns.MX:
		r.Type, r.Value = capabilities.DNSRecordType("MX"), strconv.Itoa(int(v.Preference))+" "+trimName(v.Mx)
	case *dns.TXT:
		r.Type, r.Value = capabilities.DNSRecordType("TXT"), strings.Join(v.Txt, "")
	case *dns.SPF:
		r.Type, r.Value = capabilities.DNSRecordType("TXT"), strings.Join(v.Txt, "")
	case *dns.SRV:
		r.Type = capabilities.DNSRecordType("SRV")
		r.Value = fmt.Sprintf("%d %d %d %s", v.Priority, v.Weight, v.Port, trimName(v.Target))
	case *dns.CAA:
		r.Type = capabilities.DNSRecordType("CAA")
		r.Value = fmt.Sprintf("%d %s %q", v.Flag, v.Tag, v.Value)
	case *dns.TLSA:
		r.Type = capabilities.DNSRecordType("TLSA")
		r.Value = fmt.Sprintf("%d %d %d %s", v.Usage, v.Selector, v.MatchingType, v.Certificate)
	case *dns.DS:
		r.Type = capabilities.DNSRecordType("DS")
		r.Value = fmt.Sprintf("%d %d %d %s", v.KeyTag, v.Algorithm, v.DigestType, v.Digest)
	default:
		return r, fmt.Errorf("the %s record of %s has a type archives don't carry", dns.TypeToString[rr.Header().Rrtype], owner)
	}
	if strings.ContainsAny(r.Value, "\r\n\x00") {
		return r, fmt.Errorf("the %s record of %s has a value of more than one line", r.Type, owner)
	}
	return r, nil
}

// RenderZone writes a zone file of a zone item, as a cutover writes it
// back on the source: with an SOA whose serial is serial and the name
// servers given, then every record, TTLs no longer than maxTTL when that
// isn't zero, and the addresses of names in moved pointing at to.
func RenderZone(z *capabilities.DNSZoneItem, serial uint32, soa SOA, nameservers []string, maxTTL uint32, moved map[string]bool, to []netip.Addr) []byte {
	var b strings.Builder
	ttl := z.TTL
	if ttl == 0 {
		ttl = 3600
	}
	if maxTTL > 0 && ttl > maxTTL {
		ttl = maxTTL
	}
	fmt.Fprintf(&b, "$ORIGIN %s.\n$TTL %d\n", z.Name, ttl)
	fmt.Fprintf(&b, "@\tIN\tSOA\t%s. %s. ( %d %d %d %d %d )\n", soa.Primary, strings.Replace(soa.Mailbox, "@", ".", 1), serial, soa.Refresh, soa.Retry, soa.Expire, min(soa.Minimum, ttl))
	for _, ns := range nameservers {
		fmt.Fprintf(&b, "@\tIN\tNS\t%s.\n", strings.TrimSuffix(ns, "."))
	}
	var v4, v6 []string
	for _, a := range to {
		if a.Unmap().Is4() {
			v4 = append(v4, a.Unmap().String())
		} else {
			v6 = append(v6, a.String())
		}
	}
	done := map[string]bool{}
	for _, r := range z.Records {
		rttl := r.TTL
		if rttl == 0 {
			rttl = ttl
		}
		if maxTTL > 0 && rttl > maxTTL {
			rttl = maxTTL
		}
		name := r.Name + "."
		if moved[r.Name] && (r.Type == "A" || r.Type == "AAAA") {
			key := r.Name + " " + string(r.Type)
			if done[key] {
				continue
			}
			done[key] = true
			addrs := v4
			if r.Type == "AAAA" {
				addrs = v6
			}
			for _, a := range addrs {
				fmt.Fprintf(&b, "%s\t%d\tIN\t%s\t%s\n", name, rttl, r.Type, a)
			}
			continue
		}
		fmt.Fprintf(&b, "%s\t%d\tIN\t%s\t%s\n", name, rttl, r.Type, zoneValue(r))
	}
	// Names that move and had no AAAA get one when this server has an IPv6
	// address, and the other way round.
	names := []string{}
	for n := range moved {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		for _, t := range []string{"A", "AAAA"} {
			addrs := v4
			if t == "AAAA" {
				addrs = v6
			}
			if done[n+" "+t] || len(addrs) == 0 || !hasAddress(z, n) {
				continue
			}
			for _, a := range addrs {
				fmt.Fprintf(&b, "%s.\t%d\tIN\t%s\t%s\n", n, ttl, t, a)
			}
		}
	}
	return []byte(b.String())
}

// hasAddress reports whether a name of the zone has an address record,
// so a name that only had a CNAME doesn't get one beside it.
func hasAddress(z *capabilities.DNSZoneItem, name string) bool {
	for _, r := range z.Records {
		if r.Name == name && (r.Type == "A" || r.Type == "AAAA") {
			return true
		}
	}
	return false
}

// zoneValue writes a record's value as a zone file needs it: names with
// their final dot, and text quoted in strings of 255 bytes at most.
func zoneValue(r capabilities.DNSRecord) string {
	switch r.Type {
	case "CNAME", "NS", "PTR":
		return r.Value + "."
	case "MX":
		pref, host, _ := strings.Cut(r.Value, " ")
		return pref + " " + host + "."
	case "SRV":
		f := strings.Fields(r.Value)
		if len(f) == 4 {
			return strings.Join(f[:3], " ") + " " + f[3] + "."
		}
	case "TXT":
		var parts []string
		v := r.Value
		for len(v) > 255 {
			parts = append(parts, strconv.Quote(v[:255]))
			v = v[255:]
		}
		parts = append(parts, strconv.Quote(v))
		return strings.Join(parts, " ")
	}
	return r.Value
}

// SOA is what a rendered zone's SOA says besides its serial.
type SOA struct {
	Primary string
	Mailbox string
	Refresh uint32
	Retry   uint32
	Expire  uint32
	Minimum uint32
}

// ReadSOA reads the SOA of a zone file, so a zone written back keeps it.
func ReadSOA(name string, data []byte) (SOA, uint32, bool) {
	zp := dns.NewZoneParser(bytes.NewReader(data), dns.Fqdn(name), "")
	zp.SetIncludeAllowed(false)
	for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
		if soa, ok := rr.(*dns.SOA); ok {
			return SOA{
				Primary: trimName(soa.Ns), Mailbox: trimName(soa.Mbox),
				Refresh: soa.Refresh, Retry: soa.Retry, Expire: soa.Expire, Minimum: soa.Minttl,
			}, soa.Serial, true
		}
	}
	return SOA{}, 0, false
}

// NextSerial is the serial after old, as a date-based one moves on: today
// with a counter when old is older, or one more otherwise.
func NextSerial(old uint32, today string) uint32 {
	if n, err := strconv.ParseUint(today+"01", 10, 32); err == nil && uint32(n) > old {
		return uint32(n)
	}
	return old + 1
}

// Nameservers returns the name servers a zone file names for its apex.
func Nameservers(name string, data []byte) []string {
	zp := dns.NewZoneParser(bytes.NewReader(data), dns.Fqdn(name), "")
	zp.SetIncludeAllowed(false)
	var out []string
	for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
		if ns, ok := rr.(*dns.NS); ok && trimName(ns.Hdr.Name) == trimName(name) {
			out = append(out, trimName(ns.Ns))
		}
	}
	return out
}
