package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The suites write their reports into the logs, which CI uploads, whatever
// directory they run from.
func TestRunSuitesWritesIntoTheLogs(t *testing.T) {
	record := `#!/bin/sh
printf '%s\n%s\n%s\n%s\n' "$(pwd)" "$RACKSAIL_E2E_REPORT" "$RACKSAIL_E2E_RESULTS" "$RACKSAIL_E2E_PATIENCE" >"$RECORD/$(basename "$0")"
`
	installStubs(t, map[string]string{"go": record, "npx": record})
	recorded := t.TempDir()
	t.Setenv("RECORD", recorded)
	work := t.TempDir()
	t.Chdir(work)
	repo := filepath.Join(work, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "test", "e2e"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join("build", "e2e", "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RunSuites(context.Background(), repo, "https://127.0.0.1:18443", "1.2.3", filepath.Join("build", "e2e", "logs"), []string{"api", "ui"}, 4); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(work, "build", "e2e", "logs")
	data, err := os.ReadFile(filepath.Join(recorded, "npx"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	resolve := func(p string) string {
		p, _ = filepath.EvalSymlinks(p)
		return p
	}
	if len(lines) != 4 || resolve(lines[0]) != resolve(filepath.Join(repo, "test", "e2e")) {
		t.Fatalf("Playwright ran with %q", lines)
	}
	if lines[1] != filepath.Join(logs, "playwright-report") || lines[2] != filepath.Join(logs, "playwright-results") {
		t.Errorf("Playwright writes its report to %s and its results to %s, outside %s", lines[1], lines[2], logs)
	}
	if lines[3] != "4" {
		t.Errorf("Playwright waits %s times as long, want 4", lines[3])
	}
	for _, suite := range []string{"api", "ui"} {
		if _, err := os.Stat(filepath.Join(logs, suite+".txt")); err != nil {
			t.Errorf("the %s suite's output isn't in the logs: %v", suite, err)
		}
	}
}

// A new server's panel answers before the network module has loaded the
// firewall, and then fails its check while nftables is being installed;
// only a report with the firewall's check passing says it has set itself
// up.
func TestWaitForSetUp(t *testing.T) {
	answering := http.StatusOK
	starting := `{"status":"ok","checks":[{"name":"agent","status":"ok"}]}`
	installing := `{"status":"degraded","checks":[{"name":"agent","status":"ok"},{"name":"network.firewall","status":"failing"}]}`
	set := `{"status":"ok","checks":[{"name":"agent","status":"ok"},{"name":"network.firewall","status":"ok"}]}`
	type answer struct {
		status int
		body   string
	}
	// health answers each request with the next answer, then the last.
	health := func(answers ...answer) (string, *atomic.Int32) {
		var asked atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/health" {
				http.NotFound(w, r)
				return
			}
			a := answers[min(int(asked.Add(1)), len(answers))-1]
			w.WriteHeader(a.status)
			_, _ = w.Write([]byte(a.body))
		}))
		t.Cleanup(srv.Close)
		return srv.URL, &asked
	}

	url, asked := health(answer{answering, starting}, answer{http.StatusServiceUnavailable, installing}, answer{answering, set})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := WaitForSetUp(ctx, url, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if n := asked.Load(); n != 3 {
		t.Errorf("asked %d times, not until the firewall's check passed", n)
	}

	// A server that never gets there is reported with its last answer.
	url, _ = health(answer{answering, starting}, answer{http.StatusServiceUnavailable, installing})
	ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := WaitForSetUp(ctx, url, time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "setting itself up") || !strings.Contains(err.Error(), `"network.firewall","status":"failing"`) {
		t.Errorf("a server that doesn't set itself up: %v", err)
	}
}
