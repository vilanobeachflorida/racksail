package monitoring

import (
	"bytes"
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test ./modules/monitoring -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from what is rendered now; run go test ./modules/monitoring -update after an intended change:\n%s", file, got)
	}
}

// The journals' settings are rendered the same way every time, for the
// server's journal and every account's namespace.
func TestJournaldRender(t *testing.T) {
	sys, acct := journalSettings(settingsOf{})
	golden(t, "journald-system.conf", renderJournald(sys))
	golden(t, "journald-account.conf", renderJournald(acct))
	sys, acct = journalSettings(settingsOf{SettingsSpec: SettingsSpec{Logs: LogSettings{
		SystemMaxMB: 4096, SystemDays: 90, AccountMaxMB: 64, AccountDays: 7, ForwardSyslog: true,
	}}})
	golden(t, "journald-system-custom.conf", renderJournald(sys))
	golden(t, "journald-account-custom.conf", renderJournald(acct))
	for _, bad := range []map[string]string{{"Storage": "volatile\n[Journal]"}, {"ExecStart": "/bin/sh"}, {"SystemMaxUse": ""}} {
		if err := (ConfigureJournalsInput{System: bad}).Validate(); err == nil {
			t.Errorf("%v was taken", bad)
		}
	}
	if err := (ConfigureJournalsInput{Namespaces: map[string]map[string]string{"../etc": {}}}).Validate(); err == nil {
		t.Error("a namespace that isn't a name was taken")
	}
}

// The settings write the journals' retention for the server and every
// account, hooks patch them within what keeps the panel reading the
// journals, a file someone else wrote stays theirs, and deleting the
// settings takes Racksail's files away.
func TestJournalsFollowTheSettings(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	files := e.Machine.Backend().Files
	acct, err := account.Kind.Get(ctx, e.Store, e.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Services.Hooks.Registry.Register(hooks.Registration{
		Point: pointJournald, Kind: hooks.System, Owner: "addon:journal-tuning",
		OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
			sys := p.Config["system"].(map[string]any)
			sys["MaxLevelStore"] = "info"
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Services.Hooks.Registry.Register(hooks.Registration{
		Point: pointJournald, Kind: hooks.System, Owner: "addon:volatile",
		OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
			p.Config["system"].(map[string]any)["Storage"] = "volatile"
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	cs := e.MustApply(t, changeset.Request{Title: "Keep logs longer", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, SettingsSpec{Logs: LogSettings{SystemDays: 60}}),
	}}})
	e.Settle(t)
	sys, err := files.ReadFile(ctx, journaldDropIn, maxJournalConfig)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"MaxRetentionSec=60day", "MaxLevelStore=info", "Storage=persistent"} {
		if !strings.Contains(string(sys), want) {
			t.Errorf("the system journal's settings lack %s:\n%s", want, sys)
		}
	}
	if _, err := files.ReadFile(ctx, namespaceConfig(acct.Spec.Slug), maxJournalConfig); err != nil {
		t.Errorf("the account's namespace has no settings: %v", err)
	}
	obj, err := Settings.Get(ctx, e.Store, cs.Changes[0].ID)
	if err != nil || !slices.Contains(obj.Status.Journals, acct.Spec.Slug) {
		t.Errorf("the settings' status = %+v, %v", obj.Status, err)
	}

	// A namespace's file that Racksail didn't write is left alone, and
	// says why the settings can't be applied.
	other := e.Account(t)
	otherAcct, err := account.Kind.Get(ctx, e.Store, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, namespaceConfig(otherAcct.Spec.Slug), []byte("[Journal]\nSystemMaxUse=1G\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(t, changeset.Request{Title: "Keep logs even longer", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Settings.Name(), ID: obj.ID, Spec: modulestest.JSON(t, SettingsSpec{Logs: LogSettings{SystemDays: 90}}),
	}}}); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if obj, err = Settings.Get(ctx, e.Store, obj.ID); err != nil || obj.Status.Phase != store.PhaseFailed || !strings.Contains(obj.Status.Message, "wasn't written by Racksail") {
		t.Errorf("the settings applied over someone else's file: %+v, %v", obj.Status, err)
	}
	theirs, _ := files.ReadFile(ctx, namespaceConfig(otherAcct.Spec.Slug), maxJournalConfig)
	if string(theirs) != "[Journal]\nSystemMaxUse=1G\n" {
		t.Errorf("someone else's file was changed: %q", theirs)
	}
	if err := files.Remove(ctx, namespaceConfig(otherAcct.Spec.Slug)); err != nil {
		t.Fatal(err)
	}

	e.MustApply(t, changeset.Request{Title: "Forget the settings", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Settings.Name(), ID: obj.ID,
	}}})
	e.Settle(t)
	for _, p := range []string{journaldDropIn, namespaceConfig(acct.Spec.Slug), namespaceConfig(otherAcct.Spec.Slug)} {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
}

// The registries' files become ranges of addresses by country, which look
// addresses up, and a file whose checksum doesn't match is left out.
func TestCountriesFromTheRegistries(t *testing.T) {
	file := `2|ripencc|20261018|5|19830101|20261017|+0000
ripencc|*|ipv4|*|3|summary
ripencc|DE|ipv4|198.19.160.0|4096|20100101|allocated|abc
ripencc|DE|ipv4|198.19.176.0|1024|20100101|assigned|abc
ripencc|NL|ipv4|203.0.113.0|256|20100101|allocated|def
ripencc|RU|ipv6|2001:db8:8000::|35|20100101|allocated|ghi
ripencc|ZZ|ipv4|198.19.240.0|4096|20100101|available|
`
	name, ranges, err := parseRegistry(strings.NewReader(file))
	if err != nil || name != "ripencc" || len(ranges) != 4 {
		t.Fatalf("parse = %q, %v, %v", name, ranges, err)
	}
	merged := mergeRanges(ranges)
	if len(merged) != 3 {
		t.Errorf("the touching German ranges weren't merged: %v", merged)
	}
	data, err := encodeGeo(merged)
	if err != nil {
		t.Fatal(err)
	}
	g, err := decodeGeo(data)
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]string{
		"198.19.160.1": "DE", "198.19.179.255": "DE", "198.19.180.0": "", "203.0.113.77": "NL",
		"2001:db8:8000::1": "RU", "2001:db8:a000::1": "", "::ffff:203.0.113.5": "NL",
	} {
		if got := g.country(netip.MustParseAddr(addr)); got != want {
			t.Errorf("country(%s) = %q, want %q", addr, got, want)
		}
	}
	if _, err := decodeGeo([]byte("not gzip")); err == nil {
		t.Error("data that isn't the module's was read")
	}

	// Downloaded through the agent, checked against the checksums.
	for _, r := range registries {
		body := []byte(strings.ReplaceAll(file, "ripencc", r.Name))
		sum := md5.Sum(body)
		if r.Name == "apnic" {
			sum = md5.Sum([]byte("something else"))
		}
		sim.RegisterDownload(r.URL, body)
		sim.RegisterDownload(r.URL+".md5", fmt.Appendf(nil, "MD5 (delegated-%s-extended-latest) = %x\n", r.Name, sum))
	}
	e := newTestEnv(t)
	res, err := FetchCountryData.Call(context.Background(), e.Services.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Registries) != 4 || !strings.Contains(res.Failed["apnic"], "MD5") {
		t.Errorf("fetched %v, failed %v", res.Registries, res.Failed)
	}
}

// What a user agent says about a visitor, the names of bots, which
// requests are page views and where visitors came from.
func TestVisitorsFromTheirRequests(t *testing.T) {
	for ua, want := range map[string]agentInfo{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36":                             {DeviceDesktop, "Chrome", "Windows"},
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1": {DeviceMobile, "Safari", "iOS"},
		"Mozilla/5.0 (Linux; Android 15; SM-X710) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36":                              {DeviceTablet, "Chrome", "Android"},
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36 Edg/131.0":                {DeviceDesktop, "Edge", "macOS"},
		"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0":                                                                  {DeviceDesktop, "Firefox", "Linux"},
		"curl/8.11.0": {DeviceOther, "Other", "Other"},
	} {
		if got := parseAgent(ua); got != want {
			t.Errorf("parseAgent(%q) = %+v, want %+v", ua, got, want)
		}
	}
	for ua, want := range map[string]string{
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)": "GPTBot",
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)":                               "Googlebot",
		"Mozilla/5.0 (compatible; Google-Extended)":                                                              "Google-Extended",
		"SomeNewCrawler/0.1 (+https://crawler.example)":                                                          "SomeNewCrawler",
		"":                     "No user agent",
		"python-requests/2.32": "python-requests",
	} {
		if got := botName(ua); got != want {
			t.Errorf("botName(%q) = %q, want %q", ua, got, want)
		}
	}
	for _, c := range []struct {
		method, path string
		status       int
		want         bool
	}{
		{"GET", "/", 200, true}, {"GET", "/blog/post", 304, true}, {"GET", "/style.css", 200, false},
		{"POST", "/checkout", 200, false}, {"GET", "/missing", 404, false}, {"GET", "/old", 301, false},
		{"GET", "/wp-json/wp/v2/posts", 200, false}, {"GET", "/files/report.v2", 200, true},
	} {
		if got := pageView(c.method, c.path, c.status); got != c.want {
			t.Errorf("pageView(%s %s %d) = %v", c.method, c.path, c.status, got)
		}
	}
	own := func(host string) bool { return host == "shop.example.com" }
	for ref, want := range map[string]string{
		"https://www.news.example/story?id=1": "news.example",
		"https://shop.example.com/cart":       "",
		"http://user:pw@forum.example:8080/":  "forum.example",
		"android-app://com.example.app/":      "com.example.app",
		"":                                    "",
		"not a url":                           "",
	} {
		if got := referrerHost(ref, own); got != want {
			t.Errorf("referrerHost(%q) = %q, want %q", ref, got, want)
		}
	}
}

// Forecasts fit a line to how a value grew, and only trust one that fits.
func TestForecasts(t *testing.T) {
	now := start
	var growing, noisy []TimedValue
	for i := range 48 {
		at := now.Add(time.Duration(i-48) * time.Hour)
		growing = append(growing, TimedValue{T: at, V: 20e9 + float64(i)*1e9})
		v := 50e9
		if i%2 == 0 {
			v = 70e9
		}
		noisy = append(noisy, TimedValue{T: at, V: v})
	}
	f, ok := forecastFull(growing, 100e9, now)
	// 68 GB of 100 GB by now, growing 24 GB a day: full in a day and a third.
	if !ok || f.PerDay < 23e9 || f.PerDay > 25e9 || f.Days < 1.2 || f.Days > 1.5 || f.Confidence < 0.99 {
		t.Errorf("forecast = %+v, %v", f, ok)
	}
	if f, ok := forecastFull(noisy, 100e9, now); ok {
		t.Errorf("a value that doesn't grow was forecast: %+v", f)
	}
	if _, ok := forecastFull(growing[:4], 100e9, now); ok {
		t.Error("four hours were enough for a forecast")
	}
	var leak, steady []TimedValue
	for i := range 24 {
		at := now.Add(time.Duration(i-24) * time.Hour)
		leak = append(leak, TimedValue{T: at, V: 200e6 + float64(i)*10e6})
		steady = append(steady, TimedValue{T: at, V: 400e6})
	}
	if from, to, ok := creeping(leak); !ok || to-from < 200e6 {
		t.Errorf("creeping(leak) = %v, %v, %v", from, to, ok)
	}
	if _, _, ok := creeping(steady); ok {
		t.Error("steady memory was said to creep")
	}
}

// The access log archive keeps a site's entries in a compressed file a
// day, searches them newest first, and drops what is older than kept.
func TestAccessLogArchive(t *testing.T) {
	a := accessArchive{dir: t.TempDir()}
	site := store.NewID("site")
	day1, day2 := start.Add(-24*time.Hour), start
	entry := func(at time.Time, path string, status int) edge.AccessEntry {
		return edge.AccessEntry{Time: at, Host: "shop.example.com", Method: "GET", Path: path, Status: status, Bytes: 100, IP: "198.51.100.7", UserAgent: "Firefox"}
	}
	if err := a.Append(site, []edge.AccessEntry{entry(day1, "/a", 200), entry(day2, "/b", 404)}); err != nil {
		t.Fatal(err)
	}
	// A minute later, another member of today's file.
	if err := a.Append(site, []edge.AccessEntry{entry(day2.Add(time.Minute), "/checkout", 500), entry(day2.Add(2*time.Minute), "/c", 200)}); err != nil {
		t.Fatal(err)
	}
	got, err := a.Search(site, AccessQuery{})
	if err != nil || len(got) != 4 || got[0].Path != "/c" || got[3].Path != "/a" {
		t.Fatalf("search = %+v, %v", got, err)
	}
	if got, _ := a.Search(site, AccessQuery{Status: 5}); len(got) != 1 || got[0].Path != "/checkout" {
		t.Errorf("5xx = %+v", got)
	}
	if got, _ := a.Search(site, AccessQuery{Grep: "CHECK"}); len(got) != 1 {
		t.Errorf("grep = %+v", got)
	}
	if got, _ := a.Search(site, AccessQuery{Limit: 2}); len(got) != 2 || got[0].Path != "/c" || got[1].Path != "/checkout" {
		t.Errorf("the newest two = %+v", got)
	}
	if got, _ := a.Search(site, AccessQuery{From: day2.Truncate(24 * time.Hour)}); len(got) != 3 {
		t.Errorf("today's = %+v", got)
	}
	days, err := a.Days(site)
	if err != nil || len(days) != 2 || days[0].Size == 0 {
		t.Errorf("days = %+v, %v", days, err)
	}
	if err := a.Prune(day2, 0); err != nil {
		t.Fatal(err)
	}
	if days, _ := a.Days(site); len(days) != 1 || days[0].Day != day2.Format(time.DateOnly) {
		t.Errorf("after pruning = %+v", days)
	}
	if _, err := a.Search(store.ID("../../etc"), AccessQuery{}); err == nil {
		t.Error("a path was taken for a site")
	}
	if err := a.Forget(site); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Search(site, AccessQuery{}); len(got) != 0 {
		t.Errorf("a forgotten site's log = %+v", got)
	}
}

// The Prometheus format, as Prometheus reads it.
func TestPrometheusText(t *testing.T) {
	var b bytes.Buffer
	err := writePrometheus(&b, []promFamily{
		{Name: "racksail_system_cpu_percent", Help: "The share of the server's CPU time spent working", Type: "gauge", Samples: []promSample{{Value: 23.5}}},
		{Name: "racksail_edge_requests_per_second", Help: "Requests the edge answered\nfor a site", Type: "gauge", Samples: []promSample{
			{Labels: map[string]string{"target": "site_1", "owner": "account:acct_1"}, Value: 1.25},
			{Labels: map[string]string{"target": `a "quoted" \ name`}, Value: 0},
		}},
		{Name: "racksail_monitoring_rounds_total", Help: "Rounds", Type: "counter", Samples: []promSample{{Value: 42}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "prometheus.txt", b.Bytes())
}

// The endpoint and the export send what monitoring records, and an export
// that fails says so until the collector answers again.
func TestPrometheusAndOpenTelemetry(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	e.minutes(t, 2)

	resp := e.api(t, e.Admin).Get("/api/v1/monitoring/prometheus")
	if resp.Code != http.StatusOK || !strings.HasPrefix(resp.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("prometheus = %d %s", resp.Code, resp.Header())
	}
	for _, want := range []string{"# TYPE racksail_system_cpu_percent gauge", "racksail_system_memory_percent_percent ", "racksail_monitoring_rounds_total 2"} {
		if !strings.Contains(resp.Body.String(), want) {
			t.Errorf("the endpoint lacks %q:\n%s", want, resp.Body)
		}
	}
	if resp := e.api(t, e.owner()).Get("/api/v1/monitoring/prometheus"); resp.Code != http.StatusForbidden {
		t.Errorf("an account's owner reading every metric = %d", resp.Code)
	}

	var mu sync.Mutex
	var bodies [][]byte
	var auth []string
	failing := true
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, body)
		auth = append(auth, r.Header.Get("Authorization"))
		if r.URL.Path != "/v1/metrics" || failing {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()
	e.m.client = collector.Client()
	cs := e.MustApply(t, changeset.Request{Title: "Send metrics to the collector", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(),
		Spec:    modulestest.JSON(t, SettingsSpec{Export: ExportSettings{OTel: &OTelExport{Endpoint: collector.URL}}}),
		Secrets: map[string]string{"export.otel.headers": "Authorization: Bearer s3cret"},
	}}})
	e.Settle(t)
	id := cs.Changes[0].ID

	e.m.exporter.tick(ctx, e.advance(time.Minute))
	if got := e.eventsOf(t, EventExportFailed); len(got) != 1 {
		t.Fatalf("export.failed events = %+v", got)
	}
	obj, _ := Settings.Get(ctx, e.Store, id)
	if obj.Status.Export == nil || obj.Status.Export.LastError == "" || obj.Status.Export.FailingAt == nil {
		t.Errorf("the settings don't say the export fails: %+v", obj.Status.Export)
	}

	mu.Lock()
	failing = false
	mu.Unlock()
	e.m.exporter.tick(ctx, e.advance(time.Minute))
	if got := e.eventsOf(t, EventExportRecovered); len(got) != 1 {
		t.Errorf("export.recovered events = %+v", got)
	}
	obj, _ = Settings.Get(ctx, e.Store, id)
	if obj.Status.Export == nil || obj.Status.Export.LastError != "" || obj.Status.Export.LastAt == nil || obj.Status.Export.Points == 0 {
		t.Errorf("the settings' export status = %+v", obj.Status.Export)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || auth[1] != "Bearer s3cret" {
		t.Fatalf("the collector got %d exports, with %v", len(bodies), auth)
	}
	var sent struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name  string `json:"name"`
					Gauge *struct {
						DataPoints []json.RawMessage `json:"dataPoints"`
					} `json:"gauge"`
					Sum *struct {
						IsMonotonic bool `json:"isMonotonic"`
					} `json:"sum"`
				} `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	if err := json.Unmarshal(bodies[1], &sent); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, m := range sent.ResourceMetrics[0].ScopeMetrics[0].Metrics {
		names[m.Name] = true
		if m.Name == "racksail.monitoring.rounds.total" && (m.Sum == nil || !m.Sum.IsMonotonic) {
			t.Errorf("a counter went as %+v", m)
		}
	}
	if !names["racksail.system.cpu.percent"] || !names["racksail.monitoring.rounds.total"] {
		t.Errorf("the export's metrics = %v", names)
	}
}

// The server's journal is its admins', and an account's namespace is for
// whoever may see the account.
func TestLogsOfTheServerAndOfAnAccount(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	acct, err := account.Kind.Get(ctx, e.Store, e.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	units := e.Machine.Backend().Units
	unit := "racksail-site-shop.service"
	content := "[Unit]\nDescription=shop\n\n[Service]\nExecStart=/usr/bin/sleep infinity\nLogNamespace=" + acct.Spec.Slug + "\n"
	if err := units.WriteUnit(ctx, unit, []byte(content)); err != nil {
		t.Fatal(err)
	}
	e.Machine.Log(unit, system.PriorityError, "PHP Fatal error: Allowed memory size exhausted")
	e.Machine.Log("ssh.service", system.PriorityInfo, "Accepted publickey for ann from 198.51.100.7")

	owner := e.api(t, e.owner())
	resp := owner.Get("/api/v1/monitoring/logs?account=" + string(e.scope.ID) + "&level=error")
	if resp.Code != http.StatusOK {
		t.Fatalf("the account's logs = %d %s", resp.Code, resp.Body)
	}
	page := decode[LogPage](t, resp.Body.Bytes())
	if len(page.Lines) != 1 || page.Lines[0].Level != "error" || page.Namespace != acct.Spec.Slug || !strings.Contains(page.Lines[0].Message, "memory size") {
		t.Errorf("the account's logs = %s", resp.Body)
	}
	if resp := owner.Get("/api/v1/monitoring/logs"); resp.Code != http.StatusForbidden {
		t.Errorf("the owner reading the server's journal = %d", resp.Code)
	}
	other := e.Account(t)
	if resp := owner.Get("/api/v1/monitoring/logs?account=" + string(other.ID)); resp.Code != http.StatusNotFound && resp.Code != http.StatusForbidden {
		t.Errorf("the owner reading another account's journal = %d", resp.Code)
	}

	admin := e.api(t, e.Admin)
	resp = admin.Get("/api/v1/monitoring/logs?unit=ssh.service&grep=publickey&newest=true")
	page = decode[LogPage](t, resp.Body.Bytes())
	if resp.Code != http.StatusOK || len(page.Lines) != 1 || page.Lines[0].Unit != "ssh.service" {
		t.Errorf("the server's journal = %d %s", resp.Code, resp.Body)
	}
	if resp := admin.Get("/api/v1/monitoring/logs?unit=not%20a%20unit"); resp.Code != http.StatusBadRequest && resp.Code != http.StatusUnprocessableEntity {
		t.Errorf("a unit that isn't one = %d %s", resp.Code, resp.Body)
	}
}

// writeHistory keeps hourly values of a series, as the rollups would have
// made them over the hours before.
func writeHistory(t *testing.T, ds *dataStore, key seriesKey, scope store.Scope, resource store.ID, last time.Time, values []TimedValue) {
	t.Helper()
	ctx := context.Background()
	err := ds.db.Write(ctx, func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO monitoring_series (name, target, labels, scope, resource, last) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (name, target, labels) DO UPDATE SET last = excluded.last RETURNING id`,
			key.Name, key.Target, key.Labels, scope.String(), string(resource), last.Unix()).Scan(&id); err != nil {
			return err
		}
		for _, v := range values {
			if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_rollups (series, res, t, n, sum, min, max) VALUES (?, ?, ?, 60, ?, ?, ?)`,
				id, resHour, v.T.Unix()/resHour*resHour, v.V*60, v.V, v.V); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Early warnings come from what monitoring records, without any rule:
// a disk forecast to fill up, memory creeping up, a spike of server
// errors, someone trying passwords and sudden outgoing mail.
func TestEarlyWarnings(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	e.minutes(t, 1)
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := e.clock()

	// The root filesystem grows towards full within a few days.
	e.m.col.mu.Lock()
	var root system.FSUsage
	for _, fs := range e.m.col.prev.System.Filesystems {
		if fs.Mount == "/" {
			root = fs
		}
	}
	e.m.col.mu.Unlock()
	capacity := float64(root.UsedBytes + root.FreeBytes)
	perHour := float64(root.FreeBytes) / 72
	var disk []TimedValue
	for i := range 48 {
		disk = append(disk, TimedValue{T: now.Add(time.Duration(i-48) * time.Hour), V: float64(root.UsedBytes) - perHour*float64(48-i)})
	}
	writeHistory(t, ds, seriesKey{Name: MetricFSUsed, Target: "/"}, store.ServerScope(), "", now, disk)

	// A site's process keeps taking more memory.
	shop := e.site(t, "shop", "shop.example.com")
	var leak []TimedValue
	for i := range 24 {
		leak = append(leak, TimedValue{T: now.Add(time.Duration(i-24) * time.Hour), V: 100e6 + float64(i)*20e6})
	}
	writeHistory(t, ds, seriesKey{Name: MetricResMemory, Target: string(shop.ID)}, e.scope, shop.ID, now, leak)

	// The site answers with many more server errors than usual.
	var samples []sample
	key := seriesKey{Name: MetricErrors, Target: string(shop.ID)}
	if err := ds.metrics.Write(ctx, now.Add(-12*time.Hour), []sample{{Key: key, Scope: e.scope, Resource: shop.ID, Value: 1}}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		samples = []sample{{Key: key, Scope: e.scope, Resource: shop.ID, Value: 8}}
		if err := ds.metrics.Write(ctx, now.Add(-time.Duration(i)*time.Minute), samples); err != nil {
			t.Fatal(err)
		}
	}

	// Someone tries passwords over SSH.
	for range 31 {
		e.Machine.Log("ssh.service", system.PriorityInfo, "Failed password for root from 203.0.113.9 port 40022 ssh2")
	}

	// The mail module suddenly sends much more mail.
	mail := seriesKey{Name: "racksail_mail_sent_total"}
	if err := ds.metrics.Write(ctx, now.Add(-6*time.Hour), []sample{{Key: mail, Scope: store.ServerScope(), Value: 0.01}}); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if err := ds.metrics.Write(ctx, now.Add(-time.Duration(i)*time.Minute), []sample{{Key: mail, Scope: store.ServerScope(), Value: 2}}); err != nil {
			t.Fatal(err)
		}
	}

	if err := e.m.warnings.round(ctx, now); err != nil {
		t.Fatal(err)
	}
	list, err := activeWarnings(ctx, ds.db)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Warning{}
	for _, w := range list {
		got[w.ID] = w
	}
	if w, ok := got["disk_full:/"]; !ok || w.Forecast == nil || w.Forecast.Days > 4 || w.Values["capacity"] != capacity {
		t.Errorf("the disk warning = %+v (of %v)", w, list)
	}
	if w, ok := got["memory_creep:"+string(shop.ID)]; !ok || w.Scope != e.scope || w.Resource != shop.ID {
		t.Errorf("the memory warning = %+v", w)
	}
	if w, ok := got["error_spike:"+string(shop.ID)]; !ok || w.Values["errors"] != 40 {
		t.Errorf("the error spike = %+v", w)
	}
	if w, ok := got[WarnLoginAttack]; !ok || w.Values["ssh"] < 31 || !strings.Contains(w.Message, "203.0.113.9") {
		t.Errorf("the sign-in attack = %+v", w)
	}
	if _, ok := got["mail_volume"]; !ok {
		t.Errorf("the mail volume warning is missing: %v", list)
	}
	if raised := e.eventsOf(t, EventWarningRaised); len(raised) != len(list) {
		t.Errorf("%d warnings, %d raised", len(list), len(raised))
	}

	// The account's owner sees the site's warnings, not the server's.
	resp := e.api(t, e.owner()).Get("/api/v1/monitoring/warnings")
	seen := decode[WarningList](t, resp.Body.Bytes()).Warnings
	for _, w := range seen {
		if w.Scope != e.scope {
			t.Errorf("the owner sees %s", w.ID)
		}
	}
	if len(seen) != 2 {
		t.Errorf("the owner sees %d warnings", len(seen))
	}

	// Turned off in the settings, a warning clears.
	e.MustApply(t, changeset.Request{Title: "No sign-in warnings", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, SettingsSpec{Warnings: WarningSettings{Off: []string{WarnLoginAttack}}}),
	}}})
	e.Settle(t)
	if err := e.m.warnings.round(ctx, e.advance(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if list, _ := activeWarnings(ctx, ds.db); slices.ContainsFunc(list, func(w Warning) bool { return w.Kind == WarnLoginAttack }) {
		t.Errorf("the sign-in warning still holds: %+v", list)
	}
}

// Response times are kept as a histogram, from which half and 95 in 100
// answers are estimated within their bucket.
func TestResponseTimePercentiles(t *testing.T) {
	hist := make([]int64, len(durationBuckets)+1)
	for _, ms := range []float64{0.4, 0.8, 1.2, 3, 4, 7, 9, 30, 80, 600} {
		hist[durationBucket(ms)]++
	}
	if p50 := percentile(hist, 0.5); p50 > 5 {
		t.Errorf("p50 = %v, want within the first bucket of 5 ms", p50)
	}
	if p95 := percentile(hist, 0.95); p95 < 500 || p95 > 1000 {
		t.Errorf("p95 = %v, want within the bucket of 600 ms", p95)
	}
	slow := make([]int64, len(durationBuckets)+1)
	slow[len(slow)-1] = 3
	if p := percentile(slow, 0.5); p <= 5000 {
		t.Errorf("answers slower than the last bucket = %v", p)
	}
	if p := percentile(make([]int64, len(durationBuckets)+1), 0.5); p != 0 {
		t.Errorf("no answers = %v", p)
	}
}
