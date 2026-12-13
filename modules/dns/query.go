package dns

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The panel asks the world's name servers only when a person asks it to:
// checking propagation or a delegation, scanning a domain's public records
// or transferring a zone for an import, and looking up what ALIAS records
// point at, which a person asked for by adding one.

// Resolver asks name servers questions. The module asks the network; tests
// give it one that answers from memory.
type Resolver interface {
	// Exchange sends a question to a server, written as address:port.
	Exchange(ctx context.Context, q *mdns.Msg, server string) (*mdns.Msg, error)
	// Transfer copies a zone from a server with AXFR, signed with key
	// when there is one.
	Transfer(ctx context.Context, zone, server string, key *TSIGKey) ([]mdns.RR, error)
	// LookupAddrs returns the addresses a name has, as the server's
	// resolvers answer, without the hosts only /etc/hosts names.
	LookupAddrs(ctx context.Context, name string) ([]netip.Addr, error)
}

// TSIGKey signs a zone transfer.
type TSIGKey struct {
	Name      string `json:"name" maxLength:"64" doc:"The key's name, as the server knows it" example:"transfer-key"`
	Algorithm string `json:"algorithm,omitempty" enum:"hmac-sha256,hmac-sha384,hmac-sha512,hmac-sha224,hmac-sha1,hmac-md5" doc:"The key's algorithm; hmac-sha256 when left out"`
	Secret    string `json:"secret" doc:"The key, in base64"`
}

// PublicResolver is one of the resolvers propagation checks ask.
type PublicResolver struct {
	Name    string
	Address string
}

// PublicResolvers are well-known resolvers people's computers use.
var PublicResolvers = []PublicResolver{
	{Name: "Cloudflare", Address: "1.1.1.1"},
	{Name: "Google", Address: "8.8.8.8"},
	{Name: "Quad9", Address: "9.9.9.9"},
	{Name: "OpenDNS", Address: "208.67.222.222"},
}

const queryTimeout = 3 * time.Second

// netResolver asks the network.
type netResolver struct{}

func (netResolver) Exchange(ctx context.Context, q *mdns.Msg, server string) (*mdns.Msg, error) {
	c := &mdns.Client{Net: "udp", Timeout: queryTimeout}
	r, _, err := c.ExchangeContext(ctx, q, server)
	if err == nil && r.Truncated {
		c.Net = "tcp"
		r, _, err = c.ExchangeContext(ctx, q, server)
	}
	return r, err
}

var tsigAlgorithms = map[string]string{
	"": mdns.HmacSHA256, "hmac-sha256": mdns.HmacSHA256, "hmac-sha384": mdns.HmacSHA384, "hmac-sha512": mdns.HmacSHA512,
	"hmac-sha224": mdns.HmacSHA224, "hmac-sha1": mdns.HmacSHA1, "hmac-md5": mdns.HmacMD5,
}

func (netResolver) Transfer(ctx context.Context, zone, server string, key *TSIGKey) ([]mdns.RR, error) {
	t := &mdns.Transfer{DialTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 5 * time.Second}
	q := new(mdns.Msg)
	q.SetAxfr(zone + ".")
	if key != nil {
		alg, ok := tsigAlgorithms[key.Algorithm]
		if !ok {
			return nil, fmt.Errorf("the key's algorithm %q", key.Algorithm)
		}
		name := mdns.Fqdn(strings.ToLower(key.Name))
		t.TsigSecret = map[string]string{name: key.Secret}
		q.SetTsig(name, alg, 300, time.Now().Unix())
	}
	ch, err := t.In(q, server)
	if err != nil {
		return nil, err
	}
	var out []mdns.RR
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case env, ok := <-ch:
			if !ok {
				return out, nil
			}
			if env.Error != nil {
				return nil, env.Error
			}
			out = append(out, env.RR...)
			if len(out) > MaxImportRecords+1000 {
				return nil, fmt.Errorf("the zone has more than %d records", MaxImportRecords)
			}
		}
	}
}

// LookupAddrs asks the resolvers /etc/resolv.conf names, the local one
// first while it runs. The system's own lookups read /etc/hosts before
// them, whose names only this server knows, and an ALIAS record would
// publish what it says to the world.
func (r netResolver) LookupAddrs(ctx context.Context, name string) ([]netip.Addr, error) {
	conf, err := mdns.ClientConfigFromFile(ResolvConf)
	if err != nil {
		return nil, err
	}
	servers := make([]string, len(conf.Servers))
	for i, s := range conf.Servers {
		servers[i] = net.JoinHostPort(s, conf.Port)
	}
	return lookupAddrs(ctx, r, servers, name)
}

// lookupAddrs asks resolvers, in turn until one answers, for a name's
// IPv4 and IPv6 addresses.
func lookupAddrs(ctx context.Context, r Resolver, servers []string, name string) ([]netip.Addr, error) {
	if len(servers) == 0 {
		return nil, errors.New("the server has no resolver to ask")
	}
	var out []netip.Addr
	var lastErr error
	missing := 0
	for _, qtype := range []uint16{mdns.TypeA, mdns.TypeAAAA} {
		q := new(mdns.Msg)
		q.SetQuestion(mdns.Fqdn(name), qtype)
		for _, server := range servers {
			qctx, cancel := context.WithTimeout(ctx, queryTimeout)
			resp, err := r.Exchange(qctx, q, server)
			cancel()
			switch {
			case err != nil:
				lastErr = err
				continue
			case resp.Rcode == mdns.RcodeNameError:
				missing++
			case resp.Rcode != mdns.RcodeSuccess:
				lastErr = fmt.Errorf("%s answered %s", server, mdns.RcodeToString[resp.Rcode])
				continue
			}
			for _, rr := range resp.Answer {
				switch v := rr.(type) {
				case *mdns.A:
					if a, ok := netip.AddrFromSlice(v.A); ok {
						out = append(out, a.Unmap())
					}
				case *mdns.AAAA:
					if a, ok := netip.AddrFromSlice(v.AAAA); ok {
						out = append(out, a)
					}
				}
			}
			break
		}
	}
	switch {
	case len(out) > 0:
		return out, nil
	case missing > 0 || lastErr == nil:
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
	return nil, lastErr
}

// ask sends one question to a server on port 53.
func ask(ctx context.Context, r Resolver, server, name string, qtype uint16, recursive bool) (*mdns.Msg, time.Duration, error) {
	if err := reachable(ctx, server); err != nil {
		return nil, 0, err
	}
	q := new(mdns.Msg)
	q.SetQuestion(mdns.Fqdn(name), qtype)
	q.RecursionDesired = recursive
	q.SetEdns0(1232, true)
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	start := time.Now()
	resp, err := r.Exchange(ctx, q, net.JoinHostPort(server, "53"))
	if err == nil && resp == nil {
		err = errors.New("no answer")
	}
	return resp, time.Since(start), err
}

// valuesOf picks the values of one type out of a message's answers, as
// specs keep them.
func valuesOf(msg *mdns.Msg, qtype uint16) ([]string, uint32) {
	var out []string
	var ttl uint32
	for _, rr := range msg.Answer {
		if rr.Header().Rrtype != qtype {
			continue
		}
		if _, v, ok := valueOf(rr); ok && !slices.Contains(out, v) {
			out = append(out, v)
			ttl = rr.Header().Ttl
		}
	}
	sort.Strings(out)
	return out, ttl
}

// nameserver is a name server with its addresses.
type nameserver struct {
	Name  string
	Addrs []string
}

// resolveAddrs asks a public resolver for a name's addresses.
func resolveAddrs(ctx context.Context, r Resolver, name string) []string {
	var out []string
	for _, t := range []uint16{mdns.TypeA, mdns.TypeAAAA} {
		resp, _, err := ask(ctx, r, PublicResolvers[0].Address, name, t, true)
		if err != nil {
			continue
		}
		for _, rr := range resp.Answer {
			switch v := rr.(type) {
			case *mdns.A:
				out = append(out, v.A.String())
			case *mdns.AAAA:
				out = append(out, v.AAAA.String())
			}
		}
	}
	return out
}

// authoritative finds the zone a name is in and that zone's name servers,
// asking a public resolver.
func authoritative(ctx context.Context, r Resolver, name string) (string, []nameserver, error) {
	var lastErr error
	for n := name; n != ""; n = parentZone(n) {
		resp, _, err := ask(ctx, r, PublicResolvers[0].Address, n, mdns.TypeNS, true)
		if err != nil {
			lastErr = err
			continue
		}
		var servers []nameserver
		for _, rr := range resp.Answer {
			if ns, ok := rr.(*mdns.NS); ok && cleanName(ns.Hdr.Name) == n {
				servers = append(servers, nameserver{Name: cleanName(ns.Ns)})
			}
		}
		if len(servers) == 0 {
			continue
		}
		sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
		for i := range servers {
			servers[i].Addrs = resolveAddrs(ctx, r, servers[i].Name)
		}
		return n, servers, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no zone above it has name servers")
	}
	return "", nil, ErrLookupFailed.New("name", name, "reason", lastErr.Error())
}

// PropagationAnswer is what one server answers for a name and type.
type PropagationAnswer struct {
	Server        string   `json:"server" doc:"The server asked: a public resolver's name, or a name server of the zone" example:"Cloudflare"`
	Address       string   `json:"address" doc:"Its address" example:"1.1.1.1"`
	Authoritative bool     `json:"authoritative" doc:"Whether it is one of the zone's own name servers, rather than a resolver"`
	Values        []string `json:"values,omitempty" doc:"What it answers with"`
	TTL           uint32   `json:"ttl,omitempty" doc:"How long it keeps the answer, in seconds"`
	// Status compares Values with what the zone has.
	Status       string `json:"status" enum:"match,differs,missing,error" doc:"match when it answers with what the zone has, differs when it answers with something else, missing when it has no answer, error when it couldn't be asked"`
	Error        string `json:"error,omitempty" doc:"Why it couldn't be asked"`
	Milliseconds int64  `json:"milliseconds" doc:"How long it took to answer"`
}

// PropagationReport is what the world's servers answer for a record.
type PropagationReport struct {
	Name      string              `json:"name" doc:"The fully qualified name checked" example:"www.example.com"`
	Type      RecordType          `json:"type" doc:"The record type checked"`
	Expected  []string            `json:"expected" doc:"What the zone has for the name and type"`
	Answers   []PropagationAnswer `json:"answers" doc:"What each server answered"`
	CheckedAt time.Time           `json:"checkedAt" doc:"When the servers were asked"`
}

// queryType is what a type is asked as; ALIAS records are served as
// addresses.
func queryType(t RecordType) uint16 {
	if t == TypeALIAS {
		return mdns.TypeA
	}
	return mdns.StringToType[string(t)]
}

func compare(values, expected []string) string {
	switch {
	case len(values) == 0:
		return "missing"
	case slices.Equal(values, expected):
		return "match"
	}
	return "differs"
}

// propagation asks the public resolvers what they answer for a name, and
// the zone's own name servers too when authoritative is set, as the check
// people run for a name does. Whoever edits a zone names its name servers,
// so a record's check, which the assistant runs, leaves them out: it would
// tell them which of the zone's records the assistant was led to look at.
func (m *Module) propagation(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus], name string, t RecordType, expected []string, authoritative bool) *PropagationReport {
	r := m.resolver()
	qtype := queryType(t)
	sort.Strings(expected)
	report := &PropagationReport{Name: name, Type: t, Expected: expected, CheckedAt: time.Now().UTC()}
	type target struct {
		server, address string
		auth            bool
	}
	var targets []target
	if authoritative {
		glue := map[string][]string{}
		for _, g := range z.Status.Glue {
			glue[g.Name] = g.Addresses
		}
		for _, ns := range z.Status.Nameservers {
			addrs := glue[ns]
			if len(addrs) == 0 {
				addrs = resolveAddrs(ctx, r, ns)
			}
			for _, a := range addrs {
				targets = append(targets, target{server: ns, address: a, auth: true})
			}
		}
	}
	for _, p := range PublicResolvers {
		targets = append(targets, target{server: p.Name, address: p.Address})
	}
	report.Answers = make([]PropagationAnswer, len(targets))
	var wg sync.WaitGroup
	for i, tg := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := PropagationAnswer{Server: tg.server, Address: tg.address, Authoritative: tg.auth}
			resp, took, err := ask(ctx, r, tg.address, name, qtype, !tg.auth)
			a.Milliseconds = took.Milliseconds()
			switch {
			case err != nil:
				a.Status, a.Error = "error", err.Error()
			case resp.Rcode != mdns.RcodeSuccess && resp.Rcode != mdns.RcodeNameError:
				a.Status, a.Error = "error", mdns.RcodeToString[resp.Rcode]
			default:
				a.Values, a.TTL = valuesOf(resp, qtype)
				a.Status = compare(a.Values, expected)
			}
			report.Answers[i] = a
		}()
	}
	wg.Wait()
	return report
}

// GlueCheck compares a name server's addresses at the parent with this
// server's.
type GlueCheck struct {
	Name     string   `json:"name" doc:"The name server" example:"ns1.example.com"`
	Expected []string `json:"expected" doc:"The addresses it has here"`
	Found    []string `json:"found,omitempty" doc:"The addresses the parent zone has for it"`
	Match    bool     `json:"match" doc:"Whether they agree"`
}

// ServerCheck says whether a name server answers for the zone.
type ServerCheck struct {
	Name    string `json:"name" doc:"The name server" example:"ns1.example.net"`
	Address string `json:"address" doc:"The address asked"`
	Answers bool   `json:"answers" doc:"Whether it answers for the zone with authority"`
	Serial  uint32 `json:"serial,omitempty" doc:"The serial it serves"`
	Error   string `json:"error,omitempty" doc:"Why it couldn't be asked"`
}

// DelegationReport compares what a zone's parent says of it with what it
// should say.
type DelegationReport struct {
	Zone          string        `json:"zone" doc:"The zone's name" example:"example.com"`
	Parent        string        `json:"parent" doc:"The parent zone" example:"com"`
	ParentServers []string      `json:"parentServers,omitempty" doc:"The parent zone's name servers that were asked"`
	Delegated     bool          `json:"delegated" doc:"Whether the parent zone delegates the zone at all"`
	Nameservers   []string      `json:"nameservers,omitempty" doc:"The name servers the parent zone delegates to"`
	Expected      []string      `json:"expected" doc:"The name servers the zone names"`
	Match         bool          `json:"match" doc:"Whether the parent delegates to exactly the zone's name servers"`
	Glue          []GlueCheck   `json:"glue,omitempty" doc:"The host records name servers inside the zone need at the parent"`
	DS            DSCheck       `json:"ds" doc:"The zone's DS records at the parent"`
	Servers       []ServerCheck `json:"servers,omitempty" doc:"Whether each name server answers for the zone"`
	Error         string        `json:"error,omitempty" doc:"Why the parent couldn't be asked"`
	CheckedAt     time.Time     `json:"checkedAt" doc:"When the servers were asked"`
}

// DSCheck compares the zone's DS records at its parent with its keys.
type DSCheck struct {
	Signed   bool     `json:"signed" doc:"Whether the zone is signed here"`
	Expected []string `json:"expected,omitempty" doc:"The DS records the zone's keys need"`
	Found    []string `json:"found,omitempty" doc:"The DS records the parent zone has"`
	Match    bool     `json:"match" doc:"Whether the parent has a DS record of one of the zone's active keys and none of keys it doesn't have, or no DS record for an unsigned zone"`
}

// delegation asks the zone's parent how it delegates the zone, and the
// zone's name servers whether they answer for it.
func (m *Module) delegation(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus]) *DelegationReport {
	r := m.resolver()
	rep := &DelegationReport{Zone: z.Spec.Name, Parent: parentZone(z.Spec.Name), Expected: z.Status.Nameservers, CheckedAt: time.Now().UTC()}
	if s := z.Status.DNSSEC; s != nil && s.Signed {
		rep.DS.Signed, rep.DS.Expected = true, s.DS
	}
	_, parents, err := authoritative(ctx, r, rep.Parent)
	if err != nil {
		rep.Error = err.Error()
		return rep
	}
	var referral *mdns.Msg
	for _, p := range parents {
		rep.ParentServers = append(rep.ParentServers, p.Name)
		for _, a := range p.Addrs {
			resp, _, err := ask(ctx, r, a, z.Spec.Name, mdns.TypeNS, false)
			if err != nil {
				continue
			}
			referral = resp
			if ds, _, err := ask(ctx, r, a, z.Spec.Name, mdns.TypeDS, false); err == nil {
				rep.DS.Found, _ = valuesOf(ds, mdns.TypeDS)
			}
			break
		}
		if referral != nil {
			break
		}
	}
	if referral == nil {
		rep.Error = "the parent zone's name servers didn't answer"
		return rep
	}
	glue := map[string][]string{}
	for _, rr := range append(slices.Clone(referral.Ns), referral.Answer...) {
		if ns, ok := rr.(*mdns.NS); ok && cleanName(ns.Hdr.Name) == z.Spec.Name {
			rep.Nameservers = appendNew(rep.Nameservers, cleanName(ns.Ns))
		}
	}
	for _, rr := range referral.Extra {
		switch v := rr.(type) {
		case *mdns.A:
			glue[cleanName(v.Hdr.Name)] = append(glue[cleanName(v.Hdr.Name)], v.A.String())
		case *mdns.AAAA:
			glue[cleanName(v.Hdr.Name)] = append(glue[cleanName(v.Hdr.Name)], v.AAAA.String())
		}
	}
	sort.Strings(rep.Nameservers)
	expected := slices.Clone(rep.Expected)
	sort.Strings(expected)
	rep.Delegated = len(rep.Nameservers) > 0
	rep.Match = rep.Delegated && slices.Equal(rep.Nameservers, expected)
	for _, g := range z.Status.Glue {
		found := glue[g.Name]
		sort.Strings(found)
		want := slices.Clone(g.Addresses)
		sort.Strings(want)
		rep.Glue = append(rep.Glue, GlueCheck{Name: g.Name, Expected: want, Found: found, Match: slices.Equal(found, want)})
	}
	if rep.DS.Signed {
		rep.DS.Match = len(rep.DS.Found) > 0
		for _, f := range rep.DS.Found {
			if !slices.Contains(rep.DS.Expected, f) && !slices.Contains(z.Status.DNSSEC.WaitingDS, f) {
				rep.DS.Match = false
			}
		}
	} else {
		rep.DS.Match = len(rep.DS.Found) == 0
	}
	servers := rep.Nameservers
	if len(servers) == 0 {
		servers = rep.Expected
	}
	for _, ns := range servers {
		addrs := glue[ns]
		if len(addrs) == 0 {
			addrs = resolveAddrs(ctx, r, ns)
		}
		if len(addrs) == 0 {
			rep.Servers = append(rep.Servers, ServerCheck{Name: ns, Error: "it has no address"})
		}
		for _, a := range addrs {
			sc := ServerCheck{Name: ns, Address: a}
			resp, _, err := ask(ctx, r, a, z.Spec.Name, mdns.TypeSOA, false)
			switch {
			case err != nil:
				sc.Error = err.Error()
			default:
				for _, rr := range resp.Answer {
					if soa, ok := rr.(*mdns.SOA); ok {
						sc.Serial = soa.Serial
					}
				}
				sc.Answers = resp.Authoritative && sc.Serial > 0
			}
			rep.Servers = append(rep.Servers, sc)
		}
	}
	return rep
}

// scanNames are the names a scan asks for, besides the domain itself, as
// sites and mail providers commonly use them.
var scanNames = []string{
	"www", "mail", "webmail", "smtp", "imap", "pop", "pop3", "mx", "ftp", "cpanel", "whm", "autodiscover", "autoconfig",
	"blog", "shop", "store", "api", "app", "dev", "staging", "test", "admin", "portal", "vpn", "remote", "cdn", "static",
	"docs", "status", "help", "support", "m", "ns1", "ns2", "sip", "lyncdiscover", "enterpriseregistration", "enterpriseenrollment",
	"mta-sts", "_mta-sts", "_smtp._tls", "_dmarc", "_domainkey", "default._domainkey", "google._domainkey",
	"selector1._domainkey", "selector2._domainkey", "k1._domainkey", "k2._domainkey", "s1._domainkey", "s2._domainkey",
	"mail._domainkey", "dkim._domainkey", "zoho._domainkey", "zmail._domainkey", "protonmail._domainkey", "protonmail2._domainkey",
	"protonmail3._domainkey", "fm1._domainkey", "fm2._domainkey", "fm3._domainkey", "sig1._domainkey", "mandrill._domainkey",
	"_autodiscover._tcp", "_sip._tls", "_sipfederationtls._tcp", "_caldavs._tcp", "_carddavs._tcp", "_imaps._tcp",
	"_submission._tcp", "_submissions._tcp", "_pop3s._tcp", "_xmpp-client._tcp", "_xmpp-server._tcp",
}

// scanTypes are the types a scan asks each name for.
func scanTypes(rel string) []uint16 {
	switch {
	case rel == Apex:
		return []uint16{mdns.TypeA, mdns.TypeAAAA, mdns.TypeMX, mdns.TypeTXT, mdns.TypeCAA, mdns.TypeHTTPS, mdns.TypeNS}
	case strings.HasPrefix(rel, "_") && strings.Contains(rel, "._t"):
		return []uint16{mdns.TypeSRV}
	case strings.HasSuffix(rel, "_domainkey") || strings.HasPrefix(rel, "_"):
		return []uint16{mdns.TypeTXT, mdns.TypeCNAME}
	}
	return []uint16{mdns.TypeCNAME, mdns.TypeA, mdns.TypeAAAA, mdns.TypeMX, mdns.TypeTXT}
}

// scan reads a domain's public records from its name servers, asking for
// the names domains commonly have, since a name server only lists every
// name to a transfer.
func (m *Module) scan(ctx context.Context, zone string) (*ImportedZone, error) {
	r := m.resolver()
	found, servers, err := authoritative(ctx, r, zone)
	if err != nil {
		return nil, err
	}
	if found != zone {
		return nil, ErrLookupFailed.New("name", zone, "reason", "it has no name servers of its own; it is part of "+found)
	}
	var server string
	for _, s := range servers {
		if len(s.Addrs) > 0 {
			server = s.Addrs[0]
			break
		}
	}
	if server == "" {
		return nil, ErrLookupFailed.New("name", zone, "reason", "its name servers have no addresses")
	}
	// A wildcard answers every name; answers equal to its own are left out.
	var b [6]byte
	_, _ = rand.Read(b[:])
	probe := "racksail-" + hex.EncodeToString(b[:]) + "." + zone
	wild := map[uint16][]string{}
	for _, t := range []uint16{mdns.TypeA, mdns.TypeAAAA, mdns.TypeCNAME, mdns.TypeTXT} {
		if resp, _, err := ask(ctx, r, server, probe, t, false); err == nil {
			wild[t], _ = valuesOf(resp, t)
		}
	}
	type question struct {
		name  string
		qtype uint16
	}
	var qs []question
	for _, rel := range append([]string{Apex}, scanNames...) {
		for _, t := range scanTypes(rel) {
			qs = append(qs, question{absoluteName(rel, zone), t})
		}
	}
	var mu sync.Mutex
	var rrs []mdns.RR
	cnames := map[string]bool{}
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, q := range qs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			resp, _, err := ask(ctx, r, server, q.name, q.qtype, false)
			if err != nil || resp.Rcode != mdns.RcodeSuccess {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, rr := range resp.Answer {
				h := rr.Header()
				owner := cleanName(h.Name)
				if owner != q.name || (h.Rrtype != q.qtype && h.Rrtype != mdns.TypeCNAME) {
					continue
				}
				if _, v, ok := valueOf(rr); ok && len(wild[h.Rrtype]) > 0 && slices.Contains(wild[h.Rrtype], v) {
					continue
				}
				if h.Rrtype == mdns.TypeCNAME {
					if cnames[owner] {
						continue
					}
					cnames[owner] = true
				}
				rrs = append(rrs, rr)
			}
		}()
	}
	wg.Wait()
	for t, values := range wild {
		for _, v := range values {
			if rr, err := mdns.NewRR(fmt.Sprintf("*.%s. 3600 IN %s %s", zone, mdns.TypeToString[t], zoneData(RecordType(mdns.TypeToString[t]), v))); err == nil {
				rrs = append(rrs, rr)
			}
		}
	}
	return FromRRs(zone, rrs, 0, false)
}

// reserved are networks that aren't private but aren't the internet
// either: shared, documentation, benchmarking and reserved space, and the
// IPv6 ranges that carry IPv4 addresses inside them.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// publicAddress reports whether anyone on the internet could reach an
// address: it isn't loopback, private, link-local, multicast or set aside.
func publicAddress(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	return !slices.ContainsFunc(reserved, func(p netip.Prefix) bool { return p.Contains(a) })
}

// reach is where the queries a request makes may go. Account owners'
// checks and scans ask servers on the internet and this server's own
// addresses only, as their transfers do: a domain's name servers can
// resolve to anything, and would otherwise let them probe the networks
// behind the server. The server's administrators may reach those too.
type reach struct {
	own     []netip.Addr
	private bool
}

type reachKey struct{}

func withReach(ctx context.Context, rc reach) context.Context {
	return context.WithValue(ctx, reachKey{}, rc)
}

// reachable reports why a query can't go to server, when it can't. A
// query made outside a request, as the module's own checks are, goes
// anywhere.
func reachable(ctx context.Context, server string) error {
	rc, ok := ctx.Value(reachKey{}).(reach)
	if !ok || rc.private {
		return nil
	}
	a, err := netip.ParseAddr(server)
	if err != nil {
		return fmt.Errorf("%q isn't an address", server)
	}
	a = a.Unmap().WithZone("")
	if publicAddress(a) || slices.Contains(rc.own, a) {
		return nil
	}
	return fmt.Errorf("%s isn't an address on the internet", a)
}

// transfer copies a zone from its current server for an import, never
// from this one. Account owners copy zones only from servers on the
// internet, as webhooks reach only those: anything else would let them
// probe the networks behind the server. private allows those networks
// too, for the server's administrators, whose old server often is there.
func (m *Module) transfer(ctx context.Context, zone, server string, port int, key *TSIGKey, own []netip.Addr, private bool) (*ImportedZone, error) {
	r := m.resolver()
	addrs, err := lookupServer(ctx, r, server)
	if err != nil {
		return nil, ErrTransferFailed.New("server", server, "zone", zone, "reason", err.Error())
	}
	var reasons []string
	for _, a := range addrs {
		if err := hooks.SourceAddress(a, own); err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		if !private && !publicAddress(a) {
			reasons = append(reasons, a.String()+" isn't an address on the internet")
			continue
		}
		rrs, err := r.Transfer(ctx, zone, net.JoinHostPort(a.String(), strconv.Itoa(port)), key)
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		return FromRRs(zone, rrs, 0, false)
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "it has no address")
	}
	return nil, ErrTransferFailed.New("server", server, "zone", zone, "reason", strings.Join(reasons, "; "))
}

// lookupServer reads an address, or looks a name up.
func lookupServer(ctx context.Context, r Resolver, server string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(server); err == nil {
		return []netip.Addr{a}, nil
	}
	if !validHostname(cleanName(server)) {
		return nil, fmt.Errorf("%q is neither an address nor a name", server)
	}
	return r.LookupAddrs(ctx, cleanName(server))
}

// checkPublic asks the name servers of each record's zone whether they
// answer with the record, as dns.records' Check does.
func (m *Module) checkPublic(ctx context.Context, records []capabilities.DNSRecord) []capabilities.DNSRecordCheck {
	r := m.resolver()
	out := make([]capabilities.DNSRecordCheck, len(records))
	servers := map[string]string{}
	for i, rec := range records {
		c := capabilities.DNSRecordCheck{Record: rec}
		server, ok := servers[rec.Name]
		if !ok {
			_, ns, err := authoritative(ctx, r, rec.Name)
			if err == nil {
				for _, s := range ns {
					if len(s.Addrs) > 0 {
						server = s.Addrs[0]
						break
					}
				}
			}
			servers[rec.Name] = server
		}
		if server == "" {
			c.Error = "no name server answers for " + rec.Name
			out[i] = c
			continue
		}
		qtype := queryType(rec.Type)
		resp, _, err := ask(ctx, r, server, rec.Name, qtype, false)
		if err != nil {
			c.Error = err.Error()
			out[i] = c
			continue
		}
		c.Answers, _ = valuesOf(resp, qtype)
		want, err := NormalizeValue(rec.Type, rec.Value)
		if err != nil {
			want = rec.Value
		}
		c.Found = slices.Contains(c.Answers, want)
		out[i] = c
	}
	return out
}
