package hosting

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// newReseller adds a reseller as the server's admins do, and returns it
// with one of the people who run it.
func newReseller(t *testing.T, e *env, spec ResellerSpec) (store.ID, *auth.Actor) {
	t.Helper()
	id := store.NewID(Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Reseller.Name(), ID: id, Scope: store.ResellerScope(id), Spec: modulestest.JSON(t, spec),
	}}})
	return id, person("bright", auth.RoleReseller, store.ResellerScope(id))
}

// A reseller can't take the panel's own host name or a name under it, nor
// a name the edge serves for someone else, and a name that comes to be
// someone else's later stops being the reseller's panel.
func TestResellerPanelHostClaims(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.Services.Config.Panel.Hostname = "server.example.net"
	victim := e.account(t, "victim", "")
	e.site(t, victim, "shop.victim.example", "*.wild.example")
	reseller, them := newReseller(t, e, ResellerSpec{Name: "Brightweb", Allocation: Allocation{Accounts: 5}})
	e.dns.AddZone("panel.brightweb.example", store.ResellerScope(reseller))
	brand := func(host, email string) error {
		r, err := Reseller.Get(ctx, e.Store, reseller)
		if err != nil {
			t.Fatal(err)
		}
		spec := r.Spec
		spec.Branding.PanelHostname, spec.Branding.SupportEmail = host, email
		_, err = e.Submit(t, changeset.Request{Actor: them, Title: "Brand the panel", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Reseller.Name(), ID: reseller, Spec: modulestest.JSON(t, spec), Revision: r.Revision,
		}}})
		return err
	}
	for _, c := range []struct {
		host string
		want *i18n.Def
	}{
		{"server.example.net", ErrPanelHostOwn},
		{"admin.server.example.net", ErrPanelHostOwn},
		{"shop.victim.example", ErrPanelHostTaken},
		{"a.wild.example", ErrPanelHostTaken},
	} {
		if err := brand(c.host, ""); !c.want.Is(err) {
			t.Errorf("%s: %v", c.host, err)
		}
	}
	if route, ok := e.table.Match("shop.victim.example", "/"); !ok || route.Owner == reseller {
		t.Errorf("the victim's site is served by %v", route.Owner)
	}
	if err := brand("panel.brightweb.example", ""); err != nil {
		t.Fatal(err)
	}
	if route, ok := e.table.Match("panel.brightweb.example", "/"); !ok || route.Owner != reseller {
		t.Fatalf("the reseller's panel isn't served: %+v", route)
	}
	hosts := e.m.PanelHosts(e.Services)
	if _, ok, err := hosts.PanelHost(ctx, "server.example.net"); ok || err != nil {
		t.Errorf("the panel's own name is someone else's: %v", err)
	}
	if got, ok, _ := hosts.PanelHost(ctx, "panel.brightweb.example"); !ok || got.Owner != store.ResellerScope(reseller) {
		t.Errorf("the reseller's name = %+v, %v", got, ok)
	}

	// A site that came to serve the name first keeps it: the reseller's
	// route comes down the next time the reseller is reconciled, while the
	// rest of its settings still change.
	other := e.account(t, "other", "")
	site := e.site(t, other, "panel.brightweb.example")
	if route, ok := e.table.Match("panel.brightweb.example", "/"); !ok || route.Owner != site {
		t.Errorf("the site doesn't come first at its name: %+v", route)
	}
	if err := brand("panel.brightweb.example", "help@brightweb.example"); err != nil {
		t.Fatal(err)
	}
	r, _ := Reseller.Get(ctx, e.Store, reseller)
	if r.Status.Panel.Routed || r.Status.Panel.Reason != panelHostTaken {
		t.Errorf("panel status = %+v", r.Status.Panel)
	}
	if route, ok := e.table.Match("panel.brightweb.example", "/"); !ok || route.Owner == reseller {
		t.Errorf("the name is still the reseller's: %+v", route)
	}
}

// A reseller's people can't give their customers' slices more than their
// plans give, nor an account of theirs more than their allocation; the
// server's admins can.
func TestAccountLimitsFollowThePlan(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	reseller, them := newReseller(t, e, ResellerSpec{Name: "Brightweb", Allocation: Allocation{
		Accounts: 5, Resources: PlanResources{CPU: 100, Memory: gib, Processes: 64},
	}})
	small := starter
	small.Resources = PlanResources{CPU: 100, Memory: gib, Processes: 64}
	plan := e.plan(t, store.ResellerScope(reseller), small)
	acct := e.account(t, "first", reseller)
	e.customer(t, acct, plan, "jo@example.com")
	limits := func(actor *auth.Actor, l account.AccountLimits) error {
		obj, err := account.Kind.Get(ctx, e.Store, acct)
		if err != nil {
			t.Fatal(err)
		}
		spec := obj.Spec
		spec.Limits = l
		_, err = e.Submit(t, changeset.Request{Actor: actor, Title: "Change the limits", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: account.Kind.Name(), ID: acct, Spec: modulestest.JSON(t, spec), Revision: obj.Revision,
		}}})
		return err
	}
	huge := account.AccountLimits{MemoryMax: 64 * gib, CPU: 1600, Tasks: 100000}
	if err := limits(them, huge); !ErrLimitsFromPlan.Is(err) {
		t.Errorf("a reseller raising a customer's limits: %v", err)
	}
	if obj, _ := account.Kind.Get(ctx, e.Store, acct); obj.Spec.Limits != small.Resources.AccountLimits() {
		t.Errorf("the account's limits = %+v", obj.Spec.Limits)
	}

	// An account of the reseller's without a plan stays within the
	// allocation.
	loose := e.account(t, "loose", reseller)
	obj, _ := account.Kind.Get(ctx, e.Store, loose)
	spec := obj.Spec
	spec.Limits = huge
	_, err := e.Submit(t, changeset.Request{Actor: them, Title: "Change the limits", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: account.Kind.Name(), ID: loose, Spec: modulestest.JSON(t, spec), Revision: obj.Revision,
	}}})
	if !ErrOutsideAllocation.Is(err) {
		t.Errorf("limits over the allocation: %v", err)
	}

	// Nor can they open an account without limits, which would have none,
	// even where the panel lets them open it, as it does on a plan.
	id := store.NewID(account.Kind.Info().Prefix)
	e.m.ownership.expect(id, reseller, expectedFor)
	_, err = e.Submit(t, changeset.Request{Actor: them, Title: "Open an account", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: id, Scope: store.AccountScope(id),
		Spec: modulestest.JSON(t, account.AccountSpec{Slug: "bare", Name: "Bare", Reseller: reseller}),
	}}})
	if !ErrOutsideAllocation.Is(err) {
		t.Errorf("an account without limits: %v", err)
	}

	// The server's admins decide for themselves.
	if err := limits(nil, huge); err != nil {
		t.Errorf("an admin changing the limits: %v", err)
	}
}

// Other modules learn whether an account is suspended, and why, through
// hosting.suspensions.
func TestSuspensionsCapability(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	held, err := capabilities.Suspensions.Get(e.Services.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := held.Suspension(ctx, e.Store, acct); ok || err != nil {
		t.Errorf("an active account is held: %v", err)
	}
	e.action(t, cust, ActionSuspendAccount, SuspendInput{Reason: ReasonAbuse})
	s, ok, err := held.Suspension(ctx, e.Store, acct)
	if !ok || err != nil || s.State != string(StateSuspended) || s.Reason != string(ReasonAbuse) || s.Since.IsZero() {
		t.Errorf("suspension = %+v, %v, %v", s, ok, err)
	}
	if _, ok, err := held.Suspension(ctx, e.Store, e.account(t, "other", "")); ok || err != nil {
		t.Errorf("an account without hosting is held: %v", err)
	}
}

// A reseller's people can't put its name servers or its panel in a DNS
// zone here that is neither the reseller's nor one of its customers': the
// records and the panel would land in someone else's zone. The server's
// admins can.
func TestResellerNamesStayInTheirZones(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	reseller, them := newReseller(t, e, ResellerSpec{Name: "Brightweb", Allocation: Allocation{Accounts: 5}})
	victim := e.account(t, "victim", "")
	customer := e.account(t, "first", reseller)
	e.dns.AddZone("victim.example", store.AccountScope(victim))
	e.dns.AddZone("first.example", store.AccountScope(customer))
	e.dns.AddZone("bright.example", store.ResellerScope(reseller))
	set := func(actor *auth.Actor, nameservers []string, host string) error {
		r, err := Reseller.Get(ctx, e.Store, reseller)
		if err != nil {
			t.Fatal(err)
		}
		spec := r.Spec
		spec.Nameservers, spec.Branding.PanelHostname = nameservers, host
		_, err = e.Submit(t, changeset.Request{Actor: actor, Title: "Brand the panel", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Reseller.Name(), ID: reseller, Spec: modulestest.JSON(t, spec), Revision: r.Revision,
		}}})
		return err
	}
	for _, c := range []struct {
		nameservers []string
		host        string
	}{
		{[]string{"ns1.brightweb.example", "www.brightweb.example"}, ""},
		{nil, "login.brightweb.example"},
		{[]string{"ns1.victim.example", "ns2.victim.example"}, ""},
		{nil, "panel.victim.example"},
	} {
		if err := set(them, c.nameservers, c.host); !ErrZoneNotSeller.Is(err) {
			t.Errorf("%v %s: %v", c.nameservers, c.host, err)
		}
	}
	if records := e.dns.Owned(reseller); len(records) != 0 {
		t.Errorf("records in others' zones: %+v", records)
	}
	if route, ok := e.table.Match("login.brightweb.example", "/"); ok && route.Owner == reseller {
		t.Errorf("the panel is served in the server's zone: %+v", route)
	}
	// Its own zone, its customers' and names in no zone here are the
	// reseller's to use.
	if err := set(them, []string{"ns1.bright.example", "ns2.first.example"}, "panel.bright.example"); err != nil {
		t.Fatal(err)
	}
	if err := set(them, []string{"ns1.bright.example", "ns2.first.example"}, "panel.elsewhere.example"); err != nil {
		t.Fatal(err)
	}
	// The server's admins may give it names in the server's zones.
	admin := person("admin", auth.RoleAdmin, store.ServerScope())
	if err := set(admin, []string{"ns1.brightweb.example", "ns2.brightweb.example"}, "login.brightweb.example"); err != nil {
		t.Fatal(err)
	}
	// Names it was given stay while its people change the rest.
	if err := set(them, []string{"ns1.brightweb.example", "ns2.brightweb.example"}, "login.brightweb.example"); err != nil {
		t.Fatal(err)
	}
}
