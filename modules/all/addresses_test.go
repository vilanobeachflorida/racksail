package all

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/mail"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/network"
)

// Mail follows what the network module does with the server's addresses
// for outgoing mail, whoever changes them: dedicated to an account, one
// carries that account's mail and no other's, and freed, it is the
// server's again for the domains that name it.
func TestMailFollowsTheNetworksAddresses(t *testing.T) {
	ctx := context.Background()
	dns := capabilitiestest.NewDNS("example.com", "example.org")
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("dns", capabilities.DNS.Provide(dns)), modulestest.StandIn("web"),
		network.New(), mail.New())
	running(t, e)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")

	addresses := map[string]store.ID{}
	for _, ip := range []string{"203.0.113.25", "203.0.113.30"} {
		id := store.NewID(network.Address.Info().Prefix)
		e.MustApply(t, changeset.Request{Title: "An address for mail", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: network.Address.Name(), ID: id, Scope: store.ServerScope(),
			Spec: modulestest.JSON(t, network.AddressSpec{Address: ip, Prefix: 24, Interface: "enp1s0", External: true, Role: capabilities.AddressMail}),
		}}})
		addresses[ip] = id
	}
	dedicate := func(ip string, owner store.ID) {
		t.Helper()
		a, err := network.Address.Get(ctx, e.Store, addresses[ip])
		if err != nil {
			t.Fatal(err)
		}
		next := a.Spec
		next.Owner = owner
		e.MustApply(t, changeset.Request{Title: "Dedicate " + ip, Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: network.Address.Name(), ID: a.ID, Spec: modulestest.JSON(t, next),
		}}})
	}
	acme, other := e.Account(t), e.Account(t)
	acmeDomain, otherDomain := store.NewID(mail.Domain.Info().Prefix), store.NewID(mail.Domain.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Two domains", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: mail.Domain.Name(), ID: acmeDomain, Scope: acme, Spec: modulestest.JSON(t, mail.DomainSpec{Name: "example.com"})},
		{Op: changeset.OpCreate, Kind: mail.Domain.Name(), ID: otherDomain, Scope: other, Spec: modulestest.JSON(t, mail.DomainSpec{Name: "example.org", OutboundAddress: "203.0.113.30"})},
	}})
	e.Settle(t)

	transport := func(name string) string {
		data, err := e.Machine.Backend().Files.ReadFile(ctx, mailauth.DomainFile(mailauth.DataDir, name), 0)
		if err != nil {
			return "unwritten"
		}
		var d mailauth.Domain
		if err := json.Unmarshal(data, &d); err != nil {
			t.Fatal(err)
		}
		return d.Transport
	}
	spf := func(domain store.ID) string {
		for _, r := range dns.Owned(domain) {
			if r.Type == capabilities.DNSTXT && strings.HasPrefix(r.Value, "v=spf1") {
				return r.Value
			}
		}
		return ""
	}
	eventually := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s: example.com leaves by %q with %q, example.org by %q with %q",
					what, transport("example.com"), spf(acmeDomain), transport("example.org"), spf(otherDomain))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	// Both addresses are the server's: acme's domain leaves from the first,
	// the other account's from the one it names.
	if transport("example.com") != "" || !strings.Contains(spf(acmeDomain), "ip4:203.0.113.25") {
		t.Fatalf("example.com leaves by %q with %q", transport("example.com"), spf(acmeDomain))
	}
	if transport("example.org") != "smtp-203-0-113-30:" || !strings.Contains(spf(otherDomain), "ip4:203.0.113.30") {
		t.Fatalf("example.org leaves by %q with %q", transport("example.org"), spf(otherDomain))
	}

	// An admin dedicates the second to acme's mail: acme's domain leaves
	// from it, and the other account's, which named it, from the server's.
	dedicate("203.0.113.30", acme.ID)
	eventually("acme's mail to leave from its address", func() bool {
		return transport("example.com") == "smtp-203-0-113-30:" && strings.Contains(spf(acmeDomain), "ip4:203.0.113.30")
	})
	eventually("the other account's mail to leave from the server's", func() bool {
		return transport("example.org") == "" && strings.Contains(spf(otherDomain), "ip4:203.0.113.25") && !strings.Contains(spf(otherDomain), "203.0.113.30")
	})

	// Freed, it is the server's again, and the domain that names it leaves
	// from it once more.
	dedicate("203.0.113.30", "")
	eventually("acme's mail to leave from the server's address", func() bool {
		return transport("example.com") == "" && strings.Contains(spf(acmeDomain), "ip4:203.0.113.25")
	})
	eventually("the other account's mail to leave from the address it names", func() bool {
		return transport("example.org") == "smtp-203-0-113-30:" && strings.Contains(spf(otherDomain), "ip4:203.0.113.30")
	})
}
