package monitoring

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// eventsOf returns the timeline's events of a type, newest first.
func (e *testEnv) eventsOf(t *testing.T, typ string) []events.Event {
	t.Helper()
	list, _, err := e.Events.QueryEvents(context.Background(), events.Query{Types: []string{typ}, Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestTheServerAndWhatRunsAreMeasured(t *testing.T) {
	e := newTestEnv(t)
	e.minutes(t, 3)

	admin := e.api(t, e.Admin)
	resp := admin.Get("/api/v1/monitoring/overview")
	if resp.Code != http.StatusOK {
		t.Fatalf("overview = %d %s", resp.Code, resp.Body)
	}
	o := decode[Overview](t, resp.Body.Bytes())
	if o.System == nil || o.System.CPU == nil || o.System.MemoryPercent == nil || len(o.System.Filesystems) == 0 || o.System.CPUs == 0 || o.Collected == nil {
		t.Fatalf("the overview lacks the server: %s", resp.Body)
	}
	if o.Services == 0 {
		t.Errorf("Racksail's own services aren't listed: %s", resp.Body)
	}

	q := url.Values{"name": {MetricCPU, MetricMemoryPercent}, "from": {start.Format(time.RFC3339)}, "to": {e.clock().Format(time.RFC3339)}}
	resp = admin.Get("/api/v1/monitoring/query?" + q.Encode())
	if resp.Code != http.StatusOK {
		t.Fatalf("query = %d %s", resp.Code, resp.Body)
	}
	chart := decode[Chart](t, resp.Body.Bytes())
	if chart.Resolution != resMinute || len(chart.Series) != 2 {
		t.Fatalf("chart = %s", resp.Body)
	}
	for _, s := range chart.Series {
		if len(s.Points) == 0 || s.Unit != UnitPercent {
			t.Errorf("%s has no points: %+v", s.Name, s)
		}
	}

	// The account's owner sees neither the server nor its metrics.
	owner := e.api(t, e.owner())
	resp = owner.Get("/api/v1/monitoring/overview")
	if resp.Code != http.StatusOK || strings.Contains(resp.Body.String(), `"system"`) || strings.Contains(resp.Body.String(), "securityUpdates") {
		t.Errorf("the owner's overview = %d %s", resp.Code, resp.Body)
	}
	resp = owner.Get("/api/v1/monitoring/query?" + url.Values{"name": {MetricCPU}}.Encode())
	if resp.Code != http.StatusForbidden {
		t.Errorf("the owner charting the server's CPU = %d %s", resp.Code, resp.Body)
	}
	resp = owner.Get("/api/v1/monitoring/series")
	if resp.Code != http.StatusOK || strings.Contains(resp.Body.String(), MetricCPU) {
		t.Errorf("the owner's series = %d %s", resp.Code, resp.Body)
	}
}

func TestWhatModulesRunIsMeasuredAndChecked(t *testing.T) {
	e := newTestEnv(t)
	shop := e.site(t, "shop", "shop.example.com")
	ctx := context.Background()
	// A unit for the site, running in the account's slice.
	e.startUnit(t, "racksail-site-shop.service")
	e.targets.SetTargets(capabilities.MonitoringTarget{
		Name: "shop.example.com", Resource: shop.ID, Kind: webSiteKind, Scope: e.scope,
		Units: []string{"racksail-site-shop.service"}, DependsOn: []store.ID{store.NewID("db")},
	})
	e.targets.Set(
		capabilities.MetricSample{Name: "racksail_web_requests_total", Help: "Requests sites answered", Counter: true, Value: 100, Resource: shop.ID},
		capabilities.MetricSample{Name: "racksail_web_workers", Help: "Workers sites run", Value: 3, Resource: shop.ID, Labels: map[string]string{"pool": "php"}},
		capabilities.MetricSample{Name: "racksail_mail_queue", Help: "Not this module's", Value: 9},
	)
	e.minutes(t, 1)
	e.targets.Set(
		capabilities.MetricSample{Name: "racksail_web_requests_total", Help: "Requests sites answered", Counter: true, Value: 220, Resource: shop.ID},
		capabilities.MetricSample{Name: "racksail_web_workers", Help: "Workers sites run", Value: 4, Resource: shop.ID, Labels: map[string]string{"pool": "php"}},
	)
	e.minutes(t, 1)

	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rate, err := ds.metrics.Recent(ctx, seriesKey{Name: "racksail_web_requests_total", Target: string(shop.ID)}, start)
	if err != nil || len(rate) != 1 || rate[0] != 2 {
		t.Errorf("the counter's rate = %v, %v; want 2 a second", rate, err)
	}
	if got, _ := ds.metrics.Series(ctx, seriesFilter{Names: []string{"racksail_mail_queue"}}); len(got) != 0 {
		t.Errorf("a module's metric under another module's name was kept: %+v", got)
	}

	owner := e.api(t, e.owner())
	resp := owner.Get("/api/v1/monitoring/services")
	if resp.Code != http.StatusOK {
		t.Fatalf("services = %d %s", resp.Code, resp.Body)
	}
	list := decode[struct{ Services []Service }](t, resp.Body.Bytes()).Services
	if len(list) != 1 || list[0].Resource != shop.ID || list[0].State != ServiceOK || list[0].Units[0].ActiveState != "active" || list[0].Memory == nil {
		t.Fatalf("the owner's services = %s", resp.Body)
	}
	if len(list[0].DependsOn) != 1 {
		t.Errorf("what the site depends on is missing: %+v", list[0])
	}
	// The site's resource series reach its owner.
	resp = owner.Get("/api/v1/monitoring/query?" + url.Values{"name": {MetricResCPU, MetricResMemory}, "target": {string(shop.ID)}}.Encode())
	if resp.Code != http.StatusOK || len(decode[Chart](t, resp.Body.Bytes()).Series) != 2 {
		t.Errorf("the owner's chart of the site = %d %s", resp.Code, resp.Body)
	}
	// How long its tasks wait for a CPU, memory and the disks is the site's
	// too.
	for _, name := range []string{MetricResPressureCPU, MetricResPressureMemory, MetricResPressureIO} {
		if got, err := ds.metrics.Recent(ctx, seriesKey{Name: name, Target: string(shop.ID)}, start); err != nil || len(got) == 0 {
			t.Errorf("%s of the site = %v, %v", name, got, err)
		}
	}

	// Stopping the site's unit shows, and the services' health check finds
	// it down twice in a row.
	e.targets.SetTargets(capabilities.MonitoringTarget{
		Name: "shop.example.com", Resource: shop.ID, Kind: webSiteKind, Scope: e.scope, Units: []string{"racksail-site-shop.service"},
		Checks: []reconcile.HealthCheck{{Name: "unit", Type: reconcile.CheckUnit, Target: "racksail-site-shop.service"}},
	})
	e.minutes(t, 1)
	e.stopUnit(t, "racksail-site-shop.service")
	for range 3 {
		e.advance(time.Minute)
		e.m.checks.tick(ctx, e.clock(), false)
	}
	if got := e.eventsOf(t, EventServiceDown); len(got) != 1 || got[0].Subject != shop.ID {
		t.Fatalf("service down events = %+v", got)
	}
	resp = owner.Get("/api/v1/monitoring/services")
	list = decode[struct{ Services []Service }](t, resp.Body.Bytes()).Services
	if len(list) != 1 || list[0].State != ServiceDown || list[0].Checks[0].State != StateDown {
		t.Errorf("a stopped site = %s", resp.Body)
	}
	e.startUnit(t, "racksail-site-shop.service")
	e.advance(time.Minute)
	e.m.checks.tick(ctx, e.clock(), false)
	if got := e.eventsOf(t, EventServiceUp); len(got) != 1 {
		t.Errorf("service up events = %+v", got)
	}
}

// entry is a request the edge answered for a site.
func entry(at time.Time, ip, path string, status int, ua string) edge.AccessEntry {
	return edge.AccessEntry{
		Time: at, Route: "site", Host: "shop.example.com", Method: http.MethodGet, Path: path, Status: status,
		Bytes: 2048, DurationMS: 80, IP: ip, UserAgent: ua, Bot: string(edge.ClassifyBot(ua)),
	}
}

const (
	firefox = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:131.0) Gecko/20100101 Firefox/131.0"
	iphone  = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"
	gptbot  = "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2)"
	google  = "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"
)

func TestAccessLogsBecomeAnalytics(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	shop := e.site(t, "shop", "shop.example.com")
	blog := e.site(t, "blog", "blog.example.com")
	e.MustApply(t, e.analyticsRequest(t, shop.ID, "198.51.100.0/24"))

	at := e.clock().Add(10 * time.Second)
	visit := func(site store.ID, ip, path, ua, ref string, status int) {
		en := entry(at, ip, path, status, ua)
		en.Referer = ref
		e.edge.served(site, en)
		at = at.Add(time.Second)
	}
	visit(shop.ID, "203.0.113.5", "/", firefox, "https://www.search.example/?q=shop", 200)
	visit(shop.ID, "203.0.113.5", "/style.css", firefox, "https://shop.example.com/", 200)
	visit(shop.ID, "203.0.113.5", "/cart", firefox, "https://shop.example.com/", 200)
	visit(shop.ID, "2001:db8::7", "/", iphone, "", 200)
	visit(shop.ID, "203.0.113.9", "/missing", iphone, "", 404)
	visit(shop.ID, "203.0.113.9", "/checkout", iphone, "", 502)
	visit(shop.ID, "198.51.100.4", "/", firefox, "", 200)
	visit(shop.ID, "192.0.2.1", "/", gptbot, "", 200)
	visit(shop.ID, "192.0.2.2", "/about", google, "", 200)
	blocked := entry(at, "192.0.2.3", "/wp-login.php", 403, firefox)
	blocked.WAF = "blocked"
	e.edge.served(shop.ID, blocked)
	visit(blog.ID, "203.0.113.5", "/", firefox, "", 200)
	e.minutes(t, 1)

	owner := e.api(t, e.owner())
	from := start.Format(time.RFC3339)
	resp := owner.Get("/api/v1/monitoring/sites/" + string(shop.ID) + "/analytics?from=" + url.QueryEscape(from))
	if resp.Code != http.StatusOK {
		t.Fatalf("analytics = %d %s", resp.Code, resp.Body)
	}
	a := decode[AnalyticsReport](t, resp.Body.Bytes())
	switch {
	case a.Analytics == nil || a.Since == nil || a.Off:
		t.Errorf("the site's analytics aren't said to be on: %s", resp.Body)
	case a.Totals.Requests != 10 || a.Totals.Bots != 2 || a.Totals.S5xx != 1 || a.Totals.S4xx != 2:
		t.Errorf("totals = %+v", a.Totals)
	// The office's address isn't counted, the bots and the attack the
	// firewall stopped aren't visitors, and neither the style sheet nor an
	// error is a page.
	case a.Totals.Visitors != 3 || a.Totals.Pageviews != 3:
		t.Errorf("visitors and page views = %+v", a.Totals)
	}
	if !slices.ContainsFunc(a.Pages, func(b Breakdown) bool { return b.Key == "/cart" && b.Hits == 1 }) ||
		slices.ContainsFunc(a.Pages, func(b Breakdown) bool { return b.Key == "/style.css" }) {
		t.Errorf("pages = %+v", a.Pages)
	}
	if !slices.ContainsFunc(a.Referrers, func(b Breakdown) bool { return b.Key == "search.example" }) ||
		slices.ContainsFunc(a.Referrers, func(b Breakdown) bool { return b.Key == "shop.example.com" }) {
		t.Errorf("referrers = %+v", a.Referrers)
	}
	if !slices.ContainsFunc(a.Devices, func(b Breakdown) bool { return b.Key == DeviceMobile && b.Visitors == 2 }) {
		t.Errorf("devices = %+v", a.Devices)
	}
	if !slices.ContainsFunc(a.Statuses, func(b Breakdown) bool { return b.Key == "502" && b.Hits == 1 }) {
		t.Errorf("statuses = %+v", a.Statuses)
	}

	// The site without analytics has its traffic, and no visitors.
	resp = owner.Get("/api/v1/monitoring/sites/" + string(blog.ID) + "/analytics?from=" + url.QueryEscape(from))
	b := decode[AnalyticsReport](t, resp.Body.Bytes())
	if resp.Code != http.StatusOK || b.Analytics != nil || b.Counting || b.Totals.Requests != 1 || b.Totals.Visitors != 0 || len(b.Pages) != 0 {
		t.Errorf("a site without analytics = %d %s", resp.Code, resp.Body)
	}

	// The bots view tells the crawlers apart.
	resp = owner.Get("/api/v1/monitoring/sites/" + string(shop.ID) + "/bots?from=" + url.QueryEscape(from))
	bots := decode[SiteBots](t, resp.Body.Bytes())
	if resp.Code != http.StatusOK || !slices.ContainsFunc(bots.Bots, func(b BotTraffic) bool { return b.Name == "GPTBot" && b.Class == "ai" }) ||
		!slices.ContainsFunc(bots.Classes, func(b BotTraffic) bool { return b.Class == "search" && b.Requests == 1 }) {
		t.Errorf("bots = %d %s", resp.Code, resp.Body)
	}

	// The access log is kept and searched.
	resp = owner.Get("/api/v1/monitoring/sites/" + string(shop.ID) + "/access?status=5&from=" + url.QueryEscape(from))
	access := decode[struct {
		Entries []AccessEntry
		Days    []ArchiveDay
	}](t, resp.Body.Bytes())
	if resp.Code != http.StatusOK || len(access.Entries) != 1 || access.Entries[0].Path != "/checkout" || len(access.Days) != 1 {
		t.Errorf("searching the access log = %d %s", resp.Code, resp.Body)
	}
	resp = owner.Get("/api/v1/monitoring/sites/" + string(shop.ID) + "/access?grep=gptbot&from=" + url.QueryEscape(from))
	if got := decode[struct{ Entries []AccessEntry }](t, resp.Body.Bytes()).Entries; len(got) != 1 || got[0].IP != "192.0.2.1" {
		t.Errorf("grep = %s", resp.Body)
	}

	// The minute's server errors and response times are metrics.
	ds, _ := e.m.store(ctx)
	if v, _ := ds.metrics.Recent(ctx, seriesKey{Name: MetricErrors, Target: string(shop.ID)}, start); len(v) != 1 || v[0] != 1 {
		t.Errorf("server errors = %v", v)
	}

	// What the firewall stopped is a security event.
	report, err := e.m.securityReport(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(report.Events, func(s SecurityEvent) bool { return s.Kind == "waf" && s.Subject == shop.ID && s.Count == 1 }) {
		t.Errorf("security events = %+v", report.Events)
	}

	// Reading again later takes only what is new.
	e.minutes(t, 1)
	resp = owner.Get("/api/v1/monitoring/sites/" + string(shop.ID) + "/analytics?from=" + url.QueryEscape(from))
	if got := decode[AnalyticsReport](t, resp.Body.Bytes()); got.Totals.Requests != 10 {
		t.Errorf("reading again counted %d requests", got.Totals.Requests)
	}

	// Turning analytics off forgets the visitors and keeps the traffic.
	r, err := SiteAnalytics.Get(ctx, e.Store, *a.Analytics)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Turn off", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: SiteAnalytics.Name(), ID: r.ID}}})
	waitFor(t, func() bool {
		resp = owner.Get("/api/v1/monitoring/sites/" + string(shop.ID) + "/analytics?from=" + url.QueryEscape(from))
		got := decode[AnalyticsReport](t, resp.Body.Bytes())
		return got.Analytics == nil && got.Totals.Visitors == 0 && len(got.Pages) == 0 && got.Totals.Requests == 10
	})

	// A deleted site takes everything with it.
	e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: webSiteKind, ID: shop.ID}}})
	waitFor(t, func() bool {
		days, err := e.m.archive(ds).Days(shop.ID)
		return err == nil && len(days) == 0
	})
}

func TestAnalyticsFollowThePlan(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	shop := e.site(t, "shop", "shop.example.com")
	small := capabilities.AccountPlan{ID: store.NewID("plan"), Name: "Starter", Features: []string{capabilities.FeatureCron}}
	e.plans.Put(e.scope.ID, small)

	_, err := e.Submit(t, e.analyticsRequest(t, shop.ID))
	if !capabilities.ErrNotInPlan.Is(err) {
		t.Fatalf("turning analytics on outside the plan = %v", err)
	}
	if f := i18n.From(err).Fields; len(f) != 1 || f[0].Path != "spec.site" || f[0].Code != capabilities.ErrNotInPlan.Code {
		t.Errorf("the refusal = %v %+v", err, f)
	}

	big := small
	big.Name, big.Features = "Business", []string{capabilities.FeatureAnalytics}
	e.plans.Put(e.scope.ID, big)
	cs := e.MustApply(t, e.analyticsRequest(t, shop.ID))
	id := cs.Changes[0].ID

	// Moving to a smaller plan doesn't turn analytics off.
	e.plans.Put(e.scope.ID, small)
	e.edge.served(shop.ID, entry(e.clock().Add(time.Second), "203.0.113.5", "/", 200, firefox))
	e.minutes(t, 1)
	ds, _ := e.m.store(ctx)
	report, err := e.m.siteAnalytics(ctx, ds, shop.ID, start, e.clock().Add(time.Hour))
	if err != nil || report.Totals.Visitors != 1 {
		t.Errorf("analytics after moving to a smaller plan = %+v, %v", report.Totals, err)
	}

	// Turning them off and back on is held to the plan the account is on.
	del := e.MustApply(t, changeset.Request{Title: "Turn off", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: SiteAnalytics.Name(), ID: id}}})
	if _, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: del.ID}); !capabilities.ErrNotInPlan.Is(err) {
		t.Errorf("undoing the delete on the smaller plan = %v", err)
	}

	// Without hosting no plan holds analytics back, not even the smaller
	// one the account is on.
	e.plans.Put(e.scope.ID, small)
	e.SetAvailable(t, "hosting", false)
	e.MustApply(t, e.analyticsRequest(t, shop.ID))
	if _, err := e.Submit(t, e.analyticsRequest(t, shop.ID)); !ErrAnalyticsTaken.Is(err) {
		t.Errorf("turning analytics on twice = %v", err)
	}
}

func TestAnalyticsNeedTheOwnersSite(t *testing.T) {
	e := newTestEnv(t)
	shop := e.site(t, "shop", "shop.example.com")
	other := e.Account(t)
	cases := []struct {
		name  string
		scope store.Scope
		spec  SiteAnalyticsSpec
		field string
	}{
		{"no site", e.scope, SiteAnalyticsSpec{}, "spec.site"},
		{"someone else's site", other, SiteAnalyticsSpec{Site: shop.ID}, "spec.site"},
		{"not a site", e.scope, SiteAnalyticsSpec{Site: e.scope.ID}, "spec.site"},
		{"a bad network", e.scope, SiteAnalyticsSpec{Site: shop.ID, Ignore: []string{"office"}}, "spec.ignore[0]"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := e.Submit(t, changeset.Request{Title: c.name, Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: SiteAnalytics.Name(), Scope: c.scope, Spec: modulestest.JSON(t, c.spec),
			}}})
			if !slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return strings.HasSuffix(f.Path, c.field) }) {
				t.Errorf("%s = %v %+v", c.name, err, i18n.From(err).Fields)
			}
		})
	}
}

func TestBotControlsChangeTheSite(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	shop := e.site(t, "shop", "shop.example.com")
	owner := e.api(t, e.owner())
	path := "/api/v1/monitoring/sites/" + string(shop.ID) + "/bots"

	body := map[string]any{"rules": map[string]any{"ai": "block", "other": "limit", "perMinute": 30}, "robots": "block-ai"}
	resp := owner.Post(path+"?dryRun=true", body)
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"dryRun":true`) {
		t.Fatalf("a preview = %d %s", resp.Code, resp.Body)
	}
	resp = owner.Post(path, body)
	if resp.Code != http.StatusAccepted {
		t.Fatalf("changing the bots = %d %s", resp.Code, resp.Body)
	}
	e.Settle(t)
	r, err := siteKind.Get(ctx, e.Store, shop.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b := r.Spec.Rules.Bots; b == nil || b.AI != "block" || b.Other != "limit" || b.Search != "" || b.PerMinute != 30 {
		t.Errorf("bots = %+v", r.Spec.Rules.Bots)
	}
	if rb := r.Spec.Rules.Robots; rb == nil || rb.Mode != "block-ai" {
		t.Errorf("robots = %+v", r.Spec.Rules.Robots)
	}
	if r.Spec.Name != "shop" || len(r.Spec.Domains) != 1 {
		t.Errorf("the rest of the site changed: %+v", r.Spec)
	}

	resp = owner.Get(path)
	view := decode[SiteBots](t, resp.Body.Bytes())
	if view.Rules.AI != "block" || view.Robots.Mode != "block-ai" || view.Revision != r.Revision {
		t.Errorf("the bots view = %s", resp.Body)
	}

	resp = owner.Post(path, body)
	if resp.Code != http.StatusUnprocessableEntity || !strings.Contains(resp.Body.String(), string(ErrBotsNoChange.Code)) {
		t.Errorf("the same rules again = %d %s", resp.Code, resp.Body)
	}
	resp = owner.Post(path, map[string]any{"rules": map[string]any{}, "robots": "site"})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("allowing every bot = %d %s", resp.Code, resp.Body)
	}
	e.Settle(t)
	r, _ = siteKind.Get(ctx, e.Store, shop.ID)
	if r.Spec.Rules.Bots != nil || r.Spec.Rules.Robots != nil {
		t.Errorf("allowing every bot left %+v", r.Spec.Rules)
	}
	resp = owner.Post(path+"?dryRun=true", map[string]any{"rules": map[string]any{"ai": "maybe"}})
	if resp.Code != http.StatusUnprocessableEntity {
		t.Errorf("a rule that isn't one = %d %s", resp.Code, resp.Body)
	}

	// Someone who may not see the site doesn't learn it exists.
	stranger := e.api(t, nobody())
	if resp := stranger.Get(path); resp.Code != http.StatusNotFound {
		t.Errorf("a stranger's bots view = %d %s", resp.Code, resp.Body)
	}
}

// waitFor waits for what observe hooks do in the background.
func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("it didn't happen in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
