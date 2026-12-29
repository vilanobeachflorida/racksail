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
	"github.com/vilanobeachflorida/racksail/internal/ownca"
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
	e.Services.OwnCA = ownca.New(ownca.Options{Host: func() (string, error) { return "nas", nil }, Search: func() []string { return nil }})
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
		{"nas.local", ErrPanelHostOwn},
		{"nas.fritz.box", ErrPanelHostOwn},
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

// A reseller can undo moving a customer to a plan with other resources,
// and a change of a plan's resources, though the undo puts the account's
// limits back before it puts back the customer or the plan: they follow
// the plan the undo leaves the customer on. The undo of the undo, and the
// undo of that, go through too.
func TestResellersUndoWhatTheirPlansGive(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	reseller, them := newReseller(t, e, ResellerSpec{Name: "Brightweb", Allocation: Allocation{
		Accounts: 5, Resources: PlanResources{CPU: 400, Memory: 4 * gib, Processes: 256},
	}})
	small, big := starter, starter
	small.Resources = PlanResources{CPU: 100, Memory: gib, Processes: 64}
	big.Name, big.Code, big.Resources = "Big", "big", PlanResources{CPU: 200, Memory: 2 * gib, Processes: 128}
	smallPlan := e.plan(t, store.ResellerScope(reseller), small)
	bigPlan := e.plan(t, store.ResellerScope(reseller), big)
	acct := e.account(t, "first", reseller)
	cust := e.customer(t, acct, smallPlan, "jo@example.com")
	limits := func() account.AccountLimits {
		t.Helper()
		obj, err := account.Kind.Get(ctx, e.Store, acct)
		if err != nil {
			t.Fatal(err)
		}
		return obj.Spec.Limits
	}
	as := func(change changeset.Change, want account.AccountLimits) *changeset.ChangeSet {
		t.Helper()
		cs, err := e.Submit(t, changeset.Request{Actor: them, Title: "Change " + change.Kind, Changes: []changeset.Change{change}})
		if err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("the reseller's change of %s: %+v, %v", change.Kind, cs, err)
		}
		if got := limits(); got != want {
			t.Fatalf("after %q, the account's limits = %+v, want %+v", cs.Title, got, want)
		}
		return cs
	}
	// undoes has the reseller undo a change set, then the undo, and so on,
	// checking the account's limits after each.
	undoes := func(cs *changeset.ChangeSet, want ...account.AccountLimits) {
		t.Helper()
		for _, w := range want {
			undo, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: them, ChangeSet: cs.ID})
			if err != nil {
				t.Fatalf("undoing %q: %v", cs.Title, err)
			}
			if _, err := e.Queue.Wait(ctx, undo.Job); err != nil {
				t.Fatal(err)
			}
			if cs, err = e.Pipeline.Get(ctx, undo.ID); err != nil || cs.State != changeset.StateApplied {
				t.Fatalf("the undo: %+v, %v", cs, err)
			}
			if got := limits(); got != w {
				t.Errorf("after %q, the account's limits = %+v, want %+v", cs.Title, got, w)
			}
		}
	}
	smallLimits, bigLimits := small.Resources.AccountLimits(), big.Resources.AccountLimits()

	sub, err := Customer.Get(ctx, e.Store, cust)
	if err != nil {
		t.Fatal(err)
	}
	spec := sub.Spec
	spec.Plan = bigPlan
	moved := as(changeset.Change{Op: changeset.OpUpdate, Kind: Customer.Name(), ID: cust, Revision: sub.Revision, Spec: modulestest.JSON(t, spec)}, bigLimits)
	undoes(moved, smallLimits, bigLimits, smallLimits)

	p, err := Plan.Get(ctx, e.Store, smallPlan)
	if err != nil {
		t.Fatal(err)
	}
	more := p.Spec
	more.Resources.CPU = 150
	changed := as(changeset.Change{Op: changeset.OpUpdate, Kind: Plan.Name(), ID: smallPlan, Revision: p.Revision, Spec: modulestest.JSON(t, more)}, more.Resources.AccountLimits())
	undoes(changed, smallLimits, more.Resources.AccountLimits(), smallLimits)

	// Limits of the reseller's own choosing are still refused.
	obj, err := account.Kind.Get(ctx, e.Store, acct)
	if err != nil {
		t.Fatal(err)
	}
	own := obj.Spec
	own.Limits = bigLimits
	if _, err := e.Submit(t, changeset.Request{Actor: them, Title: "Change the limits", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: account.Kind.Name(), ID: acct, Spec: modulestest.JSON(t, own), Revision: obj.Revision,
	}}}); !ErrLimitsFromPlan.Is(err) {
		t.Errorf("a reseller's own limits for a customer: %v", err)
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
