package hosting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

const gib = int64(1) << 30

// starter is a plan every test can use.
var starter = PlanSpec{
	Name: "Starter", Code: "starter",
	Resources: PlanResources{CPU: 100, Memory: 1 * gib, Processes: 64, DiskSpeed: 100},
	Limits:    map[string]int64{MeterDisk: 5 * gib, MeterSites: 2, MeterBandwidth: 50 * gib},
	OverLimit: OverLimitPolicy{Action: ActionThrottle},
}

// The module turns on without installing anything, is used, and is removed
// leaving nothing behind on the server.
func TestLifecycle(t *testing.T) {
	m := New()
	modulestest.Lifecycle(t, m, modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			scope := e.Account(t)
			plan := store.NewID(Plan.Info().Prefix)
			return []changeset.Change{
				{Op: changeset.OpCreate, Kind: Plan.Name(), ID: plan, Scope: store.ServerScope(), Spec: modulestest.JSON(t, starter)},
				{Op: changeset.OpCreate, Kind: Customer.Name(), Scope: scope, Spec: modulestest.JSON(t, CustomerSpec{Plan: plan})},
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			list, _, err := Customer.List(context.Background(), e.Store, store.Query{})
			if err != nil || len(list) != 1 || list[0].Status.Phase != store.PhaseReady || list[0].Status.Plan.Name != "Starter" {
				t.Errorf("customers = %+v, %v", list, err)
			}
		},
	},
		modulestest.StandIn("web", capabilities.Usage.Provide(capabilitiestest.NewUsage())),
		modulestest.StandIn("network"), modulestest.StandIn("dns"), modulestest.StandIn("databases"),
		modulestest.StandIn("mail"), modulestest.StandIn("ai"),
	)
}

// sliceLimits reads the limits of an account's slice from its unit file.
func sliceLimits(t *testing.T, e *env, slug string) map[string]string {
	t.Helper()
	data, err := e.Machine.Backend().Files.ReadFile(context.Background(), system.UnitDir+"/"+system.AccountSlice(slug), 0)
	if err != nil {
		t.Fatalf("the slice of %s: %v", slug, err)
	}
	unit, err := system.ParseUnitFile(data)
	if err != nil {
		t.Fatalf("the slice of %s: %v", slug, err)
	}
	out := map[string]string{}
	for _, entry := range unit.Section("Slice").Entries {
		out[entry.Key] = entry.Value
	}
	return out
}

// A plan's resources become the account's slice limits, its disk limit the
// quota of the account's files, and changing the plan changes them both.
func TestPlanReachesTheAccount(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")

	a, _ := account.Kind.Get(ctx, e.Store, acct)
	if want := starter.Resources.AccountLimits(); a.Spec.Limits != want {
		t.Errorf("account limits = %+v, want %+v", a.Spec.Limits, want)
	}
	// The slice's limits are in its unit file, as systemd keeps them.
	if slice := sliceLimits(t, e, "acme"); slice["MemoryMax"] != "1073741824" || slice["CPUQuota"] == "" {
		t.Errorf("slice limits = %v", slice)
	}
	q, err := e.Machine.Backend().Btrfs.Quota(ctx, system.AccountDir("acme"))
	if err != nil || q.LimitBytes != 5*gib {
		t.Errorf("quota = %+v, %v", q, err)
	}
	st := e.get(t, cust).Status
	if !st.Quota.Enforced || st.Quota.LimitBytes != 5*gib || st.Plan.Code != "starter" || st.Limits[MeterSites] != 2 {
		t.Errorf("status = %+v", st)
	}

	bigger := starter
	bigger.Resources.Memory = 2 * gib
	bigger.Limits = map[string]int64{MeterDisk: 20 * gib, MeterSites: 2}
	p, _ := Plan.Get(ctx, e.Store, plan)
	e.MustApply(t, changeset.Request{Title: "Grow the plan", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Plan.Name(), ID: plan, Spec: modulestest.JSON(t, bigger), Revision: p.Revision,
	}}})
	a, _ = account.Kind.Get(ctx, e.Store, acct)
	if a.Spec.Limits.MemoryMax != 2*gib {
		t.Errorf("account limits after the plan grew = %+v", a.Spec.Limits)
	}
	if slice := sliceLimits(t, e, "acme"); slice["MemoryMax"] != "2147483648" {
		t.Errorf("slice limits after the plan grew = %v", slice)
	}
	if q, _ := e.Machine.Backend().Btrfs.Quota(ctx, system.AccountDir("acme")); q.LimitBytes != 20*gib {
		t.Errorf("quota after the plan grew = %+v", q)
	}
	if p, _ := Plan.Get(ctx, e.Store, plan); p.Status.Accounts != 1 {
		t.Errorf("plan status = %+v", p.Status)
	}

	// A plan accounts are on can't go.
	_, err = e.Submit(t, changeset.Request{Title: "Delete the plan", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Plan.Name(), ID: plan}}})
	if !ErrPlanInUse.Is(err) {
		t.Errorf("deleting a plan in use: %v", err)
	}
	// The welcome email went to the contact.
	if mails := e.waitEmails(t, 1); len(mails) != 1 || mails[0].Address != "jo@example.com" || !strings.Contains(mails[0].Title, "ready") {
		t.Errorf("emails = %+v", mails)
	}
}

// Plans and resellers count their accounts as customers come, move between
// plans and go, not only when the plan or reseller itself changes.
func TestPlansCountTheirAccounts(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	reseller := store.NewID(Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Reseller.Name(), ID: reseller, Scope: store.ResellerScope(reseller),
		Spec: modulestest.JSON(t, ResellerSpec{Name: "Brightweb"}),
	}}})
	small := e.plan(t, store.ResellerScope(reseller), starter)
	bigger := starter
	bigger.Name, bigger.Code = "Bigger", "bigger"
	big := e.plan(t, store.ResellerScope(reseller), bigger)
	accounts := func(plan store.ID) int {
		p, err := Plan.Get(ctx, e.Store, plan)
		if err != nil {
			t.Fatal(err)
		}
		return p.Status.Accounts
	}
	acct := e.account(t, "acme", reseller)
	cust := e.customer(t, acct, small, "jo@example.com")
	if accounts(small) != 1 || accounts(big) != 0 {
		t.Errorf("after opening: %d on the small plan, %d on the big one", accounts(small), accounts(big))
	}
	if r, _ := Reseller.Get(ctx, e.Store, reseller); r.Status.Accounts != 1 {
		t.Errorf("the reseller counts %d accounts", r.Status.Accounts)
	}

	c := e.get(t, cust)
	spec := c.Spec
	spec.Plan = big
	e.MustApply(t, changeset.Request{Title: "Move to the big plan", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Customer.Name(), ID: cust, Spec: modulestest.JSON(t, spec), Revision: c.Revision,
	}}})
	if accounts(small) != 0 || accounts(big) != 1 {
		t.Errorf("after moving: %d on the small plan, %d on the big one", accounts(small), accounts(big))
	}

	e.MustApply(t, changeset.Request{Title: "Take the account off its plan", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Customer.Name(), ID: cust,
	}}})
	if accounts(big) != 0 {
		t.Errorf("after leaving: %d on the big plan", accounts(big))
	}
	if r, _ := Reseller.Get(ctx, e.Store, reseller); r.Status.Accounts != 0 {
		t.Errorf("the reseller still counts %d accounts", r.Status.Accounts)
	}
}

// Suspending an account freezes what it runs, shows its sites' visitors the
// suspension page, keeps its own people from changing anything and tells
// the customer; unsuspending undoes all of it.
func TestSuspension(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	e.startSlice(t, "acme")
	site := store.NewID(siteKind.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a site", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: siteKind.Name(), ID: site, Scope: store.AccountScope(acct), Spec: modulestest.JSON(t, siteSpec{Domain: "acme.example"}),
	}}})
	siteRoute := edge.Route{ID: "main", Owner: site, Hosts: []string{"acme.example", "www.acme.example"}, Handler: edge.Handler{Type: edge.HandleRespond, Body: "hello"}}
	// Something else of the site's has a port of the server and no name.
	portRoute := edge.Route{ID: "app", Owner: site, Port: 62000, Handler: edge.Handler{Type: edge.HandleRespond, Body: "hello"}}
	if err := e.table.SetRoutes(ctx, site, []edge.Route{siteRoute, portRoute}); err != nil {
		t.Fatal(err)
	}

	e.action(t, cust, ActionSuspendAccount, SuspendInput{Reason: ReasonBilling, Message: "Your invoice is overdue."})
	if st := e.unit(t, system.AccountSlice("acme")); !st.Frozen() {
		t.Errorf("slice = %+v", st)
	}
	route, ok := e.table.Match("www.acme.example", "/")
	if !ok || route.Owner != cust || route.Handler.Code != 503 || !strings.Contains(route.Handler.Body, "Your invoice is overdue.") {
		t.Errorf("www.acme.example is answered by %+v", route)
	}
	route, ok = e.table.MatchPort(62000, "/deep")
	if !ok || route.Owner != cust || route.Handler.Code != 503 || !strings.Contains(route.Handler.Body, "Your invoice is overdue.") || !strings.Contains(route.Handler.Body, ":62000 · ") {
		t.Errorf("port 62000 is answered by %+v", route)
	}
	obj := e.get(t, cust)
	if obj.Status.State != StateSuspended || obj.Status.SuspendedAt == nil || !slices.Contains(obj.Status.Hosts, "acme.example") || !slices.Equal(obj.Status.Ports, []int{62000}) {
		t.Errorf("status = %+v", obj.Status)
	}
	// The account's owner can't change anything while it is suspended.
	owner := person("jo", auth.RoleOwner, store.AccountScope(acct))
	_, err := e.Submit(t, changeset.Request{Actor: owner, Title: "Add a site", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: siteKind.Name(), Scope: store.AccountScope(acct), Spec: modulestest.JSON(t, siteSpec{Domain: "other.example"}),
	}}})
	if r := refusal(err, ErrAccountReadOnly); r == nil || r.Params["state"] != "suspended" ||
		r.Message != "The account Account acme is suspended, so only its reseller or the server's admins can change it." {
		t.Errorf("a change by the owner of a suspended account: %v", err)
	}
	// Nor change its own hosting.
	spec := obj.Spec
	spec.State, spec.Suspension = StateActive, nil
	_, err = e.Submit(t, changeset.Request{Actor: owner, Title: "Unsuspend myself", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Customer.Name(), ID: cust, Spec: modulestest.JSON(t, spec),
	}}})
	if err == nil {
		t.Error("the owner lifted their own suspension")
	}
	mails := e.waitEmails(t, 2)
	if len(mails) < 2 || !strings.Contains(mails[0].Title, "suspended") {
		t.Errorf("emails = %+v", mails)
	}

	e.action(t, cust, ActionUnsuspendAccount, nil)
	if st := e.unit(t, system.AccountSlice("acme")); st.Frozen() {
		t.Errorf("slice after unsuspending = %+v", st)
	}
	if route, _ := e.table.Match("acme.example", "/"); route.Owner != site {
		t.Errorf("acme.example after unsuspending is answered by %s", route.Owner)
	}
	if route, _ := e.table.MatchPort(62000, "/deep"); route.Owner != site || len(e.get(t, cust).Status.Ports) != 0 {
		t.Errorf("port 62000 after unsuspending is answered by %s", route.Owner)
	}
	if mails := e.waitEmails(t, 3); !strings.Contains(mails[0].Title, "active again") {
		t.Errorf("emails = %+v", mails)
	}
	// Unsuspending an active account is refused.
	_, err = e.Submit(t, changeset.Request{Title: "Unsuspend", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Customer.Name(), ID: cust, Action: ActionUnsuspendAccount}}})
	// The refusal says the state and the action in its own words.
	if r := refusal(err, ErrWrongState); r == nil || r.Params["state"] != "active" || r.Params["action"] != ActionUnsuspendAccount ||
		r.Message != "The account is active, so it can't be unsuspended." {
		t.Errorf("unsuspending an active account: %v", err)
	}
}

// An account suspended while nothing of it runs stays held back: what
// starts in its slice later, such as a site its socket wakes, starts
// frozen, until the account is unsuspended.
func TestSuspendingAnIdleAccount(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	slice := system.AccountSlice("acme")
	if st := e.unit(t, slice); st.Active() {
		t.Fatalf("the slice runs before anything is in it: %+v", st)
	}
	site := "racksail-site-acme-blog.service"
	if err := e.Machine.Backend().Units.WriteUnit(ctx, site, []byte("[Service]\nUser=acme\nSlice="+slice+"\nExecStart=/usr/bin/sleep infinity\n")); err != nil {
		t.Fatal(err)
	}

	e.action(t, cust, ActionSuspendAccount, SuspendInput{Reason: ReasonBilling})
	if st := e.unit(t, slice); !st.Active() || !st.Frozen() {
		t.Errorf("slice of a suspended idle account = %+v", st)
	}
	if err := e.Machine.Backend().Units.Start(ctx, site); err != nil {
		t.Fatal(err)
	}
	if st := e.unit(t, site); !st.Frozen() {
		t.Errorf("a site woken while its account is suspended = %+v", st)
	}

	e.action(t, cust, ActionUnsuspendAccount, nil)
	if st := e.unit(t, site); st.Frozen() || st.FreezerState != "running" {
		t.Errorf("the site once its account is unsuspended = %+v", st)
	}
}

// Plans refuse creating more of what a count meter counts than they allow.
func TestCountLimits(t *testing.T) {
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	e.customer(t, acct, plan, "jo@example.com")
	add := func(domain string) error {
		_, err := e.Submit(t, changeset.Request{Title: "Add " + domain, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: siteKind.Name(), Scope: store.AccountScope(acct), Spec: modulestest.JSON(t, siteSpec{Domain: domain}),
		}}})
		return err
	}
	for _, d := range []string{"one.example", "two.example"} {
		if err := add(d); err != nil {
			t.Fatal(err)
		}
	}
	err := add("three.example")
	if !ErrLimitReached.Is(err) {
		t.Fatalf("a third site on a plan of two: %v", err)
	}
	if reason := i18n.From(err).Params["reason"]; !strings.Contains(fmt.Sprint(reason), "allows 2 of sites, and it has 2") {
		t.Errorf("refused with %v", reason)
	}
	// The meter is named by the message, which chooses its words by it.
	if r := refusal(err, ErrLimitReached); r == nil || r.Params["meter"] != "web_sites" || r.Params["limit"] != int64(2) || r.Params["count"] != int64(2) {
		t.Errorf("refused with %+v", r)
	}
}

// An account whose sites serve more than its plan's bandwidth is slowed
// down, as its plan says, and let go once a new month starts it again.
func TestOverLimit(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	site := e.site(t, acct, "acme.example")
	follow := e.Events.Subscribe(events.Filter{}, 100)
	defer follow.Close()
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)

	e.edge.served(site, 45*gib)
	if err := e.m.Round(ctx, now); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	obj := e.get(t, cust)
	if line := usageLine(obj.Status.Usage, MeterBandwidth); line == nil || line.Level != LevelWarning || line.Percent != 90 || line.Value != 45*gib {
		t.Errorf("bandwidth at 90%% = %+v", line)
	}
	e.edge.served(site, 60*gib)
	if err := e.m.Round(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	obj = e.get(t, cust)
	if obj.Spec.Throttle == nil || !obj.Spec.Throttle.Automatic || obj.Spec.Throttle.Meter != MeterBandwidth || !obj.Status.Throttled {
		t.Fatalf("an account over its bandwidth = %+v, %+v", obj.Spec.Throttle, obj.Status)
	}
	dropIn := system.UnitDir + "/" + system.AccountSlice("acme") + ".d/" + throttleDropIn + ".conf"
	if data, err := e.Machine.Backend().Files.ReadFile(ctx, dropIn, 0); err != nil || !strings.Contains(string(data), "CPUQuota=25%") {
		t.Errorf("throttle drop-in = %q, %v", data, err)
	}

	// A new month starts from nothing.
	if err := e.m.Round(ctx, now.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if obj = e.get(t, cust); obj.Spec.Throttle != nil || obj.Status.Throttled {
		t.Errorf("an account in a new month = %+v", obj.Spec.Throttle)
	}
	if line := usageLine(obj.Status.Usage, MeterBandwidth); line == nil || line.Value != 0 || line.Level != LevelOK {
		t.Errorf("bandwidth in a new month = %+v", line)
	}
	if _, err := e.Machine.Backend().Files.Stat(ctx, dropIn); err == nil {
		t.Error("the throttle drop-in stayed")
	}
	var seen []string
	timeout := time.After(2 * time.Second)
	for len(seen) < 3 {
		select {
		case ev := <-follow.C:
			if strings.HasPrefix(ev.Type, "hosting.usage.") {
				seen = append(seen, ev.Type)
			}
		case <-timeout:
			t.Fatalf("usage events = %v", seen)
		}
	}
	if !slices.Equal(seen, []string{EventUsageWarning, EventUsageExceeded, EventUsageRecovered}) {
		t.Errorf("usage events = %v", seen)
	}
}

// What the edge served is added up by month for the account its sites
// belong to, also once the edge started counting again or a site went.
func TestBandwidth(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	e.customer(t, acct, plan, "jo@example.com")
	blog, shop := e.site(t, acct, "blog.acme.example"), e.site(t, acct, "shop.acme.example")
	other := e.account(t, "other", "")
	e.customer(t, other, plan, "")
	theirs := e.site(t, other, "other.example")
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	bandwidth := func(acct store.ID, month time.Time) int64 {
		t.Helper()
		n, err := e.m.usageStore().Bandwidth(ctx, acct, monthOf(month))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	round := func(at time.Time) {
		t.Helper()
		if err := e.m.Round(ctx, at); err != nil {
			t.Fatal(err)
		}
	}

	e.edge.served(blog, 100)
	e.edge.served(shop, 50)
	e.edge.served(theirs, 7)
	round(now)
	if got := bandwidth(acct, now); got != 150 {
		t.Errorf("after the first reading = %d", got)
	}
	// Only what came since counts.
	e.edge.served(blog, 160)
	round(now.Add(time.Hour))
	if got := bandwidth(acct, now); got != 210 {
		t.Errorf("after the second reading = %d", got)
	}
	// The edge started again: everything it counted since is new.
	e.edge.restarted()
	e.edge.served(shop, 40)
	round(now.Add(2 * time.Hour))
	if got := bandwidth(acct, now); got != 250 {
		t.Errorf("after the edge started again = %d", got)
	}
	// A site that went still counts for its account what it served before.
	e.MustApply(t, changeset.Request{Title: "Remove the shop", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: shop}}})
	e.edge.served(shop, 45)
	round(now.Add(3 * time.Hour))
	if got := bandwidth(acct, now); got != 255 {
		t.Errorf("after the site went = %d", got)
	}
	if got := bandwidth(other, now); got != 7 {
		t.Errorf("the other account's = %d", got)
	}
	// What is read in a new month counts for that month.
	e.edge.served(blog, 1000)
	round(now.AddDate(0, 1, 0))
	if bandwidth(acct, now) != 255 || bandwidth(acct, now.AddDate(0, 1, 0)) != 1000 {
		t.Errorf("months = %d and %d", bandwidth(acct, now), bandwidth(acct, now.AddDate(0, 1, 0)))
	}
	cust, _ := customerOf(ctx, e.Store, acct)
	if line := usageLine(cust.Status.Usage, MeterBandwidth); line == nil || line.Value != 1000 {
		t.Errorf("the account's bandwidth = %+v", line)
	}
	// What the suspension page serves for a suspended account isn't the
	// account's bandwidth.
	e.edge.served(cust.ID, 5*gib)
	round(now.AddDate(0, 1, 0).Add(time.Hour))
	if got := bandwidth(acct, now.AddDate(0, 1, 0)); got != 1000 {
		t.Errorf("the bandwidth with the suspension page's = %d", got)
	}
}

// An account's domains are the registered domains its sites answer on.
func TestDomains(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	limited := starter
	limited.Limits = map[string]int64{MeterDomains: 2}
	plan := e.plan(t, store.ServerScope(), limited)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	e.site(t, acct, "acme.example", "www.acme.example")
	e.site(t, acct, "shop.acme.example", "blog-acme.sim.racksail.test")
	if err := e.m.Round(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if line := usageLine(e.get(t, cust).Status.Usage, MeterDomains); line == nil || line.Value != 1 || line.Level != LevelOK {
		t.Errorf("one domain = %+v", line)
	}
	e.site(t, acct, "acme.example.co.uk", "acme-shop.example")
	if err := e.m.Round(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if line := usageLine(e.get(t, cust).Status.Usage, MeterDomains); line == nil || line.Value != 3 || line.Level != LevelOver {
		t.Errorf("three domains on a plan of two = %+v", line)
	}
}

func usageLine(lines []UsageLine, meter string) *UsageLine {
	for i := range lines {
		if lines[i].Meter == meter {
			return &lines[i]
		}
	}
	return nil
}

// A terminated account keeps its data for its retention, can be reinstated
// until then, and is removed for good once it ends.
func TestTermination(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")

	e.action(t, cust, ActionTerminateAccount, TerminateInput{RetentionDays: 2, Reason: "Cancelled"})
	obj := e.get(t, cust)
	if obj.Status.State != StateTerminated || obj.Status.RemoveAt == nil || obj.Spec.Termination.RetentionDays != 2 {
		t.Fatalf("terminated = %+v", obj.Status)
	}
	removeAt := *obj.Status.RemoveAt
	// Not yet.
	if err := e.m.Round(ctx, removeAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if _, err := account.Kind.Get(ctx, e.Store, acct); err != nil {
		t.Fatalf("the account went before its retention ended: %v", err)
	}
	if err := e.m.Round(ctx, removeAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if _, err := account.Kind.Get(ctx, e.Store, acct); !store.ErrNotFound.Is(err) {
		t.Errorf("the account after its retention ended: %v", err)
	}
	if _, err := e.Machine.Backend().Files.Stat(ctx, system.AccountDir("acme")); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the account's files after its retention ended: %v", err)
	}
}

// Reinstating takes a termination back.
func TestReinstate(t *testing.T) {
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	e.startSlice(t, "acme")
	e.action(t, cust, ActionTerminateAccount, TerminateInput{})
	if obj := e.get(t, cust); obj.Spec.Termination.RetentionDays != defaultRetentionDays || !e.unit(t, system.AccountSlice("acme")).Frozen() {
		t.Errorf("terminated = %+v", obj.Spec.Termination)
	}
	e.action(t, cust, ActionReinstateAccount, nil)
	obj := e.get(t, cust)
	if obj.Status.State != StateActive || obj.Status.RemoveAt != nil || e.unit(t, system.AccountSlice("acme")).Frozen() {
		t.Errorf("reinstated = %+v", obj.Status)
	}
}

// Resellers sell plans of their own within their allocation, to as many
// customers as it allows.
func TestResellerAllocation(t *testing.T) {
	e := newEnv(t)
	reseller := store.NewID(Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Reseller.Name(), ID: reseller, Scope: store.ResellerScope(reseller),
		Spec: modulestest.JSON(t, ResellerSpec{Name: "Brightweb", Allocation: Allocation{
			Accounts: 2, Limits: map[string]int64{MeterDisk: 8 * gib}, Resources: PlanResources{Memory: 2 * gib},
		}}),
	}}})
	them := person("bright", auth.RoleReseller, store.ResellerScope(reseller))
	newPlan := func(spec PlanSpec) error {
		_, err := e.Submit(t, changeset.Request{Actor: them, Title: "Add a plan", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Plan.Name(), Scope: store.ResellerScope(reseller), Spec: modulestest.JSON(t, spec),
		}}})
		return err
	}
	tooBig := starter
	tooBig.Resources.Memory = 4 * gib
	if err := newPlan(tooBig); fieldMessage(err, "spec.resources.memory", ErrOutsideAllocation) != "Brightweb may sell up to 2 GiB of memory, and this asks for 4 GiB." {
		t.Errorf("a plan with more memory than the allocation: %v", err)
	}
	unlimited := starter
	unlimited.Limits = map[string]int64{MeterSites: 2}
	if err := newPlan(unlimited); fieldMessage(err, "spec.limits."+MeterDisk, ErrOutsideAllocation) != "Brightweb may sell up to 8 GiB of disk space, and this asks for no limit." {
		t.Errorf("a plan without a disk limit, which the allocation caps: %v", err)
	}
	small := starter
	small.Limits = map[string]int64{MeterDisk: 5 * gib}
	if err := newPlan(small); err != nil {
		t.Fatal(err)
	}
	plans, _, _ := Plan.List(context.Background(), e.Store, store.Query{Scopes: []store.Scope{store.ResellerScope(reseller)}})
	plan := plans[0].ID

	// The reseller's customers.
	first := e.account(t, "first", reseller)
	if _, err := e.Submit(t, changeset.Request{Actor: them, Title: "Put first on a plan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Customer.Name(), Scope: store.AccountScope(first), Spec: modulestest.JSON(t, CustomerSpec{Plan: plan}),
	}}}); err != nil {
		t.Fatal(err)
	}
	// What the reseller's customers' limits add up to, against the
	// allocation.
	if r, _ := Reseller.Get(context.Background(), e.Store, reseller); r.Status.Accounts != 1 || len(r.Status.Allocated) != 1 ||
		r.Status.Allocated[0].Meter != MeterDisk || r.Status.Allocated[0].Value != 5*gib || *r.Status.Allocated[0].Limit != 8*gib {
		t.Errorf("reseller status = %+v", r.Status)
	}
	second := e.account(t, "second", reseller)
	_, err := e.Submit(t, changeset.Request{Actor: them, Title: "Put second on a plan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Customer.Name(), Scope: store.AccountScope(second), Spec: modulestest.JSON(t, CustomerSpec{Plan: plan}),
	}}})
	if r := refusal(err, ErrAllocation); r == nil ||
		r.Message != "Brightweb may have up to 8 GiB of disk space across its customers, and this would make it 10 GiB." {
		t.Errorf("two plans of 5 GiB within 8 GiB: %v", err)
	}
	_, err = e.Submit(t, changeset.Request{Title: "Open a third account", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: "acct_01k6zzzzzzzzzzzzzzzzzzzzzz", Scope: store.AccountScope("acct_01k6zzzzzzzzzzzzzzzzzzzzzz"),
		Spec: modulestest.JSON(t, account.AccountSpec{Slug: "third", Name: "Third", Reseller: reseller}),
	}}})
	if !ErrAllocation.Is(err) {
		t.Errorf("a third account of a reseller allowed two: %v", err)
	}
	// The reseller can't give itself more.
	r, _ := Reseller.Get(context.Background(), e.Store, reseller)
	spec := r.Spec
	spec.Allocation.Accounts = 100
	_, err = e.Submit(t, changeset.Request{Actor: them, Title: "More accounts", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Reseller.Name(), ID: reseller, Spec: modulestest.JSON(t, spec),
	}}})
	if !ErrAdminOnly.Is(err) {
		t.Errorf("a reseller raising its own allocation: %v", err)
	}
	// Nor a plan of the server.
	server := e.plan(t, store.ServerScope(), starter)
	_, err = e.Submit(t, changeset.Request{Actor: them, Title: "Use the server's plan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Customer.Name(), Scope: store.AccountScope(second), Spec: modulestest.JSON(t, CustomerSpec{Plan: server}),
	}}})
	if err == nil {
		t.Error("a reseller's customer on the server's plan")
	}
	// The account's own people can't put it on a plan.
	_, err = e.Submit(t, changeset.Request{Actor: person("second", auth.RoleOwner, store.AccountScope(second)), Title: "Choose my plan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Customer.Name(), Scope: store.AccountScope(second), Spec: modulestest.JSON(t, CustomerSpec{Plan: plan}),
	}}})
	if err == nil {
		t.Error("an owner put their own account on a plan")
	}
}

// A reseller's brand: name servers with their records in the zones the
// server serves, addresses dedicated through the network module, and the
// panel under their own host name.
func TestResellerBrand(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	reseller := store.NewID(Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Reseller.Name(), ID: reseller, Scope: store.ResellerScope(reseller),
		Spec: modulestest.JSON(t, ResellerSpec{
			Name: "Brightweb", Nameservers: []string{"ns1.brightweb.example", "ns2.brightweb.example"},
			Addresses: []string{"203.0.113.20"},
			Branding:  Branding{PanelHostname: "panel.brightweb.example", SupportEmail: "help@brightweb.example"},
		}),
	}}})
	records := e.dns.Owned(reseller)
	if len(records) != 2 || records[0].Value != "203.0.113.53" || records[0].Type != capabilities.DNSA {
		t.Errorf("name server records = %+v", records)
	}
	if reqs := e.addrs.Requests(); len(reqs) != 1 || reqs[0].Address.String() != "203.0.113.20" || reqs[0].Owner.ID != reseller {
		t.Errorf("address requests = %+v", reqs)
	}
	if route, ok := e.table.Match("panel.brightweb.example", "/"); !ok || route.Owner != reseller || route.Handler.Type != edge.HandleProxy {
		t.Errorf("the reseller's panel host name is answered by %+v", route)
	}
	r, _ := Reseller.Get(ctx, e.Store, reseller)
	if !r.Status.Panel.Routed || len(r.Status.Nameservers) != 2 || r.Status.Nameservers[0].Zone != "brightweb.example" ||
		!slices.Equal(r.Status.Addresses, []string{"203.0.113.20"}) {
		t.Errorf("status = %+v", r.Status)
	}

	// Taking the name servers away takes their records away.
	spec := r.Spec
	spec.Nameservers, spec.Branding.PanelHostname = nil, ""
	e.MustApply(t, changeset.Request{Title: "No vanity name servers", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Reseller.Name(), ID: reseller, Spec: modulestest.JSON(t, spec), Revision: r.Revision,
	}}})
	if records := e.dns.Owned(reseller); len(records) != 0 {
		t.Errorf("records after the name servers went = %+v", records)
	}
	if _, ok := e.table.Match("panel.brightweb.example", "/"); ok {
		t.Error("the panel is still served under the reseller's host name")
	}
}

// A reseller's customers hear from the reseller alone: their emails wear
// the reseller's theme and name and replies go to the reseller, and their
// sites' suspension page is the reseller's own.
func TestResellerWhiteLabel(t *testing.T) {
	e := newEnv(t)
	e.Services.Config.Panel.Hostname = "server.example.net"
	reseller := store.NewID(Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Reseller.Name(), ID: reseller, Scope: store.ResellerScope(reseller),
		Spec: modulestest.JSON(t, ResellerSpec{Name: "Brightweb", Branding: Branding{SupportEmail: "help@brightweb.example"}}),
	}}})
	bright := theme.Default()
	bright.ID, bright.Name = "bright", "Bright"
	bright.Templates.Suspended = "pages/suspended.html"
	page := `<!doctype html><html lang="{{lang}}"><head><title>{{title}}</title></head><body><h1>{{brandName}} says: {{title}}</h1><p>{{message}}</p><p>{{contact}}</p></body></html>`
	e.theme(t, store.ResellerScope(reseller), bright, "Brightweb Hosting", map[string][]byte{"pages/suspended.html": []byte(page)})
	plan := e.plan(t, store.ResellerScope(reseller), starter)
	acct := e.account(t, "acme", reseller)
	cust := e.customer(t, acct, plan, "jo@example.com")

	e.waitEmails(t, 1)
	msg := e.message(t, "jo@example.com")
	if msg.Theme != store.ResellerScope(reseller).String() || msg.Brand != "Brightweb Hosting" || msg.ReplyTo != "help@brightweb.example" {
		t.Errorf("the welcome email is dressed as %q, %q, %q", msg.Theme, msg.Brand, msg.ReplyTo)
	}
	if strings.Contains(msg.Body, "Racksail") || strings.Contains(msg.Body, "server.example.net") ||
		!strings.Contains(msg.Body, "Brightweb Hosting") || !strings.Contains(msg.Body, "help@brightweb.example") {
		t.Errorf("the welcome email says:\n%s", msg.Body)
	}

	site := e.site(t, acct, "acme.example")
	e.action(t, cust, ActionSuspendAccount, SuspendInput{Reason: ReasonBilling})
	route, ok := e.table.Match("acme.example", "/")
	if !ok || route.Owner == site || !strings.Contains(route.Handler.Body, "<h1>Brightweb Hosting says: This site is suspended</h1>") {
		t.Errorf("the suspension page = %+v", route.Handler.Body)
	}

	// The server's own customers get the server's brand.
	server := e.plan(t, store.ServerScope(), starter)
	own := e.account(t, "own", "")
	e.customer(t, own, server, "own@example.com")
	e.waitEmails(t, 3)
	if msg := e.message(t, "own@example.com"); msg.Theme != "server" || msg.Brand != "Racksail" || msg.ReplyTo != "" ||
		!strings.Contains(msg.Body, "https://server.example.net/") {
		t.Errorf("the server's customer's email is dressed as %q, %q, %q:\n%s", msg.Theme, msg.Brand, msg.ReplyTo, msg.Body)
	}
}

// Notices go to every customer they are for.
func TestNotice(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	for _, slug := range []string{"one", "two"} {
		e.customer(t, e.account(t, slug, ""), plan, slug+"@example.com")
	}
	e.waitEmails(t, 2)
	notice := store.NewID(Notice.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Write a notice", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Notice.Name(), ID: notice, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, NoticeSpec{Subject: "Maintenance on Sunday", Body: "The server restarts at 03:00 UTC.", Severity: events.SeverityWarning}),
	}}})
	cs := e.MustApply(t, changeset.Request{Title: "Send it", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Notice.Name(), ID: notice, Action: ActionSendNotice}}})
	var out SendNoticeOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Accounts != 2 || out.Recipients != 2 {
		t.Errorf("sent = %+v, %v", out, err)
	}
	mails := e.waitEmails(t, 4)
	if len(mails) != 4 || mails[0].Title != "Maintenance on Sunday" {
		t.Errorf("emails = %+v", mails)
	}
	if n, _ := Notice.Get(ctx, e.Store, notice); n.Status.SentAt == nil || n.Status.Recipients != 2 {
		t.Errorf("notice status = %+v", n.Status)
	}
}

// The module provides its part of the account archive, and says which
// reseller each account belongs to and where its add-ons run.
func TestProvidesWhatTheCoreAsks(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	e.customer(t, acct, plan, "")
	place, err := e.m.Accounts(e.Services).AddonPlacement(ctx, e.Store, acct)
	if err != nil || place.Slug != "acme" || place.Limits.MemoryMaxBytes != gib {
		t.Errorf("placement = %+v, %v", place, err)
	}
	var _ modules.OwnershipProvider = e.m
}

// Two limits going over in one round take one slowdown, which holds while
// either is still over and is let go once both are back under.
func TestTwoLimitsOver(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	limited := starter
	limited.Limits = map[string]int64{MeterBandwidth: 50 * gib, MeterDomains: 1}
	plan := e.plan(t, store.ServerScope(), limited)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	site := e.site(t, acct, "acme.example")
	other := e.site(t, acct, "acme-shop.example")
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	e.edge.served(site, 60*gib)
	if err := e.m.Round(ctx, now); err != nil {
		t.Fatalf("a round with two limits over = %v", err)
	}
	e.Settle(t)
	obj := e.get(t, cust)
	if obj.Spec.Throttle == nil || obj.Spec.Throttle.Meter != MeterBandwidth || !obj.Status.Throttled {
		t.Fatalf("an account over two limits = %+v", obj.Spec.Throttle)
	}
	// A new month brings the bandwidth back under; the domains still hold
	// the slowdown.
	if err := e.m.Round(ctx, now.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if obj = e.get(t, cust); obj.Spec.Throttle == nil || obj.Spec.Throttle.Meter != MeterDomains || !obj.Status.Throttled {
		t.Fatalf("the slowdown once the bandwidth is back under = %+v", obj.Spec.Throttle)
	}
	e.MustApply(t, changeset.Request{Title: "Remove the shop", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: other}}})
	if err := e.edge.Table.SetRoutes(ctx, other, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Round(ctx, now.AddDate(0, 1, 0).Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if obj = e.get(t, cust); obj.Spec.Throttle != nil || obj.Status.Throttled {
		t.Errorf("the slowdown once both are back under = %+v", obj.Spec.Throttle)
	}

	// Suspending works alike: the second limit keeps the first's suspension.
	suspending := limited
	suspending.Name, suspending.Code = "Strict", "strict"
	suspending.OverLimit = OverLimitPolicy{Action: ActionSuspend}
	strict := e.plan(t, store.ServerScope(), suspending)
	acct2 := e.account(t, "bolt", "")
	cust2 := e.customer(t, acct2, strict, "")
	e.edge.served(e.site(t, acct2, "bolt.example"), 70*gib)
	e.site(t, acct2, "bolt-shop.example")
	if err := e.m.Round(ctx, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("a round suspending for two limits = %v", err)
	}
	e.Settle(t)
	if s := e.get(t, cust2).Spec.Suspension; s == nil || !s.Automatic || s.Meter != MeterBandwidth {
		t.Errorf("an account suspended for two limits = %+v", s)
	}
}

// An account slowed down for a limit its new plan doesn't have is let go
// by the next round, and its usage no longer says it is over.
func TestLimitTheNewPlanDoesntHave(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	plan := e.plan(t, store.ServerScope(), starter)
	unmetered := starter
	unmetered.Name, unmetered.Code = "Unmetered", "unmetered"
	unmetered.Limits = map[string]int64{MeterDisk: 5 * gib, MeterSites: 2}
	other := e.plan(t, store.ServerScope(), unmetered)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	e.edge.served(e.site(t, acct, "acme.example"), 60*gib)
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	if err := e.m.Round(ctx, now); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	c := e.get(t, cust)
	if !c.Status.Throttled {
		t.Fatalf("an account over its bandwidth = %+v", c.Status)
	}
	spec := c.Spec
	spec.Plan = other
	e.MustApply(t, changeset.Request{Title: "Move to a plan without a bandwidth limit", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Customer.Name(), ID: cust, Spec: modulestest.JSON(t, spec), Revision: c.Revision,
	}}})
	if err := e.m.Round(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	c = e.get(t, cust)
	if c.Spec.Throttle != nil || c.Status.Throttled {
		t.Errorf("the slowdown on the new plan = %+v", c.Spec.Throttle)
	}
	if line := usageLine(c.Status.Usage, MeterBandwidth); line == nil || line.Level != LevelOK || line.Limit != nil || line.Since != nil {
		t.Errorf("the bandwidth on the new plan = %+v", line)
	}
}

// Changing a plan that accounts are on keeps a reseller's customers within
// its allocation, and brings what they and the reseller show up to date.
func TestPlanChangeWithinAllocation(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	reseller := store.NewID(Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Reseller.Name(), ID: reseller, Scope: store.ResellerScope(reseller),
		Spec: modulestest.JSON(t, ResellerSpec{Name: "Brightweb", Allocation: Allocation{Limits: map[string]int64{MeterDisk: 10 * gib}}}),
	}}})
	them := person("bright", auth.RoleReseller, store.ResellerScope(reseller))
	spec := starter
	spec.Limits = map[string]int64{MeterDisk: 5 * gib}
	plan := e.plan(t, store.ResellerScope(reseller), spec)
	var subs []store.ID
	for _, slug := range []string{"first", "second"} {
		subs = append(subs, e.customer(t, e.account(t, slug, reseller), plan, ""))
	}
	edit := func(disk int64) error {
		p, err := Plan.Get(ctx, e.Store, plan)
		if err != nil {
			t.Fatal(err)
		}
		next := p.Spec
		next.Limits = map[string]int64{MeterDisk: disk}
		_, err = e.Submit(t, changeset.Request{Actor: them, Title: "Change the plan", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Plan.Name(), ID: plan, Revision: p.Revision, Spec: modulestest.JSON(t, next),
		}}})
		return err
	}
	// Each plan fits on its own, but two accounts on it don't.
	if err := edit(6 * gib); fieldMessage(err, "spec.limits."+MeterDisk, ErrAllocation) !=
		"Brightweb may have up to 10 GiB of disk space across its customers, and this would make it 12 GiB." {
		t.Errorf("raising a plan past what the allocation holds for its accounts: %v", err)
	}
	if err := edit(4 * gib); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	for _, id := range subs {
		if st := e.get(t, id).Status; st.Limits[MeterDisk] != 4*gib || st.Quota.LimitBytes != 4*gib {
			t.Errorf("a customer after its plan changed = %+v, %+v", st.Limits, st.Quota)
		}
	}
	if r, _ := Reseller.Get(ctx, e.Store, reseller); len(r.Status.Allocated) != 1 || r.Status.Allocated[0].Value != 8*gib {
		t.Errorf("the reseller after its plan changed = %+v", r.Status.Allocated)
	}
	// One that may oversell may raise it.
	r, _ := Reseller.Get(ctx, e.Store, reseller)
	r.Spec.Allocation.Oversell = true
	e.MustApply(t, changeset.Request{Title: "Oversell", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Reseller.Name(), ID: reseller, Revision: r.Revision, Spec: modulestest.JSON(t, r.Spec),
	}}})
	if err := edit(6 * gib); err != nil {
		t.Errorf("raising the plan of a reseller that may oversell: %v", err)
	}
}
