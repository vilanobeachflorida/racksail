package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	if err := RunSuites(context.Background(), repo, "https://127.0.0.1:18443", filepath.Join("build", "e2e", "logs"), []string{"api", "ui"}, 4); err != nil {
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

// statusSudo stands in for sudo on a server whose panel says how it is:
// each time it is asked the next of the answers in $ANSWERS, which are files
// named 1, 2 and so on, and the last one from then on. The command fails
// with one that says "degraded", as it does while a check fails, and "slow"
// stands for one that comes too late for anyone. Something else comes before
// it, as from sudo on a server it can't find the name of.
const statusSudo = `#!/bin/sh
[ "$*" = "-n racksail status --output json" ] || { echo "sudo $*: not that" >&2; exit 1; }
n=$(($(cat "$ANSWERS/asked" 2>/dev/null || echo 0) + 1))
echo $n >"$ANSWERS/asked"
while [ ! -e "$ANSWERS/$n" ]; do n=$((n - 1)); done
answer=$(cat "$ANSWERS/$n")
[ "$answer" != slow ] || exec sleep 60
echo "sudo: unable to resolve host nas: Name or service not known" >&2
echo "$answer"
case $answer in
*degraded*) exit 2 ;;
esac
`

// says has a server's panel answer with these from now on, and returns how
// often it was asked.
func says(t *testing.T, answers ...string) func() string {
	t.Helper()
	dir := t.TempDir()
	for i, a := range answers {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i+1)), []byte(a), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	installStubs(t, map[string]string{"ssh": sshStub, "sudo": statusSudo})
	t.Setenv("ANSWERS", dir)
	return func() string {
		asked, _ := os.ReadFile(filepath.Join(dir, "asked"))
		return strings.TrimSpace(string(asked))
	}
}

// A new server's panel answers before the network module has loaded the
// firewall, and then fails its check while nftables is being installed;
// only when it says that the firewall's check passes, with all the others,
// has the server set itself up.
func TestWaitForSetUp(t *testing.T) {
	const version = `,"version":{"version":"1.2.4","channel":"stable"}}`
	starting := `{"server":"https://localhost:8443","health":{"status":"ok","checks":[{"name":"agent","status":"ok"}]}` + version
	installing := `{"server":"https://localhost:8443","health":{"status":"degraded","checks":[{"name":"agent","status":"ok"},{"name":"network.firewall","status":"failing","message":"nftables isn't there"}]}` + version
	set := `{"server":"https://localhost:8443","health":{"status":"ok","checks":[{"name":"agent","status":"ok"},{"name":"network.firewall","status":"ok"}]}` + version

	asked := says(t, starting, installing, set)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := WaitForSetUp(ctx, SSH{}, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if n := asked(); n != "3" {
		t.Errorf("asked %s times, not until the firewall's check passed", n)
	}

	// A server that never gets there is reported with its last answer.
	says(t, starting, installing, "slow")
	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := WaitForSetUp(ctx, SSH{}, time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "setting itself up") || !strings.Contains(err.Error(), "{Name:agent Status:ok Message:} {Name:network.firewall Status:failing Message:nftables isn't there}") {
		t.Errorf("a server that doesn't set itself up: %v", err)
	}
}
