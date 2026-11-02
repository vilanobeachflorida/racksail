package dns

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"

	mdns "github.com/miekg/dns"
)

// Limits on what an import reads, so a file or a server can't make the
// panel hold more than a real zone needs. An import is previewed while
// the request waits, and the preview of a change set takes time growing
// faster than its size, so one import brings in at most MaxImportRecords;
// a larger zone comes in parts, each adding to what is there.
const (
	MaxZoneFile      = 8 << 20
	MaxImportRecords = 5000
)

// ImportedRecord is a record read from a zone file, a transfer, a scan or
// an outside DNS service, as a zone here would keep it.
type ImportedRecord struct {
	Name  string     `json:"name" doc:"The record's name, relative to the zone" example:"www"`
	Type  RecordType `json:"type" enum:"A,AAAA,CNAME,ALIAS,MX,TXT,SRV,CAA,NS,PTR,TLSA,HTTPS,SVCB,DS" doc:"The record type"`
	TTL   uint32     `json:"ttl,omitempty" doc:"Its TTL in seconds; the zone's default when left out"`
	Value string     `json:"value" doc:"The record's data, as a zone file writes it"`
}

// SkippedRecord is something an import left out, with why.
type SkippedRecord struct {
	Name   string `json:"name" doc:"The name it was at"`
	Type   string `json:"type" doc:"Its type"`
	Reason string `json:"reason" doc:"Why it was left out"`
}

// ImportedZone is what an import read.
type ImportedZone struct {
	Name string `json:"name" doc:"The zone's name"`
	// TTL is the zone's default TTL, as the source had it.
	TTL         uint32           `json:"ttl,omitempty" doc:"The zone's default TTL in seconds, as the source had it"`
	Records     []ImportedRecord `json:"records" doc:"The records read, ready to import"`
	Skipped     []SkippedRecord  `json:"skipped,omitempty" doc:"What was left out, with why"`
	Nameservers []string         `json:"nameservers,omitempty" doc:"The name servers the source named for the zone, which the zone's own settings replace"`
}

// skipTypes are what Knot DNS makes itself when it signs a zone.
var skipTypes = map[uint16]string{
	mdns.TypeRRSIG: "", mdns.TypeNSEC: "", mdns.TypeNSEC3: "", mdns.TypeNSEC3PARAM: "", mdns.TypeDNSKEY: "",
	mdns.TypeCDS: "", mdns.TypeCDNSKEY: "", mdns.TypeZONEMD: "",
}

// ParseZoneFile reads a zone file in the format of RFC 1035. It never
// follows $INCLUDE, and reads at most MaxZoneFile bytes and
// MaxImportRecords records.
func ParseZoneFile(zone string, data []byte) (*ImportedZone, error) {
	zone = cleanName(zone)
	if !validZoneName(zone) {
		return nil, fmt.Errorf("%q isn't a zone's name", zone)
	}
	if len(data) > MaxZoneFile {
		return nil, fmt.Errorf("the file is larger than %d MB", MaxZoneFile>>20)
	}
	zp := mdns.NewZoneParser(bytes.NewReader(data), zone+".", "")
	zp.SetIncludeAllowed(false)
	defaultTTL, haveTTL := fileTTL(data)
	if haveTTL {
		zp.SetDefaultTTL(defaultTTL)
	} else {
		zp.SetDefaultTTL(3600)
	}
	var rrs []mdns.RR
	for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
		rrs = append(rrs, rr)
		if len(rrs) > MaxImportRecords+1000 {
			return nil, fmt.Errorf("the file has more than %d records", MaxImportRecords)
		}
	}
	if err := zp.Err(); err != nil {
		return nil, errors.New(parseReason(err))
	}
	return FromRRs(zone, rrs, defaultTTL, haveTTL)
}

// parseReason says what the parser found wrong, without its "dns:"
// prefix, and with the token it quotes shortened: a token can be as long
// as the file.
func parseReason(err error) string {
	text := strings.TrimPrefix(err.Error(), "dns: ")
	const most = 160
	if len(text) <= most {
		return text
	}
	if at := strings.LastIndex(text, " at line: "); at > 0 && len(text)-at < most/2 {
		return strings.ToValidUTF8(text[:most-(len(text)-at)], "") + "…" + text[at:]
	}
	return strings.ToValidUTF8(text[:most], "") + "…"
}

// fileTTL finds a zone file's $TTL directive.
func fileTTL(data []byte) (uint32, bool) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 2 && strings.EqualFold(f[0], "$TTL") {
			if ttl, ok := parseTTL(f[1]); ok {
				return ttl, true
			}
		}
	}
	return 0, false
}

// parseTTL reads a TTL in seconds, or with units as BIND writes them, such
// as 1h or 1d12h.
func parseTTL(s string) (uint32, bool) {
	if n, err := strconv.ParseUint(s, 10, 32); err == nil {
		return uint32(n), true
	}
	var total, cur uint64
	for _, c := range strings.ToLower(s) {
		switch {
		case c >= '0' && c <= '9':
			cur = cur*10 + uint64(c-'0')
		default:
			unit := map[rune]uint64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 604800}[c]
			if unit == 0 {
				return 0, false
			}
			total += cur * unit
			cur = 0
		}
		if total > 1<<31 || cur > 1<<31 {
			return 0, false
		}
	}
	return uint32(total + cur), true
}

// FromRRs turns records read with miekg/dns into what a zone here keeps:
// the zone's SOA, its own NS records and what Knot DNS makes when it signs
// are left out, as are records outside the zone and types zones here don't
// hold. A record whose TTL is the zone's default inherits it.
func FromRRs(zone string, rrs []mdns.RR, defaultTTL uint32, haveTTL bool) (*ImportedZone, error) {
	out := &ImportedZone{Name: zone, TTL: defaultTTL, Records: []ImportedRecord{}}
	if !haveTTL {
		for _, rr := range rrs {
			if soa, ok := rr.(*mdns.SOA); ok {
				out.TTL = soa.Hdr.Ttl
				break
			}
		}
		if out.TTL == 0 {
			out.TTL = 3600
		}
	}
	seen := map[ImportedRecord]bool{}
	for _, rr := range rrs {
		h := rr.Header()
		name := cleanName(h.Name)
		typ := mdns.TypeToString[h.Rrtype]
		if typ == "" {
			typ = fmt.Sprintf("TYPE%d", h.Rrtype)
		}
		skip := func(reason string) {
			out.Skipped = append(out.Skipped, SkippedRecord{Name: name, Type: typ, Reason: reason})
		}
		rel, ok := relativeName(name, zone)
		switch {
		case h.Class != mdns.ClassINET:
			skip("only records of class IN are kept")
			continue
		case !ok:
			skip("it isn't in " + zone)
			continue
		case h.Rrtype == mdns.TypeSOA:
			continue
		case h.Rrtype == mdns.TypeNS && rel == Apex:
			if ns, ok := rr.(*mdns.NS); ok {
				out.Nameservers = append(out.Nameservers, cleanName(ns.Ns))
			}
			continue
		case h.Rrtype == mdns.TypeDS && rel == Apex:
			skip("a zone's DS record belongs in its parent zone")
			continue
		}
		if _, ok := skipTypes[h.Rrtype]; ok {
			skip("Knot DNS makes the DNSSEC records when it signs the zone")
			continue
		}
		if !validRelativeName(rel) {
			skip("the name has characters a record's name can't have")
			continue
		}
		t, value, ok := valueOf(rr)
		if !ok {
			skip("zones here don't hold " + typ + " records, or the value isn't valid")
			continue
		}
		rec := ImportedRecord{Name: rel, Type: t, TTL: h.Ttl, Value: value}
		if rec.TTL == out.TTL {
			rec.TTL = 0
		}
		if seen[rec] {
			continue
		}
		seen[rec] = true
		out.Records = append(out.Records, rec)
		if len(out.Records) > MaxImportRecords {
			return nil, fmt.Errorf("the zone has more than %d records", MaxImportRecords)
		}
	}
	SortImported(out.Records)
	return out, nil
}

// SortImported orders imported records as a zone file lists them.
func SortImported(records []ImportedRecord) {
	fr := make([]FileRecord, len(records))
	for i, r := range records {
		fr[i] = FileRecord{Name: r.Name, Type: r.Type, TTL: r.TTL, Value: r.Value}
	}
	SortRecords(fr)
	for i, r := range fr {
		records[i] = ImportedRecord{Name: r.Name, Type: r.Type, TTL: r.TTL, Value: r.Value}
	}
}
