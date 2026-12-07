package mail

import (
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A domain in a DNS zone another account has here is that account's to
// receive mail for: whoever else added it would take its mail, the mail
// its sites and the panel send included.
func TestDomainsStayOutOfOtherAccountsZones(t *testing.T) {
	dns := capabilitiestest.NewDNS("example.com")
	e := modulestest.New(t, modulestest.Options{}, append(standIns(dns), New())...)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	alice, bob := e.Account(t), e.Account(t)
	dns.AddZone("alice2.example", alice)

	refused := func(err error) bool {
		return err != nil && slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool {
			return f.Path == "spec.name" && f.Code == ErrZoneElsewhere.Code
		})
	}
	for _, name := range []string{"alice2.example", "shop.alice2.example", "Alice2.Example"} {
		_, err := e.Submit(t, changeset.Request{Title: "Bob adds " + name, Actor: owner(bob), Changes: []changeset.Change{domainChange(t, bob, name)}})
		if !refused(err) {
			t.Errorf("Bob added %s, in Alice's zone: %v", name, err)
		}
	}
	// Not even an administrator gives another account the zone's mail.
	if _, err := e.Submit(t, changeset.Request{Title: "Give Bob the domain", Changes: []changeset.Change{domainChange(t, bob, "alice2.example")}}); !refused(err) {
		t.Errorf("an administrator gave Bob Alice's domain: %v", err)
	}

	// Alice adds it, and the server's own zone's names stay anyone's.
	e.MustApply(t, changeset.Request{Title: "Alice adds her domain", Actor: owner(alice), Changes: []changeset.Change{domainChange(t, alice, "alice2.example")}})
	e.MustApply(t, changeset.Request{Title: "Bob adds a name of the server's zone", Actor: owner(bob), Changes: []changeset.Change{domainChange(t, bob, "bob.example.com")}})
}

// Without a zone, a name another account's sites serve, or one above it, is
// still that account's to receive mail for: its sites send their mail to
// it on this server, such as a shop's orders to the domain above the shop.
func TestDomainsStayOffNamesOtherAccountsUse(t *testing.T) {
	// The names stand in for those sites serve.
	names := capabilitiestest.NewDNSNames()
	e := modulestest.New(t, modulestest.Options{}, network(), modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))),
		modulestest.StandIn("web", capabilities.DNSNames.Provide(names)), New())
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	alice, bob := e.Account(t), e.Account(t)
	site := func(name string, scope store.Scope) capabilities.DNSNameUse {
		return capabilities.DNSNameUse{Name: name, Resource: store.NewID("site"), Kind: "web.site", Scope: scope}
	}
	names.Use(site("alice-own.example", alice), site("shop.alice-shop.example", alice), site("*.apps.alice-apps.example", alice),
		capabilities.DNSNameUse{Name: "web1.example.net", Scope: store.ServerScope()})

	refused := func(err error) bool {
		return err != nil && slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool {
			return f.Path == "spec.name" && f.Code == ErrNameElsewhere.Code
		})
	}
	for _, name := range []string{"alice-own.example", "Alice-Own.Example", "alice-shop.example", "apps.alice-apps.example", "x.apps.alice-apps.example"} {
		_, err := e.Submit(t, changeset.Request{Title: "Bob adds " + name, Actor: owner(bob), DryRun: true, Changes: []changeset.Change{domainChange(t, bob, name)}})
		if !refused(err) {
			t.Errorf("Bob added %s, which Alice's sites use: %v", name, err)
		}
	}
	// A name below what Alice's sites serve is anyone's, and so are the
	// server's own names as far as this check goes.
	for _, name := range []string{"news.alice-own.example", "web1.example.net"} {
		if _, err := e.Submit(t, changeset.Request{Title: "Bob adds " + name, Actor: owner(bob), DryRun: true, Changes: []changeset.Change{domainChange(t, bob, name)}}); err != nil {
			t.Errorf("Bob can't add %s: %v", name, err)
		}
	}
	// Alice adds her own, and an administrator may give the domain above
	// her shop to Bob, as when it changes hands.
	e.MustApply(t, changeset.Request{Title: "Alice adds her domain", Actor: owner(alice), Changes: []changeset.Change{domainChange(t, alice, "alice-own.example")}})
	e.MustApply(t, changeset.Request{Title: "Give Bob the domain", Changes: []changeset.Change{domainChange(t, bob, "alice-shop.example")}})
}

// Mail domains say which names they receive mail for, so the DNS module
// keeps other accounts' zones off them.
func TestDomainsSayWhichNamesTheyUse(t *testing.T) {
	dns := capabilitiestest.NewDNS("example.com")
	e := modulestest.New(t, modulestest.Options{}, append(standIns(dns), New())...)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	alice := e.Account(t)
	cs := e.MustApply(t, changeset.Request{Title: "Alice adds her domain", Actor: owner(alice), Changes: []changeset.Change{domainChange(t, alice, "lists.alice.example")}})
	for domain, want := range map[string]int{"alice.example": 1, "lists.alice.example": 1, "news.alice.example": 0, "example": 1} {
		uses, err := dnsNames{}.NamesUnder(t.Context(), e.Store, domain)
		if err != nil {
			t.Fatal(err)
		}
		if len(uses) != want {
			t.Fatalf("under %s mail uses %+v", domain, uses)
		}
		if want == 1 && (uses[0].Name != "lists.alice.example" || uses[0].Scope != alice || uses[0].Resource != cs.Changes[0].ID) {
			t.Errorf("under %s mail uses %+v", domain, uses[0])
		}
	}
}
