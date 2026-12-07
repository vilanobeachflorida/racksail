package all

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/hosting"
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

// A reseller's plans dedicate the server's addresses to its customers'
// accounts through the network module, though the reseller's grants don't
// reach the server's addresses, whatever else the change does to the
// account: moving a customer onto a plan that gives one, or off it, with
// the same resources; a plan starting to give one, or no longer; deleting
// a customer whose account stays; and putting that account on a plan
// again. The reseller can undo each of these, and undo the undo, though
// the address changes stand only with a change of the account. The
// reseller still can't change the address itself.
func TestResellersPlansDedicateAddresses(t *testing.T) {
	ctx := context.Background()
	h := hosting.New()
	e := modulestest.New(t, modulestest.Options{Kinds: []store.Kind{identity.UserKind}},
		modulestest.StandIn("web", capabilities.Usage.Provide(capabilitiestest.NewUsage())),
		modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS())),
		modulestest.StandIn("databases"), modulestest.StandIn("mail"), modulestest.StandIn("ai"),
		network.New(), h)
	running(t, e)
	e.Services.Authorizer.(*auth.RoleAuthorizer).SetOwnership(account.NewOwnership(e.Store, h.Ownership(e.Services)))
	e.TurnOn(t, "hosting")
	ip := store.NewID(network.Address.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "A dedicated address", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: network.Address.Name(), ID: ip, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, network.AddressSpec{Address: "203.0.113.20", Prefix: 24, Interface: "enp1s0", External: true, Role: capabilities.AddressDedicated}),
	}}})
	reseller := store.NewID(hosting.Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: hosting.Reseller.Name(), ID: reseller, Scope: store.ResellerScope(reseller),
		Spec: json.RawMessage(`{"name":"Brightweb"}`),
	}}})
	basic := hosting.PlanSpec{Name: "Basic", Code: "basic", Resources: hosting.PlanResources{CPU: 100, Memory: 1 << 30, Processes: 64}}
	withIP := basic
	withIP.Name, withIP.Code, withIP.DedicatedIP = "Own address", "own-address", true
	plain, own := store.NewID(hosting.Plan.Info().Prefix), store.NewID(hosting.Plan.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Plans", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: hosting.Plan.Name(), ID: plain, Scope: store.ResellerScope(reseller), Spec: modulestest.JSON(t, basic)},
		{Op: changeset.OpCreate, Kind: hosting.Plan.Name(), ID: own, Scope: store.ResellerScope(reseller), Spec: modulestest.JSON(t, withIP)},
	}})
	acct := store.NewID(account.Kind.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Open acme", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: acct, Scope: store.AccountScope(acct),
		Spec: modulestest.JSON(t, account.AccountSpec{Slug: "acme", Name: "Acme", Reseller: reseller}),
	}}})
	cust := store.NewID(hosting.Customer.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Basic", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: hosting.Customer.Name(), ID: cust, Scope: store.AccountScope(acct), Spec: modulestest.JSON(t, hosting.CustomerSpec{Plan: plain}),
	}}})
	before, err := account.Kind.Get(ctx, e.Store, acct)
	if err != nil {
		t.Fatal(err)
	}

	bright := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "bright", Source: auth.SourceAPI,
		Grants: []auth.Grant{{Role: auth.RoleReseller, Scope: store.ResellerScope(reseller)}}}
	// owner is whom the address is dedicated to.
	owner := func() store.ID {
		t.Helper()
		a, err := network.Address.Get(ctx, e.Store, ip)
		if err != nil {
			t.Fatal(err)
		}
		return a.Spec.Owner
	}
	// as has the reseller make a change, then undo it and undo the undo,
	// checking whom the address is dedicated to before and after.
	as := func(what string, change changeset.Change) {
		t.Helper()
		was := owner()
		cs, err := e.Submit(t, changeset.Request{Actor: bright, Title: what, Changes: []changeset.Change{change}})
		if err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("the reseller %s: %+v, %v", what, cs, err)
		}
		e.Settle(t)
		is := owner()
		for _, want := range []store.ID{was, is} {
			undo, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: bright, ChangeSet: cs.ID})
			if err != nil {
				t.Fatalf("the reseller undoing %q: %v", cs.Title, err)
			}
			if _, err := e.Queue.Wait(ctx, undo.Job); err != nil {
				t.Fatal(err)
			}
			if cs, err = e.Pipeline.Get(ctx, undo.ID); err != nil || cs.State != changeset.StateApplied {
				t.Fatalf("the reseller undoing that it %s: %+v, %v", what, cs, err)
			}
			e.Settle(t)
			if got := owner(); got != want {
				t.Errorf("after %q, the address is %q's, want %q's", cs.Title, got, want)
			}
		}
	}
	onPlan := func(plan store.ID) changeset.Change {
		t.Helper()
		sub, err := hosting.Customer.Get(ctx, e.Store, cust)
		if err != nil {
			t.Fatal(err)
		}
		spec := sub.Spec
		spec.Plan = plan
		return changeset.Change{Op: changeset.OpUpdate, Kind: hosting.Customer.Name(), ID: cust, Revision: sub.Revision, Spec: modulestest.JSON(t, spec)}
	}
	planGives := func(id store.ID, dedicated bool) changeset.Change {
		t.Helper()
		p, err := hosting.Plan.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		spec := p.Spec
		spec.DedicatedIP = dedicated
		return changeset.Change{Op: changeset.OpUpdate, Kind: hosting.Plan.Name(), ID: id, Revision: p.Revision, Spec: modulestest.JSON(t, spec)}
	}

	as("moves its customer to Own address", onPlan(own))
	if got := owner(); got != acct {
		t.Errorf("on Own address, the address is %q's", got)
	}
	as("moves its customer back to Basic", onPlan(plain))
	if got := owner(); got != "" {
		t.Errorf("back on Basic, the address is %q's", got)
	}
	as("gives an address with Basic", planGives(plain, true))
	if got := owner(); got != acct {
		t.Errorf("on Basic with an address, the address is %q's", got)
	}
	as("stops giving an address with Basic", planGives(plain, false))
	if got := owner(); got != "" {
		t.Errorf("on Basic without an address again, the address is %q's", got)
	}
	as("moves its customer to Own address again", onPlan(own))
	sub, err := hosting.Customer.Get(ctx, e.Store, cust)
	if err != nil {
		t.Fatal(err)
	}
	as("deletes its customer", changeset.Change{Op: changeset.OpDelete, Kind: hosting.Customer.Name(), ID: cust, Revision: sub.Revision})
	if got := owner(); got != "" {
		t.Errorf("with the customer deleted, the address is %q's", got)
	}
	as("puts the account on Own address again", changeset.Change{
		Op: changeset.OpCreate, Kind: hosting.Customer.Name(), Scope: store.AccountScope(acct), Spec: modulestest.JSON(t, hosting.CustomerSpec{Plan: own}),
	})
	if got := owner(); got != acct {
		t.Errorf("back on Own address, the address is %q's", got)
	}

	// What the plans change for the account is its address alone.
	after, err := account.Kind.Get(ctx, e.Store, acct)
	if err != nil || after.Spec != before.Spec || !maps.Equal(after.Labels, before.Labels) {
		t.Errorf("the account went from %+v to %+v (%v)", before.Spec, after.Spec, err)
	}
	// The reseller still can't free the address itself, even in a change of
	// the account it is dedicated to.
	a, err := network.Address.Get(ctx, e.Store, ip)
	if err != nil {
		t.Fatal(err)
	}
	free := a.Spec
	free.Owner = ""
	_, err = e.Submit(t, changeset.Request{Actor: bright, Title: "Take the address back", Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: account.Kind.Name(), ID: acct, Spec: modulestest.JSON(t, after.Spec)},
		{Op: changeset.OpUpdate, Kind: network.Address.Name(), ID: ip, Spec: modulestest.JSON(t, free)},
	}})
	if err == nil || owner() != acct {
		t.Errorf("the reseller freed the address itself: %v", err)
	}
}

// The server's admins may change the server's addresses themselves, so
// what their changes to plans and customers dedicate or free stands
// without an update of the account: their change sets, previews and audit
// log hold the address alone, and nothing that follows the account's
// updates runs for it.
func TestAdminsPlansDedicateAddressesAlone(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{Kinds: []store.Kind{identity.UserKind}},
		modulestest.StandIn("web", capabilities.Usage.Provide(capabilitiestest.NewUsage())),
		modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS())),
		modulestest.StandIn("databases"), modulestest.StandIn("mail"), modulestest.StandIn("ai"),
		network.New(), hosting.New())
	running(t, e)
	e.TurnOn(t, "hosting")
	ip := store.NewID(network.Address.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "A dedicated address", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: network.Address.Name(), ID: ip, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, network.AddressSpec{Address: "203.0.113.20", Prefix: 24, Interface: "enp1s0", External: true, Role: capabilities.AddressDedicated}),
	}}})
	basic := hosting.PlanSpec{Name: "Basic", Code: "basic", Resources: hosting.PlanResources{CPU: 100, Memory: 1 << 30, Processes: 64}}
	withIP := basic
	withIP.Name, withIP.Code, withIP.DedicatedIP = "Own address", "own-address", true
	plain, own := store.NewID(hosting.Plan.Info().Prefix), store.NewID(hosting.Plan.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Plans", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: hosting.Plan.Name(), ID: plain, Scope: store.ServerScope(), Spec: modulestest.JSON(t, basic)},
		{Op: changeset.OpCreate, Kind: hosting.Plan.Name(), ID: own, Scope: store.ServerScope(), Spec: modulestest.JSON(t, withIP)},
	}})
	acct := e.Account(t)
	cust := store.NewID(hosting.Customer.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Basic", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: hosting.Customer.Name(), ID: cust, Scope: acct, Spec: modulestest.JSON(t, hosting.CustomerSpec{Plan: plain}),
	}}})

	// alone submits changes as an admin, and checks that the change set
	// changes the address and not the account.
	alone := func(what string, changes ...changeset.Change) {
		t.Helper()
		cs, err := e.Submit(t, changeset.Request{Title: what, Changes: changes})
		if err != nil {
			t.Fatalf("the admin %s: %v", what, err)
		}
		var address bool
		for _, c := range cs.Changes {
			switch c.Kind {
			case account.Kind.Name():
				t.Errorf("when the admin %s, the change set updates the account too: %s %s", what, c.Op, c.ID)
			case network.Address.Name():
				address = address || c.ID == ip
			}
		}
		if !address {
			t.Errorf("when the admin %s, the change set leaves the address as it is", what)
		}
	}
	owner := func() store.ID {
		t.Helper()
		a, err := network.Address.Get(ctx, e.Store, ip)
		if err != nil {
			t.Fatal(err)
		}
		return a.Spec.Owner
	}
	onPlan := func(plan store.ID) changeset.Change {
		t.Helper()
		sub, err := hosting.Customer.Get(ctx, e.Store, cust)
		if err != nil {
			t.Fatal(err)
		}
		spec := sub.Spec
		spec.Plan = plan
		return changeset.Change{Op: changeset.OpUpdate, Kind: hosting.Customer.Name(), ID: cust, Revision: sub.Revision, Spec: modulestest.JSON(t, spec)}
	}
	planGives := func(id store.ID, dedicated bool) changeset.Change {
		t.Helper()
		p, err := hosting.Plan.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		spec := p.Spec
		spec.DedicatedIP = dedicated
		return changeset.Change{Op: changeset.OpUpdate, Kind: hosting.Plan.Name(), ID: id, Revision: p.Revision, Spec: modulestest.JSON(t, spec)}
	}

	alone("moves the customer to Own address", onPlan(own))
	if got := owner(); got != acct.ID {
		t.Errorf("on Own address, the address is %q's", got)
	}
	alone("moves the customer back to Basic", onPlan(plain))
	if got := owner(); got != "" {
		t.Errorf("back on Basic, the address is %q's", got)
	}
	alone("gives an address with Basic", planGives(plain, true))
	if got := owner(); got != acct.ID {
		t.Errorf("on Basic with an address, the address is %q's", got)
	}
	alone("stops giving an address with Basic", planGives(plain, false))
	if got := owner(); got != "" {
		t.Errorf("on Basic without an address again, the address is %q's", got)
	}
	alone("moves the customer to Own address again", onPlan(own))
	sub, err := hosting.Customer.Get(ctx, e.Store, cust)
	if err != nil {
		t.Fatal(err)
	}
	alone("deletes the customer", changeset.Change{Op: changeset.OpDelete, Kind: hosting.Customer.Name(), ID: cust, Revision: sub.Revision})
	if got := owner(); got != "" {
		t.Errorf("with the customer deleted, the address is %q's", got)
	}
}
