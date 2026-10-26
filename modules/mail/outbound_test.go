package mail

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

func TestOutboundChoice(t *testing.T) {
	acct := store.AccountScope(store.NewID("acct"))
	server := capabilities.NetworkAddress{IP: netip.MustParseAddr("203.0.113.25"), Role: capabilities.AddressMail}
	own := capabilities.NetworkAddress{IP: netip.MustParseAddr("203.0.113.30"), Role: capabilities.AddressMail, Owner: acct.ID}
	addrs := []capabilities.NetworkAddress{server, own}
	for _, tc := range []struct {
		name  string
		spec  DomainSpec
		scope store.Scope
		want  string
		named bool
	}{
		{"the account's own", DomainSpec{}, acct, "203.0.113.30", false},
		{"named in the settings", DomainSpec{OutboundAddress: "203.0.113.25"}, acct, "203.0.113.25", true},
		{"the server's", DomainSpec{}, store.AccountScope(store.NewID("acct")), "203.0.113.25", false},
		{"not one for mail", DomainSpec{OutboundAddress: "198.51.100.1"}, acct, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ok := outboundOf(addrs, tc.spec, tc.scope)
			got := ""
			if ok {
				got = a.IP.String()
			}
			if got != tc.want {
				t.Errorf("mail leaves from %q, want %q", got, tc.want)
			}
			if _, _, named := ownOutbound(addrs, tc.spec, tc.scope); named != tc.named {
				t.Errorf("named %v", named)
			}
		})
	}
	if _, ok := serverOutbound([]capabilities.NetworkAddress{own}); ok {
		t.Error("an account's address served the whole server")
	}
}

// A domain's mail leaves from its account's own address for outgoing mail,
// and everything else from the server's, each named in the SPF record.
func TestOutboundAddresses(t *testing.T) {
	ctx := context.Background()
	addrs := capabilitiestest.NewAddresses(
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared},
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.25"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressMail, ReverseName: "mx.example.net"},
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: netip.MustParseAddr("10.0.0.30"), Public: netip.MustParseAddr("198.51.100.30"), Prefix: 24, Interface: "eth1", Role: capabilities.AddressDedicated},
	)
	network := modulestest.StandIn("network",
		capabilities.Firewall.Provide(capabilitiestest.NewFirewall()),
		capabilities.Addresses.Provide(addrs))
	dns := capabilitiestest.NewDNS("example.com", "example.org")
	mod := New()
	e := modulestest.New(t, modulestest.Options{}, network, modulestest.StandIn("dns", capabilities.DNS.Provide(dns)), modulestest.StandIn("web"), mod)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	acme, other := e.Account(t), e.Account(t)
	if _, err := addrs.Assign(ctx, e.Store, capabilities.AddressRequest{
		Owner: capabilities.Owner{ID: acme.ID, Kind: "core.account", Scope: acme}, Role: capabilities.AddressMail,
		Address: netip.MustParseAddr("10.0.0.30"),
	}); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Two domains", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindDomain, Scope: acme, Spec: modulestest.JSON(t, DomainSpec{Name: "example.com"})},
		{Op: changeset.OpCreate, Kind: kindDomain, Scope: other, Spec: modulestest.JSON(t, DomainSpec{Name: "example.org"})},
	}})

	var srv mailauth.Server
	if err := json.Unmarshal(readFile(t, e, mailauth.ServerFile(mailauth.DataDir)), &srv); err != nil {
		t.Fatal(err)
	}
	if srv.Transport != "smtp-203-0-113-25:" {
		t.Errorf("the server's mail leaves by %q", srv.Transport)
	}
	for name, want := range map[string]string{"example.com": "smtp-10-0-0-30:", "example.org": ""} {
		var d mailauth.Domain
		if err := json.Unmarshal(readFile(t, e, mailauth.DomainFile(mailauth.DataDir, name)), &d); err != nil {
			t.Fatal(err)
		}
		if d.Transport != want {
			t.Errorf("%s's mail leaves by %q, want %q", name, d.Transport, want)
		}
	}
	master := string(readFile(t, e, "/etc/postfix/master.cf"))
	if !strings.Contains(master, "smtp_bind_address=10.0.0.30") || !strings.Contains(master, "smtp_helo_name=mx.example.net") {
		t.Errorf("master.cf has no transport for each address:\n%s", master)
	}
	domains, _, err := Domain.List(ctx, e.Store, store.Query{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range domains {
		want := map[string]string{"example.com": "ip4:198.51.100.30", "example.org": "ip4:203.0.113.25"}[d.Spec.Name]
		found := false
		for _, r := range d.Status.Records {
			if r.Purpose == "spf" && strings.Contains(r.Value, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s's SPF doesn't name %s: %+v", d.Spec.Name, want, d.Status.Records)
		}
		if got := mod.outboundAddress(ctx, e.Store, d).String(); got != strings.TrimPrefix(want, "ip4:") {
			t.Errorf("the checklist says %s's mail leaves from %s", d.Spec.Name, got)
		}
	}
}
