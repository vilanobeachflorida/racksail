package web

import (
	"context"
	"encoding/json"
	"net/netip"
	"path"
	"strconv"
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

// published returns the events of a type, oldest first.
func (e *testEnv) published(t *testing.T, typ string) []events.Event {
	t.Helper()
	list, _, err := e.Events.QueryEvents(context.Background(), events.Query{Types: []string{typ}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]events.Event, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		out = append(out, list[i])
	}
	return out
}

// reconcile reconciles a resource now, as the queue would.
func (e *testEnv) reconcile(t *testing.T, id store.ID) {
	t.Helper()
	if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
}

// A domain in a zone of the account's this server's DNS serves is
// verified on the site's first reconcile, which says so once, however
// often the site changes.
func TestDomainVerifiedOnce(t *testing.T) {
	e := newTestEnv(t)
	e.dns.AddZone("example.com", e.scope)
	s := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic}, nil)
	if len(s.Status.Domains) != 1 || !s.Status.Domains[0].Verified || s.Status.Domains[0].Method != "zone" {
		t.Fatalf("the domain: %+v", s.Status.Domains)
	}
	e.update(t, s.ID, func(spec *SiteSpec) { spec.WWW = WWWOff })
	got := e.published(t, eventDomainVerified.Name)
	if len(got) != 1 {
		t.Fatalf("%d domain_verified events", len(got))
	}
	var data DomainVerified
	if err := json.Unmarshal(got[0].Data, &data); err != nil {
		t.Fatal(err)
	}
	if data != (DomainVerified{Domain: "shop.example.com", Method: "zone"}) || got[0].Subject != s.ID {
		t.Errorf("the event says %+v about %s", data, got[0].Subject)
	}
}

// pointingChecker finds every domain pointing at the server, and verified
// by nothing else.
type pointingChecker struct{}

func (c pointingChecker) verify(ctx context.Context, domain, _ string, own []netip.Addr, ds *DomainStatus) string {
	c.point(ctx, domain, own, ds)
	return "pointing"
}

func (pointingChecker) point(_ context.Context, _ string, own []netip.Addr, ds *DomainStatus) {
	ds.Pointing, ds.Addresses = true, []string{own[0].String()}
}

func (pointingChecker) lookup(_ context.Context, records []capabilities.DNSRecord) []capabilities.DNSRecordCheck {
	return fakeChecker{}.lookup(context.Background(), records)
}

// A name below another account's domain needs its TXT record or file:
// that account's DNS may send every name below its domain here, so
// pointing here proves nothing. Names of nobody else's are verified by
// pointing here.
func TestPointingBelowAnotherAccountsDomain(t *testing.T) {
	e := newTestEnv(t)
	e.mod.checker = pointingChecker{}
	theirs := e.create(t, SiteSpec{Name: "corp", Domains: []SiteDomain{{Name: "example.net"}}, Stack: StackStatic}, nil)
	if !theirs.Status.Domains[0].Verified {
		t.Fatalf("a domain pointing here: %+v", theirs.Status.Domains)
	}
	other, _ := e.account(t)
	below := e.createIn(t, other, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.net"}, {Name: "shop.example.org"}}, Stack: StackStatic})
	ds := below.Status.Domains
	if len(ds) != 2 || ds[0].Verified || !ds[0].Pointing {
		t.Errorf("a name below another account's domain is %+v", ds)
	}
	if len(ds) == 2 && !ds[1].Verified {
		t.Errorf("a name of nobody else's is %+v", ds[1])
	}
	// The same account's own names below its domain are its own.
	mine := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.net"}}, Stack: StackStatic}, nil)
	if !mine.Status.Domains[0].Verified {
		t.Errorf("a name below the account's own domain: %+v", mine.Status.Domains)
	}
}

// downAgent answers that one unit isn't running, whatever the machine
// says, as when a service keeps failing right after it starts.
type downAgent struct {
	agent.Client
	unit string
}

func (d downAgent) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	out, err := d.Client.Call(ctx, op, input, opts)
	if err != nil || op != agent.UnitStatus.Name() {
		return out, err
	}
	var in agent.UnitStatusInput
	if json.Unmarshal(input, &in) == nil && in.Name == d.unit {
		return json.Marshal(system.UnitState{Name: in.Name, LoadState: "loaded", ActiveState: "failed", SubState: "failed"})
	}
	return out, err
}

// A site whose service doesn't stay up needs attention, and says so once
// until it runs again.
func TestSiteUnreachable(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "api", Domains: []SiteDomain{{Name: "api.example.com"}}, Stack: StackNode, AlwaysOn: true,
		Processes: []Process{{Name: "web", Command: "node server.js"}}}, nil)
	if s.Status.Phase != store.PhaseReady || s.Status.Unreachable {
		t.Fatalf("the site is %s, unreachable %v: %s", s.Status.Phase, s.Status.Unreachable, s.Status.Message)
	}
	unit := unitBase(e.slug, "api") + ".service"
	healthy := e.Runner.Agent
	e.Runner.Agent = downAgent{Client: healthy, unit: unit}
	e.reconcile(t, s.ID)
	e.reconcile(t, s.ID)
	s = e.site(t, s.ID)
	if s.Status.Phase != store.PhaseDegraded || !s.Status.Unreachable || s.Status.Code != ErrSiteDown.Code {
		t.Fatalf("a site that doesn't run is %s (%s): %s", s.Status.Phase, s.Status.Code, s.Status.Message)
	}
	if !strings.Contains(s.Status.Message, unit) {
		t.Errorf("the message doesn't name the unit: %s", s.Status.Message)
	}
	got := e.published(t, eventUnreachable.Name)
	if len(got) != 1 {
		t.Fatalf("%d unreachable events for one outage", len(got))
	}
	var data SiteDown
	if err := json.Unmarshal(got[0].Data, &data); err != nil || data.Unit != unit || data.State != "failed" {
		t.Errorf("the event says %+v (%v)", data, err)
	}
	last := s.Status.Uptime[len(s.Status.Uptime)-1]
	if last.Up == last.Total {
		t.Errorf("the uptime doesn't count the outage: %+v", last)
	}

	if got := e.published(t, eventReachable.Name); len(got) != 0 {
		t.Errorf("a site that doesn't run says it runs again: %d events", len(got))
	}

	e.Runner.Agent = healthy
	e.reconcile(t, s.ID)
	e.reconcile(t, s.ID)
	s = e.site(t, s.ID)
	if s.Status.Phase != store.PhaseReady || s.Status.Unreachable {
		t.Errorf("the site running again is %s, unreachable %v", s.Status.Phase, s.Status.Unreachable)
	}
	// It says so once, which ends the alert.
	back := e.published(t, eventReachable.Name)
	if len(back) != 1 {
		t.Fatalf("%d events for running again", len(back))
	}
	var up SiteUp
	if err := json.Unmarshal(back[0].Data, &up); err != nil || up.Unit != unit {
		t.Errorf("the event says %+v (%v)", up, err)
	}
}

// A Node line moves to a newer patch release nodejs.org offers once it
// has been out a few days, restarting the sites on it; a release out for
// less waits.
func TestNodeFollowsItsReleases(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackNode, Runtime: RuntimeRef{Version: "24"},
		Processes: []Process{{Name: "web", Command: "node server.js"}}}, nil)
	rt := e.runtimeOf(t, RuntimeNode, "24")
	pinned := rt.Status.Patch
	if pinned == "" || !rt.Status.Installed {
		t.Fatalf("Node 24 is %s at %q", rt.Status.Phase, pinned)
	}
	now := time.Now().UTC()
	tried := bumpPatch(pinned, 1)
	fresh := bumpPatch(pinned, 2)
	index, _ := json.Marshal([]map[string]any{
		{"version": "v" + fresh, "date": now.Format(time.DateOnly), "security": false},
		{"version": "v" + tried, "date": now.Add(-10 * 24 * time.Hour).Format(time.DateOnly), "security": false},
		{"version": "v" + pinned, "date": "2026-01-06", "security": false},
		{"version": "v22.1.0", "date": "2024-04-24", "security": false},
	})
	e.Machine.SetDownload(nodeIndexURL, index)

	// The first reconcile learns of the release; the one it asks for
	// installs it.
	e.reconcile(t, rt.ID)
	rt = e.runtimeOf(t, RuntimeNode, "24")
	if rt.Status.Latest != tried || rt.Status.CheckedAt == nil || rt.Status.CheckError != "" {
		t.Fatalf("Node 24 learned of %q (checked %v, %q)", rt.Status.Latest, rt.Status.CheckedAt, rt.Status.CheckError)
	}
	e.reconcile(t, rt.ID)
	rt = e.runtimeOf(t, RuntimeNode, "24")
	if rt.Status.Patch != tried {
		t.Fatalf("Node 24 runs %s, not %s", rt.Status.Patch, tried)
	}
	if !e.exists(runtimeDir(RuntimeNode, tried)) || e.exists(runtimeDir(RuntimeNode, pinned)) {
		t.Errorf("the new release isn't installed in place of the old one")
	}
	link, err := e.Machine.Backend().Files.Stat(context.Background(), runtimeDir(RuntimeNode, "24"))
	if err != nil || link.Target != tried {
		t.Errorf("Node 24 points at %q (%v)", link.Target, err)
	}
	got := e.published(t, eventRuntimeUpdated.Name)
	if len(got) != 1 {
		t.Fatalf("%d runtime updates", len(got))
	}
	var data RuntimeUpdated
	if err := json.Unmarshal(got[0].Data, &data); err != nil {
		t.Fatal(err)
	}
	if data != (RuntimeUpdated{Runtime: RuntimeNode, Version: "24", From: pinned, To: tried, Sites: 1}) {
		t.Errorf("the update says %+v", data)
	}
	// The site runs on the line's directory, which now holds the release.
	e.reconcile(t, s.ID)
	unit := e.file(t, path.Join("/etc/systemd/system", unitBase(e.slug, "app")+".service"))
	if !strings.Contains(unit, runtimeDir(RuntimeNode, "24")+"/bin/node") {
		t.Errorf("the site doesn't run Node 24's line:\n%s", unit)
	}
}

// The sites on a line that moved to a newer patch release are reconciled
// once the line's status says so, through the queue, and say which
// release they run on now.
func TestSitesFollowTheirRuntimesRelease(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackNode, Runtime: RuntimeRef{Version: "24"},
		Processes: []Process{{Name: "web", Command: "node server.js"}}}, nil)
	pinned := e.runtimeOf(t, RuntimeNode, "24").Status.Patch
	tried := bumpPatch(pinned, 1)
	index, _ := json.Marshal([]map[string]any{
		{"version": "v" + tried, "date": time.Now().Add(-10 * 24 * time.Hour).Format(time.DateOnly), "security": false},
		{"version": "v" + pinned, "date": "2026-01-06", "security": false},
	})
	e.Machine.SetDownload(nodeIndexURL, index)

	// The queue's first pass has the line learn of the release, and the
	// reconcile that asks for installs it.
	run, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(run, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		rt := e.site(t, s.ID).Status.Runtime
		if rt != nil && rt.Patch == tried {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the site still says it runs on %+v; Node 24 is at %s", rt, e.runtimeOf(t, RuntimeNode, "24").Status.Patch)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// bumpPatch makes a patch release some numbers after another.
func bumpPatch(v string, n int) string {
	parts := strings.Split(v, ".")
	last, _ := strconv.Atoi(parts[2])
	parts[2] = strconv.Itoa(last + n)
	return strings.Join(parts, ".")
}

// Security releases are taken at once; others wait for the cooldown.
func TestEligiblePatch(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	releases := []NodeRelease{
		{Version: "24.23.0", Date: "2026-10-19"},
		{Version: "24.22.9", Date: "2026-10-18", Security: true},
		{Version: "24.22.8", Date: "2026-10-01"},
		{Version: "24.22.10", Date: "2026-10-15"},
	}
	if got := eligiblePatch(releases, now); got != "24.22.10" {
		t.Errorf("eligible: %q", got)
	}
	if got := eligiblePatch(releases[:2], now); got != "24.22.9" {
		t.Errorf("a security release waits: %q", got)
	}
	if got := eligiblePatch(releases[:1], now); got != "" {
		t.Errorf("a release out today was taken: %q", got)
	}
	parsed, err := parseNodeIndex([]byte(`[{"version":"v26.0.0","date":"2026-04-21"},{"version":"v24.2.0","date":"2025-05-08","security":true},{"version":"v24.10.1","date":"2025-10-20"},{"version":"v240.1.0","date":"2025-10-20"}]`), "24")
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 2 || parsed[0].Version != "24.10.1" || parsed[1].Version != "24.2.0" || !parsed[1].Security {
		t.Errorf("parsed %+v", parsed)
	}
	if _, err := parseNodeIndex([]byte("<html>"), "24"); err == nil {
		t.Error("a page that isn't the list was read")
	}
}

// Changing PHP's settings rewrites its php.ini and reloads PHP-FPM, which
// keeps answering meanwhile, rather than restarting it.
func TestPHPSettingsReload(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}}, nil)
	ini := path.Join(configDirOf(s.ID), "php.ini")
	if !strings.Contains(e.file(t, ini), "memory_limit = 256M") {
		t.Fatalf("php.ini:\n%s", e.file(t, ini))
	}
	php := unitBase(e.slug, "blog") + ".service"
	// A request has woken the site.
	if err := e.Machine.Backend().Units.Start(context.Background(), php); err != nil {
		t.Fatal(err)
	}
	e.Machine.ResetCalls()
	e.update(t, s.ID, func(spec *SiteSpec) {
		spec.PHP.MemoryLimitMB = 512
		spec.PHP.INI = "max_input_time = 120"
	})
	written := e.file(t, ini)
	for _, want := range []string{"memory_limit = 512M", "max_input_time = 120"} {
		if !strings.Contains(written, want) {
			t.Errorf("php.ini has no %q:\n%s", want, written)
		}
	}
	var reloaded, restarted bool
	for _, c := range e.Machine.Calls() {
		if c.Area == "units" && c.Target == php {
			reloaded = reloaded || c.Op == "reload"
			restarted = restarted || c.Op == "restart"
		}
	}
	if !reloaded || restarted {
		t.Errorf("PHP-FPM was reloaded %v and restarted %v", reloaded, restarted)
	}
}

// createIn makes a site in another account and returns it once reconciled.
func (e *testEnv) createIn(t *testing.T, scope store.Scope, spec SiteSpec) *store.Object[SiteSpec, SiteStatus] {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Create " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Site.Name(), Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	return e.site(t, cs.Changes[0].ID)
}
