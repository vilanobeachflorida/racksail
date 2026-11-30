package linux

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The cluster's sets of networks and ports read back as the elements the
// cluster module writes, and keep them when a new ruleset is applied.
func TestNftClusterPortSets(t *testing.T) {
	out := []byte(`{"nftables":[{"set":{"family":"inet","name":"cluster_tcp_v4","table":"racksail","type":["ipv4_addr","inet_service"],"flags":["interval"],
		"elem":[{"concat":["10.0.0.12",3306]},{"concat":[{"prefix":{"addr":"10.0.1.0","len":24}},5432]},
		{"concat":[{"range":["10.0.0.13","10.0.0.13"]},{"range":[3307,3307]}]},{"concat":[{"range":["10.0.0.20","10.0.0.29"]},3306]}]}}]}`)
	elems, err := parseNftSet(out)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range elems {
		got = append(got, e.Value)
	}
	if strings.Join(got, ", ") != "10.0.0.12 . 3306, 10.0.0.13 . 3307, 10.0.1.0/24 . 5432" {
		t.Errorf("elements = %q", got)
	}
	list, err := elementList(elems, false)
	if err != nil || list != "{ 10.0.0.12 . 3306, 10.0.0.13 . 3307, 10.0.1.0/24 . 5432 }" {
		t.Errorf("element list = %q, %v", list, err)
	}
	if _, err := elementPart(system.SetElement{Value: "10.0.0.12 . 3306 }"}, false); err == nil {
		t.Error("an element with more after its port was written")
	}

	sets := parseKeptSets([]byte(`{"nftables":[{"set":{"family":"inet","name":"cluster_tcp_v4","table":"racksail","flags":["interval"]}},
		{"set":{"family":"inet","name":"cluster_v6","table":"racksail","flags":["interval"]}},
		{"set":{"family":"inet","name":"allow_v4","table":"racksail","flags":["interval"]}}]}`))
	var kept []string
	for _, s := range sets {
		kept = append(kept, s.ref.Set)
	}
	if strings.Join(kept, ", ") != "cluster_tcp_v4, cluster_v6" {
		t.Errorf("kept sets = %q", kept)
	}
}

// The ports the cluster opens for what runs on a server read back as it
// writes them, ranges of ports and every address included, however an
// interval set lists them.
func TestNftClusterOpenSets(t *testing.T) {
	out := []byte(`{"nftables":[{"set":{"family":"inet","name":"cluster_open_udp_v4","table":"racksail","type":["ipv4_addr","inet_service"],"flags":["interval"],
		"elem":[{"concat":[{"prefix":{"addr":"0.0.0.0","len":0}},53]},{"concat":[{"range":["0.0.0.0","255.255.255.255"]},{"range":[60000,61000]}]},
		{"concat":[{"range":["192.0.2.0","192.0.2.255"]},{"range":[443,443]}]},{"concat":["198.51.100.7",{"range":[9000,8000]}]}]}}]}`)
	elems, err := parseNftSet(out)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range elems {
		got = append(got, e.Value)
	}
	if strings.Join(got, ", ") != "0.0.0.0/0 . 53, 0.0.0.0/0 . 60000-61000, 192.0.2.0/24 . 443" {
		t.Errorf("elements = %q", got)
	}
	list, err := elementList(elems, false)
	if err != nil || list != "{ 0.0.0.0/0 . 53, 0.0.0.0/0 . 60000-61000, 192.0.2.0/24 . 443 }" {
		t.Errorf("element list = %q, %v", list, err)
	}
	v6 := []byte(`{"nftables":[{"set":{"family":"inet","name":"cluster_open_tcp_v6","table":"racksail","type":["ipv6_addr","inet_service"],"flags":["interval"],
		"elem":[{"concat":[{"prefix":{"addr":"::","len":0}},{"range":[53,53]}]},{"concat":[{"range":["2001:db8::","2001:db8::ffff:ffff:ffff:ffff"]},8080]}]}}]}`)
	if elems, err = parseNftSet(v6); err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, e := range elems {
		got = append(got, e.Value)
	}
	if strings.Join(got, ", ") != "2001:db8::/64 . 8080, ::/0 . 53" {
		t.Errorf("IPv6 elements = %q", got)
	}
}
