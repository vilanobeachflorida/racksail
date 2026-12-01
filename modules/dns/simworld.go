package dns

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	mdns "github.com/miekg/dns"

	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// SimulatedWorld is the internet as a simulated server finds it, for
// racksail dev, whose server has no network. Its one name server is the
// server's own Knot DNS, which answers for the zones it has loaded, from
// their files and the records set in them since. The names those zones
// give their name servers lead to the addresses Knot DNS listens on, as
// glue at the zones' parents would, and every resolver answers from what
// it serves. No other name exists, and no other server answers, so what
// the panel checks the world for, such as a mail domain's records, is
// what the simulated server publishes.
func SimulatedWorld(m *sim.Machine) Resolver { return simWorld{m: m} }

type simWorld struct{ m *sim.Machine }

// cnameHops is how many CNAMEs an answer follows before it gives up.
const cnameHops = 8

// served reads what the simulated Knot DNS serves: the records of each
// zone it has loaded, by zone, and the addresses it answers on.
func (w simWorld) served(ctx context.Context) (map[string][]mdns.RR, []netip.Addr) {
	files := w.m.Backend().Files
	raw, err := files.ReadFile(ctx, simStateFile, 0)
	if err != nil {
		return nil, nil
	}
	var k knotSim
	if err := json.Unmarshal(raw, &k); err != nil {
		return nil, nil
	}
	conf, _ := files.ReadFile(ctx, KnotConfigFile, 0)
	zones := map[string][]mdns.RR{}
	for name, z := range k.Zones {
		if !z.Loaded || !z.Configured || name == CatalogZone {
			continue
		}
		data, err := files.ReadFile(ctx, zoneFilePath(name), 0)
		if err != nil {
			continue
		}
		var rrs []mdns.RR
		zp := mdns.NewZoneParser(bytes.NewReader(data), name+".", zoneFilePath(name))
		for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
			// Knot DNS serves the serial it keeps, not the file's.
			if soa, isSOA := rr.(*mdns.SOA); isSOA {
				soa.Serial = z.Serial
			}
			rrs = append(rrs, rr)
		}
		for owner, values := range z.Dynamic {
			for _, v := range values {
				if rr, err := mdns.NewRR(fmt.Sprintf("%s. 60 IN TXT %s", owner, v)); err == nil {
					rrs = append(rrs, rr)
				}
			}
		}
		zones[name] = rrs
	}
	return zones, listenAddrs(string(conf))
}

// listenAddrs reads the addresses knot.conf has Knot DNS answer on, on
// port 53, without the loopback ones only the server itself reaches.
func listenAddrs(conf string) []netip.Addr {
	var out []netip.Addr
	for _, line := range strings.Split(conf, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || key != "listen" {
			continue
		}
		for _, item := range strings.Split(strings.Trim(strings.TrimSpace(value), "[]"), ",") {
			host, port, hasPort := strings.Cut(strings.TrimSpace(item), "@")
			a, err := netip.ParseAddr(host)
			if err == nil && !a.IsLoopback() && (!hasPort || port == "53") {
				out = append(out, a.Unmap())
			}
		}
	}
	return out
}

// worldZone is the served zone nearest to a name, if any is above it.
func worldZone(zones map[string][]mdns.RR, name string) string {
	for n := name; n != ""; n = parentZone(n) {
		if _, ok := zones[n]; ok {
			return n
		}
	}
	return ""
}

// worldGlue answers for the names the served zones give their name
// servers, where no served zone holds them: the addresses Knot DNS listens
// on.
func worldGlue(zones map[string][]mdns.RR, own []netip.Addr, name string, qtype uint16) ([]mdns.RR, bool) {
	if worldZone(zones, name) != "" {
		return nil, false
	}
	named := false
	for zone, rrs := range zones {
		for _, rr := range rrs {
			if ns, ok := rr.(*mdns.NS); ok && cleanName(ns.Hdr.Name) == zone && cleanName(ns.Ns) == name {
				named = true
			}
		}
	}
	if !named {
		return nil, false
	}
	var out []mdns.RR
	for _, a := range own {
		hdr := mdns.RR_Header{Name: mdns.Fqdn(name), Class: mdns.ClassINET, Ttl: 3600}
		switch {
		case qtype == mdns.TypeA && a.Is4():
			hdr.Rrtype = mdns.TypeA
			out = append(out, &mdns.A{Hdr: hdr, A: net.IP(a.AsSlice())})
		case qtype == mdns.TypeAAAA && a.Is6():
			hdr.Rrtype = mdns.TypeAAAA
			out = append(out, &mdns.AAAA{Hdr: hdr, AAAA: net.IP(a.AsSlice())})
		}
	}
	return out, true
}

// worldHas reports whether a zone has a name: records of it, or of a name
// below it.
func worldHas(rrs []mdns.RR, name string) bool {
	return slices.ContainsFunc(rrs, func(rr mdns.RR) bool {
		owner := cleanName(rr.Header().Name)
		return owner == name || strings.HasSuffix(owner, "."+name)
	})
}

// worldRecords are a zone's records of a name and type, with a CNAME of
// the name standing in for any other type, and a wildcard's for a name
// the zone doesn't have.
func worldRecords(zone string, rrs []mdns.RR, name string, qtype uint16) (out []mdns.RR, found bool) {
	pick := func(owner string) {
		for _, rr := range rrs {
			h := rr.Header()
			if cleanName(h.Name) != owner || (h.Rrtype != qtype && (h.Rrtype != mdns.TypeCNAME || qtype == mdns.TypeCNAME)) {
				continue
			}
			c := mdns.Copy(rr)
			c.Header().Name = mdns.Fqdn(name)
			out = append(out, c)
		}
	}
	if worldHas(rrs, name) {
		pick(name)
		return out, true
	}
	// The closest name above it that the zone has decides the wildcard.
	for n := parentZone(name); n != "" && inZone(n, zone); n = parentZone(n) {
		if worldHas(rrs, n) {
			if !worldHas(rrs, "*."+n) {
				return nil, false
			}
			pick("*." + n)
			return out, true
		}
	}
	return nil, false
}

// worldAnswer is what the served zones say of a name and type, following
// CNAMEs through them, and whether the name exists.
func worldAnswer(zones map[string][]mdns.RR, name string, qtype uint16) ([]mdns.RR, bool) {
	var out []mdns.RR
	for hop := 0; hop < cnameHops; hop++ {
		zone := worldZone(zones, name)
		if zone == "" {
			return out, hop > 0
		}
		rrs, found := worldRecords(zone, zones[zone], name, qtype)
		if !found {
			return out, hop > 0
		}
		out = append(out, rrs...)
		next := ""
		for _, rr := range rrs {
			if c, ok := rr.(*mdns.CNAME); ok && qtype != mdns.TypeCNAME {
				next = cleanName(c.Target)
			}
		}
		if next == "" {
			return out, true
		}
		name = next
	}
	return out, true
}

// worldSOA is a zone's SOA record, for answers that have none of what
// was asked.
func worldSOA(rrs []mdns.RR) []mdns.RR {
	for _, rr := range rrs {
		if _, ok := rr.(*mdns.SOA); ok {
			return []mdns.RR{rr}
		}
	}
	return nil
}

// Exchange answers as the server asked would: the simulated server's own
// addresses for the zones it serves, with authority, and any other
// address as a resolver does, from what it serves.
func (w simWorld) Exchange(ctx context.Context, q *mdns.Msg, server string) (*mdns.Msg, error) {
	if len(q.Question) != 1 {
		return nil, errors.New("a question at a time")
	}
	host, _, err := net.SplitHostPort(server)
	if err != nil {
		return nil, err
	}
	zones, own := w.served(ctx)
	name, qtype := cleanName(q.Question[0].Name), q.Question[0].Qtype
	addr, _ := netip.ParseAddr(host)
	ours := addr.IsValid() && slices.Contains(own, addr.Unmap().WithZone(""))
	resp := new(mdns.Msg)
	resp.SetReply(q)
	resp.Authoritative, resp.RecursionAvailable = ours, !ours
	if !ours {
		if rrs, ok := worldGlue(zones, own, name, qtype); ok {
			resp.Answer = rrs
			return resp, nil
		}
	}
	zone := worldZone(zones, name)
	if zone == "" {
		if ours {
			resp.Authoritative = false
			resp.Rcode = mdns.RcodeRefused
		} else {
			resp.Rcode = mdns.RcodeNameError
		}
		return resp, nil
	}
	rrs, found := worldAnswer(zones, name, qtype)
	if !found {
		resp.Rcode = mdns.RcodeNameError
	}
	resp.Answer = rrs
	if len(rrs) == 0 {
		resp.Ns = worldSOA(zones[zone])
	}
	return resp, nil
}

// Transfer is refused: the only name server there is is the simulated
// server's own, which imports never copy from.
func (w simWorld) Transfer(ctx context.Context, zone, server string, key *TSIGKey) ([]mdns.RR, error) {
	return nil, fmt.Errorf("nothing answers at %s: the simulated server's is the only name server there is", server)
}

// LookupAddrs asks a resolver of the simulated world, as the server's
// resolvers would answer.
func (w simWorld) LookupAddrs(ctx context.Context, name string) ([]netip.Addr, error) {
	return lookupAddrs(ctx, w, []string{net.JoinHostPort(PublicResolvers[0].Address, "53")}, name)
}
