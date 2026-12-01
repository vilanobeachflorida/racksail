package hosting

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// The summary and description of an operation document the API, label the
// CLI's help and describe the assistant's tools, so none goes without.
func TestOperationsAreDescribed(t *testing.T) {
	_, a := humatest.New(t)
	New().RegisterAPI(a, &modules.Services{})
	count := 0
	for path, item := range a.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{http.MethodGet: item.Get, http.MethodPost: item.Post} {
			if op == nil {
				continue
			}
			count++
			if op.Summary == "" || op.Description == "" {
				t.Errorf("%s %s (%s) needs a summary and a description", method, path, op.OperationID)
			}
		}
	}
	if count != 8 {
		t.Errorf("%d operations", count)
	}
}

// apiEnv is the module's operations served for one actor at a time.
type apiEnv struct {
	*env
	api   humatest.TestAPI
	actor *auth.Actor
}

func newAPIEnv(t *testing.T) *apiEnv {
	e := &apiEnv{env: newEnv(t)}
	e.actor = e.Admin
	_, test := humatest.New(t)
	test.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), e.actor)))
	})
	e.m.RegisterAPI(test, e.Services)
	e.api = test
	return e
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

// A billing system opens an account on a plan by its code, finds it by its
// service and suspends it, unsuspends it and moves it to another plan.
func TestProvisioning(t *testing.T) {
	ctx := context.Background()
	e := newAPIEnv(t)
	e.plan(t, store.ServerScope(), starter)
	pro := starter
	pro.Name, pro.Code = "Pro", "pro"
	e.plan(t, store.ServerScope(), pro)

	body := map[string]any{
		"slug": "acme", "name": "Acme", "plan": "starter",
		"owner":   map[string]any{"username": "jo", "name": "Jo", "email": "jo@example.com"},
		"billing": map[string]any{"system": "fossbilling", "customer": "17", "service": "7781"},
	}
	preview := e.api.Post("/api/v1/hosting/provisioning/accounts?dryRun=true", body)
	if preview.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", preview.Code, preview.Body)
	}
	if p := decode[Provisioned](t, preview.Body.Bytes()); p.ChangeSet == nil || !p.ChangeSet.DryRun || len(p.ChangeSet.Changes) < 3 {
		t.Errorf("preview = %+v", p)
	}
	resp := e.api.Post("/api/v1/hosting/provisioning/accounts", "Idempotency-Key: open-acme", body)
	if resp.Code != http.StatusAccepted {
		t.Fatalf("open = %d %s", resp.Code, resp.Body)
	}
	opened := decode[Provisioned](t, resp.Body.Bytes())
	if !opened.Account.Valid() || !opened.Customer.Valid() || !opened.Owner.Valid() {
		t.Fatalf("opened = %+v", opened)
	}
	if _, err := e.Queue.Wait(ctx, opened.ChangeSet.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	// A retry answers with the same account.
	again := e.api.Post("/api/v1/hosting/provisioning/accounts", "Idempotency-Key: open-acme", body)
	if a := decode[Provisioned](t, again.Body.Bytes()); a.Account != opened.Account {
		t.Errorf("a retry opened %s, not %s", a.Account, opened.Account)
	}
	acct, err := account.Kind.Get(ctx, e.Store, opened.Account)
	if err != nil || acct.Spec.Limits != starter.Resources.AccountLimits() {
		t.Errorf("account = %+v, %v", acct, err)
	}

	found := e.api.Get("/api/v1/hosting/provisioning/accounts/service:7781")
	if found.Code != http.StatusOK {
		t.Fatalf("find = %d %s", found.Code, found.Body)
	}
	view := decode[ProvisionedAccount](t, found.Body.Bytes())
	if view.Slug != "acme" || view.State != StateActive || view.Plan.Code != "starter" || view.Billing.Service != "7781" {
		t.Errorf("found = %+v", view)
	}
	for _, ref := range []string{"acme", string(opened.Account), string(opened.Customer)} {
		if r := e.api.Get("/api/v1/hosting/provisioning/accounts/" + ref); r.Code != http.StatusOK {
			t.Errorf("finding %s = %d", ref, r.Code)
		}
	}
	if r := e.api.Get("/api/v1/hosting/provisioning/accounts/service:nope"); r.Code != http.StatusNotFound {
		t.Errorf("finding nothing = %d", r.Code)
	}

	change := func(body map[string]any) {
		t.Helper()
		r := e.api.Post("/api/v1/hosting/provisioning/accounts/acme", body)
		if r.Code != http.StatusAccepted {
			t.Fatalf("%v = %d %s", body, r.Code, r.Body)
		}
		cs := decode[changeset.ChangeSet](t, r.Body.Bytes())
		if _, err := e.Queue.Wait(ctx, cs.Job); err != nil {
			t.Fatal(err)
		}
		e.Settle(t)
	}
	change(map[string]any{"action": "suspend", "message": "Invoice 42 is overdue."})
	if c := e.get(t, opened.Customer); c.Spec.Suspension == nil || c.Spec.Suspension.Reason != ReasonBilling {
		t.Errorf("suspended = %+v", c.Spec)
	}
	change(map[string]any{"action": "unsuspend"})
	change(map[string]any{"action": "change_plan", "plan": "pro"})
	if c := e.get(t, opened.Customer); c.Status.Plan.Code != "pro" || c.Spec.effectiveState() != StateActive {
		t.Errorf("moved = %+v", c.Status.Plan)
	}
	if r := e.api.Post("/api/v1/hosting/provisioning/accounts/acme", map[string]any{"action": "change_plan", "plan": "gold"}); r.Code != http.StatusUnprocessableEntity {
		t.Errorf("moving to a plan that isn't there = %d %s", r.Code, r.Body)
	}

	// Somebody else's account isn't found, nor changed.
	e.actor = person("other", auth.RoleOwner, store.AccountScope(store.NewID("acct")))
	if r := e.api.Get("/api/v1/hosting/provisioning/accounts/acme"); r.Code != http.StatusNotFound {
		t.Errorf("another person finds acme: %d", r.Code)
	}
	if r := e.api.Post("/api/v1/hosting/provisioning/accounts/acme", map[string]any{"action": "suspend"}); r.Code != http.StatusNotFound {
		t.Errorf("another person suspends acme: %d", r.Code)
	}
	if r := e.api.Post("/api/v1/hosting/provisioning/accounts", body); r.Code != http.StatusForbidden {
		t.Errorf("an account's owner opens accounts: %d", r.Code)
	}
}

// A reseller's token opens accounts as its customers, on its own plans.
func TestResellerProvisions(t *testing.T) {
	ctx := context.Background()
	e := newAPIEnv(t)
	reseller := store.NewID(Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Reseller.Name(), ID: reseller, Scope: store.ResellerScope(reseller),
		Spec: json.RawMessage(`{"name":"Brightweb"}`),
	}}})
	e.plan(t, store.ResellerScope(reseller), starter)
	e.actor = person("bright", auth.RoleReseller, store.ResellerScope(reseller))
	resp := e.api.Post("/api/v1/hosting/provisioning/accounts", map[string]any{"slug": "acme", "name": "Acme", "plan": "starter", "contact": map[string]any{"email": "jo@example.com"}})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("open = %d %s", resp.Code, resp.Body)
	}
	opened := decode[Provisioned](t, resp.Body.Bytes())
	if _, err := e.Queue.Wait(ctx, opened.ChangeSet.Job); err != nil {
		t.Fatal(err)
	}
	if acct, err := account.Kind.Get(ctx, e.Store, opened.Account); err != nil || acct.Spec.Reseller != reseller {
		t.Errorf("account = %+v, %v", acct, err)
	}
}

// An account's usage, and the business at a glance.
func TestUsageAndOverview(t *testing.T) {
	ctx := context.Background()
	e := newAPIEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	e.customer(t, acct, plan, "jo@example.com")
	e.edge.served(e.site(t, acct, "acme.example"), 60*gib)
	if err := e.m.Round(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	resp := e.api.Get("/api/v1/hosting/accounts/" + string(acct) + "/usage?days=7")
	if resp.Code != http.StatusOK {
		t.Fatalf("usage = %d %s", resp.Code, resp.Body)
	}
	usage := decode[AccountUsage](t, resp.Body.Bytes())
	line := usageLine(usage.Lines, MeterBandwidth)
	if line == nil || line.Level != LevelOver || line.Value != 60*gib || len(usage.History[MeterBandwidth]) != 1 {
		t.Errorf("usage = %+v", usage)
	}
	overview := decode[Overview](t, e.api.Get("/api/v1/hosting/overview").Body.Bytes())
	if overview.Accounts != 1 || overview.OverLimit != 1 || overview.Throttled != 1 {
		t.Errorf("overview = %+v", overview)
	}
	meters := decode[struct{ Meters []MeterInfo }](t, e.api.Get("/api/v1/hosting/meters").Body.Bytes())
	names := []string{}
	for _, m := range meters.Meters {
		names = append(names, m.Name)
		if m.Name == MeterMailboxes && m.Available {
			t.Error("mailboxes are measured without the mail module providing them")
		}
	}
	if !slices.Contains(names, MeterDisk) || !slices.Contains(names, MeterMailboxes) {
		t.Errorf("meters = %v", names)
	}
	e.actor = person("other", auth.RoleOwner, store.AccountScope(store.NewID("acct")))
	if r := e.api.Get("/api/v1/hosting/accounts/" + string(acct) + "/usage"); r.Code != http.StatusNotFound {
		t.Errorf("another person reads acme's usage: %d", r.Code)
	}
	if r := e.api.Get("/api/v1/hosting/meters"); r.Code != http.StatusForbidden {
		t.Errorf("an owner lists meters: %d", r.Code)
	}
	if r := e.api.Get("/api/v1/hosting/meters?scope=nonsense"); !strings.Contains(r.Body.String(), "scope") {
		t.Errorf("a scope that isn't one = %d %s", r.Code, r.Body)
	}
}

// An email reads as its customers would get it, with the words it has now
// or those being tried, before anyone rewords it.
func TestEmailPreview(t *testing.T) {
	e := newAPIEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")

	resp := e.api.Post("/api/v1/hosting/emails/preview", map[string]any{"template": "welcome"})
	if resp.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", resp.Code, resp.Body)
	}
	got := decode[EmailPreview](t, resp.Body.Bytes())
	if got.Subject != "Your hosting account Example Shop is ready" || !strings.HasPrefix(got.Text, "Hello Jo Doe,") ||
		got.Words.Own || got.Words.Subject != "Your hosting account {account} is ready" || !strings.Contains(got.HTML, "Example Shop") {
		t.Errorf("Racksail's words = %+v", got)
	}

	// Words being tried, in German.
	resp = e.api.Post("/api/v1/hosting/emails/preview", map[string]any{"template": "welcome", "locale": "de", "subject": "Willkommen, {name}", "body": "Ihr Tarif: {plan}."})
	got = decode[EmailPreview](t, resp.Body.Bytes())
	if got.Subject != "Willkommen, Jo Doe" || !strings.Contains(got.Text, "Ihr Tarif: Starter.") {
		t.Errorf("words being tried = %+v", got)
	}
	// As a customer gets it.
	resp = e.api.Post("/api/v1/hosting/emails/preview", map[string]any{"template": "usage_warning", "customer": string(cust)})
	got = decode[EmailPreview](t, resp.Body.Bytes())
	if !strings.HasPrefix(got.Text, "Hello Jo,") || got.Subject != "Your account Account acme is close to its disk space limit" {
		t.Errorf("as a customer gets it = %+v", got)
	}
	if r := e.api.Post("/api/v1/hosting/emails/preview", map[string]any{"template": "welcome", "body": "Hi {nobody}"}); r.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(r.Body.String(), string(ErrTemplateVar.Code)) {
		t.Errorf("a variable the email doesn't have = %d %s", r.Code, r.Body)
	}
	// The account's own people don't see the server's emails, nor another
	// account's customer.
	e.actor = person("jo", auth.RoleOwner, store.AccountScope(store.NewID("acct")))
	if r := e.api.Post("/api/v1/hosting/emails/preview", map[string]any{"template": "welcome"}); r.Code != http.StatusForbidden {
		t.Errorf("an owner previews the server's emails: %d", r.Code)
	}
	if r := e.api.Post("/api/v1/hosting/emails/preview", map[string]any{"template": "welcome", "customer": string(cust)}); r.Code != http.StatusNotFound {
		t.Errorf("another account's customer: %d", r.Code)
	}
}

// A reseller that still has anything can't be deleted; removing it with
// everything it has deletes all of it in one change set.
func TestResellerRemoval(t *testing.T) {
	ctx := context.Background()
	e := newAPIEnv(t)
	reseller := store.NewID(Reseller.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Reseller.Name(), ID: reseller, Scope: store.ResellerScope(reseller),
		Spec: json.RawMessage(`{"name":"Brightweb"}`),
	}}})
	plan := e.plan(t, store.ResellerScope(reseller), starter)
	e.theme(t, store.ResellerScope(reseller), theme.Default(), "Brightweb Hosting", nil)
	_, err := e.Submit(t, changeset.Request{Title: "Delete the reseller", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Reseller.Name(), ID: reseller}}})
	// The refusal counts what is left in its own words, and names its kinds
	// as the panel does.
	if r := refusal(err, ErrResellerNotEmpty); r == nil || r.Params["count"] != 2 || r.Params["kinds"] != "Theme: 1, Plan: 1" ||
		r.Message != "Brightweb still has 2 resources of its own (Theme: 1, Plan: 1). Delete them first, or remove the reseller with everything it has." {
		t.Errorf("deleting a reseller that has a plan and a theme: %v", err)
	}
	// Not while it has accounts.
	acct := e.account(t, "acme", reseller)
	if r := e.api.Post("/api/v1/hosting/resellers/"+string(reseller)+"/removal", map[string]any{}); r.Code == http.StatusAccepted || !strings.Contains(r.Body.String(), "still has 1 account") {
		t.Errorf("removing a reseller with an account = %d %s", r.Code, r.Body)
	}
	e.MustApply(t, changeset.Request{Title: "Close acme", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: account.Kind.Name(), ID: acct}}})
	preview := e.api.Post("/api/v1/hosting/resellers/"+string(reseller)+"/removal?dryRun=true", map[string]any{})
	if preview.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", preview.Code, preview.Body)
	}
	if cs := decode[changeset.ChangeSet](t, preview.Body.Bytes()); len(cs.Changes) != 3 || cs.Changes[2].Kind != Reseller.Name() {
		t.Errorf("the removal's preview = %+v", cs.Changes)
	}
	// Only the server's admins remove resellers.
	e.actor = person("bright", auth.RoleReseller, store.ResellerScope(reseller))
	if r := e.api.Post("/api/v1/hosting/resellers/"+string(reseller)+"/removal", map[string]any{}); r.Code != http.StatusForbidden {
		t.Errorf("a reseller removing itself = %d %s", r.Code, r.Body)
	}
	e.actor = e.Admin
	resp := e.api.Post("/api/v1/hosting/resellers/"+string(reseller)+"/removal", map[string]any{})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("removal = %d %s", resp.Code, resp.Body)
	}
	if _, err := e.Queue.Wait(ctx, decode[changeset.ChangeSet](t, resp.Body.Bytes()).Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	for _, id := range []store.ID{reseller, plan} {
		if r, err := e.Store.Get(ctx, id); err == nil && r.DeletedAt == nil {
			t.Errorf("%s is still there", id)
		}
	}
	scope := store.ResellerScope(reseller)
	if left, _ := listAll(ctx, e.Store, store.Query{Kind: "core.theme", Scope: &scope}); len(left) != 0 {
		t.Errorf("the reseller's theme is still there: %+v", left)
	}
}

// Two billing systems that number services alike: a service reference
// that several accounts have finds none of them unless the billing system
// is named.
func TestServiceAmbiguous(t *testing.T) {
	ctx := context.Background()
	e := newAPIEnv(t)
	e.plan(t, store.ServerScope(), starter)
	for _, open := range []struct{ slug, system string }{{"acme", "fossbilling"}, {"bolt", "ledger"}} {
		resp := e.api.Post("/api/v1/hosting/provisioning/accounts", map[string]any{
			"slug": open.slug, "name": open.slug, "plan": "starter",
			"billing": map[string]any{"system": open.system, "customer": "17", "service": "7781"},
		})
		if resp.Code != http.StatusAccepted {
			t.Fatalf("open %s = %d %s", open.slug, resp.Code, resp.Body)
		}
		if _, err := e.Queue.Wait(ctx, decode[Provisioned](t, resp.Body.Bytes()).ChangeSet.Job); err != nil {
			t.Fatal(err)
		}
	}
	e.Settle(t)
	if r := e.api.Get("/api/v1/hosting/provisioning/accounts/service:7781"); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "hosting.service_ambiguous") {
		t.Errorf("an ambiguous service = %d %s", r.Code, r.Body)
	}
	if r := e.api.Post("/api/v1/hosting/provisioning/accounts/service:7781", map[string]any{"action": "suspend"}); r.Code != http.StatusConflict {
		t.Errorf("suspending an ambiguous service = %d %s", r.Code, r.Body)
	}
	for system, slug := range map[string]string{"fossbilling": "acme", "LEDGER": "bolt"} {
		r := e.api.Get("/api/v1/hosting/provisioning/accounts/service:7781?system=" + system)
		if r.Code != http.StatusOK || decode[ProvisionedAccount](t, r.Body.Bytes()).Slug != slug {
			t.Errorf("the service of %s = %d %s", system, r.Code, r.Body)
		}
	}
	if r := e.api.Get("/api/v1/hosting/provisioning/accounts/service:7781?system=whmcs"); r.Code != http.StatusNotFound {
		t.Errorf("the service of a billing system that has none = %d", r.Code)
	}
}
