package monitoring

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestPendingSecurityUpdates(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	e.Machine.OfferSecurityUpgrade("sudo", "1.9.16p2-3+deb13u1")
	e.Machine.OfferUpgrade("linux-image-amd64", "6.12.57-1")

	res, err := PendingUpdates.Call(ctx, e.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Packages) != 2 {
		t.Fatalf("pending = %+v", res.Packages)
	}
	sudo := res.Packages[slices.IndexFunc(res.Packages, func(p PendingUpdate) bool { return p.Name == "sudo" })]
	if !sudo.Security || sudo.Installed == "" || sudo.Candidate != "1.9.16p2-3+deb13u1" || !strings.Contains(sudo.Origin, "Security") {
		t.Errorf("sudo = %+v", sudo)
	}
	if kernel := res.Packages[slices.IndexFunc(res.Packages, func(p PendingUpdate) bool { return p.Name == "linux-image-amd64" })]; kernel.Security {
		t.Errorf("the kernel came from the security archive: %+v", kernel)
	}

	ds, _ := e.m.store(ctx)
	if err := e.m.security.checkUpdates(ctx, ds, e.clock()); err != nil {
		t.Fatal(err)
	}
	found := e.eventsOf(t, EventUpdatesFound)
	if len(found) != 1 || !strings.Contains(found[0].Message, "sudo") {
		t.Fatalf("updates found = %+v", found)
	}
	// The same updates aren't news the second time.
	if err := e.m.security.checkUpdates(ctx, ds, e.advance(updatesEvery)); err != nil {
		t.Fatal(err)
	}
	if got := e.eventsOf(t, EventUpdatesFound); len(got) != 1 {
		t.Errorf("updates found twice: %+v", got)
	}

	items, err := e.m.inboxItems(ctx, inbox.Query{Now: e.clock()})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Code != "security_updates" || items[0].Params["packages"] != "sudo" || items[0].Access.Permission != PermServerRead {
		t.Errorf("inbox = %+v", items)
	}

	rule := e.rule(t, AlertRuleSpec{Name: "Security updates", Condition: AlertCondition{Type: CondSecurity, Security: "updates"}})
	e.minutes(t, 1)
	if st := e.ruleStatus(t, rule); !st.Firing || !strings.Contains(st.Detail, "sudo") {
		t.Errorf("the security rule = %+v", st)
	}

	// The security view is the server's.
	if resp := e.api(t, e.owner()).Get("/api/v1/monitoring/security"); resp.Code != http.StatusForbidden {
		t.Errorf("the owner's security view = %d %s", resp.Code, resp.Body)
	}
	resp := e.api(t, e.Admin).Get("/api/v1/monitoring/security")
	report := decode[SecurityReport](t, resp.Body.Bytes())
	if resp.Code != http.StatusOK || len(report.Updates) != 2 || !report.Updates[0].Security || report.UpdatesChecked == nil {
		t.Errorf("security = %d %s", resp.Code, resp.Body)
	}
	// Checking now makes network calls, so it needs the module running.
	if resp := e.api(t, e.Admin).Post("/api/v1/monitoring/security/check"); resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), string(ErrModuleOff.Code)) {
		t.Errorf("checking while the module doesn't run = %d %s", resp.Code, resp.Body)
	}
}

// Updates that were waiting may be in after a restart, such as the kernel of
// a server that starts a new image, so the panel looks again once it starts
// rather than hours later.
func TestUpdatesAreListedAfterAStart(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	e.Machine.OfferSecurityUpgrade("sudo", "1.9.16p2-3+deb13u1")
	waiting := func() int {
		t.Helper()
		ds, err := e.m.store(ctx)
		if err != nil {
			t.Fatal(err)
		}
		list, err := listUpdates(ctx, ds.db)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	e.m.security.due(ctx, e.clock())
	if n := waiting(); n != 1 {
		t.Fatalf("%d updates are waiting", n)
	}
	if err := e.Machine.Backend().Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	e.m.security.due(ctx, e.advance(time.Minute))
	if n := waiting(); n != 1 {
		t.Errorf("a minute later the updates were listed again: %d", n)
	}
	e.m.security = newSecurityWatch(e.m)
	e.m.security.due(ctx, e.advance(time.Minute))
	if n := waiting(); n != 0 {
		t.Errorf("after a start, %d updates that are in still wait", n)
	}
}

// runtimeSpecs and runtimeKind stand in for the web module's runtimes.
type testRuntimeSpec struct {
	Name    string `json:"name" doc:"The runtime"`
	Version string `json:"version" doc:"Its line"`
	Build   string `json:"build,omitempty" doc:"A custom build"`
	Ref     string `json:"ref,omitempty" doc:"What identifies it"`
}

type testRuntimeStatus struct {
	store.Status
	Patch     string   `json:"patch,omitempty" doc:"The patch release installed"`
	Packages  []string `json:"packages,omitempty" doc:"Its Debian packages"`
	Installed bool     `json:"installed,omitempty" doc:"Whether it is installed"`
}

var testRuntimeKind = store.Define[testRuntimeSpec, testRuntimeStatus](store.KindInfo{
	Name: runtimeKind, Prefix: "trt", Scope: store.ScopeServer, Title: "Runtime", Plural: "runtimes", Description: "A runtime the tests install.",
})

// runtime puts an installed runtime in the store.
func (e *testEnv) runtime(t *testing.T, spec testRuntimeSpec, st testRuntimeStatus) {
	t.Helper()
	ctx := context.Background()
	id := store.NewID("trt")
	raw, _ := json.Marshal(spec)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: runtimeKind, Scope: store.ServerScope()}, Spec: raw})
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetStatus(ctx, e.Store, id, st); err != nil {
		t.Fatal(err)
	}
}

// fakeOSV answers as osv.dev does about a PHP release with one advisory.
type fakeOSV struct {
	mu      sync.Mutex
	queries []osvQuery
}

func (f *fakeOSV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/querybatch":
		var body struct {
			Queries []osvQuery `json:"queries"`
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.queries = append(f.queries, body.Queries...)
		f.mu.Unlock()
		results := make([]map[string]any, len(body.Queries))
		for i, q := range body.Queries {
			results[i] = map[string]any{}
			if q.Package.Name == "php" && q.Version == "8.4.13" {
				results[i] = map[string]any{"vulns": []map[string]string{{"id": "BIT-php-2026-1111"}}}
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/vulns/BIT-php-2026-1111":
		w.Write([]byte(`{"id":"BIT-php-2026-1111","summary":"Memory corruption in the URL parser.","aliases":["CVE-2026-1111"],
			"affected":[{"package":{"name":"php","ecosystem":"Bitnami"},"ranges":[{"events":[{"introduced":"8.4.0"},{"fixed":"8.4.14"}]},{"events":[{"introduced":"8.3.0"},{"fixed":"8.3.27"}]}],
			"database_specific":{"severity":"HIGH"}}]}`))
	default:
		http.NotFound(w, r)
	}
}

func TestVulnerabilitiesInRuntimes(t *testing.T) {
	e := newTestEnvWith(t, testRuntimeKind)
	ctx := context.Background()
	osv := &fakeOSV{}
	srv := httptest.NewServer(osv)
	defer srv.Close()
	e.m.osvURL, e.m.client = srv.URL, srv.Client()
	e.runtime(t, testRuntimeSpec{Name: "php", Version: "8.4", Ref: "php/8.4"}, testRuntimeStatus{Patch: "8.4.13", Installed: true})
	e.runtime(t, testRuntimeSpec{Name: "node", Version: "24", Ref: "node/24"}, testRuntimeStatus{Patch: "24.10.0", Installed: true})
	e.runtime(t, testRuntimeSpec{Name: "php", Version: "8.3", Build: strings.Repeat("ab", 16), Ref: "php/build-abab"}, testRuntimeStatus{Installed: true})
	e.runtime(t, testRuntimeSpec{Name: "bun", Version: "1.3", Ref: "bun/1.3"}, testRuntimeStatus{Patch: "1.3.1", Installed: true})

	ds, _ := e.m.store(ctx)
	if err := e.m.security.checkVulnerabilities(ctx, ds, e.clock()); err != nil {
		t.Fatal(err)
	}
	if len(osv.queries) != 2 {
		t.Errorf("osv.dev was asked about %+v", osv.queries)
	}
	vulns, err := listVulnerabilities(ctx, ds.db)
	if err != nil {
		t.Fatal(err)
	}
	if len(vulns) != 1 || vulns[0].Runtime != "php/8.4" || vulns[0].Fixed != "8.4.14" || vulns[0].Severity != "HIGH" || vulns[0].Aliases[0] != "CVE-2026-1111" {
		t.Fatalf("vulnerabilities = %+v", vulns)
	}
	if got := e.eventsOf(t, EventVulnerability); len(got) != 1 || got[0].Severity != events.SeverityNotice {
		t.Errorf("vulnerability events = %+v", got)
	}
	items, _ := e.m.inboxItems(ctx, inbox.Query{Now: e.clock()})
	if len(items) != 1 || items[0].Code != "runtime_vulnerabilities" || items[0].Params["fixed"] != "8.4.14" || items[0].Severity != events.SeverityWarning {
		t.Errorf("inbox = %+v", items)
	}

	report, err := e.m.securityReport(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, r := range report.Runtimes {
		reasons[r.Ref] = r.Reason
	}
	if reasons["php/8.4"] != "" || reasons["php/build-abab"] == "" || reasons["bun/1.3"] == "" {
		t.Errorf("runtimes = %+v", report.Runtimes)
	}

	// What osv.dev said stands while it can't be asked.
	srv.Close()
	if err := e.m.security.checkVulnerabilities(ctx, ds, e.advance(vulnsEvery)); err == nil {
		t.Error("asking a server that is gone worked")
	}
	if vulns, _ := listVulnerabilities(ctx, ds.db); len(vulns) != 1 {
		t.Errorf("after a failed check = %+v", vulns)
	}
}

// running marks the module's background work as running without starting
// it, so what needs it can be called while the tests drive the work.
func (e *testEnv) running(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	close(done)
	e.m.mu.Lock()
	e.m.stop, e.m.done = func() {}, done
	e.m.mu.Unlock()
}

// Checking now keeps to the settings' security switches, as the schedule
// does: osv.dev isn't asked when the settings say not to ask it.
func TestCheckNowKeepsToTheSecuritySwitches(t *testing.T) {
	e := newTestEnvWith(t, testRuntimeKind)
	ctx := context.Background()
	osv := &fakeOSV{}
	srv := httptest.NewServer(osv)
	defer srv.Close()
	e.m.osvURL, e.m.client = srv.URL, srv.Client()
	e.runtime(t, testRuntimeSpec{Name: "php", Version: "8.4", Ref: "php/8.4"}, testRuntimeStatus{Patch: "8.4.13", Installed: true})
	e.Machine.OfferSecurityUpgrade("sudo", "1.9.16p2-3+deb13u1")
	e.running(t)

	cs := e.MustApply(t, changeset.Request{Title: "Ask nobody about security", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, SettingsSpec{Security: SecuritySettings{NoUpdates: true, NoVulnerabilities: true}}),
	}}})
	id := cs.Changes[0].ID

	resp := e.api(t, e.Admin).Post("/api/v1/monitoring/security/check")
	got := decode[SecurityCheck](t, resp.Body.Bytes())
	if resp.Code != http.StatusAccepted || !got.UpdatesOff || !got.VulnerabilitiesOff || got.Updates != 0 || got.Vulnerabilities != 0 {
		t.Fatalf("checking with both checks off = %d %s", resp.Code, resp.Body)
	}
	osv.mu.Lock()
	asked := len(osv.queries)
	osv.mu.Unlock()
	if asked != 0 {
		t.Errorf("osv.dev was asked %d times although the settings say not to", asked)
	}
	ds, _ := e.m.store(ctx)
	if _, ok := cursorTime(ctx, ds.db, "security.updates"); ok {
		t.Error("updates were listed although the settings say not to")
	}
	report := decode[SecurityReport](t, e.api(t, e.Admin).Get("/api/v1/monitoring/security").Body.Bytes())
	if !report.UpdatesOff || !report.VulnerabilitiesOff {
		t.Errorf("the report doesn't say the checks are off: %+v", report)
	}

	// With osv.dev off only, the updates are looked for.
	e.MustApply(t, changeset.Request{Title: "Look for updates", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Settings.Name(), ID: id,
		Spec: modulestest.JSON(t, SettingsSpec{Security: SecuritySettings{NoVulnerabilities: true}}),
	}}})
	resp = e.api(t, e.Admin).Post("/api/v1/monitoring/security/check")
	got = decode[SecurityCheck](t, resp.Body.Bytes())
	if resp.Code != http.StatusAccepted || got.UpdatesOff || !got.VulnerabilitiesOff || got.SecurityUpdates != 1 {
		t.Fatalf("checking with osv.dev off = %d %s", resp.Code, resp.Body)
	}
	osv.mu.Lock()
	asked = len(osv.queries)
	osv.mu.Unlock()
	if asked != 0 {
		t.Errorf("osv.dev was asked %d times although the settings say not to", asked)
	}

	// With both on, osv.dev is asked too.
	e.MustApply(t, changeset.Request{Title: "Ask osv.dev", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Settings.Name(), ID: id, Spec: modulestest.JSON(t, SettingsSpec{}),
	}}})
	resp = e.api(t, e.Admin).Post("/api/v1/monitoring/security/check")
	got = decode[SecurityCheck](t, resp.Body.Bytes())
	if resp.Code != http.StatusAccepted || got.UpdatesOff || got.VulnerabilitiesOff || got.Vulnerabilities != 1 {
		t.Fatalf("checking with both checks on = %d %s", resp.Code, resp.Body)
	}
}

func TestVersions(t *testing.T) {
	for _, c := range []struct{ a, b string }{{"8.4.13", "8.4.14"}, {"8.4.9", "8.4.10"}, {"1.2", "1.2.1"}} {
		if compareVersions(c.a, c.b) >= 0 || compareVersions(c.b, c.a) <= 0 {
			t.Errorf("%s < %s", c.a, c.b)
		}
	}
	for v, want := range map[string]string{"8.4.13-1+0~20251001.31+debian13~1": "8.4.13", "1:2.39.5-0+deb13u1": "2.39.5", "3.3.8": "3.3.8"} {
		if got := upstreamVersion(v); got != want {
			t.Errorf("upstreamVersion(%s) = %s", v, got)
		}
	}
	for origin, want := range map[string]bool{
		"Debian-Security:13/stable-security":                     true,
		"Debian:13.1/stable, Debian-Security:13/stable-security": true,
		"Debian:13/trixie-security":                              true,
		"Debian:13.1/stable":                                     false,
		"packages.sury.org":                                      false,
		// Third-party repositories with security in their names.
		"security.example.com":           false,
		"Wazuh Security:stable":          false,
		"Example:1.0/trixie-security":    false,
		"Acme:security-tools":            false,
		"Debian:13.1/stable-securityish": false,
		"":                               false,
	} {
		if securityArchive(origin) != want {
			t.Errorf("securityArchive(%s) != %v", origin, want)
		}
	}
}
