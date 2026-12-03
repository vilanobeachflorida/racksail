package dns

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	mdns "github.com/miekg/dns"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// RecordType is a record type a zone holds.
type RecordType = capabilities.DNSRecordType

// Record types, as capabilities defines them.
const (
	TypeA     = capabilities.DNSA
	TypeAAAA  = capabilities.DNSAAAA
	TypeCNAME = capabilities.DNSCNAME
	TypeALIAS = capabilities.DNSALIAS
	TypeMX    = capabilities.DNSMX
	TypeTXT   = capabilities.DNSTXT
	TypeSRV   = capabilities.DNSSRV
	TypeCAA   = capabilities.DNSCAA
	TypeNS    = capabilities.DNSNS
	TypePTR   = capabilities.DNSPTR
	TypeTLSA  = capabilities.DNSTLSA
	TypeHTTPS = capabilities.DNSHTTPS
	TypeSVCB  = capabilities.DNSSVCB
	TypeDS    = capabilities.DNSDS
)

// maxValue bounds a record's value; long TXT records, such as DKIM keys,
// fit with room to spare.
const maxValue = 8192

// Values are kept as a zone file writes them, with names lowercase and
// without the final dot and TXT text without quotes: 203.0.113.10,
// mail.example.com, "10 mail.example.com" for MX, 0 issue "letsencrypt.org"
// for CAA.

// NormalizeValue checks a record's value for its type and returns it as
// specs keep it.
func NormalizeValue(t RecordType, value string) (string, error) {
	if t != TypeTXT {
		value = strings.TrimSpace(value)
	}
	switch {
	case strings.TrimSpace(value) == "":
		return "", errors.New("the record needs a value")
	case len(value) > maxValue:
		return "", fmt.Errorf("the value is longer than %d characters", maxValue)
	case strings.ContainsAny(value, "\x00\r\n"):
		return "", errors.New("the value has to be on one line")
	}
	switch t {
	case TypeA:
		addr, err := netip.ParseAddr(value)
		if err != nil || !addr.Is4() {
			return "", fmt.Errorf("%q isn't an IPv4 address", value)
		}
		return addr.String(), nil
	case TypeAAAA:
		addr, err := netip.ParseAddr(value)
		if err != nil || !addr.Is6() || addr.Is4In6() || addr.Zone() != "" {
			return "", fmt.Errorf("%q isn't an IPv6 address", value)
		}
		return addr.String(), nil
	case TypeCNAME, TypeNS, TypePTR, TypeALIAS:
		name := cleanName(value)
		if !validHostname(name) {
			return "", fmt.Errorf("%q isn't a fully qualified name", value)
		}
		return name, nil
	case TypeMX:
		f := strings.Fields(value)
		if len(f) != 2 {
			return "", errors.New("write an MX record as a preference and a mail server, such as 10 mail.example.com")
		}
		pref, err := uint16Field(f[0], "preference")
		if err != nil {
			return "", err
		}
		host := cleanName(f[1])
		if f[1] == "." {
			// A null MX (RFC 7505) says the domain takes no mail.
			if pref != 0 {
				return "", errors.New("a null MX, with . as its server, has the preference 0")
			}
			return "0 .", nil
		}
		if !validHostname(host) {
			return "", fmt.Errorf("%q isn't a mail server's fully qualified name", f[1])
		}
		return fmt.Sprintf("%d %s", pref, host), nil
	case TypeSRV:
		f := strings.Fields(value)
		if len(f) != 4 {
			return "", errors.New("write an SRV record as priority, weight, port and target, such as 10 5 5060 sip.example.com")
		}
		var nums [3]uint16
		for i, what := range []string{"priority", "weight", "port"} {
			n, err := uint16Field(f[i], what)
			if err != nil {
				return "", err
			}
			nums[i] = n
		}
		target := "."
		if f[3] != "." {
			target = cleanName(f[3])
			if !validHostname(target) {
				return "", fmt.Errorf("%q isn't a fully qualified name", f[3])
			}
		}
		return fmt.Sprintf("%d %d %d %s", nums[0], nums[1], nums[2], target), nil
	case TypeTXT:
		return normalizeTXT(value)
	case TypeCAA:
		return normalizeCAA(value)
	case TypeTLSA:
		rr, err := parseRR(TypeTLSA, value)
		if err != nil {
			return "", err
		}
		t := rr.(*mdns.TLSA)
		if _, err := hex.DecodeString(t.Certificate); err != nil {
			return "", fmt.Errorf("the certificate data %q isn't hexadecimal", t.Certificate)
		}
		return fmt.Sprintf("%d %d %d %s", t.Usage, t.Selector, t.MatchingType, strings.ToLower(t.Certificate)), nil
	case TypeDS:
		rr, err := parseRR(TypeDS, value)
		if err != nil {
			return "", err
		}
		d := rr.(*mdns.DS)
		if _, err := hex.DecodeString(d.Digest); err != nil {
			return "", fmt.Errorf("the digest %q isn't hexadecimal", d.Digest)
		}
		return fmt.Sprintf("%d %d %d %s", d.KeyTag, d.Algorithm, d.DigestType, strings.ToUpper(d.Digest)), nil
	case TypeHTTPS, TypeSVCB:
		return normalizeSVCB(t, value)
	}
	return "", fmt.Errorf("record type %q", t)
}

func uint16Field(s, what string) (uint16, error) {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("the %s %q isn't a number from 0 to 65535", what, s)
	}
	return uint16(n), nil
}

// parseRR reads rdata written as specs keep it with miekg/dns, which knows
// every type's syntax.
func parseRR(t RecordType, rdata string) (mdns.RR, error) {
	rr, err := mdns.NewRR("x. 3600 IN " + string(t) + " " + rdata)
	if err != nil {
		var pe *mdns.ParseError
		if errors.As(err, &pe) {
			return nil, fmt.Errorf("%q isn't a valid %s value", rdata, t)
		}
		return nil, err
	}
	if rr == nil {
		return nil, fmt.Errorf("%q isn't a valid %s value", rdata, t)
	}
	return rr, nil
}

// normalizeTXT keeps a TXT record's text as it is, unless it is written
// the way a zone file writes it, in quotes, which are taken off.
func normalizeTXT(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) && len(trimmed) > 1 {
		if rr, err := mdns.NewRR("x. 3600 IN TXT " + trimmed); err == nil && rr != nil {
			return joinTXT(rr.(*mdns.TXT).Txt), nil
		}
	}
	if !utf8.ValidString(value) {
		return "", errors.New("the text isn't valid UTF-8")
	}
	return value, nil
}

// joinTXT joins the strings of a parsed TXT record, which miekg/dns keeps
// with their escapes, into the text they hold.
func joinTXT(parts []string) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(unescapeTXT(p))
	}
	return b.String()
}

// unescapeTXT decodes \DDD and \X escapes.
func unescapeTXT(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		if i+3 < len(s) && isDigit(s[i+1]) && isDigit(s[i+2]) && isDigit(s[i+3]) {
			n, _ := strconv.Atoi(s[i+1 : i+4])
			if n <= 255 {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i+1])
		i++
	}
	return b.String()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// quoteTXT writes text as a zone file's TXT strings: quoted pieces of at
// most 255 bytes, cut between characters, with quotes, backslashes and
// every byte outside printable ASCII escaped, so the file stays ASCII.
func quoteTXT(text string) string {
	if text == "" {
		return `""`
	}
	var out []string
	for len(text) > 0 {
		n := min(255, len(text))
		for n < len(text) && n > 0 && !utf8.RuneStart(text[n]) {
			n--
		}
		if n == 0 {
			n = min(255, len(text))
		}
		out = append(out, escapeTXT(text[:n]))
		text = text[n:]
	}
	return strings.Join(out, " ")
}

func escapeTXT(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < ' ' || c > '~':
			fmt.Fprintf(&b, `\%03d`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

var caaTagPattern = lazyregexp.New(`^[a-z0-9]{1,15}$`)

// CAATags are the property tags certificate authorities know.
var CAATags = []string{"issue", "issuewild", "iodef", "issuemail", "issuevmc", "contactemail", "contactphone"}

// normalizeCAA reads flags, a tag and a value, quoting a value written
// without quotes.
func normalizeCAA(value string) (string, error) {
	flags, rest, ok := strings.Cut(strings.TrimSpace(value), " ")
	if !ok {
		return "", errors.New(`write a CAA record as flags, a tag and a value, such as 0 issue "letsencrypt.org"`)
	}
	tag, val, ok := strings.Cut(strings.TrimSpace(rest), " ")
	if !ok {
		return "", errors.New(`write a CAA record as flags, a tag and a value, such as 0 issue "letsencrypt.org"`)
	}
	tag = strings.ToLower(tag)
	if !caaTagPattern.MatchString(tag) {
		return "", fmt.Errorf("the CAA tag %q isn't letters and digits", tag)
	}
	f, err := strconv.ParseUint(flags, 10, 8)
	if err != nil {
		return "", fmt.Errorf("the CAA flags %q aren't a number from 0 to 255", flags)
	}
	val = strings.TrimSpace(val)
	if !strings.HasPrefix(val, `"`) {
		val = escapeTXT(val)
	}
	rr, err := parseRR(TypeCAA, fmt.Sprintf("%d %s %s", f, tag, val))
	if err != nil {
		return "", err
	}
	c := rr.(*mdns.CAA)
	return fmt.Sprintf("%d %s %s", c.Flag, c.Tag, escapeTXT(unescapeTXT(c.Value))), nil
}

// normalizeSVCB reads a priority, a target and parameters.
func normalizeSVCB(t RecordType, value string) (string, error) {
	f := strings.Fields(value)
	if len(f) < 2 {
		return "", fmt.Errorf("write an %s record as a priority, a target and parameters, such as 1 . alpn=h2,h3", t)
	}
	target := f[1]
	if target != "." {
		target = cleanName(target)
		if !validHostname(target) {
			return "", fmt.Errorf("%q isn't a fully qualified name", f[1])
		}
		f[1] = target + "."
	}
	rr, err := parseRR(t, strings.Join(f, " "))
	if err != nil {
		return "", err
	}
	var svcb *mdns.SVCB
	switch v := rr.(type) {
	case *mdns.SVCB:
		svcb = v
	case *mdns.HTTPS:
		svcb = &v.SVCB
	}
	if svcb.Priority == 0 && len(svcb.Value) > 0 {
		return "", errors.New("a record of priority 0 is an alias and takes no parameters")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d %s", svcb.Priority, target)
	for _, kv := range svcb.Value {
		fmt.Fprintf(&b, " %s=%q", kv.Key().String(), kv.String())
	}
	return b.String(), nil
}

// zoneData writes a normalized value as a zone file's rdata, with names
// fully qualified.
func zoneData(t RecordType, value string) string {
	switch t {
	case TypeCNAME, TypeNS, TypePTR, TypeALIAS:
		return value + "."
	case TypeMX:
		pref, host, _ := strings.Cut(value, " ")
		return pref + " " + fqdn(host)
	case TypeSRV:
		f := strings.Fields(value)
		if len(f) == 4 {
			f[3] = fqdn(f[3])
		}
		return strings.Join(f, " ")
	case TypeHTTPS, TypeSVCB:
		f := strings.SplitN(value, " ", 3)
		if len(f) >= 2 {
			f[1] = fqdn(f[1])
		}
		return strings.Join(f, " ")
	case TypeTXT:
		return quoteTXT(value)
	}
	return value
}

func fqdn(name string) string {
	if name == "." {
		return name
	}
	return name + "."
}

// targetOf returns the name a record points at, for the record types that
// point at one; empty otherwise, and for the root.
func targetOf(t RecordType, value string) string {
	var target string
	switch t {
	case TypeCNAME, TypeNS, TypePTR, TypeALIAS:
		target = value
	case TypeMX:
		_, target, _ = strings.Cut(value, " ")
	case TypeSRV:
		if f := strings.Fields(value); len(f) == 4 {
			target = f[3]
		}
	case TypeHTTPS, TypeSVCB:
		if f := strings.Fields(value); len(f) >= 2 {
			target = f[1]
		}
	}
	if target == "." {
		return ""
	}
	return target
}

// valueOf turns a record read with miekg/dns, from a zone file, a transfer
// or an answer, into its type and value as specs keep them; ok is false
// for types zones here don't hold.
func valueOf(rr mdns.RR) (RecordType, string, bool) {
	t := RecordType(mdns.TypeToString[rr.Header().Rrtype])
	if !slices.Contains(capabilities.DNSRecordTypes, t) {
		return "", "", false
	}
	var raw string
	switch v := rr.(type) {
	case *mdns.TXT:
		text := joinTXT(v.Txt)
		if _, err := NormalizeValue(t, text); err != nil {
			return "", "", false
		}
		return t, text, true
	case *mdns.CNAME:
		raw = v.Target
	case *mdns.NS:
		raw = v.Ns
	case *mdns.PTR:
		raw = v.Ptr
	case *mdns.MX:
		raw = fmt.Sprintf("%d %s", v.Preference, v.Mx)
	case *mdns.SRV:
		raw = fmt.Sprintf("%d %d %d %s", v.Priority, v.Weight, v.Port, v.Target)
	default:
		raw = strings.TrimPrefix(rr.String(), rr.Header().String())
	}
	value, err := NormalizeValue(t, strings.TrimSpace(raw))
	if err != nil {
		return "", "", false
	}
	return t, value, true
}
