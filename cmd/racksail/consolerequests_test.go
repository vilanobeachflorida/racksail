package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/cli"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/packaging/motd"
)

func TestThePanelAnswersTheConsole(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	// The installer's admin may have only SSH keys, so the console's link
	// is how they first sign in to the panel, though they hold more than
	// an admin's role: viewing the panel as customers.
	answers := filepath.Join(dir, "installer-admin.json")
	raw, _ := json.Marshal(identity.InstallerAccount{Username: "root2", SSHKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7 admin@laptop"}})
	if err := os.WriteFile(answers, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := d.core.identity.Bootstrap(ctx, answers); err != nil || code != "" {
		t.Fatalf("bootstrap = %q, %v", code, err)
	}
	if resp := d.core.answerConsole(ctx, installer.ConsoleRequest{Action: installer.RequestReset, By: "sam", Username: "root2"}); resp.Error != "" || resp.Link == "" {
		t.Fatalf("the installer's admin = %+v", resp)
	}
	id := store.NewID(identity.PrefixUser)
	spec, _ := json.Marshal(identity.UserSpec{Username: "ada", Name: "Ada", Email: "ada@example.com"})
	if err := d.core.services.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: identity.UserKind.Name(), Scope: store.ServerScope()}, Spec: spec})
	}); err != nil {
		t.Fatal(err)
	}
	resp := d.core.answerConsole(ctx, installer.ConsoleRequest{Action: installer.RequestReset, By: "sam", Username: "ada"})
	if resp.Error != "" || resp.Link == "" || resp.ExpiresAt.IsZero() {
		t.Fatalf("reset = %+v", resp)
	}
	if resp := d.core.answerConsole(ctx, installer.ConsoleRequest{Action: installer.RequestReset, By: "sam", Username: "nobody"}); !strings.Contains(resp.Error, "no user nobody") {
		t.Errorf("unknown user = %+v", resp)
	}
	if resp := d.core.answerConsole(ctx, installer.ConsoleRequest{Action: installer.RequestAudit, By: "sam", What: "console.shell", Summary: "Opened a shell from the console", Outcome: "success"}); resp.Error != "" {
		t.Errorf("audit = %+v", resp)
	}
	var status panelStatus
	resp = d.core.answerConsole(ctx, installer.ConsoleRequest{Action: installer.RequestStatus, By: "sam"})
	if err := json.Unmarshal(resp.Status, &status); err != nil || resp.Error != "" {
		t.Fatalf("status = %+v, %v", resp, err)
	}
	if status.Version == nil || status.Version.Version != updates.Build().Version || !slices.ContainsFunc(status.Health.Checks, func(c api.Check) bool { return c.Name == "agent" && c.Status == "ok" }) {
		t.Errorf("status = %s", resp.Status)
	}
	if resp := d.core.answerConsole(ctx, installer.ConsoleRequest{Action: "format-disks", By: "sam"}); resp.Error == "" {
		t.Error("an unknown request was answered")
	}
	if a := consoleActor("sam"); a.Name != "console:sam" {
		t.Errorf("actor = %+v", a)
	}
}

// A panel tells strangers only whether it works. Root on its own server
// needs no token to learn the rest, which the panel answers the way it
// answers the server's console.
func TestRootLearnsHowItsOwnPanelIs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"status":"degraded","checks":[]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"status":401,"code":"core.unauthenticated","detail":"Sign in to continue."}`))
	}))
	defer panel.Close()
	reqs := installer.Requests{Dir: filepath.Join(shortTemp(t), installer.RequestsDir), Owner: func(string) error { return nil }, Poll: 5 * time.Millisecond, Stats: &installer.RequestStats{}}
	go reqs.Serve(ctx, func(_ context.Context, req installer.ConsoleRequest) installer.ConsoleResponse {
		if req.Action != installer.RequestStatus || req.By == "" {
			return installer.ConsoleResponse{Error: "not that"}
		}
		return installer.ConsoleResponse{Status: json.RawMessage(`{"health":{"status":"degraded","checks":[{"name":"network.firewall","status":"failing"}]},"version":{"version":"1.2.3","channel":"stable"}}`)}
	})
	for deadline := time.Now().Add(5 * time.Second); !reqs.Stats.State().Serving; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("nothing serves the requests")
		}
	}
	c, err := cli.NewClient(panel.URL, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	here := func() (installer.Requests, error) { return reqs, nil }
	nowhere := func() (installer.Requests, error) {
		return installer.Requests{Dir: filepath.Join(t.TempDir(), "none")}, nil
	}

	// Another panel's address says nothing about this server's own.
	st, err := readStatus(ctx, c, here)
	if err != nil || st.Version != nil || st.Health.Status != "degraded" || len(st.Health.Checks) != 0 {
		t.Errorf("another server's panel = %+v, %v", st, err)
	}
	c.Local = true
	st, err = readStatus(ctx, c, here)
	if err != nil || st.Version == nil || st.Version.Version != "1.2.3" || len(st.Health.Checks) != 1 || st.Health.Checks[0].Name != "network.firewall" {
		t.Errorf("root asks its own panel: %+v, %v", st, err)
	}
	// Someone who may not leave it requests hears what strangers do.
	st, err = readStatus(ctx, c, nowhere)
	if err != nil || st.Version != nil || st.Health.Status != "degraded" {
		t.Errorf("someone else asks: %+v, %v", st, err)
	}
}

// The panel answers the console again after serving stopped on an error,
// as when its directory can't be made, trying again a little later each
// time, and stops when its context ends.
func TestThePanelKeepsAnsweringTheConsole(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	blocked := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stats := &installer.RequestStats{}
	reqs := installer.Requests{Dir: filepath.Join(blocked, installer.RequestsDir), Owner: func(string) error { return nil }, Poll: 5 * time.Millisecond, Stats: stats}
	answer := func(context.Context, installer.ConsoleRequest) installer.ConsoleResponse {
		return installer.ConsoleResponse{Link: "/sign-in/reset#abc"}
	}
	done := make(chan struct{})
	go func() {
		serveRetrying(ctx, reqs, answer, slog.New(slog.DiscardHandler), 20*time.Millisecond)
		close(done)
	}()
	until := func(what string, ok func(installer.RequestState) bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !ok(stats.State()) {
			if time.Now().After(deadline) {
				t.Fatalf("waiting for %s: %+v", what, stats.State())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	until("serving to stop twice", func(st installer.RequestState) bool { return st.Stopped >= 2 })
	if err := stats.Check(ctx); err == nil {
		t.Error("the check passes while nothing answers the console")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	until("serving to start again", func(st installer.RequestState) bool { return st.Serving })
	resp, err := reqs.Ask(ctx, installer.ConsoleRequest{Action: installer.RequestReset, By: "sam", Username: "ada"})
	if err != nil || resp.Link == "" {
		t.Fatalf("asking once it serves again = %+v, %v", resp, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("serving didn't stop with its context")
	}
}

// The health report has the console's checks: the one for its requests
// once the panel answers them, as only the panel on a server does, and the
// one for the first console, which passes on a server without one. The
// metrics say how answering goes.
func TestTheConsoleHasItsHealthChecksAndMetrics(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	checks := map[string]api.HealthCheck{}
	for _, hc := range d.core.health {
		checks[hc.Name] = hc
	}
	requests, console := checks["console_requests"], checks["console"]
	if requests.Check == nil || console.Check == nil {
		t.Fatalf("the health report has no console checks: %v", slices.Collect(maps.Keys(checks)))
	}
	if requests.Active() {
		t.Error("the console requests' check applies before the panel answers them")
	}
	if err := console.Check(ctx); err != nil {
		t.Errorf("a server without a first console: %v", err)
	}
	d.core.serveConsoleRequests(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for !requests.Active() || requests.Check(ctx) != nil {
		if time.Now().After(deadline) {
			t.Fatalf("the console requests' check once the panel answers them: %v", requests.Check(ctx))
		}
		time.Sleep(5 * time.Millisecond)
	}
	metrics, err := d.core.metrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, m := range metrics {
		values[m.Name] = m.Value
	}
	for name, want := range map[string]float64{
		"racksail_console_requests_serving": 1, "racksail_console_requests_answered_total": 0,
		"racksail_console_requests_dropped_total": 0, "racksail_console_requests_stopped_total": 0, "racksail_console_running": 0,
	} {
		if got, ok := values[name]; !ok || got != want {
			t.Errorf("%s = %v (%v), want %v", name, got, ok, want)
		}
	}
	if _, ok := values["racksail_console_requests_polling"]; !ok {
		t.Error("the metrics don't say whether the panel looks for the console's requests on a timer")
	}

	// A first console that runs passes and counts as running; one that
	// failed fails the check.
	units := d.machine.Backend().Units
	if err := units.WriteUnit(ctx, motd.ConsoleUnit, []byte("[Unit]\nDescription=Getty on tty1\n\n[Service]\nExecStart=/usr/bin/sleep infinity\n")); err != nil {
		t.Fatal(err)
	}
	if err := units.Start(ctx, motd.ConsoleUnit); err != nil {
		t.Fatal(err)
	}
	if err := console.Check(ctx); err != nil {
		t.Errorf("a first console that runs: %v", err)
	}
	if metrics, err = d.core.metrics(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(metrics, func(m api.Metric) bool { return m.Name == "racksail_console_running" && m.Value == 1 }) {
		t.Error("the metrics don't count the first console as running")
	}
	d.machine.CrashUnit(motd.ConsoleUnit)
	if err := console.Check(ctx); err == nil || !strings.Contains(err.Error(), "systemctl restart "+motd.ConsoleUnit) {
		t.Errorf("a first console that failed: %v", err)
	}
}
