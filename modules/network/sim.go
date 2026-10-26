package network

import (
	"crypto/md5"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server has no network, so it serves the registries'
// statistics files from here: a few networks of the documentation and
// benchmarking ranges for a handful of countries, in the registries' own
// format, with the checksum files published beside them.

// simAllocations are the simulated registries' records: country, type,
// start and size as the files write them.
var simAllocations = map[string][][4]string{
	"afrinic": {{"ZA", "ipv4", "198.18.0.0", "16384"}, {"KE", "ipv4", "198.18.64.0", "4096"}, {"ZA", "ipv6", "2001:db8:a000::", "36"}},
	"apnic":   {{"CN", "ipv4", "198.18.128.0", "16384"}, {"CN", "ipv4", "198.18.192.0", "8192"}, {"KP", "ipv4", "198.19.0.0", "1024"}, {"JP", "ipv4", "198.19.16.0", "4096"}, {"CN", "ipv6", "2001:db8:c000::", "34"}},
	"arin":    {{"US", "ipv4", "198.51.100.0", "256"}, {"US", "ipv4", "198.19.32.0", "8192"}, {"CA", "ipv4", "198.19.64.0", "4096"}, {"US", "ipv6", "2001:db8:1000::", "36"}},
	"lacnic":  {{"BR", "ipv4", "198.19.96.0", "8192"}, {"AR", "ipv4", "198.19.128.0", "2048"}, {"BR", "ipv6", "2001:db8:e000::", "36"}},
	"ripencc": {{"DE", "ipv4", "198.19.160.0", "4096"}, {"RU", "ipv4", "198.19.176.0", "6144"}, {"RU", "ipv4", "198.19.200.0", "1024"}, {"NL", "ipv4", "203.0.113.0", "256"}, {"RU", "ipv6", "2001:db8:8000::", "35"}},
}

// simDelegations renders a simulated registry's statistics file.
func simDelegations(registry string) []byte {
	records := simAllocations[registry]
	var b strings.Builder
	fmt.Fprintf(&b, "2|%s|20261018|%d|19830101|20261017|+0000\n", registry, len(records))
	counts := map[string]int{}
	for _, r := range records {
		counts[r[1]]++
	}
	for _, typ := range []string{"asn", "ipv4", "ipv6"} {
		fmt.Fprintf(&b, "%s|*|%s|*|%d|summary\n", registry, typ, counts[typ])
	}
	for _, r := range records {
		fmt.Fprintf(&b, "%s|%s|%s|%s|%s|20100101|allocated|sim-%s\n", registry, r[0], r[1], r[2], r[3], strings.ToLower(r[0]))
	}
	fmt.Fprintf(&b, "%s|ZZ|ipv4|198.19.240.0|4096|20100101|available\n", registry)
	return []byte(b.String())
}

func init() {
	for _, r := range Registries {
		data := simDelegations(r.Name)
		sim.RegisterDownload(r.URL, data)
		sim.RegisterDownload(r.MD5, fmt.Appendf(nil, "MD5 (%s) = %x\n", path.Base(r.URL), md5.Sum(data)))
	}
}
