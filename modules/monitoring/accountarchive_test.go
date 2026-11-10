package monitoring

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// archiveDir is where the tests' archives are written.
const archiveDir = "/var/lib/racksail/archives/test"

// accountRule makes an alert rule of an account's and returns its ID.
func (e *testEnv) accountRule(t *testing.T, scope store.Scope, spec AlertRuleSpec) store.ID {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Add " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: AlertRule.Name(), Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	return cs.Changes[0].ID
}

// export exports resources as an account's archive does, and returns
// their items and the resources as the archive lists them.
func (e *testEnv) export(t *testing.T, ids ...store.ID) ([]capabilities.ArchiveItem, map[store.ID]capabilities.ArchivedResource) {
	t.Helper()
	var items []capabilities.ArchiveItem
	resources := map[store.ID]capabilities.ArchivedResource{}
	for _, id := range ids {
		r := e.mustResource(t, id)
		resources[id] = capabilities.ArchivedResource{Kind: r.Kind, ID: r.ID, Spec: r.Spec}
		ex, err := accountArchive{m: e.m}.Export(context.Background(), e.Store, r, archiveDir)
		if err != nil {
			t.Fatalf("exporting %s: %v", id, err)
		}
		items = append(items, ex.Items...)
	}
	return items, resources
}

// importItems imports items into a scope as an account's archive does,
// one item type after the other, and returns the changes, the IDs the
// items were given and what was left out.
func (e *testEnv) importItems(t *testing.T, scope store.Scope, items []capabilities.ArchiveItem, resources map[store.ID]capabilities.ArchivedResource, ids map[string]store.ID) ([]changeset.Change, []capabilities.SkippedItem) {
	t.Helper()
	var changes []changeset.Change
	var skipped []capabilities.SkippedItem
	for _, typ := range capabilities.ItemOrder {
		var of []capabilities.ArchiveItem
		for _, it := range items {
			if it.Type == typ {
				of = append(of, it)
			}
		}
		if len(of) == 0 {
			continue
		}
		plan, err := accountArchive{m: e.m}.Import(context.Background(), e.Store, capabilities.ArchiveImport{
			Scope: scope, Items: of, Resources: resources, IDs: ids,
		})
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, plan.Changes...)
		skipped = append(skipped, plan.Skipped...)
		for k, v := range plan.IDs {
			ids[k] = v
		}
	}
	return changes, skipped
}

func TestAccountArchiveCarriesChecksAndRules(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	site := e.site(t, "shop", "shop.example.com")
	checkout := e.check(t, e.scope, CheckSpec{
		Name: "Checkout", Type: CheckHTTP, Target: "https://shop.example.com/checkout", Expect: "200", Contains: "Pay now",
		IntervalSeconds: 120, Failures: 3, CertificateDays: 14, Paused: true, Resource: site.ID, Note: "Call the developer.",
	})
	name := e.check(t, e.scope, CheckSpec{Name: "Name", Type: CheckDNS, Target: "shop.example.com"})
	muted := start.Add(time.Hour)
	slow := e.accountRule(t, e.scope, AlertRuleSpec{
		Name: "Checkout is slow", Severity: events.SeverityError, ForMinutes: 5, RepeatMinutes: 30, QuietResolve: true, MutedUntil: &muted,
		Note: "Look at the shop's logs.", Condition: AlertCondition{
			Type: CondMetric, Metric: MetricCheckLatency, Target: string(checkout), Aggregate: "max", Operator: "above", Threshold: 1500, WindowMinutes: 10,
		},
	})
	memory := e.accountRule(t, e.scope, AlertRuleSpec{Name: "Memory", Condition: AlertCondition{Type: CondMetric, Metric: MetricResMemory, Target: string(site.ID), Threshold: 1 << 30}})
	down := e.accountRule(t, e.scope, AlertRuleSpec{Name: "Name down", Condition: AlertCondition{Type: CondCheck, Check: name}})
	service := e.accountRule(t, e.scope, AlertRuleSpec{Name: "Shop down", Severity: events.SeverityCritical, Condition: AlertCondition{Type: CondService, Resource: site.ID}})
	failed := e.accountRule(t, e.scope, AlertRuleSpec{Name: "Backups fail", Condition: AlertCondition{
		Type: CondEvent, Events: []string{"backups.run.failed"}, MinSeverity: events.SeverityWarning, Count: 2, WindowMinutes: 60,
	}})

	// Alert rules sort before checks by their kinds' names, as an archive
	// exports them.
	items, resources := e.export(t, slow, memory, down, service, failed, checkout, name)
	siteKey := "site:" + string(site.ID)
	byKey := map[string]capabilities.ArchiveItem{}
	for _, it := range items {
		byKey[it.Key] = it
	}
	if c := byKey[checkItemKey(checkout)].Check; c == nil || c.Resource != siteKey || c.Target != "https://shop.example.com/checkout" ||
		!c.Paused || c.Contains != "Pay now" || c.Failures != 3 || c.Note != "Call the developer." {
		t.Errorf("the checkout's item = %+v", c)
	}
	for key, want := range map[string][2]string{
		ruleItemKey(slow): {checkItemKey(checkout), ""}, ruleItemKey(memory): {"", siteKey},
		ruleItemKey(down): {checkItemKey(name), ""}, ruleItemKey(service): {"", siteKey}, ruleItemKey(failed): {"", ""},
	} {
		r := byKey[key].AlertRule
		if r == nil || r.Check != want[0] || r.Resource != want[1] {
			t.Errorf("%s watches %+v, want the check %q and the resource %q", key, r, want[0], want[1])
		}
	}

	// Another account takes the archive, in one change set with the site
	// web hosting's import makes.
	other := e.Account(t)
	newSite := store.NewID(siteKind.Info().Prefix)
	ids := map[string]store.ID{siteKey: newSite}
	changes, skipped := e.importItems(t, other, items, resources, ids)
	if len(skipped) > 0 {
		t.Fatalf("left out %+v", skipped)
	}
	e.MustApply(t, changeset.Request{Title: "Import the archive", Changes: append([]changeset.Change{{
		Op: changeset.OpCreate, Kind: webSiteKind, ID: newSite, Scope: other, Spec: modulestest.JSON(t, testSiteSpec{Name: "shop"}),
	}}, changes...)})

	checks, _, err := Check.List(ctx, e.Store, store.Query{Kind: Check.Name(), Scope: &other})
	if err != nil || len(checks) != 2 {
		t.Fatalf("the other account's checks = %d, %v", len(checks), err)
	}
	for _, c := range checks {
		if c.ID != ids[checkItemKey(checkout)] && c.ID != ids[checkItemKey(name)] {
			t.Errorf("the check %s isn't one the import made", c.ID)
		}
	}
	got, err := Check.Get(ctx, e.Store, ids[checkItemKey(checkout)])
	if err != nil {
		t.Fatal(err)
	}
	want := CheckSpec{
		Name: "Checkout", Type: CheckHTTP, Target: "https://shop.example.com/checkout", Expect: "200", Contains: "Pay now",
		IntervalSeconds: 120, Failures: 3, CertificateDays: 14, Paused: true, Resource: newSite, Note: "Call the developer.",
	}
	if got.Spec != want {
		t.Errorf("the imported checkout = %+v, want %+v", got.Spec, want)
	}
	rule := func(key string) AlertRuleSpec {
		t.Helper()
		r, err := AlertRule.Get(ctx, e.Store, ids[key])
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if r.Scope != other {
			t.Errorf("%s was imported for %v", key, r.Scope)
		}
		return r.Spec
	}
	if s := rule(ruleItemKey(slow)); s.Condition.Target != string(ids[checkItemKey(checkout)]) || s.Condition.Metric != MetricCheckLatency ||
		s.Condition.Threshold != 1500 || s.Condition.Aggregate != "max" || s.Condition.WindowMinutes != 10 || s.ForMinutes != 5 ||
		s.Severity != events.SeverityError || s.RepeatMinutes != 30 || !s.QuietResolve || s.MutedUntil != nil || s.Note != "Look at the shop's logs." {
		t.Errorf("the imported slow checkout = %+v", s)
	}
	if s := rule(ruleItemKey(memory)); s.Condition.Target != string(newSite) || s.Condition.Threshold != 1<<30 {
		t.Errorf("the imported memory rule = %+v", s.Condition)
	}
	if s := rule(ruleItemKey(down)); s.Condition.Check != ids[checkItemKey(name)] {
		t.Errorf("the imported check rule watches %s", s.Condition.Check)
	}
	if s := rule(ruleItemKey(service)); s.Condition.Resource != newSite || s.Severity != events.SeverityCritical {
		t.Errorf("the imported service rule = %+v", s)
	}
	if s := rule(ruleItemKey(failed)); len(s.Condition.Events) != 1 || s.Condition.MinSeverity != events.SeverityWarning ||
		s.Condition.Count != 2 || s.Condition.WindowMinutes != 60 {
		t.Errorf("the imported event rule = %+v", s.Condition)
	}
}

func TestAccountArchiveLeavesOutWhatItCantCarry(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	a := accountArchive{m: e.m}
	elsewhere := e.Account(t)
	theirs := e.check(t, elsewhere, CheckSpec{Name: "Theirs", Type: CheckTCP, Target: "example.net:25"})
	check := func(scope store.Scope, spec CheckSpec) *store.Resource {
		t.Helper()
		obj := Check.New(scope, spec)
		obj.ID = store.NewID(Check.Info().Prefix)
		r, err := Check.Encode(obj)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	rule := func(c AlertCondition) *store.Resource {
		t.Helper()
		obj := AlertRule.New(e.scope, AlertRuleSpec{Name: "Rule", Condition: c})
		obj.ID = store.NewID(AlertRule.Info().Prefix)
		r, err := AlertRule.Encode(obj)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for name, r := range map[string]*store.Resource{
		"a unit's check":                   check(store.ServerScope(), CheckSpec{Name: "nginx", Type: CheckUnit, Target: "nginx.service"}),
		"a check of a page with a space":   check(e.scope, CheckSpec{Name: "Spaced", Type: CheckHTTP, Target: "https://example.com/a b"}),
		"a rule of security updates":       rule(AlertCondition{Type: CondSecurity, Security: "updates"}),
		"a rule of another's check":        rule(AlertCondition{Type: CondCheck, Check: theirs}),
		"a rule of a check that's gone":    rule(AlertCondition{Type: CondMetric, Metric: MetricCheckUp, Target: string(store.NewID(Check.Info().Prefix))}),
		"a rule of a metric about nothing": rule(AlertCondition{Type: CondMetric, Metric: MetricResMemory}),
		"a rule of a site that's gone":     rule(AlertCondition{Type: CondService, Resource: store.NewID(siteKind.Info().Prefix)}),
	} {
		if _, err := a.Export(ctx, e.Store, r, archiveDir); err == nil {
			t.Errorf("%s was exported", name)
		}
	}

	// A check of a site web hosting can't archive comes on its own.
	plain := e.site(t, "plain")
	e.sites.Err = errNoServices
	items, _ := e.export(t, e.check(t, e.scope, CheckSpec{Name: "Plain", Type: CheckHTTP, Target: "https://plain.example.com/", Resource: plain.ID}))
	if len(items) != 1 || items[0].Check.Resource != "" {
		t.Errorf("the check of a site the archive doesn't carry = %+v", items)
	}
	// A rule of it isn't exported, rather than come back watching every
	// service.
	if _, err := a.Export(ctx, e.Store, rule(AlertCondition{Type: CondService, Resource: plain.ID}), archiveDir); err == nil || !strings.Contains(err.Error(), "doesn't carry") {
		t.Errorf("exporting a rule of a site the archive doesn't carry = %v", err)
	}
}

func TestAccountArchiveImportLeavesOutWhatCantBeHere(t *testing.T) {
	e := newTestEnv(t)
	long := strings.Repeat("é", 700)
	items := []capabilities.ArchiveItem{
		{Type: capabilities.ItemCheck, Key: "check:inside", Title: "Inside", Check: &capabilities.CheckItem{Name: "Inside", Type: "http", Target: "http://10.0.0.1/"}},
		{Type: capabilities.ItemCheck, Key: "check:noted", Title: "Noted", Check: &capabilities.CheckItem{
			Name: "Noted", Type: "tls", Target: "example.com:443", Resource: "site:gone", Note: long,
		}},
		{Type: capabilities.ItemAlertRule, Key: "alert_rule:inside", Title: "Inside down", AlertRule: &capabilities.AlertRuleItem{
			Name: "Inside down", Condition: "check", Check: "check:inside",
		}},
		{Type: capabilities.ItemAlertRule, Key: "alert_rule:gone", Title: "Gone", AlertRule: &capabilities.AlertRuleItem{
			Name: "Gone", Condition: "service", Resource: "site:gone",
		}},
		{Type: capabilities.ItemAlertRule, Key: "alert_rule:cpu", Title: "CPU", AlertRule: &capabilities.AlertRuleItem{
			Name: "CPU", Condition: "metric", Metric: "system.cpu", Check: "check:noted", Threshold: 90,
		}},
		{Type: capabilities.ItemAlertRule, Key: "alert_rule:noted", Title: "Noted down", AlertRule: &capabilities.AlertRuleItem{
			Name: "Noted down", Condition: "check", Check: "check:noted", Note: long,
		}},
	}
	ids := map[string]store.ID{}
	changes, skipped := e.importItems(t, e.scope, items, nil, ids)
	reasons := map[string]string{}
	for _, s := range skipped {
		reasons[s.Key] = s.Reason
	}
	for key, want := range map[string]string{
		"check:inside":      "public addresses",
		"alert_rule:inside": "wasn't imported",
		"alert_rule:gone":   "wasn't imported",
		"alert_rule:cpu":    "own resources' metrics",
	} {
		if !strings.Contains(reasons[key], want) {
			t.Errorf("%s was left out for %q, want it left out for %s", key, reasons[key], want)
		}
	}
	if len(skipped) != 4 || len(changes) != 2 {
		t.Fatalf("left out %+v, and changed %d", skipped, len(changes))
	}
	e.MustApply(t, changeset.Request{Title: "Import the archive", Changes: changes})
	noted, err := Check.Get(context.Background(), e.Store, ids["check:noted"])
	if err != nil {
		t.Fatal(err)
	}
	if noted.Spec.Resource != "" || len([]rune(noted.Spec.Note)) != maxCheckNote {
		t.Errorf("the noted check = %+v", noted.Spec)
	}
	rule, err := AlertRule.Get(context.Background(), e.Store, ids["alert_rule:noted"])
	if err != nil {
		t.Fatal(err)
	}
	if rule.Spec.Condition.Check != noted.ID || len([]rune(rule.Spec.Note)) != 700 {
		t.Errorf("the noted rule = %+v", rule.Spec)
	}

	// Checks and rules are an account's, and an import for the server
	// takes none.
	if _, err := (accountArchive{m: e.m}).Import(context.Background(), e.Store, capabilities.ArchiveImport{Scope: store.ServerScope(), Items: items}); err == nil {
		t.Error("the server imported an account's checks")
	}
}

func TestAccountArchiveRestoreWatchesWhatIsStillThere(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	site := e.site(t, "shop", "shop.example.com")
	check := e.check(t, e.scope, CheckSpec{Name: "Shop", Type: CheckHTTP, Target: "https://shop.example.com/", Resource: site.ID})
	down := e.accountRule(t, e.scope, AlertRuleSpec{Name: "Shop down", Condition: AlertCondition{Type: CondCheck, Check: check}})
	service := e.accountRule(t, e.scope, AlertRuleSpec{Name: "Service down", Condition: AlertCondition{Type: CondService, Resource: site.ID}})
	items, resources := e.export(t, down, service, check)
	resources[site.ID] = capabilities.ArchivedResource{Kind: site.Kind, ID: site.ID, Spec: site.Spec}

	// The rules were deleted and the check and the site are still there,
	// so a restore brings back the rules alone.
	var rules []capabilities.ArchiveItem
	for _, it := range items {
		if it.Type == capabilities.ItemAlertRule {
			rules = append(rules, it)
		}
	}
	ids := map[string]store.ID{}
	changes, skipped := e.importItems(t, e.scope, rules, resources, ids)
	if len(skipped) > 0 || len(changes) != 2 {
		t.Fatalf("left out %+v, and changed %d", skipped, len(changes))
	}
	e.MustApply(t, changeset.Request{Title: "Restore the rules", Changes: changes})
	if r, err := AlertRule.Get(ctx, e.Store, ids[ruleItemKey(down)]); err != nil || r.Spec.Condition.Check != check {
		t.Errorf("the restored check rule watches %+v, %v", r, err)
	}
	if r, err := AlertRule.Get(ctx, e.Store, ids[ruleItemKey(service)]); err != nil || r.Spec.Condition.Resource != site.ID {
		t.Errorf("the restored service rule watches %+v, %v", r, err)
	}

	// The check was deleted and the site is still there.
	var checks []capabilities.ArchiveItem
	for _, it := range items {
		if it.Type == capabilities.ItemCheck {
			checks = append(checks, it)
		}
	}
	changes, skipped = e.importItems(t, e.scope, checks, resources, ids)
	if len(skipped) > 0 || len(changes) != 1 {
		t.Fatalf("left out %+v, and changed %d", skipped, len(changes))
	}
	e.MustApply(t, changeset.Request{Title: "Restore the check", Changes: changes})
	if c, err := Check.Get(ctx, e.Store, ids[checkItemKey(check)]); err != nil || c.Spec.Resource != site.ID {
		t.Errorf("the restored check watches %+v, %v", c, err)
	}

	// Another account's import finds nothing of this one's still there.
	other := e.Account(t)
	if _, skipped := e.importItems(t, other, rules, resources, map[string]store.ID{}); len(skipped) != 2 {
		t.Errorf("another account's import left out %+v", skipped)
	}
}
