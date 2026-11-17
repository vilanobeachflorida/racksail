package tui

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/teatest"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

const consoleUplink = system.NetworkdDir + "/" + agent.UplinkPrefix + "uplink.network"

// agentConsole is the console of a simulated server whose uplink the
// installer gave DHCP, working through a real agent runtime. reload, when
// set, holds networkd's reload until it is closed.
func agentConsole(t *testing.T, reload chan struct{}) (*installer.Console, *system.Backend) {
	t.Helper()
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "web1"})
	m.SetProgram("/usr/bin/networkctl", func(ctx context.Context, _ *sim.Machine, _ system.Command) (system.Output, error) {
		if reload != nil {
			select {
			case <-reload:
			case <-ctx.Done():
				return system.Output{}, ctx.Err()
			}
		}
		return system.Output{}, nil
	})
	b := m.Backend()
	hash, err := installer.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	for p, content := range map[string]string{
		"/etc/group":    "root:x:0:\nsudo:x:27:sam\n",
		"/etc/shadow":   "root:!:20000::::::\nsam:" + hash + ":20000:0:99999:7:::\n",
		consoleUplink:   "[Match]\nName=e*\n\n[Network]\nDHCP=yes\n",
		"/etc/hostname": "web1\n",
	} {
		if err := b.Files.WriteFile(ctx, p, []byte(content), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	client := agent.NewLocal(b, slog.New(slog.DiscardHandler))
	con := &installer.Console{Backend: b, Client: client, Runtime: client.Runtime(), StateDir: t.TempDir(), Version: "1.2.3", Listen: "[::]:8443"}
	return con, b
}

func uplinkContent(t *testing.T, b *system.Backend) string {
	t.Helper()
	data, err := b.Files.ReadFile(context.Background(), consoleUplink, 0)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// waitForDHCP waits until the agent has put the DHCP uplink back.
func waitForDHCP(t *testing.T, b *system.Backend) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(uplinkContent(t, b), "DHCP=yes") {
		if time.Now().After(deadline) {
			t.Fatalf("the uplink stayed:\n%s", uplinkContent(t, b))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// applyStatic signs in and gives the uplink a static address from the
// network screen.
func applyStatic(t *testing.T, tm *teatest.TestModel) {
	t.Helper()
	waitFor(t, tm, "Enter menu for admins")
	signIn(t, tm)
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "The server's uplink gets this configuration")
	press(tm, tea.KeyDown, tea.KeyRight, tea.KeyDown)
	typeRunes(tm, "203.0.113.20/24")
	press(tm, tea.KeyDown)
	typeRunes(tm, "203.0.113.1")
	press(tm, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter)
}

// Ctrl+C leaves neither the countdown nor the change behind: the screen
// stays, and the agent puts the old network back at the deadline.
func TestCtrlCDuringTheCountdownLeavesTheChangeToTheAgent(t *testing.T) {
	con, b := agentConsole(t, nil)
	tm := startConsole(t, con, ConsoleOptions{Every: 50 * time.Millisecond, Confirm: 2 * time.Second})
	applyStatic(t, tm)
	waitFor(t, tm, "the old network comes back in")
	if !strings.Contains(uplinkContent(t, b), "Address=203.0.113.20/24") {
		t.Fatalf("the change wasn't applied:\n%s", uplinkContent(t, b))
	}
	tm.Send(tea.KeyMsg{Type: tea.KeyCtrlC})
	waitFor(t, tm, "Nobody kept the change in time")
	waitForDHCP(t, b)
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
}

// Ctrl+C while the change is still being applied waits for it, and the
// countdown follows.
func TestCtrlCWhileTheChangeIsAppliedWaitsForIt(t *testing.T) {
	reload := make(chan struct{})
	con, b := agentConsole(t, reload)
	tm := startConsole(t, con, ConsoleOptions{Every: 50 * time.Millisecond, Confirm: 2 * time.Second})
	applyStatic(t, tm)
	waitFor(t, tm, "Changing the network")
	tm.Send(tea.KeyMsg{Type: tea.KeyCtrlC})
	close(reload)
	waitFor(t, tm, "the old network comes back in")
	waitFor(t, tm, "Nobody kept the change in time")
	waitForDHCP(t, b)
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
}

// A console started after the one that made a change ended points the
// change out, takes the admin who signs in to it, and keeps it on Enter.
func TestARestartedConsoleOffersTheChangeWaiting(t *testing.T) {
	ctx := context.Background()
	first, b := agentConsole(t, nil)
	if _, err := first.ApplyUplink(ctx, "sam", installer.Network{Mode: "static", Address: "203.0.113.20/24", Gateway: "203.0.113.1"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	client := agent.NewLocal(b, slog.New(slog.DiscardHandler))
	again := &installer.Console{Backend: b, Client: client, Runtime: client.Runtime(), StateDir: first.StateDir, Version: "1.2.3", Listen: "[::]:8443"}
	if err := again.Start(ctx); err != nil {
		t.Fatal(err)
	}
	tm := startConsole(t, again, ConsoleOptions{Every: 50 * time.Millisecond})
	waitFor(t, tm, "The network change made by sam goes back at")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Login")
	typeRunes(tm, "sam")
	press(tm, tea.KeyEnter)
	typeRunes(tm, testPassword)
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "the old network comes back in")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "The new network stays.")
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
	st, err := again.PendingUplink(ctx)
	if err != nil || st.Pending != nil || st.Last == nil || st.Last.Outcome != "confirmed" {
		t.Errorf("status = %+v, %v", st, err)
	}
	if !strings.Contains(uplinkContent(t, b), "Address=203.0.113.20/24") {
		t.Errorf("the kept uplink:\n%s", uplinkContent(t, b))
	}
}
