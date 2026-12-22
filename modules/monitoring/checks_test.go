package monitoring

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// check makes a check and returns its ID.
func (e *testEnv) check(t *testing.T, scope store.Scope, spec CheckSpec) store.ID {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Add " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Check.Name(), Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	return cs.Changes[0].ID
}

func (e *testEnv) checkStatus(t *testing.T, id store.ID) CheckStatus {
	t.Helper()
	obj, err := Check.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj.Status
}

// runChecks runs the checks that are due a minute from now.
func (e *testEnv) runChecks(t *testing.T) {
	t.Helper()
	e.m.checks.tick(context.Background(), e.advance(time.Minute), false)
}

func TestChecksGoDownAndComeBack(t *testing.T) {
	e := newTestEnv(t)
	var failing atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing.Load() {
			http.Error(w, "down for a bit", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("<h1>Checkout</h1>"))
	}))
	defer srv.Close()
	id := e.check(t, store.ServerScope(), CheckSpec{Name: "Checkout", Type: CheckHTTP, Target: srv.URL + "/checkout", Contains: "Checkout", Failures: 2})
	if st := e.checkStatus(t, id); st.State != StateUnknown {
		t.Fatalf("a new check is %q", st.State)
	}
	e.runChecks(t)
	if st := e.checkStatus(t, id); st.State != StateUp || st.LastRun == nil {
		t.Fatalf("a passing check = %+v", st)
	}

	// One failure isn't down; two in a row are.
	failing.Store(true)
	e.runChecks(t)
	if st, _ := e.m.checks.stateOf(string(id)); st.State != StateUp || st.Failures != 1 {
		t.Fatalf("after one failure = %+v", st)
	}
	e.runChecks(t)
	st := e.checkStatus(t, id)
	if st.State != StateDown || !strings.Contains(st.LastError, "503") || st.LastProblem != ProblemStatus || st.LastDetail != "503" {
		t.Fatalf("after two failures = %+v", st)
	}
	if got := e.eventsOf(t, EventCheckDown); len(got) != 1 || got[0].Subject != id {
		t.Fatalf("down events = %+v", got)
	}
	failing.Store(false)
	e.runChecks(t)
	if st := e.checkStatus(t, id); st.State != StateUp || st.Uptime.Day == nil {
		t.Errorf("after passing again = %+v", st)
	}
	if got := e.eventsOf(t, EventCheckUp); len(got) != 1 {
		t.Errorf("up events = %+v", got)
	}

	// Running it now answers what it found.
	cs := e.MustApply(t, changeset.Request{Title: "Run", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Check.Name(), ID: id, Action: ActionRun}}})
	if !strings.Contains(string(cs.Changes[0].Output), `"up":true`) {
		t.Errorf("run = %s", cs.Changes[0].Output)
	}

	// Paused, it doesn't run.
	obj, _ := Check.Get(context.Background(), e.Store, id)
	spec := obj.Spec
	spec.Paused = true
	e.MustApply(t, changeset.Request{Title: "Pause", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Check.Name(), ID: id, Spec: modulestest.JSON(t, spec)}}})
	if st := e.checkStatus(t, id); st.State != StatePaused {
		t.Errorf("a paused check is %q", st.State)
	}
}

// A service's check that was down when the panel stopped says the service
// works again once it passes after the panel started again. The module's
// tables keep it for that only while it is down, written when it goes down
// and comes back, not on the rounds in between.
func TestAServiceDownBeforeARestartComesBack(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	unit := "racksail-ai-llama.socket"
	e.startUnit(t, unit)
	e.targets.SetTargets(capabilities.MonitoringTarget{
		Name: "Local model service", Scope: store.ServerScope(), Units: []string{unit},
		Checks: []reconcile.HealthCheck{{Name: "socket", Type: reconcile.CheckUnit, Target: unit}},
	})
	e.minutes(t, 1)
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kept := func() map[string]time.Time {
		t.Helper()
		down, err := downChecks(ctx, ds.db)
		if err != nil {
			t.Fatal(err)
		}
		return down
	}
	rounds := func(n int) {
		t.Helper()
		for range n {
			e.advance(time.Minute)
			e.m.checks.tick(ctx, e.clock(), false)
		}
	}
	rounds(1)
	if got := kept(); len(got) != 0 {
		t.Fatalf("a service that works is kept as down: %v", got)
	}
	e.stopUnit(t, unit)
	rounds(2)
	if got := e.eventsOf(t, EventServiceDown); len(got) != 1 {
		t.Fatalf("down events = %+v", got)
	}
	down := kept()
	if len(down) != 1 {
		t.Fatalf("kept as down = %v", down)
	}

	// The rounds while it stays down write nothing: what is taken out of
	// the tables behind the checker's back stays out.
	if _, err := ds.db.Exec(ctx, `DELETE FROM monitoring_down`); err != nil {
		t.Fatal(err)
	}
	rounds(3)
	if got := kept(); len(got) != 0 {
		t.Fatalf("the rounds in between wrote %v", got)
	}
	for id, since := range down {
		if _, err := ds.db.Exec(ctx, `INSERT INTO monitoring_down (id, since) VALUES (?, ?)`, id, store.FormatTime(since)); err != nil {
			t.Fatal(err)
		}
	}

	// The panel restarts while the service is down, and it works again
	// after.
	e.m.checks = newChecker(e.m)
	e.startUnit(t, unit)
	rounds(1)
	up := e.eventsOf(t, EventServiceUp)
	if len(up) != 1 || !strings.Contains(string(up[0].Data), `"check":"socket"`) || up[0].Message != "Local model service works again." {
		t.Fatalf("up events after the restart = %+v", up)
	}
	if got := kept(); len(got) != 0 {
		t.Errorf("still kept as down once it works = %v", got)
	}
	// Restarted again, a service that works says nothing.
	e.m.checks = newChecker(e.m)
	rounds(2)
	if got := e.eventsOf(t, EventServiceUp); len(got) != 1 {
		t.Errorf("up events after another restart = %+v", got)
	}
}

func TestProbes(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new", http.StatusMovedPermanently)
	}))
	defer tls.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))

	cases := []struct {
		name    string
		p       probe
		up      bool
		problem string
		want    string
		// hidden is what an account's check mustn't learn.
		hidden string
	}{
		{"a redirect expected", probe{Type: CheckHTTP, Target: tls.URL + "/old", Expect: "301"}, false, ProblemUntrusted, "certificate", ""},
		{"a closed port", probe{Type: CheckTCP, Target: addr}, false, ProblemRefused, "refused", ""},
		{"a unit that runs", probe{Type: CheckUnit, Target: "systemd-journald.service"}, true, "", "active", ""},
		{"a unit that doesn't", probe{Type: CheckUnit, Target: "nothing.service", Expect: "active"}, false, ProblemUnitState, "not active", ""},
		{"an address that isn't public", probe{Type: CheckTCP, Target: "127.0.0.1:22", Public: true}, false, ProblemNotPublic, "isn't public", "127.0.0.1"},
		{"a name that leads to an address that isn't public", probe{Type: CheckHTTP, Target: "http://localhost:" + port + "/", Public: true}, false,
			ProblemNotPublic, "isn't public", "127.0.0.1"},
		{"the server's own name", probe{Type: CheckDNS, Target: "localhost"}, true, "", "127.0.0.1", ""},
		{"a name an account may not learn", probe{Type: CheckDNS, Target: "localhost", Public: true}, false, ProblemNoPublic, "no public address", "127.0.0.1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.p.Timeout = 2 * time.Second
			res := e.m.runProbe(ctx, c.p)
			if res.Up != c.up || res.Problem != c.problem || !strings.Contains(res.Error+res.Detail, c.want) {
				t.Errorf("%+v", res)
			}
			if c.hidden != "" && strings.Contains(res.Error+res.Detail, c.hidden) {
				t.Errorf("an account's check learned %s: %+v", c.hidden, res)
			}
		})
	}
	// The certificate of a TLS check is described.
	host := strings.TrimPrefix(tls.URL, "https://")
	res := e.m.runProbe(ctx, probe{Type: CheckTLS, Target: host, Timeout: 2 * time.Second, CertDays: 7})
	if res.Up || res.Certificate != nil {
		// The test server's certificate isn't trusted, so the handshake
		// fails before there is one to describe.
		t.Errorf("an untrusted certificate = %+v", res)
	}
}

func TestChecksAreValidated(t *testing.T) {
	e := newTestEnv(t)
	cases := []struct {
		name  string
		scope store.Scope
		spec  CheckSpec
		field string
	}{
		{"an account's check of the server itself", e.scope, CheckSpec{Name: "x", Type: CheckHTTP, Target: "http://127.0.0.1:8443/"}, "spec.target"},
		{"an account's check of a private network", e.scope, CheckSpec{Name: "x", Type: CheckTCP, Target: "10.0.0.5:3306"}, "spec.target"},
		{"an account's unit check", e.scope, CheckSpec{Name: "x", Type: CheckUnit, Target: "ssh.service"}, "spec.type"},
		{"not a URL", store.ServerScope(), CheckSpec{Name: "x", Type: CheckHTTP, Target: "example.com"}, "spec.target"},
		{"a password in the URL", store.ServerScope(), CheckSpec{Name: "x", Type: CheckHTTP, Target: "https://jo:secret@example.com/"}, "spec.target"},
		{"no port", store.ServerScope(), CheckSpec{Name: "x", Type: CheckTCP, Target: "example.com"}, "spec.target"},
		{"a status that isn't one", store.ServerScope(), CheckSpec{Name: "x", Type: CheckHTTP, Target: "https://example.com/", Expect: "ok"}, "spec.expect"},
		{"text a port can't have", store.ServerScope(), CheckSpec{Name: "x", Type: CheckTCP, Target: "example.com:25", Contains: "220"}, "spec.contains"},
		{"too often", store.ServerScope(), CheckSpec{Name: "x", Type: CheckDNS, Target: "example.com", IntervalSeconds: 5}, "spec.intervalSeconds"},
		{"a unit that isn't one", store.ServerScope(), CheckSpec{Name: "x", Type: CheckUnit, Target: "../../etc/passwd"}, "spec.target"},
		{"an account's check expecting a private address", e.scope, CheckSpec{Name: "x", Type: CheckDNS, Target: "db.example.com", Expect: "10.0.0.5"}, "spec.expect"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := e.Submit(t, changeset.Request{Title: c.name, DryRun: true, Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: Check.Name(), Scope: c.scope, Spec: modulestest.JSON(t, c.spec),
			}}})
			if !slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return f.Path == c.field || strings.HasSuffix(f.Path, "."+c.field) }) {
				t.Errorf("%v %+v", err, i18n.From(err).Fields)
			}
		})
	}
	if _, err := e.Submit(t, changeset.Request{Title: "public", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Check.Name(), Scope: e.scope, Spec: modulestest.JSON(t, CheckSpec{Name: "Shop", Type: CheckHTTP, Target: "https://shop.example.com/"}),
	}}}); err != nil {
		t.Errorf("an account's check of a public site = %v", err)
	}
}
