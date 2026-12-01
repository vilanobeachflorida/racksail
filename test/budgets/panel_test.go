package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for racksail dev: with
// BUDGETS_FAKE_PANEL set, it answers the health check on --addr until it's
// interrupted, after the delay BUDGETS_FAKE_PANEL names, or exits at once
// with "exit".
func TestMain(m *testing.M) {
	if mode := os.Getenv("BUDGETS_FAKE_PANEL"); mode != "" {
		os.Exit(fakePanel(mode, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakePanel(mode string, args []string) int {
	if mode == "exit" {
		fmt.Fprintln(os.Stderr, "fake panel: refusing to start")
		return 3
	}
	fs := flag.NewFlagSet("dev", flag.ContinueOnError)
	addr := fs.String("addr", "", "")
	fs.String("edge-http", "", "")
	fs.String("edge-https", "", "")
	fs.String("data", "", "")
	fs.Bool("fresh", false, "")
	if len(args) == 0 || args[0] != "dev" || fs.Parse(args[1:]) != nil {
		fmt.Fprintln(os.Stderr, "fake panel: want dev and its flags, got", args)
		return 2
	}
	delay, err := time.ParseDuration(mode)
	if err != nil {
		return 2
	}
	time.Sleep(delay)
	srv := &http.Server{Addr: *addr, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"status":"ok"}`))
	})}
	go func() {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt)
		<-stop
		srv.Close()
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func TestStartPanelWaitsForItsHealthCheckAndStopsIt(t *testing.T) {
	t.Setenv("BUDGETS_FAKE_PANEL", "300ms")
	t.Setenv("GOGC", "10")
	logPath := filepath.Join(t.TempDir(), "dev.log")
	p, took, err := startPanel(context.Background(), os.Args[0], t.TempDir(), logPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if took < 300*time.Millisecond {
		t.Errorf("start-up took %s, less than the panel waited before answering", took)
	}
	if !slices.Contains(p.cmd.Args, "--fresh") {
		t.Errorf("a fresh start without --fresh: %v", p.cmd.Args)
	}
	if slices.Contains(p.cmd.Env, "GOGC=10") {
		t.Error("the panel ran with the harness's GOGC")
	}
	p.stop()
	select {
	case <-p.exited:
	default:
		t.Fatal("the panel kept running after stop")
	}
	if log, err := os.ReadFile(logPath); err != nil || !strings.Contains(string(log), "racksail dev --addr") {
		t.Errorf("the log doesn't say how the panel was started: %q, %v", log, err)
	}
}

func TestStartPanelReportsAPanelThatExits(t *testing.T) {
	t.Setenv("BUDGETS_FAKE_PANEL", "exit")
	logPath := filepath.Join(t.TempDir(), "dev.log")
	_, _, err := startPanel(context.Background(), os.Args[0], t.TempDir(), logPath, false)
	if err == nil || !strings.Contains(err.Error(), "exited before it answered") {
		t.Fatalf("err = %v", err)
	}
	if log, _ := os.ReadFile(logPath); !strings.Contains(string(log), "refusing to start") {
		t.Errorf("the panel's output isn't in its log: %q", log)
	}
}

// A panel that answers its health check has started, whether every check
// passed or one failed, as a check of something the sim can't give may.
func TestHealthReportTellsWhichChecksFailed(t *testing.T) {
	failing, ok := healthReport(http.StatusOK, []byte(`{"status":"ok","checks":[{"name":"store","status":"ok"}]}`))
	if !ok || len(failing) != 0 {
		t.Errorf("a healthy panel: %v, %v", failing, ok)
	}
	failing, ok = healthReport(http.StatusServiceUnavailable, []byte(`{"status":"degraded","checks":[
		{"name":"store","status":"ok"},{"name":"backups.restic","status":"failing","message":"restic is missing"},{"name":"network.firewall","status":"failing"}]}`))
	if !ok || !slices.Equal(failing, []string{"backups.restic", "network.firewall"}) {
		t.Errorf("a degraded panel: %v, %v", failing, ok)
	}
	for _, answer := range []struct {
		status int
		body   string
	}{
		{http.StatusServiceUnavailable, "starting"},
		{http.StatusBadGateway, `{"status":"ok"}`},
		{http.StatusOK, `{"checks":[]}`},
	} {
		if _, ok := healthReport(answer.status, []byte(answer.body)); ok {
			t.Errorf("%d %s was taken for the panel's report", answer.status, answer.body)
		}
	}
}

func TestPanelEnvLeavesOutRuntimeSettings(t *testing.T) {
	got := panelEnv([]string{"PATH=/bin", "GOGC=50", "GOMEMLIMIT=1GiB", "GODEBUG=madvdontneed=0", "GOMAXPROCS=4", "HOME=/home/dev"})
	if want := []string{"PATH=/bin", "GOMAXPROCS=4", "HOME=/home/dev"}; !slices.Equal(got, want) {
		t.Errorf("env = %v, want %v", got, want)
	}
}

const metrics = `# HELP racksail_jobs_queued Jobs waiting for a worker.
# TYPE racksail_jobs_queued gauge
racksail_jobs_queued %d
racksail_jobs_running 0
racksail_jobs_waiting 0
racksail_jobs_started_total 12
racksail_reconcile_queued 0
racksail_reconcile_running %d
racksail_reconcile_retrying 3
`

func TestBusyAddsUpTheWorkLeft(t *testing.T) {
	got, err := busy(strings.NewReader(fmt.Sprintf(metrics, 2, 1)))
	if err != nil || got != 3 {
		t.Errorf("busy = %v, %v; want 3", got, err)
	}
	// Retrying reconciles wait for their next attempt; they aren't work
	// the panel is doing.
	if got, err := busy(strings.NewReader(fmt.Sprintf(metrics, 0, 0))); err != nil || got != 0 {
		t.Errorf("busy = %v, %v; want 0", got, err)
	}
	if _, err := busy(strings.NewReader("racksail_jobs_queued 0\n")); err == nil {
		t.Error("metrics without the reconcilers' gauges passed")
	}
	if _, err := busy(strings.NewReader(strings.Replace(fmt.Sprintf(metrics, 0, 0), "running 0", "running x", 1))); err == nil {
		t.Error("a gauge that isn't a number passed")
	}
}

func TestWaitIdleWaitsForTheWorkToBeDone(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		left := max(0, 3-int(polls.Add(1)))
		fmt.Fprintf(w, metrics, left, 0)
	}))
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}
	if err := p.waitIdle(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if polls.Load() < 3+5 {
		t.Errorf("idle after %d polls; it must stay idle for a second after the work is done", polls.Load())
	}
	if err := p.waitIdle(context.Background(), 0); err == nil {
		t.Error("no timeout")
	}
}

func TestReadMetricsReadsMetricsWithoutLabels(t *testing.T) {
	text := "# HELP racksail_monitoring_rounds_total Rounds\n# TYPE racksail_monitoring_rounds_total counter\nracksail_monitoring_rounds_total 3\n" +
		"racksail_monitoring_warnings{kind=\"disk\"} 1\nracksail_monitoring_series 5340\n"
	got, err := readMetrics(strings.NewReader(text), "racksail_monitoring_rounds_total", "racksail_monitoring_series")
	if err != nil || got["racksail_monitoring_rounds_total"] != 3 || got["racksail_monitoring_series"] != 5340 {
		t.Errorf("readMetrics = %v, %v", got, err)
	}
	if _, err := readMetrics(strings.NewReader(text), "racksail_monitoring_warnings"); err == nil {
		t.Error("a metric with labels was read as one without")
	}
}

// monitoringPanel has the monitoring module on or off, and records a
// minute's metrics at each look at its count of rounds.
type monitoringPanel struct {
	on     bool
	rounds atomic.Int32
}

func (f *monitoringPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/modules":
		state := "off"
		if f.on {
			state = "on"
		}
		fmt.Fprintf(w, `{"modules":[{"manifest":{"id":"monitoring"},"state":%q}]}`, state)
	case "/api/v1/monitoring/prometheus":
		fmt.Fprintf(w, "# TYPE racksail_monitoring_rounds_total counter\nracksail_monitoring_rounds_total %d\n", f.rounds.Add(1)-1)
	default:
		http.NotFound(w, r)
	}
}

func TestWaitRecordedWaitsForTheMinutesWhileMonitoringIsOn(t *testing.T) {
	f := &monitoringPanel{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client(), exited: make(chan struct{})}
	if waited, err := p.waitRecorded(context.Background(), 2); waited || err != nil || f.rounds.Load() != 0 {
		t.Errorf("with monitoring off: waited %v, %v, after %d looks", waited, err, f.rounds.Load())
	}
	if testing.Short() {
		t.Skip("looks at the count of rounds once a second")
	}
	f.on = true
	if waited, err := p.waitRecorded(context.Background(), 2); !waited || err != nil || f.rounds.Load() != 3 {
		t.Errorf("with monitoring on: waited %v, %v, after %d looks", waited, err, f.rounds.Load())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if _, err := p.waitRecorded(ctx, 100); err == nil || !strings.Contains(err.Error(), "didn't record 100 minutes") {
		t.Errorf("minutes that never come: %v", err)
	}
}
