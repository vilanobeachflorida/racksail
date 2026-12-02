package mail

import (
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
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
