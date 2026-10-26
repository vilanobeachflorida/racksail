package network

import (
	"bytes"
	"crypto/md5"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

const sampleDelegations = `# A comment line
2|ripencc|1760745599|7|19830705|20261017|+0200
ripencc|*|asn|*|1|summary
ripencc|*|ipv4|*|5|summary
ripencc|*|ipv6|*|2|summary
ripencc|FR|asn|2200|1|19930901|allocated|x
ripencc|FR|ipv4|2.0.0.0|1048576|20100712|allocated|x
ripencc|FR|ipv4|2.16.0.0|768|20100712|assigned|x
ripencc|FR|ipv4|2.16.3.0|256|20100712|assigned|x
ripencc|DE|ipv4|5.1.0.0|1000|20100712|allocated|x
ripencc|ZZ|ipv4|5.2.0.0|256|20100712|reserved|x
ripencc|FR|ipv6|2001:660::|32|19990805|allocated|x
ripencc|FR|ipv6|2001:661::|32|19990805|allocated|x
ripencc|DE|ipv6|2a00::|22|20100101|available|x
`

func TestParseDelegations(t *testing.T) {
	d, err := ParseDelegations(strings.NewReader(sampleDelegations))
	if err != nil {
		t.Fatal(err)
	}
	if d.Registry != "ripencc" || d.Serial != "1760745599" {
		t.Errorf("header = %s %s", d.Registry, d.Serial)
	}
	// 2.16.0.0 with 768 addresses and the 256 after it make one /22.
	if !slices.Equal(d.V4["FR"], []string{"2.0.0.0/12", "2.16.0.0/22"}) {
		t.Errorf("FR = %v", d.V4["FR"])
	}
	// 1000 addresses from 5.1.0.0 aren't a network: the fewest that cover
	// them.
	if !slices.Equal(d.V4["DE"], []string{"5.1.0.0/23", "5.1.2.0/24", "5.1.3.0/25", "5.1.3.128/26", "5.1.3.192/27", "5.1.3.224/29"}) {
		t.Errorf("DE = %v", d.V4["DE"])
	}
	if !slices.Equal(d.V6["FR"], []string{"2001:660::/31"}) || len(d.V6["DE"]) != 0 || len(d.V4["ZZ"]) != 0 {
		t.Errorf("v6 FR = %v, DE = %v, ZZ = %v", d.V6["FR"], d.V6["DE"], d.V4["ZZ"])
	}
	for name, bad := range map[string]string{
		"no header":       "ripencc|FR|ipv4|2.0.0.0|256|20100712|allocated\n",
		"version 1":       "1|ripencc|1|1|19830705|20261017|+0200\n",
		"a bad address":   "2|arin|1|1|1|1|+0000\nar|US|ipv4|3.0.0|256|1|allocated\n",
		"past the end":    "2|arin|1|1|1|1|+0000\nar|US|ipv4|255.255.255.0|512|1|allocated\n",
		"no size":         "2|arin|1|1|1|1|+0000\nar|US|ipv4|3.0.0.0|0|1|allocated\n",
		"a bad v6 length": "2|arin|1|1|1|1|+0000\nar|US|ipv6|2001:db8::|129|1|allocated\n",
		"empty":           "",
	} {
		if _, err := ParseDelegations(strings.NewReader(bad)); err == nil {
			t.Errorf("%s: should fail", name)
		}
	}
}

func TestCheckMD5(t *testing.T) {
	data := []byte(sampleDelegations)
	sum := md5.Sum(data)
	for _, format := range []string{"MD5 (delegated-ripencc-extended-latest) = %x\n", "%x  delegated-arin-extended-20261017\n", "%X"} {
		if err := CheckMD5(data, fmt.Appendf(nil, format, sum)); err != nil {
			t.Errorf("format %q: %v", format, err)
		}
	}
	if err := CheckMD5(append(data, 'x'), fmt.Appendf(nil, "%x", sum)); err == nil {
		t.Error("a changed file passed")
	}
	if err := CheckMD5(data, []byte("no checksum here")); err == nil {
		t.Error("a checksum file without a checksum passed")
	}
}

func TestCountryCacheMergesRegistries(t *testing.T) {
	c := &CountryCache{Registries: map[string]*Delegations{
		"a": {V4: map[string][]string{"XX": {"10.0.0.0/25"}}, V6: map[string][]string{"XX": {"fd00::/33"}}},
		"b": {V4: map[string][]string{"XX": {"10.0.0.128/25", "10.0.2.0/24"}}, V6: map[string][]string{"XX": {"fd00:0:8000::/33"}}},
	}}
	v4, v6 := c.Networks("XX")
	if !slices.Equal(v4, []string{"10.0.0.0/24", "10.0.2.0/24"}) || !slices.Equal(v6, []string{"fd00::/32"}) {
		t.Errorf("networks = %v, %v", v4, v6)
	}
	if sizes := c.Sizes(); sizes["XX"].V4 != 3 || sizes["XX"].V6 != 2 {
		t.Errorf("sizes = %+v", sizes)
	}
	if v4, v6 := c.Networks("YY"); v4 != nil || v6 != nil {
		t.Errorf("a country with nothing = %v, %v", v4, v6)
	}
}

func TestSimulatedRegistriesParse(t *testing.T) {
	for _, r := range Registries {
		data := simDelegations(r.Name)
		d, err := ParseDelegations(bytes.NewReader(data))
		if err != nil || d.Registry != r.Name {
			t.Errorf("%s: %+v, %v", r.Name, d, err)
		}
	}
}

func FuzzParseDelegations(f *testing.F) {
	f.Add([]byte(sampleDelegations))
	f.Add([]byte("2|arin|1|1|1|1|+0000\nar|US|ipv4|0.0.0.0|4294967296|1|allocated\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := ParseDelegations(bytes.NewReader(data))
		if err != nil {
			return
		}
		for cc, list := range d.V4 {
			var prev netip.Prefix
			for _, s := range list {
				p, err := netip.ParsePrefix(s)
				if err != nil || !p.Addr().Is4() || p != p.Masked() {
					t.Fatalf("%s: %q isn't an IPv4 network", cc, s)
				}
				if prev.IsValid() && prev.Overlaps(p) {
					t.Fatalf("%s: %s overlaps %s", cc, prev, p)
				}
				prev = p
			}
		}
		for cc, list := range d.V6 {
			for _, s := range list {
				if p, err := netip.ParsePrefix(s); err != nil || !p.Addr().Is6() {
					t.Fatalf("%s: %q isn't an IPv6 network", cc, s)
				}
			}
		}
	})
}
