package dns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	mdns "github.com/miekg/dns"
)

// fakeNet is a small internet of zones and their name servers, which
// answers as public resolvers and authoritative servers do, for tests of
// what the module asks the world.
type fakeNet struct {
	mu    sync.Mutex
	zones map[string]*fakeZone
	addrs map[string][]netip.Addr
	asked []string
}

type fakeZone struct {
	name    string
	servers map[string]string
	serial  uint32
	rrs     []mdns.RR
	// transfers lists the addresses allowed to transfer the zone.
	transfers []string
}

func newFakeNet() *fakeNet {
	return &fakeNet{zones: map[string]*fakeZone{}, addrs: map[string][]netip.Addr{}}
}

// add puts a zone on the fake internet, its records written as zone file
// lines with fully qualified names.
func (f *fakeNet) add(t *testing.T, zone string, servers map[string]string, records ...string) *fakeZone {
	t.Helper()
	z := &fakeZone{name: zone, servers: servers, serial: 2026101901}
	for _, r := range records {
		rr, err := mdns.NewRR(r)
		if err != nil {
			t.Fatalf("%s: %v", r, err)
		}
		z.rrs = append(z.rrs, rr)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.zones[zone] = z
	return z
}

func (f *fakeNet) zoneFor(name string) *fakeZone {
	for n := name; n != ""; n = parentZone(n) {
		if z, ok := f.zones[n]; ok {
			return z
		}
	}
	return nil
}

func isPublic(addr string) bool {
	return slices.ContainsFunc(PublicResolvers, func(p PublicResolver) bool { return p.Address == addr })
}

func (z *fakeZone) answer(name string, qtype uint16) []mdns.RR {
	var out []mdns.RR
	if name == z.name {
		switch qtype {
		case mdns.TypeNS:
			for ns := range z.servers {
				rr, _ := mdns.NewRR(fmt.Sprintf("%s. 3600 IN NS %s.", z.name, ns))
				out = append(out, rr)
			}
			slices.SortFunc(out, func(a, b mdns.RR) int { return strings.Compare(a.String(), b.String()) })
			return out
		case mdns.TypeSOA:
			rr, _ := mdns.NewRR(fmt.Sprintf("%s. 3600 IN SOA ns.%s. hostmaster.%s. %d 3600 600 1209600 3600", z.name, z.name, z.name, z.serial))
			return []mdns.RR{rr}
		}
	}
	for _, rr := range z.rrs {
		h := rr.Header()
		if cleanName(h.Name) != name {
			continue
		}
		if h.Rrtype == qtype || (h.Rrtype == mdns.TypeCNAME && qtype != mdns.TypeCNAME) {
			out = append(out, rr)
		}
	}
	return out
}

func (f *fakeNet) Exchange(ctx context.Context, q *mdns.Msg, server string) (*mdns.Msg, error) {
	host, _, _ := net.SplitHostPort(server)
	name, qtype := cleanName(q.Question[0].Name), q.Question[0].Qtype
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, host+" "+name+" "+mdns.TypeToString[qtype])
	resp := new(mdns.Msg)
	resp.SetReply(q)
	if isPublic(host) {
		// Resolvers know where every zone's name servers are.
		if qtype == mdns.TypeA {
			for _, z := range f.zones {
				if a, ok := z.servers[name]; ok {
					rr, _ := mdns.NewRR(fmt.Sprintf("%s. 3600 IN A %s", name, a))
					resp.Answer = append(resp.Answer, rr)
					return resp, nil
				}
			}
		}
		z := f.zoneFor(name)
		if z == nil {
			resp.Rcode = mdns.RcodeNameError
			return resp, nil
		}
		resp.Answer = z.answer(name, qtype)
		return resp, nil
	}
	// The zones the server serves; the nearest one to the name answers.
	var z *fakeZone
	for _, cand := range f.zones {
		if !inZone(name, cand.name) || (z != nil && len(cand.name) < len(z.name)) {
			continue
		}
		for _, a := range cand.servers {
			if a == host {
				z = cand
			}
		}
	}
	if z == nil {
		resp.Rcode = mdns.RcodeRefused
		return resp, nil
	}
	if child := f.zoneFor(name); child != nil && child != z && inZone(child.name, z.name) {
		if qtype == mdns.TypeDS && name == child.name {
			resp.Authoritative = true
			resp.Answer = z.answer(name, mdns.TypeDS)
			return resp, nil
		}
		resp.Ns = child.answer(child.name, mdns.TypeNS)
		for ns, a := range child.servers {
			if inZone(ns, child.name) {
				rr, _ := mdns.NewRR(fmt.Sprintf("%s. 3600 IN A %s", ns, a))
				resp.Extra = append(resp.Extra, rr)
			}
		}
		return resp, nil
	}
	resp.Authoritative = true
	resp.Answer = z.answer(name, qtype)
	return resp, nil
}

func (f *fakeNet) Transfer(ctx context.Context, zone, server string, key *TSIGKey) ([]mdns.RR, error) {
	host, _, _ := net.SplitHostPort(server)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, host+" "+zone+" AXFR")
	z, ok := f.zones[zone]
	if !ok || !slices.Contains(z.transfers, host) {
		return nil, errors.New("transfer refused")
	}
	soa := z.answer(zone, mdns.TypeSOA)
	out := append(slices.Clone(soa), z.answer(zone, mdns.TypeNS)...)
	out = append(out, z.rrs...)
	return append(out, soa...), nil
}

func (f *fakeNet) LookupAddrs(ctx context.Context, name string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.addrs[name]; ok {
		return a, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func (f *fakeNet) setAddrs(name string, addrs ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []netip.Addr
	for _, a := range addrs {
		out = append(out, netip.MustParseAddr(a))
	}
	f.addrs[name] = out
}

func TestAddressLookupsAskResolvers(t *testing.T) {
	f := newFakeNet()
	f.add(t, "example.org", map[string]string{"ns1.example.org": "192.0.2.53"},
		"lb.example.org. 3600 IN A 198.51.100.7", "lb.example.org. 3600 IN AAAA 2001:db8::7")
	ctx := context.Background()
	got, err := lookupAddrs(ctx, f, []string{"9.9.9.9:53"}, "lb.example.org")
	if err != nil || len(got) != 2 || got[0].String() != "198.51.100.7" || got[1].String() != "2001:db8::7" {
		t.Errorf("lb.example.org = %v, %v", got, err)
	}
	var dnsErr *net.DNSError
	if _, err := lookupAddrs(ctx, f, []string{"9.9.9.9:53"}, "missing.example.net"); !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
		t.Errorf("a name nobody serves: %v", err)
	}
	if _, err := lookupAddrs(ctx, f, nil, "lb.example.org"); err == nil {
		t.Error("a server without resolvers found addresses")
	}
}
