package dns

import (
	"fmt"
	"net/netip"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Names in specs are lowercase and have no final dot. A zone's name is
// fully qualified, such as example.com or 113.0.203.in-addr.arpa; a record's
// name is relative to its zone: @ for the zone's own name, www, *.dev or
// _dmarc.

// Apex is the relative name of a zone's own name.
const Apex = "@"

// maxName is the longest name DNS carries, without the final dot.
const maxName = 253

var labelPattern = lazyregexp.New(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)

// cleanName lowercases a name and drops its final dot and surrounding
// spaces, as people type names.
func cleanName(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
}

// unservedDomains are the special-use domains resolvers never ask name
// servers about (RFC 6761 and RFC 7686), so a zone in them could never
// answer. Racksail's own catalog zone is named under invalid.
var unservedDomains = []string{"invalid", "localhost", "onion"}

// unservedName reports whether name is in one of the unservedDomains.
func unservedName(name string) bool {
	for _, d := range unservedDomains {
		if name == d || strings.HasSuffix(name, "."+d) {
			return true
		}
	}
	return false
}

// validZoneName reports whether name can be a zone's: a fully qualified
// name of at least two labels, without a wildcard.
func validZoneName(name string) bool {
	return capabilities.ValidDNSName(name) && !strings.HasPrefix(name, "*.") && strings.Contains(name, ".")
}

// publicSuffix reports whether name is a public suffix, under which others
// register their own names, as Mozilla's public suffix list says: one a
// registry keeps, such as co.uk, or one a company hands out names under,
// such as github.io, which registry is false for. A zone there would take
// every name below it from the accounts that hold them.
func publicSuffix(name string) (suffix, registry bool) {
	ps, icann := publicsuffix.PublicSuffix(name)
	return ps == name, icann
}

// validRelativeName reports whether name is a record's name relative to a
// zone: @, or labels of letters, digits, hyphens and underscores, of which
// only the first may be the wildcard *.
func validRelativeName(name string) bool {
	if name == Apex {
		return true
	}
	if name == "" || len(name) > maxName {
		return false
	}
	for i, label := range strings.Split(name, ".") {
		if label == "*" && i == 0 {
			continue
		}
		if !labelPattern.MatchString(label) {
			return false
		}
	}
	return true
}

// absoluteName turns a record's relative name into the fully qualified
// name it has in zone.
func absoluteName(rel, zone string) string {
	if rel == Apex || rel == "" {
		return zone
	}
	return rel + "." + zone
}

// relativeName turns a fully qualified name into one relative to zone;
// ok is false for a name outside the zone.
func relativeName(fqdn, zone string) (string, bool) {
	fqdn = cleanName(fqdn)
	switch {
	case fqdn == zone:
		return Apex, true
	case strings.HasSuffix(fqdn, "."+zone):
		return strings.TrimSuffix(fqdn, "."+zone), true
	}
	return "", false
}

// inZone reports whether a fully qualified name is zone's own or below it.
func inZone(name, zone string) bool {
	return name == zone || strings.HasSuffix(name, "."+zone)
}

// validHostname reports whether name can be the target of a record: a
// fully qualified name of labels that may hold underscores, as the targets
// of DKIM and service records do.
func validHostname(name string) bool {
	if name == "" || len(name) > maxName || !strings.Contains(name, ".") {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !labelPattern.MatchString(label) {
			return false
		}
	}
	return true
}

// isReverseZone reports whether a zone holds reverse records.
func isReverseZone(name string) bool {
	return strings.HasSuffix(name, ".in-addr.arpa") || strings.HasSuffix(name, ".ip6.arpa")
}

// ReverseZone returns the name of the reverse zone of an address block:
// whole octets for IPv4 (/8, /16 or /24) and whole nibbles for IPv6, such
// as 113.0.203.in-addr.arpa for 203.0.113.0/24.
func ReverseZone(prefix netip.Prefix) (string, error) {
	prefix = prefix.Masked()
	addr, bits := prefix.Addr(), prefix.Bits()
	switch {
	case addr.Is4():
		if bits != 8 && bits != 16 && bits != 24 {
			return "", fmt.Errorf("an IPv4 reverse zone covers a /8, /16 or /24, not a /%d", bits)
		}
		octets := addr.As4()
		parts := make([]string, 0, bits/8)
		for i := bits/8 - 1; i >= 0; i-- {
			parts = append(parts, fmt.Sprint(octets[i]))
		}
		return strings.Join(parts, ".") + ".in-addr.arpa", nil
	case addr.Is6():
		if bits%4 != 0 || bits < 4 || bits > 124 {
			return "", fmt.Errorf("an IPv6 reverse zone covers whole nibbles, a prefix length from 4 to 124 that divides by 4, not /%d", bits)
		}
		return nibbles(addr, bits/4) + ".ip6.arpa", nil
	}
	return "", fmt.Errorf("%s isn't an address block", prefix)
}

// ReverseName returns the fully qualified name of an address's PTR record.
func ReverseName(addr netip.Addr) string {
	addr = addr.Unmap()
	if addr.Is4() {
		o := addr.As4()
		return fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa", o[3], o[2], o[1], o[0])
	}
	return nibbles(addr, 32) + ".ip6.arpa"
}

// nibbles writes the first n nibbles of an IPv6 address in reverse order.
func nibbles(addr netip.Addr, n int) string {
	const hex = "0123456789abcdef"
	b := addr.As16()
	parts := make([]string, 0, n)
	for i := n - 1; i >= 0; i-- {
		v := b[i/2]
		if i%2 == 0 {
			v >>= 4
		}
		parts = append(parts, string(hex[v&0xf]))
	}
	return strings.Join(parts, ".")
}

// reversePrefix returns the address block a reverse zone covers; ok is
// false for a zone that isn't one, or covers part of an octet.
func reversePrefix(zone string) (netip.Prefix, bool) {
	if rest, ok := strings.CutSuffix(zone, ".in-addr.arpa"); ok {
		labels := strings.Split(rest, ".")
		if len(labels) > 4 {
			return netip.Prefix{}, false
		}
		var octets [4]byte
		for i, l := range labels {
			var v int
			if _, err := fmt.Sscanf(l, "%d", &v); err != nil || v < 0 || v > 255 || fmt.Sprint(v) != l {
				return netip.Prefix{}, false
			}
			octets[len(labels)-1-i] = byte(v)
		}
		return netip.PrefixFrom(netip.AddrFrom4(octets), len(labels)*8), true
	}
	if rest, ok := strings.CutSuffix(zone, ".ip6.arpa"); ok {
		labels := strings.Split(rest, ".")
		if len(labels) > 31 {
			return netip.Prefix{}, false
		}
		var b [16]byte
		for i, l := range labels {
			if len(l) != 1 || !strings.Contains("0123456789abcdef", l) {
				return netip.Prefix{}, false
			}
			v := byte(strings.Index("0123456789abcdef", l))
			pos := len(labels) - 1 - i
			if pos%2 == 0 {
				b[pos/2] |= v << 4
			} else {
				b[pos/2] |= v
			}
		}
		return netip.PrefixFrom(netip.AddrFrom16(b), len(labels)*4), true
	}
	return netip.Prefix{}, false
}

// A provider that routes a block smaller than a /24 to a customer delegates
// its reverse names as RFC 2317 describes: the /24's reverse zone points
// each address's name, such as 9.113.0.203.in-addr.arpa, at a name in a
// zone of the block's own, 9.8-29.113.0.203.in-addr.arpa, under a label
// the provider chooses. Such a classless zone keeps its block in its spec,
// and its PTR records are named by the last octet of their address.

// ParseClassless reads the block of a classless reverse zone: an IPv4
// network of 25 to 32 bits, written as its first address and length.
func ParseClassless(block string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(block)
	switch {
	case err != nil || !p.Addr().Is4():
		return netip.Prefix{}, fmt.Errorf("%q isn't an IPv4 network such as 203.0.113.8/29", block)
	case p.Bits() < 25:
		return netip.Prefix{}, fmt.Errorf("a /%d covers whole octets, which a reverse zone of its own covers", p.Bits())
	case p.Masked() != p:
		return netip.Prefix{}, fmt.Errorf("%s isn't where a /%d starts; that is %s", p.Addr(), p.Bits(), p.Masked().Addr())
	}
	return p, nil
}

// octetZone is the reverse zone of the /24 an IPv4 address is in.
func octetZone(addr netip.Addr) string {
	o := addr.As4()
	return fmt.Sprintf("%d.%d.%d.in-addr.arpa", o[2], o[1], o[0])
}

// ClasslessZone is the name RFC 2317 suggests for a block's zone when its
// provider names none: its first octet and its length, joined by a hyphen,
// below the /24's reverse zone, such as 8-29.113.0.203.in-addr.arpa.
func ClasslessZone(block netip.Prefix) string {
	return fmt.Sprintf("%d-%d.%s", block.Addr().As4()[3], block.Bits(), octetZone(block.Addr()))
}

// checkClassless checks a classless zone's name against its block: one
// label below the reverse zone of the /24 the block is in.
func checkClassless(name string, block netip.Prefix) error {
	label, rest, ok := strings.Cut(name, ".")
	if !ok || rest != octetZone(block.Addr()) || !labelPattern.MatchString(label) {
		return fmt.Errorf("the zone of %s is a name of its own below %s, such as %s", block, octetZone(block.Addr()), ClasslessZone(block))
	}
	return nil
}

// classlessName is the name a PTR record of an address has in the
// classless zone of a block that holds it.
func classlessName(addr netip.Addr, zone string) string {
	return fmt.Sprintf("%d.%s", addr.As4()[3], zone)
}

// reverseAddress reads the IPv4 address a full in-addr.arpa name is the
// reverse name of, such as 203.0.113.9 for 9.113.0.203.in-addr.arpa.
func reverseAddress(name string) (netip.Addr, bool) {
	p, ok := reversePrefix(name)
	if !ok || !p.Addr().Is4() || p.Bits() != 32 {
		return netip.Addr{}, false
	}
	return p.Addr(), true
}

// parentZone returns the name above a zone's, such as com for example.com;
// empty for a top-level name.
func parentZone(name string) string {
	_, parent, ok := strings.Cut(name, ".")
	if !ok {
		return ""
	}
	return parent
}
