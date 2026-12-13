package web

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// domainChecker checks where domains whose zone isn't served here point,
// and whether their verification is in place. The panel asks the world's
// name servers and fetches the verification file as any visitor would.
type domainChecker interface {
	// verify fills in what a domain resolves to and returns how it is
	// verified, or "" while it isn't.
	verify(ctx context.Context, domain, token string, own []netip.Addr, ds *DomainStatus) string
	// point fills in what a domain resolves to, and whether that is one of
	// the server's addresses.
	point(ctx context.Context, domain string, own []netip.Addr, ds *DomainStatus)
	// lookup answers what the world's name servers say about records,
	// when the DNS module isn't there to ask.
	lookup(ctx context.Context, records []capabilities.DNSRecord) []capabilities.DNSRecordCheck
}

// netChecker checks domains over the network.
type netChecker struct{}

// lookupTimeout bounds each lookup and fetch.
const lookupTimeout = 4 * time.Second

func (c netChecker) verify(ctx context.Context, domain, token string, own []netip.Addr, ds *DomainStatus) string {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	c.point(ctx, domain, own, ds)
	var r net.Resolver
	if txt, err := r.LookupTXT(ctx, verificationRecord(domain)); err == nil && slices.Contains(txt, token) {
		return "dns"
	}
	if ds.Pointing {
		return "pointing"
	}
	if len(ds.Addresses) > 0 && fetchToken(ctx, domain, token) {
		return "http"
	}
	return ""
}

func (netChecker) point(ctx context.Context, domain string, own []netip.Addr, ds *DomainStatus) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	var r net.Resolver
	addrs, _ := r.LookupNetIP(ctx, "ip", domain)
	answers := make([]string, 0, len(addrs))
	for _, a := range addrs {
		answers = append(answers, a.Unmap().String())
	}
	pointedAt(ds, own, answers)
}

// pointedAt records the addresses a domain resolves to, and whether one of
// them is the server's.
func pointedAt(ds *DomainStatus, own []netip.Addr, answers []string) {
	ds.Addresses, ds.Pointing = nil, false
	for _, a := range answers {
		addr, err := netip.ParseAddr(a)
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		if !slices.Contains(ds.Addresses, addr.String()) {
			ds.Addresses = append(ds.Addresses, addr.String())
		}
		if slices.Contains(own, addr) {
			ds.Pointing = true
		}
	}
}

// zoneHops is how many CNAME and ALIAS records pointedByZone follows.
const zoneHops = 8

// pointedByZone fills in where a domain whose zone is served here points:
// to the addresses the zones here answer with for it, as their name
// servers do, wildcards included, following its CNAME and ALIAS records
// through them. Their own records say this without asking anyone, and
// whether the zone is delegated here is the zone's own check. Records that
// lead to a name no zone here answers for, such as a CNAME to a host name
// elsewhere, leave the rest to the world's DNS: world is asked where that
// name points, and without it ds is left as it was. outside reports that
// they lead there.
func pointedByZone(ctx context.Context, dns capabilities.DNSRecords, rd store.Reader, domain string, own []netip.Addr, ds *DomainStatus, world domainChecker) (outside bool) {
	var answers []string
	name := domain
	for range zoneHops {
		list, ok, err := dns.Answer(ctx, rd, name, capabilities.DNSA, capabilities.DNSAAAA, capabilities.DNSCNAME, capabilities.DNSALIAS)
		if err != nil {
			break
		}
		if !ok {
			if world != nil {
				world.point(ctx, name, own, ds)
			}
			return true
		}
		next := ""
		for _, r := range list {
			switch r.Type {
			case capabilities.DNSA, capabilities.DNSAAAA:
				answers = append(answers, r.Value)
			default:
				next = strings.TrimSuffix(r.Value, ".")
			}
		}
		if len(answers) > 0 || next == "" {
			break
		}
		name = next
	}
	pointedAt(ds, own, answers)
	return false
}

// fetchToken fetches a domain's verification file, as a visitor would. It
// only connects to public addresses: a domain that resolves to the
// server's own services or the network behind it proves nothing to anyone
// outside, and the panel mustn't be made to call them.
func fetchToken(ctx context.Context, domain, token string) bool {
	dialer := &net.Dialer{Timeout: lookupTimeout, Control: publicOnly}
	transport := &http.Transport{DialContext: dialer.DialContext, Proxy: nil, TLSHandshakeTimeout: lookupTimeout, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: lookupTimeout, Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		// Redirects to HTTPS on the same name are fine; others aren't
		// proof.
		if req.URL.Hostname() != domain || len(via) > 3 {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+domain+verificationPath(token), nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	return resp.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == token
}

// specialUse are networks that aren't private but aren't the public
// internet either: shared, documentation, benchmarking and reserved space,
// and the IPv6 ranges that carry IPv4 addresses inside them.
var specialUse = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// publicAddress reports whether anyone on the internet could reach an
// address.
func publicAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, p := range specialUse {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// publicOnly refuses connections to addresses that aren't public, once the
// name is resolved, however it was written.
func publicOnly(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if !publicAddress(ap.Addr()) {
		return fmt.Errorf("%s isn't a public address", ap.Addr().Unmap())
	}
	return nil
}

func (netChecker) lookup(ctx context.Context, records []capabilities.DNSRecord) []capabilities.DNSRecordCheck {
	var out []capabilities.DNSRecordCheck
	var r net.Resolver
	for _, rec := range records {
		ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
		check := capabilities.DNSRecordCheck{Record: rec}
		switch rec.Type {
		case capabilities.DNSA, capabilities.DNSAAAA:
			addrs, err := r.LookupNetIP(ctx, map[capabilities.DNSRecordType]string{capabilities.DNSA: "ip4", capabilities.DNSAAAA: "ip6"}[rec.Type], rec.Name)
			if err != nil {
				check.Error = err.Error()
			}
			for _, a := range addrs {
				check.Answers = append(check.Answers, a.Unmap().String())
			}
		case capabilities.DNSTXT:
			txt, err := r.LookupTXT(ctx, rec.Name)
			if err != nil {
				check.Error = err.Error()
			}
			check.Answers = txt
		case capabilities.DNSCNAME:
			cname, err := r.LookupCNAME(ctx, rec.Name)
			if err != nil {
				check.Error = err.Error()
			}
			if cname != "" {
				check.Answers = []string{strings.TrimSuffix(cname, ".")}
			}
		}
		cancel()
		check.Found = slices.Contains(check.Answers, rec.Value)
		if check.Found {
			check.Error = ""
		}
		out = append(out, check)
	}
	return out
}
