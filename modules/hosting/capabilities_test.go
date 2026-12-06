package hosting

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An account's archive holds the plan it is on; importing it brings the
// plan back where it is sold, and the account back on it.
func TestArchive(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	a := archive{m: e.m}

	r, err := e.Store.Get(ctx, cust)
	if err != nil {
		t.Fatal(err)
	}
	export, err := a.Export(ctx, e.Store, r, "/srv/racksail/staging/acme")
	if err != nil || len(export.Items) != 1 || export.Items[0].Key != "plan:starter" || export.Items[0].Resource != cust {
		t.Fatalf("export = %+v, %v", export, err)
	}
	item := export.Items[0]

	// The plan exists where it is imported, so it is used as it is.
	same, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{Scope: store.ServerScope(), Items: []capabilities.ArchiveItem{item}})
	if err != nil || same.IDs["plan:starter"] != plan || len(same.Changes) != 0 {
		t.Errorf("importing an existing plan = %+v, %v", same, err)
	}
	// Under a reseller it is made.
	reseller := store.NewID(Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Reseller.Name(), ID: reseller, Scope: store.ResellerScope(reseller), Spec: json.RawMessage(`{"name":"Brightweb"}`),
	}}})
	made, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{Scope: store.ResellerScope(reseller), Items: []capabilities.ArchiveItem{item}})
	if err != nil || len(made.Changes) != 1 || made.IDs["plan:starter"] != made.Changes[0].ID {
		t.Fatalf("importing a new plan = %+v, %v", made, err)
	}
	e.MustApply(t, changeset.Request{Title: "Import the plan", Changes: made.Changes})
	if p, err := Plan.Get(ctx, e.Store, made.IDs["plan:starter"]); err != nil || p.Spec.Resources != starter.Resources || p.Spec.Limits[MeterDisk] != 5*gib {
		t.Errorf("imported plan = %+v, %v", p, err)
	}

	// The account comes back on it, with what its archive said.
	moved := e.account(t, "moved", reseller)
	old, _ := json.Marshal(CustomerSpec{Plan: plan, Contact: Contact{Email: "jo@example.com"}, Billing: BillingRef{Service: "7781"}})
	back, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: store.AccountScope(moved), Source: capabilities.ArchiveSource{Product: "racksail"},
		IDs:       map[string]store.ID{"plan:starter": made.IDs["plan:starter"]},
		Resources: map[store.ID]capabilities.ArchivedResource{cust: {Kind: Customer.Name(), ID: cust, Spec: old}},
	})
	if err != nil || len(back.Changes) != 1 {
		t.Fatalf("importing the account = %+v, %v", back, err)
	}
	e.MustApply(t, changeset.Request{Title: "Import the account", Changes: back.Changes})
	got, err := customerOf(ctx, e.Store, moved)
	if err != nil || got == nil || got.Spec.Plan != made.IDs["plan:starter"] || got.Spec.Billing.Service != "7781" || got.Labels[LabelImported] != "racksail" {
		t.Errorf("imported customer = %+v, %v", got, err)
	}
	// Items of an account go to accounts only.
	if _, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{Scope: store.AccountScope(moved), Items: []capabilities.ArchiveItem{item}}); err == nil {
		t.Error("a plan imported into an account")
	}
}

// billing is a billing system an add-on would provide, which keeps what it
// is told.
type billing struct {
	mu      sync.Mutex
	notices []hooks.BillingNotice
	fail    error
}

func (b *billing) Notify(ctx context.Context, n hooks.BillingNotice) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail != nil {
		return b.fail
	}
	b.notices = append(b.notices, n)
	return nil
}

func (b *billing) events() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, n := range b.notices {
		out = append(out, n.Event)
	}
	return out
}

// connectBilling connects the billing system of an add-on, ledger, which
// is told about the customers.
func connectBilling(t *testing.T, e *env) (*billing, store.ID) {
	t.Helper()
	provider := &billing{}
	if err := e.Hooks.Registry.Register(hooks.Registration{
		Point: hooks.ProvideBilling, Kind: hooks.Provide, Owner: "addon:ledger",
		Provider: &hooks.Provider{Name: "ledger", Title: "Ledger", Open: func(ctx context.Context, settings json.RawMessage) (any, error) {
			return provider, nil
		}},
	}); err != nil {
		t.Fatal(err)
	}
	conn := store.NewID(Billing.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Connect the billing system", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Billing.Name(), ID: conn, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, BillingSpec{Provider: "ledger", Events: []string{"hosting.customer.*"}}),
	}}})
	return provider, conn
}

// A connected billing system hears what happens to the accounts it bills;
// one whose add-on is gone is degraded, and one that fails shows why.
func TestBillingConnection(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	provider, conn := connectBilling(t, e)
	if b, _ := Billing.Get(ctx, e.Store, conn); b.Status.Phase != store.PhaseReady {
		t.Errorf("connection = %+v", b.Status)
	}
	plan := e.plan(t, store.ServerScope(), starter)
	cust := e.customer(t, e.account(t, "acme", ""), plan, "jo@example.com")
	e.action(t, cust, ActionSuspendAccount, SuspendInput{Reason: ReasonAbuse})
	waitFor(t, func() bool { return len(provider.events()) == 2 })
	if got := provider.events(); got[0] != "hosting.customer.created" || got[1] != "hosting.customer.suspended" {
		t.Errorf("billing notices = %v", got)
	}
	provider.mu.Lock()
	last := provider.notices[1]
	provider.mu.Unlock()
	if last.Account.Slug != "acme" || last.Plan != "starter" || last.Reason != "abuse" {
		t.Errorf("notice = %+v", last)
	}
	// An account taken off its plan is told about as it was.
	gone := e.customer(t, e.account(t, "gone", ""), plan, "")
	e.MustApply(t, changeset.Request{Title: "Take gone off its plan", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Customer.Name(), ID: gone}}})
	waitFor(t, func() bool { return len(provider.events()) == 4 })
	provider.mu.Lock()
	deleted := provider.notices[3]
	provider.mu.Unlock()
	if deleted.Event != "hosting.customer.deleted" || deleted.Account.Slug != "gone" || deleted.Plan != "starter" {
		t.Errorf("notice of the deletion = %+v", deleted)
	}

	provider.mu.Lock()
	provider.fail = errors.New("the ledger is down")
	provider.mu.Unlock()
	e.action(t, cust, ActionUnsuspendAccount, nil)
	waitFor(t, func() bool {
		b, _ := Billing.Get(ctx, e.Store, conn)
		return b.Status.Pending == 1
	})
	items, err := e.m.billingItems(ctx, inbox.Query{All: true, Now: time.Now()})
	if err != nil || len(items) != 1 || items[0].Code != "billing_failing" || !strings.Contains(items[0].Message, "the ledger is down") {
		t.Errorf("inbox = %+v, %v", items, err)
	}
	// A notice it couldn't take is sent again once its pause is over, with
	// the ID it had, and the connection is well again.
	if err := e.m.retryBilling(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if got := provider.events(); len(got) != 4 {
		t.Errorf("a held notice went out before its pause was over: %v", got)
	}
	provider.mu.Lock()
	provider.fail = nil
	provider.mu.Unlock()
	if err := e.m.retryBilling(ctx, time.Now().UTC().Add(billingRetryFirst)); err != nil {
		t.Fatal(err)
	}
	if got := provider.events(); len(got) != 5 || got[4] != "hosting.customer.unsuspended" {
		t.Errorf("billing notices after the ledger came back = %v", got)
	}
	if b, _ := Billing.Get(ctx, e.Store, conn); b.Status.Pending != 0 || b.Status.LastError != "" || b.Status.Sent != 5 {
		t.Errorf("connection after the ledger came back = %+v", b.Status)
	}
	if items, _ := e.m.billingItems(ctx, inbox.Query{All: true, Now: time.Now()}); len(items) != 0 {
		t.Errorf("inbox after the ledger came back = %+v", items)
	}
	// One that can't be told for a week is given up.
	provider.mu.Lock()
	provider.fail = errors.New("the ledger is gone")
	provider.mu.Unlock()
	e.action(t, cust, ActionSuspendAccount, SuspendInput{Reason: ReasonAbuse})
	waitFor(t, func() bool {
		b, _ := Billing.Get(ctx, e.Store, conn)
		return b.Status.Pending == 1
	})
	if err := e.m.retryBilling(ctx, time.Now().UTC().Add(billingGiveUp)); err != nil {
		t.Fatal(err)
	}
	if b, _ := Billing.Get(ctx, e.Store, conn); b.Status.Pending != 0 || b.Status.Failed != 1 {
		t.Errorf("connection after a week = %+v", b.Status)
	}

	// Without its add-on the connection is degraded.
	e.Hooks.Registry.Unregister("addon:ledger")
	b, _ := Billing.Get(ctx, e.Store, conn)
	e.MustApply(t, changeset.Request{Title: "Report usage too", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Billing.Name(), ID: conn, Revision: b.Revision,
		Spec: modulestest.JSON(t, BillingSpec{Provider: "ledger", UsageReports: true}),
	}}})
	if b, _ := Billing.Get(ctx, e.Store, conn); b.Status.Phase != store.PhaseDegraded || b.Status.Code != ErrNoBillingProvider.Code {
		t.Errorf("connection without its add-on = %+v", b.Status)
	}
}

// The hook that tells billing systems about a change runs in the
// background once the change is applied, when the account may have been
// taken off its plan again: the billing system still hears it was put on
// it, before it hears it was taken off, while the account, no longer a
// customer, isn't welcomed.
func TestBillingHearsOfCustomersGoneSince(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	provider, _ := connectBilling(t, e)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "gone", "")
	// The change that put the account on its plan, as the hook gets it once
	// the customer it made is gone.
	cs := &changeset.ChangeSet{ID: store.NewID(store.PrefixChangeSet), Changes: []changeset.ResourceChange{{
		Op: changeset.OpCreate, Kind: Customer.Name(), ID: store.NewID(Customer.Info().Prefix), Scope: store.AccountScope(acct),
		After: modulestest.JSON(t, CustomerSpec{Plan: plan, Contact: Contact{Name: "Jo", Email: "jo@example.com"}}),
	}}}
	e.m.customerApplied(ctx, &hooks.Context{Point: "hosting.customer.create.applied", ChangeSet: cs, Changes: []int{0}})
	provider.mu.Lock()
	notices := slices.Clone(provider.notices)
	provider.mu.Unlock()
	if len(notices) != 1 || notices[0].Event != "hosting.customer.created" || notices[0].Account.Slug != "gone" || notices[0].Plan != "starter" {
		t.Errorf("billing notices = %+v", notices)
	}
	for _, d := range e.emails(t) {
		if d.Address == "jo@example.com" {
			t.Errorf("an account no longer on a plan was welcomed: %+v", d)
		}
	}
}

// The inbox lists accounts over a limit, and terminated ones about to go.
func TestInbox(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	limited := starter
	limited.OverLimit = OverLimitPolicy{}
	plan := e.plan(t, store.ServerScope(), limited)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	e.edge.served(e.site(t, acct, "acme.example"), 60*gib)
	if err := e.m.Round(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	e.action(t, cust, ActionTerminateAccount, TerminateInput{RetentionDays: 1})
	items, err := e.m.accountItems(ctx, inbox.Query{All: true, Now: time.Now().UTC()})
	if err != nil || len(items) != 2 {
		t.Fatalf("inbox = %+v, %v", items, err)
	}
	if items[0].Code != "over_limit" || items[0].Params["what"] != "Bandwidth" || items[0].Params["meter"] != "hosting_bandwidth" || items[1].Code != "removing" {
		t.Errorf("inbox = %+v", items)
	}
	// Someone without a grant on the account sees none of it.
	if items, _ := e.m.accountItems(ctx, inbox.Query{Scopes: []store.Scope{store.AccountScope(store.NewID("acct"))}, Now: time.Now()}); len(items) != 0 {
		t.Errorf("another account's inbox = %+v", items)
	}
}

// A hook can hold back removing a terminated account.
func TestRemovalHeldBack(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	if err := e.Hooks.Registry.Register(hooks.Registration{
		Point: PointAccountRemove, Kind: hooks.Validate, Owner: "rule:legal-hold",
		OnValidate: func(ctx context.Context, c *hooks.Context) error {
			if r, ok := c.Data.(Removal); ok && r.Slug == "acme" {
				return ErrAdminOnly.New()
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	e.action(t, cust, ActionTerminateAccount, TerminateInput{RetentionDays: 1})
	if err := e.m.Round(ctx, time.Now().UTC().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if _, err := account.Kind.Get(ctx, e.Store, acct); err != nil {
		t.Errorf("an account on legal hold was removed: %v", err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Monitoring watches every customer's account by its slice, and gets the
// module's metrics: accounts by state and what each uses of its limits.
func TestMonitoring(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	e.edge.served(e.site(t, acct, "acme.example"), 2*gib)
	if err := e.m.Round(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	var mon capabilities.MonitoringTargets
	for _, p := range capabilities.Monitoring.All(e.Services.Capabilities) {
		if p.Module == "hosting" {
			mon = p.Impl
		}
	}
	if mon == nil {
		t.Fatal("the module gives monitoring nothing")
	}
	targets, err := mon.Targets(ctx, e.Store)
	if err != nil || len(targets) != 1 || targets[0].Resource != cust || targets[0].Slice != system.AccountSlice("acme") || targets[0].Scope != store.AccountScope(acct) {
		t.Errorf("targets = %+v, %v", targets, err)
	}
	samples, err := mon.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, s := range samples {
		if err := s.Validate(); err != nil {
			t.Error(err)
		}
		key := s.Name
		if s.Labels["state"] != "" {
			key += "/" + s.Labels["state"]
		}
		if s.Labels["meter"] != "" {
			key += "/" + s.Labels["meter"]
			if s.Resource != cust {
				t.Errorf("%s is about %s", key, s.Resource)
			}
		}
		got[key] = s.Value
	}
	for key, want := range map[string]float64{
		"racksail_hosting_accounts/active":         1,
		"racksail_hosting_accounts/suspended":      0,
		"racksail_hosting_usage/hosting.bandwidth": float64(2 * gib),
		"racksail_hosting_limit/hosting.bandwidth": float64(50 * gib),
		"racksail_hosting_over_limit_accounts":     0,
		"racksail_hosting_usage_rounds_total":      1,
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
	if got["racksail_hosting_usage_last_round_timestamp_seconds"] == 0 {
		t.Error("the last round's time is missing")
	}
}

// Other modules read what an account's plan gives it through
// hosting.plans, by its customer, with the account's own limits in place
// of the plan's, and against the change set that moves it to another plan.
func TestPlansCapability(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	gold := starter
	gold.Name, gold.Code = "Gold", "gold"
	gold.Shell, gold.Isolation, gold.DedicatedIP = true, IsolationContainer, true
	gold.Features = []string{capabilities.FeatureCron, capabilities.FeatureGitDeploy}
	gold.Backups = PlanBackups{Frequency: capabilities.BackupHourly, KeepHourly: 24, KeepDaily: 7}
	plan := e.plan(t, store.ServerScope(), starter)
	better := e.plan(t, store.ServerScope(), gold)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")

	plans, err := capabilities.Plans.Get(e.Services.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	got, has, err := plans.Plan(ctx, e.Store, acct)
	if err != nil || !has {
		t.Fatalf("plan = %+v, %v, %v", got, has, err)
	}
	if got.ID != plan || got.Name != "Starter" || got.Code != "starter" || got.Shell || got.Isolation != capabilities.IsolationSandbox ||
		len(got.Features) != 0 || got.Backups.Frequency != capabilities.BackupDaily || got.Limits[MeterSites] != 2 {
		t.Errorf("starter = %+v", got)
	}
	// An account's own limits take the place of its plan's.
	sub, err := Customer.Get(ctx, e.Store, cust)
	if err != nil {
		t.Fatal(err)
	}
	spec := sub.Spec
	spec.Overrides = map[string]int64{MeterSites: 5}
	e.MustApply(t, changeset.Request{Title: "More sites", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Customer.Name(), ID: cust, Revision: sub.Revision, Spec: modulestest.JSON(t, spec),
	}}})
	if got, _, _ := plans.Plan(ctx, e.Store, acct); got.Limits[MeterSites] != 5 || got.Limits[MeterDisk] != 5*gib {
		t.Errorf("limits = %v", got.Limits)
	}

	// A change set that moves the account answers with the plan it moves
	// it to, as the hooks of what it also changes see it.
	sub, _ = Customer.Get(ctx, e.Store, cust)
	spec = sub.Spec
	spec.Plan = better
	planned := store.NewOverlay(e.Store, e.Kinds)
	r, err := e.Store.Get(ctx, cust)
	if err != nil {
		t.Fatal(err)
	}
	r.Spec = modulestest.JSON(t, spec)
	planned.Put(r)
	moved, has, err := plans.Plan(ctx, planned, acct)
	if err != nil || !has || moved.ID != better || !moved.Shell || moved.Isolation != capabilities.IsolationContainer || !moved.DedicatedIP ||
		!moved.Has(capabilities.FeatureCron) || moved.Has(capabilities.FeatureStaging) ||
		moved.Backups != (capabilities.PlanBackups{Frequency: capabilities.BackupHourly, KeepHourly: 24, KeepDaily: 7}) {
		t.Errorf("moved = %+v, %v, %v", moved, has, err)
	}
	if got, _, _ := plans.Plan(ctx, e.Store, acct); got.ID != plan {
		t.Errorf("the store's plan = %s", got.ID)
	}

	// An account without hosting is on no plan.
	other := e.account(t, "other", "")
	if _, has, err := plans.Plan(ctx, e.Store, other); has || err != nil {
		t.Errorf("an account without hosting has a plan: %v", err)
	}
}
