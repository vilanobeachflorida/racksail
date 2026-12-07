package monitoring

import (
	"bytes"
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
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

// A site's analytics travel with the site they count, with what was
// counted and the site's access logs as their data, and come back counting
// the site the import makes, the figures loaded into it once the steps
// have put them in place.
func TestAccountArchiveCarriesSiteAnalytics(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	shop := e.site(t, "shop", "shop.example.com")
	cs := e.MustApply(t, e.analyticsRequest(t, shop.ID, "198.51.100.0/24", "203.0.113.9"))
	analytics := cs.Changes[0].ID
	e.edge.served(shop.ID,
		entry(e.clock().Add(time.Second), "203.0.113.5", "/", 200, firefox),
		entry(e.clock().Add(2*time.Second), "203.0.113.6", "/shop", 200, iphone),
		entry(e.clock().Add(3*time.Second), "203.0.113.6", "/missing", 404, iphone),
	)
	e.minutes(t, 1)
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before, err := e.m.siteAnalytics(ctx, ds, shop.ID, start, start.Add(24*time.Hour))
	if err != nil || before.Totals.Requests != 3 || before.Totals.Visitors != 2 {
		t.Fatalf("the figures before the export = %+v, %v", before.Totals, err)
	}

	// The access logs, as the panel keeps them on the server. racksail dev
	// keeps the panel's state under its data directory, where the agent
	// doesn't go, so what the agent reads and writes is where it is on a
	// server whatever the panel's own path.
	e.Services.Config.Paths.State = filepath.Join(t.TempDir(), "state")
	logs := system.StateDir + "/monitoring/access/" + string(shop.ID)
	day := gzipped(t, `{"time":"2026-10-19T09:00:01Z","host":"shop.example.com","path":"/","status":200,"ip":"203.0.113.5"}`)
	if _, err := agent.Execute(ctx, e.Agent, []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: logs, Mode: 0o750, Parents: true}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: logs + "/2026-10-19.jsonl.gz", Content: day, Mode: 0o640}),
	}, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}

	r := e.mustResource(t, analytics)
	ex, err := accountArchive{m: e.m}.Export(ctx, e.Store, r, archiveDir)
	if err != nil || len(ex.Items) != 1 {
		t.Fatalf("the export = %+v, %v", ex, err)
	}
	it := ex.Items[0]
	siteKey := "site:" + string(shop.ID)
	switch a := it.SiteAnalytics; {
	case it.Type != capabilities.ItemSiteAnalytics || it.Key != analyticsItemKey(analytics) || it.Resource != analytics || a == nil:
		t.Fatalf("the item = %+v", it)
	case a.Site != siteKey || !slices.Equal(a.Ignore, []string{"198.51.100.0/24", "203.0.113.9"}):
		t.Errorf("the analytics' item = %+v", a)
	}
	if _, ok := it.DataNamed(capabilities.SiteAnalyticsFigures); !ok {
		t.Errorf("the item's data = %+v", it.Data)
	}
	if d, ok := it.DataNamed(capabilities.SiteAnalyticsAccessLogs); !ok || d.SizeBytes != int64(len(day)) || len(ex.Contents) != 2 {
		t.Errorf("the item's data = %+v, its contents %+v", it.Data, ex.Contents)
	}
	if _, err := agent.Execute(ctx, e.Agent, ex.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatalf("writing the analytics' data: %v", err)
	}
	var data []capabilities.ImportData
	for _, c := range ex.Contents {
		info, err := agent.StatPath.Call(ctx, e.Agent, agent.PathInput{Path: archiveDir + "/" + c.Path}, agent.CallOptions{})
		if err != nil || !info.Exists || c.Item != it.Key || !strings.HasPrefix(c.Path, "data/monitoring/") {
			t.Fatalf("the content %+v = %+v, %v", c, info, err)
		}
		data = append(data, capabilities.ImportData{Item: c.Item, Name: c.Name, Type: c.Type, Format: c.Format, Path: archiveDir + "/" + c.Path})
	}
	if info, _ := agent.StatPath.Call(ctx, e.Agent, agent.PathInput{Path: archiveDir + "/.monitoring-" + string(analytics)}, agent.CallOptions{}); info.Exists {
		t.Error("the export left its work behind")
	}

	// Another account takes the archive, with the site web hosting makes.
	other := e.Account(t)
	newSite := store.NewID(siteKind.Info().Prefix)
	plan, err := accountArchive{m: e.m}.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: other, Items: ex.Items, IDs: map[string]store.ID{siteKey: newSite}, Data: data,
	})
	if err != nil || len(plan.Skipped) > 0 || len(plan.Changes) != 1 {
		t.Fatalf("the import = %+v, %v", plan, err)
	}
	e.MustApply(t, changeset.Request{Title: "Import the archive", Changes: append([]changeset.Change{{
		Op: changeset.OpCreate, Kind: webSiteKind, ID: newSite, Scope: other, Spec: modulestest.JSON(t, testSiteSpec{Name: "shop"}),
	}}, plan.Changes...)})
	got, err := SiteAnalytics.Get(ctx, e.Store, plan.IDs[it.Key])
	if err != nil || got.Spec.Site != newSite || got.Scope != other || !slices.Equal(got.Spec.Ignore, []string{"198.51.100.0/24", "203.0.113.9"}) {
		t.Fatalf("the imported analytics = %+v, %v", got, err)
	}
	// The new site's first moments here are logged already, on a day the
	// archive has too: the archive's access logs go beside them, where the
	// site's archive reads them with its own, and replace none of them.
	newLogs := system.StateDir + "/monitoring/access/" + string(newSite)
	first := gzipped(t, `{"time":"2026-10-19T09:40:00Z","host":"shop.example.com","path":"/new","status":200,"ip":"203.0.113.8"}`)
	if _, err := agent.Execute(ctx, e.Agent, []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: newLogs, Mode: 0o750, Parents: true}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: newLogs + "/2026-10-19.jsonl.gz", Content: first, Mode: 0o640}),
	}, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, plan.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatalf("putting the analytics' data in place: %v", err)
	}
	back, err := agent.ReadFile.Call(ctx, e.Agent, agent.ReadFileInput{Path: newLogs + "/" + importedDir + "/2026-10-19.jsonl.gz"}, agent.CallOptions{})
	if err != nil || !bytes.Equal(back.Content, day) {
		t.Errorf("the imported site's access logs = %v", err)
	}
	if own, err := agent.ReadFile.Call(ctx, e.Agent, agent.ReadFileInput{Path: newLogs + "/2026-10-19.jsonl.gz"}, agent.CallOptions{}); err != nil || !bytes.Equal(own.Content, first) {
		t.Errorf("the import replaced what the new site logged: %v", err)
	}
	if size, err := filesSize(ctx, e.Agent, newLogs); err != nil || size != int64(len(first)+len(day)) {
		t.Errorf("the new site's access logs take %d bytes, want %d: %v", size, len(first)+len(day), err)
	}
	// Running the steps again, as a retried job does, unpacks the same.
	if _, err := agent.Execute(ctx, e.Agent, plan.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatalf("putting the analytics' data in place again: %v", err)
	}

	// The next minute loads the figures and clears what waited for it.
	e.minutes(t, 1)
	after, err := e.m.siteAnalytics(ctx, ds, newSite, start, start.Add(24*time.Hour))
	if err != nil || after.Totals.Requests != 3 || after.Totals.Visitors != 2 {
		t.Errorf("the imported site's figures = %+v, %v", after.Totals, err)
	}
	list, err := agent.ListDir.Call(ctx, e.Agent, agent.PathInput{Path: system.StateDir + "/monitoring/" + importsDir}, agent.CallOptions{})
	if err != nil || len(list.Entries) != 0 {
		t.Errorf("what waited to be loaded = %+v, %v", list.Entries, err)
	}

	// The same site again, as a second import of the archive brings it,
	// counts its visitors already.
	again, err := accountArchive{m: e.m}.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: other, Items: ex.Items, IDs: map[string]store.ID{siteKey: newSite},
	})
	if err != nil || len(again.Changes) != 0 || len(again.Skipped) != 1 || !strings.Contains(again.Skipped[0].Reason, "counts its visitors already") {
		t.Errorf("importing the analytics again = %+v, %v", again, err)
	}

	// A restore onto the server the archive came from, of analytics turned
	// off since, brings them back with their visitors and leaves the
	// access logs the site kept, which have more than the archive's.
	e.MustApply(t, changeset.Request{Title: "Turn off", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: SiteAnalytics.Name(), ID: analytics}}})
	waitFor(t, func() bool {
		r, err := e.m.siteAnalytics(ctx, ds, shop.ID, start, start.Add(24*time.Hour))
		return err == nil && r.Totals.Visitors == 0 && r.Totals.Requests == 3
	})
	kept := append(slices.Clone(day), gzipped(t, `{"time":"2026-10-19T09:30:00Z","host":"shop.example.com","path":"/later","status":200,"ip":"203.0.113.7"}`)...)
	if _, err := agent.WriteFile.Call(ctx, e.Agent, agent.WriteFileInput{Path: logs + "/2026-10-19.jsonl.gz", Content: kept, Mode: 0o640}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	restore, err := accountArchive{m: e.m}.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: e.scope, Items: ex.Items, Data: data,
		Resources: map[store.ID]capabilities.ArchivedResource{shop.ID: {Kind: shop.Kind, ID: shop.ID, Spec: shop.Spec}},
	})
	if err != nil || len(restore.Skipped) > 0 || len(restore.Changes) != 1 {
		t.Fatalf("the restore = %+v, %v", restore, err)
	}
	e.MustApply(t, changeset.Request{Title: "Restore the analytics", Changes: restore.Changes})
	if got, err := SiteAnalytics.Get(ctx, e.Store, restore.IDs[it.Key]); err != nil || got.Spec.Site != shop.ID {
		t.Fatalf("the restored analytics = %+v, %v", got, err)
	}
	if _, err := agent.Execute(ctx, e.Agent, restore.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatalf("putting the restored analytics' data in place: %v", err)
	}
	if got, err := agent.ReadFile.Call(ctx, e.Agent, agent.ReadFileInput{Path: logs + "/2026-10-19.jsonl.gz"}, agent.CallOptions{}); err != nil || !bytes.Equal(got.Content, kept) {
		t.Errorf("the restore put back older access logs than the site kept: %v", err)
	}
	e.minutes(t, 1)
	restored, err := e.m.siteAnalytics(ctx, ds, shop.ID, start, start.Add(24*time.Hour))
	if err != nil || restored.Totals.Requests != 3 || restored.Totals.Visitors != 2 {
		t.Errorf("the restored site's figures = %+v, %v", restored.Totals, err)
	}
}

// Analytics whose site neither comes back nor is still there, or that the
// account's plan leaves out, are left out of an import, which lists them,
// rather than fail it; analytics of a site the archive doesn't carry
// aren't exported.
func TestAccountArchiveLeavesOutAnalyticsThatCantBeHere(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	shop := e.site(t, "shop", "shop.example.com")
	cs := e.MustApply(t, e.analyticsRequest(t, shop.ID))
	items, _ := e.export(t, cs.Changes[0].ID)

	other := e.Account(t)
	newSite := store.NewID(siteKind.Info().Prefix)
	small := capabilities.AccountPlan{ID: store.NewID("plan"), Name: "Starter", Features: []string{capabilities.FeatureCron}}
	e.plans.Put(other.ID, small)
	changes, skipped := e.importItems(t, other, items, nil, map[string]store.ID{"site:" + string(shop.ID): newSite})
	if len(changes) != 0 || len(skipped) != 1 || skipped[0].Reason != small.NotInPlan(capabilities.FeatureAnalytics).Message {
		t.Errorf("an import onto a plan without analytics = %+v, %+v", changes, skipped)
	}

	e.plans.Remove(other.ID)
	changes, skipped = e.importItems(t, other, items, nil, map[string]store.ID{})
	if len(changes) != 0 || len(skipped) != 1 || !strings.Contains(skipped[0].Reason, "a site that wasn't imported") {
		t.Errorf("an import without the site = %+v, %+v", changes, skipped)
	}

	e.sites.Exported(shop.ID, capabilities.ArchiveExport{})
	if _, err := (accountArchive{m: e.m}).Export(ctx, e.Store, e.mustResource(t, cs.Changes[0].ID), archiveDir); err == nil {
		t.Error("analytics of a site the archive doesn't carry were exported")
	}
}

// The figures an archive brings wait under the server's own state
// directory, where the import's steps put them and the module looks for
// them, even when the panel keeps its state elsewhere, as racksail dev
// does: looking for them asks the agent for nothing outside Racksail's own
// locations.
func TestImportsWaitInTheServersState(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	e.Services.Config.Paths.State = t.TempDir() + "/state"
	if err := e.m.loadImports(ctx); err != nil {
		t.Fatalf("looking for figures to load, with the panel's state elsewhere = %v", err)
	}

	site := store.NewID(siteKind.Info().Prefix)
	waiting := path.Join(system.StateDir, "monitoring", importsDir)
	steps := accountArchive{m: e.m}.analyticsSteps(capabilities.ArchiveImport{Data: []capabilities.ImportData{{
		Item: "analytics:shop", Name: capabilities.SiteAnalyticsFigures, Type: capabilities.ContentAppData, Format: capabilities.FormatTar,
		Path: system.StateDir + "/imports/archive/data/monitoring/shop-figures.tar",
	}}}, capabilities.ArchiveItem{Key: "analytics:shop", Title: "shop"}, site, true)
	var unpacked, marked []string
	for _, st := range steps {
		switch in := st.Input.(type) {
		case agent.ExtractArchiveInput:
			unpacked = append(unpacked, path.Join(in.Root, in.Dest))
		case agent.WriteFileInput:
			marked = append(marked, in.Path)
		}
	}
	if want := path.Join(waiting, string(site)); !slices.Equal(unpacked, []string{want}) || !slices.Equal(marked, []string{want + readyMark}) {
		t.Errorf("the import unpacks the figures to %v and marks %v, want %s", unpacked, marked, want)
	}

	// What waits there for a site that doesn't count its visitors goes.
	if _, err := agent.Execute(ctx, e.Agent, []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: path.Join(waiting, string(site)), Mode: 0o700, Parents: true}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: path.Join(waiting, string(site)) + readyMark, Content: []byte("analytics:shop\n"), Mode: 0o600}),
	}, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.m.loadImports(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := agent.ListDir.Call(ctx, e.Agent, agent.PathInput{Path: waiting}, agent.CallOptions{})
	if err != nil || len(list.Entries) != 0 {
		t.Errorf("what waited to be loaded = %+v, %v", list.Entries, err)
	}
}
