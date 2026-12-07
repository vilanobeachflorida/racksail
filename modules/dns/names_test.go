package dns

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A zone over names someone else's site or mail domain uses would decide
// where they point and lock their owner out of their own site, so it is
// theirs to make, or that of who may make zones for them too.
func TestZonesStayOffNamesOthersUse(t *testing.T) {
	// The names stand in for those sites' domains and mail domains use.
	names := capabilitiestest.NewDNSNames()
	e := modulestest.New(t, modulestest.Options{}, network(), modulestest.StandIn("web", capabilities.DNSNames.Provide(names)), New())
	e.TurnOn(t, "dns")
	runQueue(t, e)
	alice, bob := e.Account(t), e.Account(t)
	names.Use(
		capabilities.DNSNameUse{Name: "alice-own.example", Resource: store.NewID("site"), Kind: "web.site", Scope: alice},
		capabilities.DNSNameUse{Name: "*.apps.alice-mail.example", Resource: store.NewID("site"), Kind: "web.site", Scope: alice},
		capabilities.DNSNameUse{Name: "alice-mail.example", Resource: store.NewID("maildomain"), Kind: "mail.domain", Scope: alice},
	)
	// The wildcard serves x.apps.alice-mail.example too.
	for _, name := range []string{"alice-own.example", "alice-mail.example", "apps.alice-mail.example", "x.apps.alice-mail.example"} {
		_, err := e.Submit(t, changeset.Request{Title: "Create " + name, Actor: owner(bob), DryRun: true,
			Changes: []changeset.Change{zoneChange(t, bob, ZoneSpec{Name: name})}})
		refused(t, err, name+" from another account", "someone else's site or mail domain")
	}
	// A name below what Alice uses that she doesn't is anyone's.
	if _, err := e.Submit(t, changeset.Request{Title: "Create Bob's zone", Actor: owner(bob), DryRun: true, Changes: []changeset.Change{
		zoneChange(t, bob, ZoneSpec{Name: "shop.alice-own.example"}),
	}}); err != nil {
		t.Errorf("Bob can't make a zone of a name nobody uses: %v", err)
	}
	// Alice makes her own, and an administrator may give one to anyone.
	e.MustApply(t, changeset.Request{Title: "Create Alice's zone", Actor: owner(alice), Changes: []changeset.Change{
		zoneChange(t, alice, ZoneSpec{Name: "alice-own.example"}),
	}})
	e.MustApply(t, changeset.Request{Title: "Give Bob a zone", Changes: []changeset.Change{
		zoneChange(t, bob, ZoneSpec{Name: "alice-mail.example"}),
	}})

	// The server's own name, which sites' temporary addresses are under, is
	// the server's admins' to put in a zone, whoever has a site.
	names.Use(capabilities.DNSNameUse{Name: "web1.example.net", Scope: store.ServerScope()})
	for _, name := range []string{"web1.example.net", "example.net"} {
		_, err := e.Submit(t, changeset.Request{Title: "Create " + name, Actor: owner(bob), DryRun: true,
			Changes: []changeset.Change{zoneChange(t, bob, ZoneSpec{Name: name})}})
		refused(t, err, name+" from an account", "this server's own name, web1.example.net")
	}
	e.MustApply(t, changeset.Request{Title: "Give Bob the server's domain", Changes: []changeset.Change{
		zoneChange(t, bob, ZoneSpec{Name: "example.net"}),
	}})
}
