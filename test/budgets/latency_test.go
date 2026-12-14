package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPercentileIsTheNearestRank(t *testing.T) {
	var sorted []time.Duration
	for i := 1; i <= 20; i++ {
		sorted = append(sorted, time.Duration(i)*time.Millisecond)
	}
	for p, want := range map[float64]time.Duration{50: 10 * time.Millisecond, 95: 19 * time.Millisecond, 100: 20 * time.Millisecond, 1: time.Millisecond} {
		if got := percentile(sorted, p); got != want {
			t.Errorf("p%v = %s, want %s", p, got, want)
		}
	}
	if got := percentile(nil, 95); got != 0 {
		t.Errorf("p95 of nothing = %s", got)
	}
	if got := percentile(sorted[:1], 95); got != time.Millisecond {
		t.Errorf("p95 of one = %s", got)
	}
}

// The budget covers every list and get, histories among them, whether a
// kind's or not; other reads are outside it, and streams are neither.
func TestCoveredReadsAreEveryListAndGet(t *testing.T) {
	ops := []operation{
		{ID: "listWebSites", Method: "GET", Path: "/api/v1/web/sites", Kind: "web.site", Operation: "list"},
		{ID: "getWebSite", Method: "GET", Path: "/api/v1/web/sites/{id}", Kind: "web.site", Operation: "get"},
		{ID: "getWebSiteHistory", Method: "GET", Path: "/api/v1/web/sites/{id}/history", Kind: "web.site", Operation: "history"},
		{ID: "createWebSite", Method: "POST", Path: "/api/v1/web/sites", Kind: "web.site", Operation: "create"},
		{ID: "listJobs", Method: "GET", Path: "/api/v1/jobs"},
		{ID: "getHealth", Method: "GET", Path: "/api/v1/health"},
		{ID: "listSchemaKindResources", Method: "GET", Path: "/api/v1/kinds/{name}/resources", Operation: "list"},
		{ID: "streamEvents", Method: "GET", Path: "/api/v1/events/stream", Stream: true},
		{ID: "listInbox", Method: "GET", Path: "/api/v1/inbox/stream", Stream: true},
		{ID: "exportAudit", Method: "GET", Path: "/api/v1/audit/export"},
		{ID: "searchFiles", Method: "GET", Path: "/api/v1/files/accounts/{account}/search", Kind: "core.account", Operation: "search files"},
	}
	var in, out []string
	for _, op := range ops {
		if covered(op) {
			in = append(in, op.ID)
		}
		if outside(op) {
			out = append(out, op.ID)
		}
	}
	if want := []string{"listWebSites", "getWebSite", "getWebSiteHistory", "listJobs", "getHealth", "listSchemaKindResources"}; !slices.Equal(in, want) {
		t.Errorf("covered = %v, want %v", in, want)
	}
	if want := []string{"exportAudit", "searchFiles"}; !slices.Equal(out, want) {
		t.Errorf("outside = %v, want %v", out, want)
	}
}

func TestListItemsReadsEveryShapeOfList(t *testing.T) {
	for _, c := range []struct {
		body, name string
		ids        []string
		ok         bool
	}{
		{`[{"id":"a"},{"id":"b"}]`, "sites", []string{"a", "b"}, true},
		{`{"items":[{"id":"a"}],"next":"x"}`, "sites", []string{"a"}, true},
		{`{"items":[]}`, "sites", nil, true},
		{`{"modules":[{"manifest":{"id":"web"}}]}`, "modules", []string{"web"}, true},
		{`{"profiles":[{"id":"p"}],"total":1}`, "anything", []string{"p"}, true},
		{`{"kinds":[{"id":"k"}],"groups":[{"id":"g"}]}`, "kinds", []string{"k"}, true},
		{`{"kinds":[{"id":"k"}],"groups":[{"id":"g"}]}`, "other", nil, false},
		{`{"id":"one"}`, "sites", nil, false},
		{`{"tags":["a","b"]}`, "tags", nil, false},
		{`{"items":"no"}`, "sites", nil, false},
		{`not json`, "sites", nil, false},
	} {
		items, ok := listItems([]byte(c.body), c.name)
		var ids []string
		for _, item := range items {
			ids = append(ids, pick(item, "id"))
		}
		if ok != c.ok || !slices.Equal(ids, c.ids) {
			t.Errorf("%s as %s: %v, %v; want %v, %v", c.body, c.name, ids, ok, c.ids, c.ok)
		}
	}
}

func TestPickReadsAParameterFromAnItem(t *testing.T) {
	for _, c := range []struct {
		item  string
		param string
		want  string
	}{
		{`{"id":"site_1","name":"blog"}`, "id", "site_1"},
		{`{"manifest":{"id":"web"},"state":"on"}`, "id", "web"},
		{`{"name":"ns1.example.net"}`, "id", "ns1.example.net"},
		{`{"id":"rec_1","spec":{"zone":"zone_1"}}`, "zone", "zone_1"},
		{`{"id":"up_1","status":{"upload":"u1"}}`, "upload", "u1"},
		{`{"account":"acct_1","id":"use_1"}`, "account", "acct_1"},
		{`{"count":3}`, "id", ""},
	} {
		var item map[string]any
		if err := json.Unmarshal([]byte(c.item), &item); err != nil {
			t.Fatal(err)
		}
		if got := pick(item, c.param); got != c.want {
			t.Errorf("pick(%s, %s) = %q, want %q", c.item, c.param, got, c.want)
		}
	}
	if got := named(map[string]any{"id": "site_1"}, "account"); got != "" {
		t.Errorf("named found %q in an item without the field", got)
	}
}

// fakeAPI answers like a panel with every case the latency round tells
// apart, counting the requests by path.
type fakeAPI struct {
	mu    sync.Mutex
	calls map[string]int
}

var fakeOperations = []operation{
	{ID: "listWebSites", Method: "GET", Path: "/api/v1/web/sites", Kind: "web.site", Operation: "list"},
	{ID: "getWebSite", Method: "GET", Path: "/api/v1/web/sites/{id}", Kind: "web.site", Operation: "get"},
	{ID: "getWebSiteHistory", Method: "GET", Path: "/api/v1/web/sites/{id}/history", Kind: "web.site", Operation: "history"},
	{ID: "getWebSiteDns", Method: "GET", Path: "/api/v1/web/sites/{id}/dns", Kind: "web.site"},
	{ID: "getMonitoringPrometheus", Method: "GET", Path: "/api/v1/monitoring/prometheus"},
	{ID: "getWebAccountUsage", Method: "GET", Path: "/api/v1/web/usage"},
	{ID: "listCoreAccounts", Method: "GET", Path: "/api/v1/core/accounts", Kind: "core.account", Operation: "list"},
	{ID: "getCoreAccount", Method: "GET", Path: "/api/v1/core/accounts/{id}", Kind: "core.account", Operation: "get"},
	{ID: "listCoreUsers", Method: "GET", Path: "/api/v1/core/users", Kind: "core.user", Operation: "list"},
	{ID: "getCoreUser", Method: "GET", Path: "/api/v1/core/users/{id}", Kind: "core.user", Operation: "get"},
	{ID: "getCoreAddon", Method: "GET", Path: "/api/v1/core/addons/{id}", Kind: "core.addon", Operation: "get"},
	{ID: "getCorePublication", Method: "GET", Path: "/api/v1/core/publications/{id}", Kind: "core.publication", Operation: "get"},
	{ID: "listCoreWebhookDeliveries", Method: "GET", Path: "/api/v1/core/webhooks/{id}/deliveries"},
	{ID: "getCoreWebhookDelivery", Method: "GET", Path: "/api/v1/core/webhooks/{id}/deliveries/{delivery}"},
	{ID: "getDnsZone", Method: "GET", Path: "/api/v1/dns/zones/{id}", Kind: "dns.zone", Operation: "get"},
	{ID: "listMailDomains", Method: "GET", Path: "/api/v1/mail/domains", Kind: "mail.domain", Operation: "list"},
	{ID: "getMailDomain", Method: "GET", Path: "/api/v1/mail/domains/{id}", Kind: "mail.domain", Operation: "get"},
	{ID: "getHostingAccountUsage", Method: "GET", Path: "/api/v1/hosting/accounts/{account}/usage"},
	{ID: "listFilesTrash", Method: "GET", Path: "/api/v1/files/accounts/{account}/trash", Kind: "core.account", Operation: "list trash"},
	{ID: "listJobs", Method: "GET", Path: "/api/v1/jobs"},
	{ID: "getJob", Method: "GET", Path: "/api/v1/jobs/{id}"},
	{ID: "getUpload", Method: "GET", Path: "/api/v1/uploads/{upload}"},
	{ID: "getHealth", Method: "GET", Path: "/api/v1/health"},
	{ID: "listModules", Method: "GET", Path: "/api/v1/modules"},
	{ID: "getModule", Method: "GET", Path: "/api/v1/modules/{id}"},
	{ID: "getKind", Method: "GET", Path: "/api/v1/kinds/{name}"},
	{ID: "listSchemaKindResources", Method: "GET", Path: "/api/v1/kinds/{name}/resources", Operation: "list"},
	{ID: "getSchemaKindResource", Method: "GET", Path: "/api/v1/kinds/{name}/resources/{id}", Operation: "get"},
	{ID: "exportAudit", Method: "GET", Path: "/api/v1/audit/export"},
	{ID: "streamEvents", Method: "GET", Path: "/api/v1/events/stream", Stream: true},
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls[r.URL.Path]++
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	answer := func(status int, body string) {
		w.WriteHeader(status)
		w.Write([]byte(body))
	}
	switch path := r.URL.Path; path {
	case "/api/v1/operations":
		json.NewEncoder(w).Encode(map[string]any{"operations": fakeOperations})
	case "/api/v1/kinds":
		answer(http.StatusOK, `{"kinds":[
			{"name":"web.site","module":"web","path":"/api/v1/web/sites"},
			{"name":"core.account","module":"core","path":"/api/v1/core/accounts"},
			{"name":"core.user","module":"core","path":"/api/v1/core/users"},
			{"name":"core.addon","module":"core","path":"/api/v1/core/addons"},
			{"name":"core.publication","module":"core","path":"/api/v1/core/publications"},
			{"name":"dns.zone","module":"dns","path":"/api/v1/dns/zones"},
			{"name":"mail.domain","module":"mail","path":"/api/v1/mail/domains"},
			{"name":"guard.rule","module":"guard","path":"/api/v1/kinds/guard.rule/resources"}]}`)
	case "/api/v1/modules":
		answer(http.StatusOK, `{"modules":[
			{"manifest":{"id":"web"},"state":"on"},{"manifest":{"id":"dns"},"state":"active"},
			{"manifest":{"id":"mail"},"state":"off"},{"manifest":{"id":"hosting"},"state":"off"},
			{"manifest":{"id":"files"},"state":"off"},{"manifest":{"id":"containers"},"state":"off"}]}`)
	case "/api/v1/modules/web", "/api/v1/modules/dns", "/api/v1/modules/mail":
		answer(http.StatusOK, `{"manifest":{"id":"`+strings.TrimPrefix(path, "/api/v1/modules/")+`"}}`)
	case "/api/v1/web/sites":
		answer(http.StatusOK, `{"items":[{"id":"site_1"},{"id":"site_2"},{"id":"site_3"},{"id":"site_4"}],"next":"x"}`)
	case "/api/v1/web/sites/site_1", "/api/v1/web/sites/site_2", "/api/v1/web/sites/site_3",
		"/api/v1/web/sites/site_1/history", "/api/v1/web/sites/site_2/history", "/api/v1/web/sites/site_3/history":
		answer(http.StatusOK, `{"id":"site"}`)
	case "/api/v1/web/usage":
		if r.URL.Query().Get("account") != "acct_1" {
			answer(http.StatusUnprocessableEntity, `{"code":"core.invalid","errors":[{"location":"query.account"}]}`)
			return
		}
		answer(http.StatusOK, `{"sites":3}`)
	case "/api/v1/core/accounts":
		answer(http.StatusOK, `{"items":[{"id":"acct_1"}]}`)
	case "/api/v1/core/accounts/acct_1":
		answer(http.StatusOK, `{"id":"acct_1"}`)
	case "/api/v1/core/users", "/api/v1/core/addons", "/api/v1/core/publications", "/api/v1/jobs":
		answer(http.StatusOK, `{"items":[]}`)
	case "/api/v1/core/webhooks":
		answer(http.StatusOK, `{"items":[{"id":"whk_1"}]}`)
	case "/api/v1/core/webhooks/whk_1/deliveries":
		answer(http.StatusOK, `{"items":[{"id":"dlv_1"},{"id":"dlv_2"}]}`)
	case "/api/v1/core/webhooks/whk_1/deliveries/dlv_1", "/api/v1/core/webhooks/whk_1/deliveries/dlv_2":
		answer(http.StatusOK, `{"id":"dlv"}`)
	case "/api/v1/dns/zones":
		answer(http.StatusOK, `{"items":[{"id":"zone_1"}]}`)
	case "/api/v1/health":
		answer(http.StatusServiceUnavailable, `{"status":"degraded","checks":[{"name":"backups.restic","status":"failing"}]}`)
	case "/api/v1/kinds/web.site", "/api/v1/kinds/core.account", "/api/v1/kinds/core.user":
		answer(http.StatusOK, `{"name":"kind"}`)
	case "/api/v1/kinds/guard.rule/resources":
		answer(http.StatusOK, `{"items":[{"id":"rule_1"}]}`)
	case "/api/v1/kinds/guard.rule/resources/rule_1":
		answer(http.StatusOK, `{"id":"rule_1"}`)
	default:
		answer(http.StatusNotFound, `{"code":"core.not_found"}`)
	}
}

func TestMeasureLatencyTimesWhatTheDataGivesAndSaysWhyNotTheRest(t *testing.T) {
	api := &fakeAPI{calls: map[string]int{}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}

	const requests = 5
	result, err := measureLatency(context.Background(), p, requests)
	if err != nil {
		t.Fatal(err)
	}
	samples := map[string]int{}
	for _, op := range result.Operations {
		samples[op.ID] = op.Samples
		if op.P50 <= 0 || op.P95 < op.P50 || op.Max < op.P95 {
			t.Errorf("%s: p50 %s, p95 %s, max %s", op.ID, op.P50, op.P95, op.Max)
		}
	}
	// A get is timed on as many resources as its list gives, up to
	// samplesPerRead, each path the given number of times.
	want := map[string]int{
		"listWebSites": requests, "getWebSite": samplesPerRead * requests, "getWebSiteHistory": samplesPerRead * requests,
		"getWebAccountUsage": requests, "listCoreAccounts": requests, "getCoreAccount": requests, "listCoreUsers": requests,
		"listCoreWebhookDeliveries": requests, "getCoreWebhookDelivery": 2 * requests, "listJobs": requests, "getHealth": requests,
		"listModules": requests, "getModule": samplesPerRead * requests, "getKind": samplesPerRead * requests,
		"listSchemaKindResources": requests, "getSchemaKindResource": requests,
	}
	for id, n := range want {
		if samples[id] != n {
			t.Errorf("%s: %d samples, want %d", id, samples[id], n)
		}
	}
	for id := range samples {
		if _, ok := want[id]; !ok {
			t.Errorf("%s was timed", id)
		}
	}

	why := map[string]string{}
	for _, u := range result.Untimed {
		why[u.ID] = u.Reason + ": " + u.Detail
	}
	wantWhy := map[string]string{
		"getWebSiteDns":           whyBeyond + ": " + beyond["getWebSiteDns"],
		"getMonitoringPrometheus": whyScraped + ": " + scraped["getMonitoringPrometheus"],
		"getCoreUser":             whyMissing + ": it had nothing to get, though its module is on",
		"getCoreAddon":            whyExcused + ": " + unfilled["core.addon"],
		"getCorePublication":      whyExcused + ": " + needsModules["core.publication"].why + ", and they are off",
		"getDnsZone":              whyAnswered + ": 404, core.not_found, for /api/v1/dns/zones/zone_1",
		"listMailDomains":         whyOff + ": the mail module is off",
		"getMailDomain":           whyOff + ": the mail module is off",
		"getHostingAccountUsage":  whyOff + ": the hosting module is off",
		"listFilesTrash":          whyOff + ": the files module is off",
		"getJob":                  whyEmpty + ": /api/v1/jobs is empty",
		"getUpload":               whyUnresolved + ": no list gives {upload}",
	}
	for id, w := range wantWhy {
		if why[id] != w {
			t.Errorf("%s: not timed because %q, want %q", id, why[id], w)
		}
	}
	if len(why) != len(wantWhy) {
		t.Errorf("untimed = %v", why)
	}
	missed := result.Missed()
	if len(missed) != 2 || missed[0].ID != "getCoreUser" || missed[1].ID != "getDnsZone" {
		t.Errorf("missed = %+v, want getCoreUser and getDnsZone", missed)
	}
	if !slices.Equal(result.Outside, []string{"exportAudit"}) {
		t.Errorf("outside = %v, want exportAudit", result.Outside)
	}
	if result.Slowest.ID == "" {
		t.Error("no slowest operation")
	}

	api.mu.Lock()
	defer api.mu.Unlock()
	// Each path is asked once for the query parameters it needs, then
	// twice to warm it up before it's timed.
	if got := api.calls["/api/v1/web/sites/site_1"]; got != 1+2+requests {
		t.Errorf("a site was got %d times, want %d", got, 1+2+requests)
	}
	for _, path := range []string{
		"/api/v1/web/sites/site_4", "/api/v1/web/sites/site_1/dns", "/api/v1/mail/domains", "/api/v1/hosting/accounts/acct_1/usage",
		"/api/v1/files/accounts/acct_1/trash", "/api/v1/audit/export", "/api/v1/events/stream", "/api/v1/kinds/web.site/resources",
	} {
		if api.calls[path] != 0 {
			t.Errorf("%s was asked %d times", path, api.calls[path])
		}
	}
}

func TestReadsOverTheBudgetAreTimedAgain(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls[r.URL.Path]++
		n := calls[r.URL.Path]
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/operations":
			json.NewEncoder(w).Encode(map[string]any{"operations": []operation{
				{ID: "getQuick", Method: "GET", Path: "/api/v1/quick"},
				{ID: "getBusy", Method: "GET", Path: "/api/v1/busy"},
				{ID: "getSlow", Method: "GET", Path: "/api/v1/slow"},
			}})
			return
		case "/api/v1/kinds":
			w.Write([]byte(`{"kinds":[]}`))
			return
		case "/api/v1/modules":
			w.Write([]byte(`{"modules":[]}`))
			return
		case "/api/v1/slow":
			time.Sleep(latencyBudget + 10*time.Millisecond)
		case "/api/v1/busy":
			// Slow while it's timed the first time: the request that asks
			// whether it needs query parameters, two that warm it up and
			// the two timed.
			if n <= 5 {
				time.Sleep(latencyBudget + 10*time.Millisecond)
			}
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}

	result, err := measureLatency(context.Background(), p, 2)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Timing{}
	for _, op := range result.Operations {
		got[op.ID] = op
	}
	if quick := got["getQuick"]; quick.First != 0 || quick.P95 >= latencyBudget {
		t.Errorf("a quick read was timed again or over the budget: %+v", quick)
	}
	if busy := got["getBusy"]; busy.First < latencyBudget || busy.P95 >= latencyBudget || busy.Samples != 2 {
		t.Errorf("a read slow only the first time doesn't keep the second time: %+v", busy)
	}
	if slow := got["getSlow"]; slow.First < latencyBudget || slow.P95 < latencyBudget {
		t.Errorf("a slow read isn't over the budget both times: %+v", slow)
	}
	if over := result.Over(latencyBudget); len(over) != 1 || over[0].ID != "getSlow" || result.Slowest.ID != "getSlow" {
		t.Errorf("over the budget: %+v; the slowest, %s", over, result.Slowest.ID)
	}
	if again := result.TimedAgain(); len(again) != 2 {
		t.Errorf("timed again: %+v", again)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls["/api/v1/quick"] != 5 || calls["/api/v1/busy"] != 9 || calls["/api/v1/slow"] != 9 {
		t.Errorf("calls = %v", calls)
	}
}

func TestMeasureLatencyNeedsTheCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"core.internal"}`, http.StatusInternalServerError)
	}))
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}
	if _, err := measureLatency(context.Background(), p, 3); err == nil || !strings.Contains(err.Error(), "/api/v1/operations") {
		t.Errorf("err = %v, want one naming the catalog", err)
	}
}

// The health check's report counts whichever way it answers, while a path
// whose answer changes while it's timed gives no timings.
func TestTimeRequestsTakesOneSteadyAnswer(t *testing.T) {
	var flips int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/health":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/flaky":
			mu.Lock()
			flips++
			n := flips
			mu.Unlock()
			if n > 2 {
				w.WriteHeader(http.StatusInternalServerError)
			}
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}
	ctx := context.Background()
	took, status, err := timeRequests(ctx, p, "/api/v1/health", 4)
	if err != nil || status != http.StatusServiceUnavailable || len(took) != 4 {
		t.Errorf("the health check: %d timings, %d, %v", len(took), status, err)
	}
	took, status, err = timeRequests(ctx, p, "/flaky", 4)
	if err != nil || status != http.StatusInternalServerError || took != nil {
		t.Errorf("a path whose answer changed: %v, %d, %v", took, status, err)
	}
	took, status, err = timeRequests(ctx, p, "/forbidden", 4)
	if err != nil || status != http.StatusForbidden || took != nil {
		t.Errorf("a refused path: %v, %d, %v", took, status, err)
	}
}

func TestLatencyOverAndCheck(t *testing.T) {
	l := LatencyResult{Operations: []Timing{
		{ID: "a", P95: 20 * time.Millisecond},
		{ID: "b", P95: 150 * time.Millisecond},
		{ID: "c", P95: 100 * time.Millisecond},
	}}
	l.Slowest = l.Operations[1]
	over := l.Over(latencyBudget)
	if len(over) != 2 || over[0].ID != "b" || over[1].ID != "c" {
		t.Errorf("over = %+v, want b then c", over)
	}
	if c := latencyCheck(l); c.Passed || !c.Missed() || !strings.Contains(c.Detail, "b") {
		t.Errorf("check = %+v", c)
	}
	if c := latencyCheck(LatencyResult{}); c.Passed {
		t.Errorf("nothing measured passed: %+v", c)
	}
}

// Only reads that should have been timed fail coverage: those the data
// leaves nothing to read, or whose modules are off, are told apart.
func TestCoverageCheckFailsOnlyOnMissedReads(t *testing.T) {
	l := LatencyResult{
		Operations: []Timing{{ID: "listWebSites"}, {ID: "getWebSite"}},
		Untimed: []Untimed{
			{ID: "getMailDomain", Kind: "mail.domain", Reason: whyOff, Detail: "the mail module is off"},
			{ID: "getCoreAddon", Kind: "core.addon", Reason: whyExcused, Detail: unfilled["core.addon"]},
			{ID: "getJob", Reason: whyEmpty, Detail: "/api/v1/jobs is empty"},
			{ID: "getWebSiteDns", Kind: "web.site", Reason: whyBeyond, Detail: beyond["getWebSiteDns"]},
		},
	}
	c := coverageCheck(l)
	if !c.Passed || c.Measured != "0 missed" || c.Detail != "timed 2 of the 6 lists and gets in the catalog" {
		t.Errorf("without misses: %+v", c)
	}
	l.Untimed = append(l.Untimed,
		Untimed{ID: "getCoreUser", Kind: "core.user", Reason: whyMissing, Detail: "it had nothing to get, though its module is on"},
		Untimed{ID: "getDnsZone", Kind: "dns.zone", Reason: whyAnswered, Detail: "404 for /api/v1/dns/zones/zone_1"})
	c = coverageCheck(l)
	if c.Passed || !c.Missed() || c.Measured != "2 missed" ||
		!strings.Contains(c.Detail, "missed getCoreUser (it had nothing to get, though its module is on), getDnsZone (404 for /api/v1/dns/zones/zone_1)") {
		t.Errorf("with misses: %+v", c)
	}
	if got := l.untimed(whyOff); len(got) != 1 || got[0].ID != "getMailDomain" {
		t.Errorf("untimed because their modules are off = %+v", got)
	}
}

// A kind made only for other modules' resources is left empty while those
// modules are all off, and must be filled once any is on.
func TestNobodyAsksWhileEveryModuleThatWouldIsOff(t *testing.T) {
	m := &measurer{on: map[string]bool{"web": true}}
	if !m.nobodyAsks("core.service_certificate") || !m.nobodyAsks("network.opening") {
		t.Error("a kind other modules ask for counted as asked for with them off")
	}
	m.on["mail"] = true
	if m.nobodyAsks("core.service_certificate") || m.nobodyAsks("network.opening") {
		t.Error("a kind mail asks for counted as empty with mail on")
	}
	if m.nobodyAsks("web.site") {
		t.Error("a kind of its own counted as one only others ask for")
	}
}
