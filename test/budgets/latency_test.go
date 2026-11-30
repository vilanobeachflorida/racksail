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

func TestReadsAreEveryListAndGet(t *testing.T) {
	ops := []operation{
		{ID: "listWebSites", Method: "GET", Path: "/api/v1/web/sites", Kind: "web.site", Operation: "list"},
		{ID: "getWebSite", Method: "GET", Path: "/api/v1/web/sites/{id}", Kind: "web.site", Operation: "get"},
		{ID: "getWebSiteHistory", Method: "GET", Path: "/api/v1/web/sites/{id}/history", Kind: "web.site", Operation: "history"},
		{ID: "createWebSite", Method: "POST", Path: "/api/v1/web/sites", Kind: "web.site", Operation: "create"},
		{ID: "listJobs", Method: "GET", Path: "/api/v1/jobs"},
		{ID: "getHealth", Method: "GET", Path: "/api/v1/health"},
		{ID: "listJobEvents", Method: "GET", Path: "/api/v1/jobs/{id}/events"},
		{ID: "streamEvents", Method: "GET", Path: "/api/v1/events/stream", Stream: true},
		{ID: "listInbox", Method: "GET", Path: "/api/v1/inbox/stream", Stream: true},
		{ID: "exportAudit", Method: "GET", Path: "/api/v1/audit/export"},
		{ID: "listSchemaKindResources", Method: "GET", Path: "/api/v1/kinds/{name}/resources", Operation: "list"},
		{ID: "getSchemaKindResource", Method: "GET", Path: "/api/v1/kinds/{name}/resources/{id}", Operation: "get"},
	}
	lists, gets := reads(ops)
	ids := func(ops []operation) []string {
		var out []string
		for _, op := range ops {
			out = append(out, op.ID)
		}
		return out
	}
	if got, want := ids(lists), []string{"listWebSites", "listJobs", "getHealth"}; !slices.Equal(got, want) {
		t.Errorf("lists = %v, want %v", got, want)
	}
	if got, want := ids(gets), []string{"getWebSite"}; !slices.Equal(got, want) {
		t.Errorf("gets = %v, want %v", got, want)
	}
}

// fakeAPI answers like a panel with sites, accounts with nothing in them,
// and a read that needs a parameter, counting the requests by path.
type fakeAPI struct {
	mu    sync.Mutex
	calls map[string]int
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls[r.URL.Path]++
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api/v1/operations":
		json.NewEncoder(w).Encode(map[string]any{"operations": []operation{
			{ID: "listWebSites", Method: "GET", Path: "/api/v1/web/sites", Kind: "web.site", Operation: "list"},
			{ID: "getWebSite", Method: "GET", Path: "/api/v1/web/sites/{id}", Kind: "web.site", Operation: "get"},
			{ID: "listCoreAccounts", Method: "GET", Path: "/api/v1/core/accounts", Kind: "core.account", Operation: "list"},
			{ID: "getCoreAccount", Method: "GET", Path: "/api/v1/core/accounts/{id}", Kind: "core.account", Operation: "get"},
			{ID: "getWebAccountUsage", Method: "GET", Path: "/api/v1/web/usage"},
		}})
	case "/api/v1/web/sites":
		w.Write([]byte(`{"items":[{"id":"site_1"},{"id":"site_2"},{"id":"site_3"},{"id":"site_4"}],"next":"x"}`))
	case "/api/v1/web/sites/site_1", "/api/v1/web/sites/site_2", "/api/v1/web/sites/site_3":
		w.Write([]byte(`{"id":"` + strings.TrimPrefix(r.URL.Path, "/api/v1/web/sites/") + `"}`))
	case "/api/v1/core/accounts":
		w.Write([]byte(`{"items":[]}`))
	case "/api/v1/web/usage":
		w.WriteHeader(http.StatusUnprocessableEntity)
		w.Write([]byte(`{"code":"core.invalid"}`))
	default:
		http.NotFound(w, r)
	}
}

func TestMeasureLatencyTimesListsAndTheFirstResourcesOfEachKind(t *testing.T) {
	api := &fakeAPI{calls: map[string]int{}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}

	result, err := measureLatency(context.Background(), p, 5)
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
	want := map[string]int{"listWebSites": 5, "listCoreAccounts": 5, "getWebSite": 3 * 5}
	if len(samples) != len(want) {
		t.Errorf("timed %v, want %v", samples, want)
	}
	for id, n := range want {
		if samples[id] != n {
			t.Errorf("%s: %d samples, want %d", id, samples[id], n)
		}
	}
	// The first answer and two more warm each path up before it's timed.
	if got := api.calls["/api/v1/web/sites"]; got != 1+2+5 {
		t.Errorf("the list was called %d times, want 8", got)
	}
	if got := api.calls["/api/v1/web/sites/site_1"]; got != 2+5 {
		t.Errorf("a site was got %d times, want 7", got)
	}
	if api.calls["/api/v1/web/sites/site_4"] != 0 {
		t.Error("got more resources than samplesPerKind")
	}
	if !slices.Equal(result.Empty, []string{"getCoreAccount"}) {
		t.Errorf("empty = %v, want getCoreAccount", result.Empty)
	}
	if len(result.Skipped) != 1 || !strings.HasPrefix(result.Skipped[0], "getWebAccountUsage (422") {
		t.Errorf("skipped = %v, want getWebAccountUsage", result.Skipped)
	}
	if result.Slowest.ID == "" {
		t.Error("no slowest operation")
	}
	if c := latencyCheck(result); !c.Passed || c.Missed() {
		t.Errorf("a loopback fake missed the latency budget: %+v", c)
	}
}

func TestMeasureLatencyFailsOnAnErrorAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/operations" {
			w.Write([]byte(`{"operations":[{"id":"listJobs","method":"GET","path":"/api/v1/jobs"}]}`))
			return
		}
		http.Error(w, `{"code":"core.internal"}`, http.StatusInternalServerError)
	}))
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}
	if _, err := measureLatency(context.Background(), p, 3); err == nil || !strings.Contains(err.Error(), "listJobs") {
		t.Errorf("err = %v, want one naming listJobs", err)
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
