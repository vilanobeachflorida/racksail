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

// RewriteZone writes a zone file back as a cutover changes it on the
// source: every record kept, of whatever type, with TTLs no longer than
// maxTTL when that isn't zero, the addresses in from replaced by those in
// to of the same family, or dropped when to has none, in A and AAAA
// records and SPF policies' ip4 and ip6 terms alike, and the SOA's serial
// moved on from the serial it had, or from atLeast when that is higher, as
// of today, a date written as 20060102.
func RewriteZone(name string, data []byte, maxTTL uint32, from, to []netip.Addr, atLeast uint32, today string) ([]byte, error) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if !capabilities.ValidDNSName(name) || len(data) > maxZone {
		return nil, fmt.Errorf("%q isn't a zone that can be written back", name)
	}
	zp := dns.NewZoneParser(bytes.NewReader(data), dns.Fqdn(name), "")
	zp.SetIncludeAllowed(false)
	var v4, v6 []netip.Addr
	for _, a := range to {
		if a.Unmap().Is4() {
			v4 = append(v4, a.Unmap())
		} else {
			v6 = append(v6, a)
		}
	}
	moved := func(a netip.Addr) bool {
		return slices.ContainsFunc(from, func(f netip.Addr) bool { return f.Unmap() == a.Unmap() })
	}
	var b strings.Builder
	fmt.Fprintf(&b, "$ORIGIN %s.\n", name)
	replaced := map[string]bool{}
	soa := false
	for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
		hdr := rr.Header()
		if maxTTL > 0 && hdr.Ttl > maxTTL {
			hdr.Ttl = maxTTL
		}
		switch v := rr.(type) {
		case *dns.SOA:
			if soa {
				continue
			}
			soa = true
			v.Serial = NextSerial(max(v.Serial, atLeast), today)
			if maxTTL > 0 && v.Minttl > maxTTL {
				v.Minttl = maxTTL
			}
		case *dns.A:
			if a, ok := netip.AddrFromSlice(v.A); ok && moved(a) {
				key := hdr.Name + " A"
				if !replaced[key] {
					replaced[key] = true
					for _, n := range v4 {
						fmt.Fprintf(&b, "%s\t%d\tIN\tA\t%s\n", hdr.Name, hdr.Ttl, n)
					}
				}
				continue
			}
		case *dns.AAAA:
			if a, ok := netip.AddrFromSlice(v.AAAA); ok && moved(a) {
				key := hdr.Name + " AAAA"
				if !replaced[key] {
					replaced[key] = true
					for _, n := range v6 {
						fmt.Fprintf(&b, "%s\t%d\tIN\tAAAA\t%s\n", hdr.Name, hdr.Ttl, n)
					}
				}
				continue
			}
		case *dns.TXT:
			if spf, ok := SPFPointedAt(strings.Join(v.Txt, ""), from, to); ok {
				v.Txt = txtStrings(spf)
			}
		case *dns.SPF:
			if spf, ok := SPFPointedAt(strings.Join(v.Txt, ""), from, to); ok {
				v.Txt = txtStrings(spf)
			}
		}
		b.WriteString(rr.String())
		b.WriteByte('\n')
	}
	if err := zp.Err(); err != nil {
		return nil, fmt.Errorf("the zone file of %s can't be read: %w", name, err)
	}
	if !soa {
		return nil, fmt.Errorf("the zone file of %s has no SOA", name)
	}
	// A record the parser takes but writes out in a form it doesn't read
	// back would break the zone on the source, so such a zone isn't
	// written.
	out := []byte(b.String())
	check := dns.NewZoneParser(bytes.NewReader(out), dns.Fqdn(name), "")
	check.SetIncludeAllowed(false)
	for _, ok := check.Next(); ok; _, ok = check.Next() {
	}
	if err := check.Err(); err != nil {
		return nil, fmt.Errorf("the zone file of %s can't be written back as it reads: %w", name, err)
	}
	return out, nil
}

// SerialOf reads the serial of a zone file's SOA.
func SerialOf(name string, data []byte) (uint32, bool) {
	zp := dns.NewZoneParser(bytes.NewReader(data), dns.Fqdn(name), "")
	zp.SetIncludeAllowed(false)
	for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
		if soa, ok := rr.(*dns.SOA); ok {
			return soa.Serial, true
		}
	}
	return 0, false
}

// NextSerial is the serial after old, as a date-based one moves on: today
// with a counter when old is older, or one more otherwise.
func NextSerial(old uint32, today string) uint32 {
	if n, err := strconv.ParseUint(today+"01", 10, 32); err == nil && uint32(n) > old {
		return uint32(n)
	}
	return old + 1
}

// Addresses returns the addresses a zone file gives a name, such as its
// apex's.
func Addresses(zone, name string, data []byte) []netip.Addr {
	zp := dns.NewZoneParser(bytes.NewReader(data), dns.Fqdn(zone), "")
	zp.SetIncludeAllowed(false)
	var out []netip.Addr
	for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
		if trimName(rr.Header().Name) != name {
			continue
		}
		var ip []byte
		switch v := rr.(type) {
		case *dns.A:
			ip = v.A
		case *dns.AAAA:
			ip = v.AAAA
		default:
			continue
		}
		if a, ok := netip.AddrFromSlice(ip); ok {
			out = append(out, a.Unmap())
		}
	}
	return out
}
