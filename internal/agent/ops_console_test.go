package agent

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/packaging/motd"
)

// consoleMachine is a simulated server whose first console runs.
func consoleMachine(t *testing.T) (*sim.Machine, *system.Backend) {
	t.Helper()
	ctx := context.Background()
	m := sim.New(sim.Options{})
	b := m.Backend()
	unit := "[Unit]\nDescription=Getty on %I\n\n[Service]\nExecStart=-/sbin/agetty -o '-p -- \\\\u' --noclear - $TERM\n"
	if err := b.Files.WriteFile(ctx, system.UnitDir+"/getty@.service", []byte(unit), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, consoleUnit); err != nil {
		t.Fatal(err)
	}
	return m, b
}

// called reports whether the machine saw op on target since the last reset.
func called(m *sim.Machine, op, target string) bool {
	return slices.ContainsFunc(m.Calls(), func(c sim.Call) bool { return c.Area+"."+c.Op == op && c.Target == target })
}

func readFile(t *testing.T, b *system.Backend, p string) string {
	t.Helper()
	data, err := b.Files.ReadFile(context.Background(), p, 0)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeFile(t *testing.T, b *system.Backend, p, content string, mode fs.FileMode) {
	t.Helper()
	if err := b.Files.WriteFile(context.Background(), p, []byte(content), mode, system.Owner{}); err != nil {
		t.Fatal(err)
	}
}

// The status screen goes in /usr/local/lib/systemd/system, where an
// administrator's drop-ins in /etc override it, and the running console
// restarts only when its drop-in changed.
func TestInstallConsoleScreen(t *testing.T) {
	ctx := context.Background()
	m, b := consoleMachine(t)
	c := NewLocal(b, nil)
	in := ConsoleScreenInput{Binary: "/usr/local/bin/racksail"}
	if res, err := InstallConsoleScreen.Call(ctx, c, in, CallOptions{}); err != nil || !res.Changed || len(res.Effects) != 2 {
		t.Fatalf("install = %+v, %v", res, err)
	}
	if got := readFile(t, b, motd.ConsoleDropInPath); got != string(motd.ConsoleDropIn(in.Binary)) {
		t.Errorf("drop-in = %q", got)
	}
	if _, err := b.Files.Stat(ctx, system.UnitDir+"/"+consoleUnit+".d"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("something went in /etc: %v", err)
	}
	if !called(m, "units.daemon_reload", "") || !called(m, "units.restart", consoleUnit) {
		t.Errorf("calls = %v", m.Calls())
	}

	m.ResetCalls()
	if res, err := InstallConsoleScreen.Call(ctx, c, in, CallOptions{}); err != nil || res.Changed {
		t.Errorf("installing it again = %+v, %v", res, err)
	}
	// Only the login message's script changed: the console keeps running.
	writeFile(t, b, motd.Path, "#!/bin/sh\n", 0o755)
	if res, err := InstallConsoleScreen.Call(ctx, c, in, CallOptions{}); err != nil || !res.Changed || len(res.Effects) != 1 {
		t.Errorf("a changed script = %+v, %v", res, err)
	}
	if called(m, "units.restart", consoleUnit) || called(m, "units.daemon_reload", "") {
		t.Errorf("calls = %v", m.Calls())
	}
}

// What an install wrote is written again when this version writes it
// differently, for the binary the drop-in runs, without restarting the
// console that asks; nothing is written where an install put nothing.
func TestRefreshConsoleScreen(t *testing.T) {
	ctx := context.Background()
	m, b := consoleMachine(t)
	c := NewLocal(b, nil)
	// A server the package set up has its drop-in in /usr/lib.
	if res, err := RefreshConsoleScreen.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("refresh without an install = %+v, %v", res, err)
	}
	for _, p := range []string{motd.ConsoleDropInPath, motd.Path} {
		if _, err := b.Files.Stat(ctx, p); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s was written: %v", p, err)
		}
	}

	// An earlier version's drop-in and script, for a binary elsewhere.
	const binary = "/opt/racksail/bin/racksail"
	old := "[Service]\nExecStart=\nExecStart=-" + binary + " console\n"
	for _, dir := range []string{path.Dir(motd.ConsoleDropInPath), path.Dir(motd.Path)} {
		if err := mkdirAll(ctx, b.Files, dir); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, b, motd.ConsoleDropInPath, old, 0o644)
	writeFile(t, b, motd.Path, "#!/bin/sh\nexec racksail motd --old\n", 0o755)
	m.ResetCalls()
	check, err := RefreshConsoleScreen.Call(ctx, c, Empty{}, CallOptions{Check: true})
	if err != nil || !check.Changed || len(check.Effects) != 2 || readFile(t, b, motd.ConsoleDropInPath) != old {
		t.Fatalf("check = %+v, %v", check, err)
	}
	if res, err := RefreshConsoleScreen.Call(ctx, c, Empty{}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("refresh = %+v, %v", res, err)
	}
	if got := readFile(t, b, motd.ConsoleDropInPath); got != string(motd.ConsoleDropIn(binary)) {
		t.Errorf("drop-in = %q", got)
	}
	if got := readFile(t, b, motd.Path); got != string(motd.Script) {
		t.Errorf("script = %q", got)
	}
	if !called(m, "units.daemon_reload", "") || called(m, "units.restart", consoleUnit) {
		t.Errorf("calls = %v", m.Calls())
	}
	if res, err := RefreshConsoleScreen.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("refreshing again = %+v, %v", res, err)
	}

	// A script the administrator removed stays removed, and a drop-in
	// that no longer runs racksail console is theirs.
	if err := b.Files.Remove(ctx, motd.Path); err != nil {
		t.Fatal(err)
	}
	if res, err := RefreshConsoleScreen.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("refresh without the script = %+v, %v", res, err)
	}
	theirs := "[Service]\nExecStart=\nExecStart=-/sbin/agetty --autologin ops --noclear %I $TERM\n"
	writeFile(t, b, motd.ConsoleDropInPath, theirs, 0o644)
	if res, err := RefreshConsoleScreen.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed || readFile(t, b, motd.ConsoleDropInPath) != theirs {
		t.Errorf("refresh over an administrator's drop-in = %+v, %v", res, err)
	}
}
