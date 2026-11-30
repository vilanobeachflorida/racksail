package dns

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"

	mdns "github.com/miekg/dns"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// In the simulated world, the world sees what the simulated server's Knot
// DNS serves: a zone's records once it loads them and the records set in
// it since, its name servers at the server's addresses, and no other name.
func TestTheSimulatedWorldIsWhatTheSimulatedServerServes(t *testing.T) {
	ctx := context.Background()
	machine := sim.New(sim.Options{Hostname: "server.example.net"})
	m := New()
	m.UseResolver(SimulatedWorld(machine))
	e := modulestest.New(t, modulestest.Options{Machine: machine}, network(), m)
	e.TurnOn(t, "dns")
	runQueue(t, e)
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc,
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeA, Value: "203.0.113.10"}),
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeTXT, Value: "v=spf1 mx ~all"}),
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeCNAME, Value: "example.com"}),
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "*.dev", Type: TypeA, Value: "203.0.113.20"}),
	}})
	e.Settle(t)

	checks := m.checkPublic(ctx, []capabilities.DNSRecord{
		{Name: "example.com", Type: capabilities.DNSTXT, Value: "v=spf1 mx ~all"},
		{Name: "example.com", Type: capabilities.DNSTXT, Value: "v=spf1 -all"},
		{Name: "preview.dev.example.com", Type: capabilities.DNSA, Value: "203.0.113.20"},
		{Name: "mail.example.org", Type: capabilities.DNSA, Value: "192.0.2.25"},
	})
	if !checks[0].Found {
		t.Errorf("the world doesn't see the zone's own record: %+v", checks[0])
	}
	if checks[1].Found || !slices.Equal(checks[1].Answers, []string{"v=spf1 mx ~all"}) {
		t.Errorf("the world sees a record the zone doesn't have: %+v", checks[1])
	}
	if !checks[2].Found {
		t.Errorf("the world doesn't see the wildcard's record: %+v", checks[2])
	}
	if checks[3].Found || checks[3].Error == "" {
		t.Errorf("a zone the server doesn't serve has an answer: %+v", checks[3])
	}

	world := m.resolver()
	addrs, err := world.LookupAddrs(ctx, "www.example.com")
	if err != nil || !slices.Equal(addrs, []netip.Addr{netip.MustParseAddr("203.0.113.10")}) {
		t.Errorf("www.example.com's addresses, through its CNAME: %v, %v", addrs, err)
	}
	var dnsErr *net.DNSError
	if _, err := world.LookupAddrs(ctx, "nowhere.example.org"); !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
		t.Errorf("a name nothing serves: %v", err)
	}
	if _, err := world.Transfer(ctx, "example.org", "192.0.2.53:53", nil); err == nil {
		t.Error("a zone transfer from a server that doesn't exist")
	}

	// The server answers for its zones with authority, and refuses others.
	q := new(mdns.Msg)
	q.SetQuestion("example.com.", mdns.TypeTXT)
	resp, err := world.Exchange(ctx, q, "203.0.113.10:53")
	if err != nil || !resp.Authoritative || len(resp.Answer) != 1 {
		t.Errorf("the server's answer for its zone: %v, %v", resp, err)
	}
	q.SetQuestion("example.org.", mdns.TypeTXT)
	if resp, err := world.Exchange(ctx, q, "203.0.113.10:53"); err != nil || resp.Rcode != mdns.RcodeRefused {
		t.Errorf("the server's answer for a zone it doesn't serve: %v, %v", resp, err)
	}
	q.SetQuestion("missing.example.com.", mdns.TypeA)
	if resp, err := world.Exchange(ctx, q, "1.1.1.1:53"); err != nil || resp.Rcode != mdns.RcodeNameError || len(resp.Ns) != 1 {
		t.Errorf("a resolver's answer for a name the zone doesn't have: %v, %v", resp, err)
	}

	// Records set in the zone since its file was loaded, as an ACME
	// challenge's are, are seen until it is loaded again.
	if _, err := withKnot(ctx, machine, func(k *knotSim) (system.Output, error) {
		k.Zones["example.com"].Dynamic = map[string][]string{"_acme-challenge.example.com": {`"challenge-token"`}}
		return system.Output{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	checks = m.checkPublic(ctx, []capabilities.DNSRecord{{Name: "_acme-challenge.example.com", Type: capabilities.DNSTXT, Value: "challenge-token"}})
	if !checks[0].Found {
		t.Errorf("a record set in the zone isn't seen: %+v", checks[0])
	}
}

func TestListenAddrs(t *testing.T) {
	conf := "server:\n    listen: [ 2001:db8::10@53, 203.0.113.10@53, 127.0.0.1@5300, 198.51.100.1@5353 ]\nremote:\n  - id: parent\n    address: [ 192.0.2.1@53 ]\n"
	got := listenAddrs(conf)
	want := []netip.Addr{netip.MustParseAddr("2001:db8::10"), netip.MustParseAddr("203.0.113.10")}
	if !slices.Equal(got, want) {
		t.Errorf("listenAddrs = %v, want %v", got, want)
	}
}
