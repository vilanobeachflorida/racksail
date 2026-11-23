package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

const uplinkFile = UplinkPrefix + "uplink.network"

var (
	dhcpUplink   = map[string]string{uplinkFile: "[Match]\nName=eno1\n\n[Network]\nDHCP=yes\n"}
	staticUplink = map[string]string{uplinkFile: "[Match]\nName=eno1\n\n[Network]\nAddress=203.0.113.10/24\nGateway=203.0.113.1\n"}
)

// uplinkMachine is a simulated server whose uplink the installer gave DHCP.
func uplinkMachine(t *testing.T) (*sim.Machine, *system.Backend) {
	t.Helper()
	m := sim.New(sim.Options{Hostname: "uplink"})
	m.SetProgram(progNetworkctl, func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
		return system.Output{}, nil
	})
	b := m.Backend()
	if _, err := ApplyUplink.Call(context.Background(), NewLocal(b, nil), UplinkInput{Files: dhcpUplink}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	return m, b
}

func uplinkNow(t *testing.T, b *system.Backend) string {
	t.Helper()
	data, err := b.Files.ReadFile(context.Background(), system.NetworkdDir+"/"+uplinkFile, 0)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// waitForUplink waits until the uplink's file holds want.
func waitForUplink(t *testing.T, b *system.Backend, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for uplinkNow(t, b) != want {
		if time.Now().After(deadline) {
			t.Fatalf("the uplink stayed %q", uplinkNow(t, b))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAnUplinkChangeNobodyKeepsGoesBack(t *testing.T) {
	ctx := context.Background()
	_, b := uplinkMachine(t)
	rt := NewRuntime(b, RuntimeOptions{})
	c := NewLocalRuntime(rt)
	events, stop := rt.Subscribe()
	defer stop()

	res, err := ApplyUplink.Call(ctx, c, UplinkInput{Files: staticUplink, ConfirmWithin: 1, By: "sam", Summary: "203.0.113.10/24 via 203.0.113.1"}, CallOptions{})
	if err != nil || !res.Changed || res.Pending == nil || res.Pending.By != "sam" {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	if uplinkNow(t, b) != staticUplink[uplinkFile] {
		t.Fatal("the change wasn't applied")
	}
	st, err := GetUplinkChange.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || st.Pending == nil || st.Pending.Token != res.Pending.Token || st.Pending.Summary == "" {
		t.Errorf("status = %+v, %v", st, err)
	}
	// Another change waits for this one.
	if _, err := ApplyUplink.Call(ctx, c, UplinkInput{Files: dhcpUplink, ConfirmWithin: 60}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("a second change while one waits: %v", err)
	}
	select {
	case e := <-events:
		if e.Type != EventUplinkRolledBack || e.By != "sam" || e.Undone || e.Token != res.Pending.Token {
			t.Errorf("event = %+v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the change didn't go back")
	}
	if uplinkNow(t, b) != dhcpUplink[uplinkFile] {
		t.Errorf("uplink after its time = %q", uplinkNow(t, b))
	}
	st, err = GetUplinkChange.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || st.Pending != nil || st.Last == nil || st.Last.Outcome != networkRolledBack || st.Last.By != "sam" {
		t.Errorf("status after = %+v, %v", st, err)
	}
	// Keeping it now is too late.
	_, err = ConfirmUplink.Call(ctx, c, UplinkTokenInput{Token: res.Pending.Token}, CallOptions{})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "wasn't kept in time") {
		t.Errorf("keeping it after it went back: %v", err)
	}
}

func TestAnUplinkChangeIsKeptOrUndone(t *testing.T) {
	ctx := context.Background()
	_, b := uplinkMachine(t)
	rt := NewRuntime(b, RuntimeOptions{})
	c := NewLocalRuntime(rt)

	res, err := ApplyUplink.Call(ctx, c, UplinkInput{Files: staticUplink, ConfirmWithin: 60}, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	// The same files again name the change waiting rather than conflict.
	again, err := ApplyUplink.Call(ctx, c, UplinkInput{Files: staticUplink, ConfirmWithin: 60}, CallOptions{})
	if err != nil || again.Changed || again.Pending == nil || again.Pending.Token != res.Pending.Token {
		t.Errorf("the same change again = %+v, %v", again, err)
	}
	check, err := ConfirmUplink.Call(ctx, c, UplinkTokenInput{Token: res.Pending.Token}, CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Errorf("check = %+v, %v", check, err)
	}
	kept, err := ConfirmUplink.Call(ctx, c, UplinkTokenInput{Token: res.Pending.Token}, CallOptions{})
	if err != nil || !kept.Changed {
		t.Fatalf("keep = %+v, %v", kept, err)
	}
	if kept, err := ConfirmUplink.Call(ctx, c, UplinkTokenInput{Token: res.Pending.Token}, CallOptions{}); err != nil || kept.Changed {
		t.Errorf("keeping it twice = %+v, %v", kept, err)
	}
	if _, err := RollBackUplink.Call(ctx, c, UplinkTokenInput{Token: res.Pending.Token}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("undoing a change that was kept: %v", err)
	}
	if uplinkNow(t, b) != staticUplink[uplinkFile] {
		t.Errorf("kept uplink = %q", uplinkNow(t, b))
	}

	// The next change is undone at once.
	events, stop := rt.Subscribe()
	defer stop()
	res, err = ApplyUplink.Call(ctx, c, UplinkInput{Files: dhcpUplink, ConfirmWithin: 60, By: "sam"}, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	undone, err := RollBackUplink.Call(ctx, c, UplinkTokenInput{Token: res.Pending.Token}, CallOptions{})
	if err != nil || !undone.Changed {
		t.Fatalf("undo = %+v, %v", undone, err)
	}
	if e := <-events; e.Type != EventUplinkRolledBack || !e.Undone || e.By != "sam" {
		t.Errorf("event = %+v", e)
	}
	if again, err := RollBackUplink.Call(ctx, c, UplinkTokenInput{Token: res.Pending.Token}, CallOptions{}); err != nil || again.Changed {
		t.Errorf("undoing it twice = %+v, %v", again, err)
	}
	if uplinkNow(t, b) != staticUplink[uplinkFile] {
		t.Errorf("undone uplink = %q", uplinkNow(t, b))
	}
	if _, err := ConfirmUplink.Call(ctx, c, UplinkTokenInput{Token: newToken()}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("a token when nothing waits: %v", err)
	}
	if _, err := ApplyUplink.Call(ctx, c, UplinkInput{Files: dhcpUplink, ConfirmWithin: 60, By: "not a login"}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a bad login: %v", err)
	}
}

// The way back is in the agent's state, so a console started again after
// the one that made the change ended puts it back at the same deadline, or
// at once when that has passed.
func TestAnUplinkChangeOutlivesItsConsole(t *testing.T) {
	ctx := context.Background()
	_, b := uplinkMachine(t)
	first := NewRuntime(b, RuntimeOptions{})
	res, err := ApplyUplink.Call(ctx, NewLocalRuntime(first), UplinkInput{Files: staticUplink, ConfirmWithin: 1}, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	// The console ends: its timer goes with it.
	first.mu.Lock()
	first.uplinkTimer.Stop()
	first.mu.Unlock()

	again := NewRuntime(b, RuntimeOptions{})
	if err := again.RecoverUplink(ctx); err != nil {
		t.Fatal(err)
	}
	if uplinkNow(t, b) != staticUplink[uplinkFile] {
		t.Fatal("the change went back before its time")
	}
	waitForUplink(t, b, dhcpUplink[uplinkFile])

	// One whose time ran out while no console ran goes back at once.
	res, err = ApplyUplink.Call(ctx, NewLocalRuntime(again), UplinkInput{Files: staticUplink, ConfirmWithin: 60}, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	again.mu.Lock()
	again.uplinkTimer.Stop()
	again.mu.Unlock()
	later := NewRuntime(b, RuntimeOptions{Clock: func() time.Time { return time.Now().Add(2 * time.Minute) }})
	if err := later.RecoverUplink(ctx); err != nil {
		t.Fatal(err)
	}
	if uplinkNow(t, b) != dhcpUplink[uplinkFile] {
		t.Errorf("uplink after a late start = %q", uplinkNow(t, b))
	}
}

// The agent's own periodic check puts back a change whose console never
// came back, once it is well past its deadline, and leaves one within its
// time to the console.
func TestTheAgentPutsBackAnUplinkChangeItsConsoleLeft(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, b := uplinkMachine(t)
	console := NewRuntime(b, RuntimeOptions{})
	res, err := ApplyUplink.Call(ctx, NewLocalRuntime(console), UplinkInput{Files: staticUplink, ConfirmWithin: 60}, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	console.mu.Lock()
	console.uplinkTimer.Stop()
	console.mu.Unlock()

	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	agent := NewRuntime(b, RuntimeOptions{Clock: clock, DriftInterval: 10 * time.Millisecond})
	if err := agent.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// Past the deadline but within the grace, the console may still be
	// putting it back itself.
	mu.Lock()
	now = res.Pending.Deadline.Add(uplinkGrace / 2)
	mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	if uplinkNow(t, b) != staticUplink[uplinkFile] {
		t.Fatal("the agent put the change back within the grace")
	}
	mu.Lock()
	now = res.Pending.Deadline.Add(uplinkGrace + time.Second)
	mu.Unlock()
	waitForUplink(t, b, dhcpUplink[uplinkFile])
}
