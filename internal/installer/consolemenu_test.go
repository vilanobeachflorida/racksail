package installer

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func noOwner(string) error { return nil }

func TestRequestsReachThePanelAndComeBack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	reqs := Requests{Dir: dir, Owner: noOwner, Poll: 5 * time.Millisecond}
	var mu sync.Mutex
	var seen []ConsoleRequest
	go func() {
		_ = reqs.Serve(ctx, func(_ context.Context, r ConsoleRequest) ConsoleResponse {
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
	// A request the console stopped waiting for long ago is dropped.
	old, _ := json.Marshal(ConsoleRequest{Action: RequestAudit, By: "sam", Time: time.Now().Add(-time.Hour)})
	if err := os.WriteFile(filepath.Join(dir, "stale.request"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "stale.request")); errors.Is(err, os.ErrNotExist) {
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
	// Nobody answers once the panel stops.
	cancel()
	quick, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	if _, err := reqs.Ask(quick, ConsoleRequest{Action: RequestAudit, By: "sam"}); err == nil || !strings.Contains(err.Error(), "didn't answer") {
		t.Errorf("no panel = %v", err)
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
	c := &Console{Backend: b, Client: agent.NewLocal(b, slog.New(slog.DiscardHandler)), StateDir: t.TempDir(), Version: "1.2.3", Listen: "[::]:8443", Requests: Requests{Owner: noOwner}}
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
	if err := c.SignIn(ctx, "sam", "correct horse battery staple"); err == nil || !strings.Contains(err.Error(), "try again in 15s") {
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
	previous, err := c.ApplyUplink(ctx, "sam", Network{Mode: "static", Address: "203.0.113.10/24", Gateway: "203.0.113.1"})
	if err != nil {
		t.Fatal(err)
	}
	now, err := c.Backend.Files.ReadFile(ctx, dhcp, 0)
	if err != nil || !strings.Contains(string(now), "Address=203.0.113.10/24") {
		t.Errorf("uplink = %s, %v", now, err)
	}
	if err := c.RevertUplink(ctx, "sam", previous); err != nil {
		t.Fatal(err)
	}
	back, err := c.Backend.Files.ReadFile(ctx, dhcp, 0)
	if err != nil || !strings.Contains(string(back), "DHCP=yes") {
		t.Errorf("put back = %s, %v", back, err)
	}
	if reloads != 2 {
		t.Errorf("networkd reloaded %d times", reloads)
	}
}
