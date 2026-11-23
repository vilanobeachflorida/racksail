package main

import (
	"fmt"
	"strconv"
	"strings"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// The record types the add-on keeps. Cloudflare has others, such as LOC
// and NAPTR, which Racksail's zones don't hold, so they are left alone.
var types = map[string]bool{
	"A": true, "AAAA": true, "CNAME": true, "MX": true, "TXT": true, "SRV": true, "CAA": true,
	"NS": true, "PTR": true, "TLSA": true, "HTTPS": true, "SVCB": true, "DS": true,
}

// fromCloudflare returns a record as Racksail holds it: its value as a
// zone file writes it, names in lowercase without the final dot, and a
// CNAME at the zone's apex, which Cloudflare flattens, as an ALIAS. ok is
// false for types Racksail doesn't hold.
func fromCloudflare(r record, zone string) (addon.DNSRecord, bool) {
	name := strings.ToLower(strings.TrimSuffix(r.Name, "."))
	if !types[r.Type] {
		return addon.DNSRecord{}, false
	}
	out := addon.DNSRecord{Name: name, Type: r.Type}
	if r.TTL > 1 {
		out.TTL = r.TTL
	}
	d := r.Data
	if d == nil {
		d = &data{}
	}
	switch r.Type {
	case "CNAME", "NS", "PTR":
		out.Value = hostname(r.Content)
		if r.Type == "CNAME" && name == zone {
			out.Type = "ALIAS"
		}
	case "MX":
		out.Value = fmt.Sprintf("%d %s", num(r.Priority), hostname(r.Content))
	case "TXT":
		out.Value = unquoteTXT(r.Content)
	case "SRV":
		if d.Port != nil && d.Target != "" {
			out.Value = fmt.Sprintf("%d %d %d %s", num(d.Priority), num(d.Weight), num(d.Port), hostname(d.Target))
		} else {
			out.Value = fmt.Sprintf("%d %s", num(r.Priority), strings.TrimSuffix(r.Content, "."))
		}
	default:
		out.Value = strings.TrimSpace(r.Content)
	}
	return out, out.Value != ""
}

// toCloudflare returns what the API takes for a record of a set.
func toCloudflare(set addon.DNSRecordSet, value string) (record, error) {
	r := record{Name: set.Name, Type: set.Type, TTL: ttl(set.TTL)}
	bad := func() (record, error) {
		return record{}, addon.Invalid("%q isn't the value of a %s record as a zone file writes it", value, set.Type)
	}
	fields := strings.Fields(value)
	switch set.Type {
	case "ALIAS":
		r.Type, r.Content = "CNAME", value
	case "A", "AAAA", "CNAME", "NS", "PTR":
		r.Content = value
	case "TXT":
		r.Content = quoteTXT(value)
	case "MX":
		if len(fields) != 2 {
			return bad()
		}
		p, err := strconv.ParseUint(fields[0], 10, 16)
		if err != nil {
			return bad()
		}
		pref := uint16(p)
		r.Priority, r.Content = &pref, fields[1]
	case "SRV":
		n, err := numbers(fields, 3, 16)
		if err != nil || len(fields) != 4 {
			return bad()
		}
		r.Data = &data{Priority: u16(n[0]), Weight: u16(n[1]), Port: u16(n[2]), Target: fields[3]}
	case "CAA":
		if len(fields) < 3 {
			return bad()
		}
		n, err := numbers(fields, 1, 8)
		if err != nil {
			return bad()
		}
		rest := strings.TrimSpace(strings.SplitN(value, fields[1], 2)[1])
		r.Data = &data{Flags: u8(n[0]), Tag: fields[1], Value: unquoteTXT(rest)}
	case "TLSA":
		n, err := numbers(fields, 3, 8)
		if err != nil || len(fields) != 4 {
			return bad()
		}
		r.Data = &data{Usage: u8(n[0]), Selector: u8(n[1]), MatchingType: u8(n[2]), Certificate: fields[3]}
	case "DS":
		if len(fields) < 4 {
			return bad()
		}
		tag, err := strconv.ParseUint(fields[0], 10, 16)
		if err != nil {
			return bad()
		}
		n, err := numbers(fields[1:], 2, 8)
		if err != nil {
			return bad()
		}
		r.Data = &data{KeyTag: u16(tag), Algorithm: u8(n[0]), DigestType: u8(n[1]), Digest: strings.Join(fields[3:], "")}
	case "HTTPS", "SVCB":
		if len(fields) < 2 {
			return bad()
		}
		p, err := strconv.ParseUint(fields[0], 10, 16)
		if err != nil {
			return bad()
		}
		r.Data = &data{Priority: u16(p), Target: fields[1], Value: strings.Join(fields[2:], " ")}
	default:
		return record{}, addon.Invalid("Cloudflare doesn't keep %s records", set.Type)
	}
	return r, nil
}

// ttl is the TTL the API takes: 1 for its automatic one, and otherwise
// between its least and most.
func ttl(seconds uint32) uint32 {
	switch {
	case seconds == 0:
		return 1
	case seconds < 60:
		return 60
	case seconds > 86400:
		return 86400
	}
	return seconds
}

func hostname(s string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), ".")) }

func num[T uint8 | uint16](p *T) T {
	if p == nil {
		return 0
	}
	return *p
}

func u8(n uint64) *uint8   { v := uint8(n); return &v }
func u16(n uint64) *uint16 { v := uint16(n); return &v }

// numbers parses the first count fields as numbers of bits bits.
func numbers(fields []string, count, bits int) ([]uint64, error) {
	if len(fields) < count {
		return nil, fmt.Errorf("%d fields", len(fields))
	}
	out := make([]uint64, count)
	for i := range out {
		n, err := strconv.ParseUint(fields[i], 10, bits)
		if err != nil {
			return nil, err
		}
		out[i] = n
	}
	return out, nil
}

// quoteTXT writes a TXT record's text as quoted strings of 255 bytes at
// most, as the API and the DNS hold it.
func quoteTXT(text string) string {
	var parts []string
	for len(text) > 255 {
		parts = append(parts, quote(text[:255]))
		text = text[255:]
	}
	return strings.Join(append(parts, quote(text)), " ")
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// unquoteTXT returns the text of quoted strings, joined, or s itself when
// it isn't quoted.
func unquoteTXT(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, `"`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == ' ' {
			i++
			continue
		}
		if s[i] != '"' {
			return s
		}
		i++
		closed := false
		for i < len(s) {
			c := s[i]
			i++
			switch {
			case c == '"':
				closed = true
			case c == '\\' && i < len(s):
				if i+2 < len(s) && isDigit(s[i]) && isDigit(s[i+1]) && isDigit(s[i+2]) {
					n, _ := strconv.Atoi(s[i : i+3])
					b.WriteByte(byte(n))
					i += 3
				} else {
					b.WriteByte(s[i])
					i++
				}
				continue
			default:
				b.WriteByte(c)
				continue
			}
			break
		}
		if !closed {
			return s
		}
	}
	return b.String()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
