package network

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/bits"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Country blocking reads the statistics files the five regional internet
// registries publish every day: which addresses each has allocated or
// assigned, to holders in which country. They are plain text, one record a
// line, as https://www.nro.net/statistics describes.

// Registry is one regional internet registry's statistics file.
type Registry struct {
	// Name is the registry as its files name it: arin, ripencc, apnic,
	// lacnic or afrinic.
	Name string
	// URL is its latest extended statistics file; MD5 the checksum file
	// published beside it.
	URL string
	MD5 string
}

// Registries are the five regional internet registries.
var Registries = []Registry{
	{Name: "afrinic", URL: "https://ftp.afrinic.net/pub/stats/afrinic/delegated-afrinic-extended-latest"},
	{Name: "apnic", URL: "https://ftp.apnic.net/stats/apnic/delegated-apnic-extended-latest"},
	{Name: "arin", URL: "https://ftp.arin.net/pub/stats/arin/delegated-arin-extended-latest"},
	{Name: "lacnic", URL: "https://ftp.lacnic.net/pub/stats/lacnic/delegated-lacnic-extended-latest"},
	{Name: "ripencc", URL: "https://ftp.ripe.net/pub/stats/ripencc/delegated-ripencc-extended-latest"},
}

func init() {
	for i := range Registries {
		Registries[i].MD5 = Registries[i].URL + ".md5"
	}
}

// maxDelegationFile bounds one registry's file; the largest are about 20 MB.
const maxDelegationFile = 128 << 20

// Delegations are one registry's networks, by country.
type Delegations struct {
	Registry string `json:"registry"`
	// Serial is the file's serial number, which grows with each one.
	Serial string `json:"serial"`
	// V4 and V6 are each country's networks, merged where they touch.
	V4 map[string][]string `json:"v4"`
	V6 map[string][]string `json:"v6"`
}

var (
	md5Pattern     = lazyregexp.New(`\b[0-9a-fA-F]{32}\b`)
	countryCode    = lazyregexp.New(`^[A-Z]{2}$`)
	errNoChecksum  = errors.New("the checksum file has no MD5 checksum")
	errNotVersion2 = errors.New("the file isn't a version 2 statistics file")
)

// CheckMD5 compares a file with the checksum file published beside it.
// The registries sign nothing, so this catches a download that broke off or
// was mangled; the connection to the registry is what vouches for it.
func CheckMD5(data, checksum []byte) error {
	want := md5Pattern.Find(checksum)
	if want == nil {
		return errNoChecksum
	}
	sum := md5.Sum(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), string(want)) {
		return fmt.Errorf("the file's MD5 checksum is %x, not the %s published beside it", sum, want)
	}
	return nil
}

// ParseDelegations reads a registry's extended statistics file. Records of
// networks allocated or assigned to a country are kept; the rest, such as
// autonomous systems, reserved space and summaries, are skipped. Networks
// of one country that touch are merged.
func ParseDelegations(r io.Reader) (*Delegations, error) {
	sc := bufio.NewScanner(io.LimitReader(r, maxDelegationFile))
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	d := &Delegations{V4: map[string][]string{}, V6: map[string][]string{}}
	v4 := map[string][]span4{}
	v6 := map[string][]netip.Prefix{}
	header := false
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		f := strings.Split(text, "|")
		if !header {
			// The version line: version|registry|serial|records|startdate|enddate|UTCoffset.
			if len(f) < 3 || (f[0] != "2" && f[0] != "2.3") {
				return nil, errNotVersion2
			}
			d.Registry, d.Serial, header = f[1], f[2], true
			continue
		}
		// Summary lines have * as the country and summary as the status.
		if len(f) < 7 || f[1] == "*" || (len(f) > 5 && f[5] == "summary") {
			continue
		}
		cc, typ, start, value, status := strings.ToUpper(f[1]), f[2], f[3], f[4], f[6]
		if status != "allocated" && status != "assigned" || !countryCode.MatchString(cc) || cc == "ZZ" {
			continue
		}
		switch typ {
		case "ipv4":
			addr, err := netip.ParseAddr(start)
			count, cerr := strconv.ParseUint(value, 10, 64)
			if err != nil || !addr.Is4() || cerr != nil || count == 0 || count > 1<<32 {
				return nil, fmt.Errorf("line %d: an IPv4 record isn't valid", line)
			}
			first := uint64(v4int(addr))
			if first+count > 1<<32 {
				return nil, fmt.Errorf("line %d: an IPv4 record goes past the end of the address space", line)
			}
			v4[cc] = append(v4[cc], span4{first: first, last: first + count - 1})
		case "ipv6":
			addr, err := netip.ParseAddr(start)
			length, lerr := strconv.Atoi(value)
			if err != nil || !addr.Is6() || addr.Is4In6() || lerr != nil || length < 0 || length > 128 {
				return nil, fmt.Errorf("line %d: an IPv6 record isn't valid", line)
			}
			v6[cc] = append(v6[cc], netip.PrefixFrom(addr, length).Masked())
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading the statistics file: %w", err)
	}
	if !header {
		return nil, errNotVersion2
	}
	for cc, spans := range v4 {
		d.V4[cc] = spanPrefixes(mergeSpans(spans))
	}
	for cc, list := range v6 {
		d.V6[cc] = mergePrefixes6(list)
	}
	return d, nil
}

// span4 is a range of IPv4 addresses as numbers.
type span4 struct{ first, last uint64 }

func v4int(a netip.Addr) uint32 {
	b := a.As4()
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func v4addr(n uint64) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)})
}

// mergeSpans sorts ranges and joins those that overlap or touch.
func mergeSpans(spans []span4) []span4 {
	slices.SortFunc(spans, func(a, b span4) int {
		switch {
		case a.first < b.first:
			return -1
		case a.first > b.first:
			return 1
		}
		return 0
	})
	var out []span4
	for _, s := range spans {
		if n := len(out); n > 0 && s.first <= out[n-1].last+1 {
			out[n-1].last = max(out[n-1].last, s.last)
			continue
		}
		out = append(out, s)
	}
	return out
}

// spanPrefixes covers ranges with the fewest networks.
func spanPrefixes(spans []span4) []string {
	var out []string
	for _, s := range spans {
		for first := s.first; first <= s.last; {
			// The largest block that starts here and fits.
			size := uint64(1) << bits.TrailingZeros32(uint32(first))
			if first == 0 {
				size = 1 << 32
			}
			for size > s.last-first+1 {
				size >>= 1
			}
			out = append(out, netip.PrefixFrom(v4addr(first), 32-bits.TrailingZeros64(size)).String())
			first += size
		}
	}
	return out
}

// mergePrefixes6 sorts IPv6 networks, drops those inside others, and joins
// pairs of halves into the network they make, as long as any do.
func mergePrefixes6(list []netip.Prefix) []string {
	for {
		slices.SortFunc(list, func(a, b netip.Prefix) int {
			if c := a.Addr().Compare(b.Addr()); c != 0 {
				return c
			}
			return a.Bits() - b.Bits()
		})
		var kept []netip.Prefix
		for _, p := range list {
			if n := len(kept); n > 0 && kept[n-1].Overlaps(p) && kept[n-1].Bits() <= p.Bits() {
				continue
			}
			kept = append(kept, p)
		}
		merged := false
		var out []netip.Prefix
		for i := 0; i < len(kept); i++ {
			p := kept[i]
			if i+1 < len(kept) && p.Bits() > 0 && p.Bits() == kept[i+1].Bits() {
				parent := netip.PrefixFrom(p.Addr(), p.Bits()-1).Masked()
				if parent.Addr() == p.Addr() && parent.Contains(kept[i+1].Addr()) {
					out = append(out, parent)
					merged = true
					i++
					continue
				}
			}
			out = append(out, p)
		}
		list = out
		if !merged {
			break
		}
	}
	strs := make([]string, len(list))
	for i, p := range list {
		strs[i] = p.String()
	}
	return strs
}

// CountryCache is what the agent keeps of the registries' files: each
// registry's networks by country, and when they were read.
type CountryCache struct {
	Registries map[string]*Delegations `json:"registries"`
	UpdatedAt  string                  `json:"updatedAt,omitempty"`
}

// Networks returns a country's IPv4 and IPv6 networks from every registry,
// merged.
func (c *CountryCache) Networks(cc string) (v4, v6 []string) {
	var spans []span4
	var p6 []netip.Prefix
	for _, d := range c.Registries {
		for _, s := range d.V4[cc] {
			if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Is4() {
				first := uint64(v4int(p.Masked().Addr()))
				spans = append(spans, span4{first: first, last: first + (uint64(1) << (32 - p.Bits())) - 1})
			}
		}
		for _, s := range d.V6[cc] {
			if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Is6() {
				p6 = append(p6, p.Masked())
			}
		}
	}
	if len(spans) > 0 {
		v4 = spanPrefixes(mergeSpans(spans))
	}
	if len(p6) > 0 {
		v6 = mergePrefixes6(p6)
	}
	return v4, v6
}

// CountryOf returns the country whose networks an address is in, from the
// first registry that has it, or "" when none does.
func (c *CountryCache) CountryOf(addr netip.Addr) string {
	addr = addr.Unmap()
	for _, name := range slices.Sorted(maps.Keys(c.Registries)) {
		d := c.Registries[name]
		lists := d.V6
		if addr.Is4() {
			lists = d.V4
		}
		for _, cc := range slices.Sorted(maps.Keys(lists)) {
			for _, s := range lists[cc] {
				if p, err := netip.ParsePrefix(s); err == nil && p.Contains(addr) {
					return cc
				}
			}
		}
	}
	return ""
}

// Sizes counts each country's networks.
func (c *CountryCache) Sizes() map[string]IPCount {
	out := map[string]IPCount{}
	for _, d := range c.Registries {
		for cc, list := range d.V4 {
			n := out[cc]
			n.V4 += len(list)
			out[cc] = n
		}
		for cc, list := range d.V6 {
			n := out[cc]
			n.V6 += len(list)
			out[cc] = n
		}
	}
	return out
}

// trimSpace drops a byte order mark and surrounding space some mirrors add.
func trimSpace(b []byte) []byte {
	return bytes.TrimSpace(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")))
}
