package installer

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/packaging/motd"
)

func noOwner(string) error { return nil }

// The panel answers what the console asks, drops what the console
// stopped waiting for, and its stats say how serving goes, for the panel's
// health check and metrics.
func TestRequestsReachThePanelAndComeBack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	stats := &RequestStats{}
	if st := stats.State(); st.Started || stats.Check(ctx) == nil {
		t.Errorf("before serving: %+v", st)
	}
	reqs := Requests{Dir: dir, Owner: noOwner, Poll: 5 * time.Millisecond, Stats: stats}
	var mu sync.Mutex
	var seen []ConsoleRequest
	served := make(chan error, 1)
	go func() {
		served <- reqs.Serve(ctx, func(_ context.Context, r ConsoleRequest) ConsoleResponse {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, r)
			if r.Username == "nobody" {
				return ConsoleResponse{Error: "the panel has no user nobody"}
			}
			return ConsoleResponse{Link: "/sign-in/reset#abc"}
		})
	}()
	resp, err := reqs.Ask(ctx, ConsoleRequest{Action: RequestReset, By: "sam", Username: "ada"})
	if err != nil || resp.Link != "/sign-in/reset#abc" {
		t.Fatalf("ask = %+v, %v", resp, err)
	}
	if _, err := reqs.Ask(ctx, ConsoleRequest{Action: RequestReset, By: "sam", Username: "nobody"}); err == nil || !strings.Contains(err.Error(), "no user nobody") {
		t.Errorf("unknown user = %v", err)
	}
	// A request the console stopped waiting for long ago is dropped. It is
	// left as the console leaves one, whole, so the panel can't read it
	// half written and answer that it couldn't.
	old, _ := json.Marshal(ConsoleRequest{Action: RequestAudit, By: "sam", Time: time.Now().Add(-time.Hour)})
	leave(t, dir, "stale.request", old)
	deadline := time.Now().Add(5 * time.Second)
	for {
		// The request goes before the stats count it.
		if _, err := os.Stat(filepath.Join(dir, "stale.request")); errors.Is(err, os.ErrNotExist) && stats.State().Dropped > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stale request stayed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0].By != "sam" {
		t.Errorf("the panel saw %+v", seen)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
	if st := stats.State(); !st.Started || !st.Serving || st.Answered != 2 || st.Dropped != 1 || st.Stopped != 0 || stats.Check(ctx) != nil {
		t.Errorf("while serving: %+v", st)
	}
	// Nobody answers once the panel stops, which isn't an error.
	cancel()
	if err := <-served; err != nil {
		t.Errorf("serving ended with %v", err)
	}
	if st := stats.State(); st.Serving || st.Stopped != 0 || st.Err != nil {
		t.Errorf("after serving: %+v", st)
	}
	quick, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	if _, err := reqs.Ask(quick, ConsoleRequest{Action: RequestAudit, By: "sam"}); !errors.Is(err, ErrPanelSilent) || !strings.Contains(err.Error(), "didn't answer") {
		t.Errorf("no panel = %v", err)
	}
}

// Serving that can't go on, as when its directory can't be made, says
// why until it serves again.
func TestServingRequestsSaysWhyItStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stats := &RequestStats{}
	reqs := Requests{Dir: filepath.Join(blocked, RequestsDir), Owner: noOwner, Poll: 5 * time.Millisecond, Stats: stats}
	if err := reqs.Serve(ctx, nil); err == nil {
		t.Fatal("serving under a file worked")
	}
	st := stats.State()
	if !st.Started || st.Serving || st.Stopped != 1 || st.Err == nil {
		t.Errorf("after serving stopped: %+v", st)
	}
	if err := stats.Check(ctx); err == nil || !strings.Contains(err.Error(), "stopped answering") {
		t.Errorf("check = %v", err)
	}
	reqs.Dir = t.TempDir()
	served := make(chan error, 1)
	go func() { served <- reqs.Serve(ctx, nil) }()
	deadline := time.Now().Add(5 * time.Second)
	for !stats.State().Serving {
		if time.Now().After(deadline) {
			t.Fatal("serving didn't start again")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st := stats.State(); st.Err != nil || st.Stopped != 1 || stats.Check(ctx) != nil {
		t.Errorf("serving again: %+v", st)
	}
	cancel()
	<-served
}

// leave puts a file in the requests' directory the way each side does:
// written beside it under a name the other side passes over, then renamed.
func leave(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	tmp := filepath.Join(dir, "."+name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func TestServeDropsWhatNobodyWaitsFor(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	reqs := Requests{Dir: dir, Owner: noOwner, Poll: 5 * time.Millisecond}
	aged := func(name string, age time.Duration) {
		t.Helper()
		leave(t, dir, name, []byte(`{"link":"/sign-in/reset#late"}`))
		at := time.Now().Add(-age)
		if err := os.Chtimes(filepath.Join(dir, name), at, at); err != nil {
			t.Fatal(err)
		}
	}
	// An answer that came after the console stopped waiting, and a file a
	// side left half written when it stopped.
	aged("late.response", maxRequestAge+time.Minute)
	aged(".gone.tmp", maxRequestAge+time.Minute)
	// One that is as old a moment after the panel starts, while nothing
	// else lands to wake it.
	aged("soon.response", maxRequestAge-100*time.Millisecond)
	// An answer the console may still be waiting for stays.
	aged("fresh.response", time.Second)
	go func() {
		_ = reqs.Serve(ctx, func(context.Context, ConsoleRequest) ConsoleResponse { return ConsoleResponse{} })
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var left []string
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			left = append(left, e.Name())
		}
		if slices.Equal(left, []string{"fresh.response"}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("left behind: %v", left)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func testConsole(t *testing.T) (*Console, *sim.Machine, *time.Time) {
	t.Helper()
	m := sim.New(sim.Options{})
	b := m.Backend()
	ctx := context.Background()
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"/etc/group":  "root:x:0:\nsudo:x:27:sam,keyonly\nusers:x:100:pat\n",
		"/etc/shadow": "root:!:20000::::::\nsam:" + hash + ":20000:0:99999:7:::\nkeyonly:!:20000:0:99999:7:::\npat:" + hash + ":20000:0:99999:7:::\n",
	}
	for p, content := range files {
		if err := b.Files.WriteFile(ctx, p, []byte(content), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	client := agent.NewLocal(b, slog.New(slog.DiscardHandler))
	c := &Console{Backend: b, Client: client, Runtime: client.Runtime(), StateDir: t.TempDir(), Version: "1.2.3", Listen: "[::]:8443", Requests: Requests{Owner: noOwner}}
	c.now = func() time.Time { return now }
	return c, m, &now
}

func TestConsoleMenuOpensToAdminsWithTheirPassword(t *testing.T) {
	c, _, now := testConsole(t)
	ctx := context.Background()
	if err := c.SignIn(ctx, "sam", "correct horse battery staple"); err != nil {
		t.Fatalf("an admin's sign-in: %v", err)
	}
	for _, tc := range []struct{ login, password string }{
		{"pat", "correct horse battery staple"}, // not an admin
		{"keyonly", "anything"},                 // no password to give
		{"root", "anything"},
		{"nobody", "anything"},
		{"sam", "wrong"},
	} {
		fresh, _, _ := testConsole(t)
		if err := fresh.SignIn(ctx, tc.login, tc.password); !errors.Is(err, ErrSignIn) {
			t.Errorf("%s: %v", tc.login, err)
		}
	}
	// Three wrong passwords are free; then the menu makes them wait.
	for range 3 {
		if err := c.SignIn(ctx, "sam", "wrong"); !errors.Is(err, ErrSignIn) {
			t.Errorf("a wrong password: %v", err)
		}
	}
	var locked *LockedOutError
	if err := c.SignIn(ctx, "sam", "correct horse battery staple"); !errors.As(err, &locked) || locked.Wait != 15*time.Second || !strings.Contains(err.Error(), "try again in 15s") {
		t.Errorf("right after too many wrong passwords: %v", err)
	}
	*now = now.Add(time.Minute)
	if err := c.SignIn(ctx, "sam", "correct horse battery staple"); err != nil {
		t.Errorf("after the wait: %v", err)
	}
	if signInDelay(2) != 0 || signInDelay(3) != 15*time.Second || signInDelay(4) != 30*time.Second || signInDelay(20) != 5*time.Minute {
		t.Errorf("delays = %v %v %v %v", signInDelay(2), signInDelay(3), signInDelay(4), signInDelay(20))
	}
}

func TestConsoleSafeModeAndStatus(t *testing.T) {
	c, _, _ := testConsole(t)
	ctx := context.Background()
	if c.SafeModeOn() {
		t.Fatal("safe mode is on to begin with")
	}
	if err := c.SafeMode(ctx, "sam"); err != nil {
		t.Fatal(err)
	}
	if !c.SafeModeOn() {
		t.Error("safe mode didn't come on")
	}
	// The status reads the setup code through the backend, which is the
	// simulated machine's own filesystem here.
	if err := simWrite(ctx, c.Backend.Files, filepath.Join(c.StateDir, "setup-code"), []byte("ABCD-EFGH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, code := c.Status(ctx); code != "ABCD-EFGH" || s.Version != "1.2.3" || len(s.Services) != 3 {
		t.Errorf("status = %+v, %q", s, code)
	}
}

func TestConsoleNetworkChangeCanBePutBack(t *testing.T) {
	c, m, _ := testConsole(t)
	ctx := context.Background()
	var reloads int
	m.SetProgram("/usr/bin/networkctl", func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
		reloads++
		return system.Output{}, nil
	})
	dhcp := filepath.Join(system.NetworkdDir, "90-racksail-installer-uplink.network")
	if err := simWrite(ctx, c.Backend.Files, dhcp, []byte("[Match]\nName=e*\n\n[Network]\nDHCP=yes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	change, err := c.ApplyUplink(ctx, "sam", Network{Mode: "static", Address: "203.0.113.10/24", Gateway: "203.0.113.1"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if change.By != "sam" || change.Summary != "203.0.113.10/24 via 203.0.113.1" {
		t.Errorf("change = %+v", change)
	}
	now, err := c.Backend.Files.ReadFile(ctx, dhcp, 0)
	if err != nil || !strings.Contains(string(now), "Address=203.0.113.10/24") {
		t.Errorf("uplink = %s, %v", now, err)
	}
	if st, err := c.PendingUplink(ctx); err != nil || st.Pending == nil || st.Pending.Token != change.Token {
		t.Errorf("waiting = %+v, %v", st, err)
	}
	if err := c.RevertUplink(ctx, "sam", change.Token); err != nil {
		t.Fatal(err)
	}
	back, err := c.Backend.Files.ReadFile(ctx, dhcp, 0)
	if err != nil || !strings.Contains(string(back), "DHCP=yes") {
		t.Errorf("put back = %s, %v", back, err)
	}
	if reloads != 2 {
		t.Errorf("networkd reloaded %d times", reloads)
	}
	// Keeping the next one keeps it.
	change, err = c.ApplyUplink(ctx, "sam", Network{Mode: "static", Address: "203.0.113.10/24", Gateway: "203.0.113.1"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.KeepUplink(ctx, "sam", change.Token); err != nil {
		t.Fatal(err)
	}
	if st, err := c.PendingUplink(ctx); err != nil || st.Pending != nil || st.Last == nil || st.Last.Outcome != "confirmed" {
		t.Errorf("kept = %+v, %v", st, err)
	}
	if _, err := c.ApplyUplink(ctx, "sam", Network{Mode: "static", Address: "203.0.113.10/24", Gateway: "203.0.113.1"}, time.Minute); !errors.Is(err, ErrUplinkUnchanged) {
		t.Errorf("applying what the uplink has already = %v", err)
	}
}

// The panel's audit log hears of a change nobody kept, which the agent put
// back on its own, under the admin who made it.
func TestConsoleRecordsAChangeNobodyKept(t *testing.T) {
	c, m, _ := testConsole(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.SetProgram("/usr/bin/networkctl", func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
		return system.Output{}, nil
	})
	// The panel drops requests from long ago, so they carry the real time.
	c.now = nil
	c.Requests = Requests{Dir: t.TempDir(), Owner: noOwner, Poll: 5 * time.Millisecond}
	audits := make(chan ConsoleRequest, 8)
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = c.Requests.Serve(ctx, func(ctx context.Context, r ConsoleRequest) ConsoleResponse {
			select {
			case audits <- r:
			case <-ctx.Done():
			}
			return ConsoleResponse{}
		})
	}()
	// The panel writes its answer once the test has the request it waits
	// for, so it has to have stopped before the directory is removed.
	defer func() {
		cancel()
		<-served
	}()
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ApplyUplink(ctx, "sam", Network{Mode: "dhcp", VLAN: 7}, time.Second); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case r := <-audits:
			if strings.Contains(r.Summary, "nobody kept") {
				if r.By != "sam" || r.What != "console.network.update" {
					t.Errorf("audit = %+v", r)
				}
				return
			}
		case <-time.After(15 * time.Second):
			t.Fatal("the change that went back wasn't recorded")
		}
	}
}

// A console started after an update writes its drop-in again as this
// version does, for the binary it already ran.
func TestAConsoleStartedAfterAnUpdateRefreshesItsDropIn(t *testing.T) {
	c, _, _ := testConsole(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	old := "[Service]\nExecStart=\nExecStart=-/usr/local/bin/racksail console\n"
	for _, dir := range []string{"/usr/local", "/usr/local/lib", "/usr/local/lib/systemd", "/usr/local/lib/systemd/system", filepath.Dir(motd.ConsoleDropInPath)} {
		if err := c.Backend.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := c.Backend.Files.WriteFile(ctx, motd.ConsoleDropInPath, []byte(old), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := c.Backend.Files.ReadFile(ctx, motd.ConsoleDropInPath, 0)
	if err != nil || string(got) != string(motd.ConsoleDropIn("/usr/local/bin/racksail")) {
		t.Errorf("drop-in = %q, %v", got, err)
	}
}
