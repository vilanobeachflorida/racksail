package sim

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func journalOf(t *testing.T, b *system.Backend, unit string) string {
	t.Helper()
	page, err := b.Journal.Read(context.Background(), system.JournalQuery{Units: []string{unit}})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range page.Entries {
		lines = append(lines, e.Message)
	}
	return strings.Join(lines, "\n")
}

// systemd-run schedules timers, hands the units modules simulate to them,
// and runs any other command as the machine runs programs.
func TestTransientUnits(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	run := func(args ...string) (system.Output, error) {
		return b.Exec.Run(ctx, system.Command{Path: "/usr/bin/systemd-run", Args: args})
	}

	out, err := run("--unit=racksail-restart", "--collect", "--quiet", "--on-active=30s", "--timer-property=AccuracySec=1s", "/usr/bin/true")
	if err != nil || len(out.Stdout) != 0 {
		t.Fatalf("a timer: %q, %v", out.Stdout, err)
	}
	if got := journalOf(t, b, "racksail-restart.timer"); !strings.Contains(got, "/usr/bin/true --on-active=30s") {
		t.Errorf("the timer's journal: %q", got)
	}

	var seen TransientUnit
	RegisterTransient("racksail-test-", func(ctx context.Context, m *Machine, u TransientUnit) (system.Output, error) {
		seen = u
		return system.Output{ExitCode: 3}, nil
	})
	defer func() {
		transientsMu.Lock()
		delete(transients, "racksail-test-")
		transientsMu.Unlock()
	}()
	_, err = run("--wait", "--unit=racksail-test-a1.service", "--slice=racksail.slice", "--uid=nobody",
		"--property=BindPaths=/a:/b", "--property", "BindPaths=/c:/d", "--property=Nice=19", "--", "/bin/sh", "/build/build.sh")
	var exit *system.ExitError
	if !errors.As(err, &exit) || exit.ExitCode != 3 || !strings.Contains(exit.Stderr, "status=3") {
		t.Fatalf("a failed unit: %v", err)
	}
	if seen.Unit != "racksail-test-a1.service" || !seen.Wait || seen.Slice != "racksail.slice" || seen.UID != "nobody" ||
		strings.Join(seen.Properties["BindPaths"], " ") != "/a:/b /c:/d" || seen.Property("Nice") != "19" ||
		strings.Join(seen.Command, " ") != "/bin/sh /build/build.sh" {
		t.Errorf("the unit as parsed: %+v", seen)
	}

	m.SetProgram("/usr/bin/hello", func(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("hello " + strings.Join(cmd.Args, " ") + "\n")}, nil
	})
	if _, err := run("--wait", "--unit=greet", "/usr/bin/hello", "world"); err != nil {
		t.Fatal(err)
	}
	if got := journalOf(t, b, "greet.service"); got != "hello world" {
		t.Errorf("the command's output went to %q", got)
	}
	// With --pipe, what it prints comes back instead, with its status.
	out, err = run("--wait", "--pipe", "--quiet", "--unit=greet-piped", "/usr/bin/hello", "again")
	if err != nil || string(out.Stdout) != "hello again\n" {
		t.Errorf("a piped command: %q, %v", out.Stdout, err)
	}
	if got := journalOf(t, b, "greet-piped.service"); got != "" {
		t.Errorf("a piped command's output went to the journal too: %q", got)
	}
	m.SetProgram("/usr/bin/fail", func(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("partly\n"), ExitCode: 2}, nil
	})
	if out, err := run("--wait", "--pipe", "--quiet", "--unit=fails", "/usr/bin/fail"); !errors.As(err, &exit) || exit.ExitCode != 2 || string(out.Stdout) != "partly\n" {
		t.Errorf("a piped command that fails: %q, %v", out.Stdout, err)
	}
	if _, err := run("--wait", "--unit=other", "/usr/bin/nothing-here"); !errors.As(err, &exit) {
		t.Errorf("a command nobody simulates: %v", err)
	}
	if _, err := run("--wait", "--unit=empty"); !errors.As(err, &exit) {
		t.Errorf("no command: %v", err)
	}
}

// systemd puts variables into a command before it runs it, which takes code
// with a $ of its own apart, unless it is told to leave the command alone.
func TestSystemdRunExpandsTheCommand(t *testing.T) {
	code := `$total = 3; echo "$total of ${MAX}, $$5";`
	for _, tc := range []struct{ args, want []string }{
		{[]string{"php", "-r", code}, []string{"php", "-r"}},
		{[]string{"--expand-environment=no", "--setenv=MAX=9", "php", "-r", code}, []string{"php", "-r", code}},
		{[]string{"--expand-environment", "no", "php", "-r", code}, []string{"php", "-r", code}},
		{[]string{"--expand-environment=yes", "--setenv=MAX=9", "echo", "of ${MAX}, $$5 $total ${NONE}."}, []string{"echo", "of 9, $5 $total ."}},
		{[]string{"--setenv=FLAGS=-a -b", "--setenv", "DIR=/srv", "ls", "$FLAGS", "${FLAGS}", "${DIR}/a", "$NONE", "end$"}, []string{"ls", "-a", "-b", "-a -b", "/srv/a", "end$"}},
	} {
		u, err := ParseSystemdRun(tc.args)
		if err != nil || !slices.Equal(u.Command, tc.want) {
			t.Errorf("systemd-run %q runs %q, %v; want %q", tc.args, u.Command, err, tc.want)
		}
	}
	if u, err := ParseSystemdRun([]string{"$NONE"}); err == nil {
		t.Errorf("a command with nothing left of it: %+v", u)
	}
}

// A unit reports the slice it runs in, system.slice unless it names
// another, and a slice holds the slices below it.
func TestUnitSlices(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	if err := b.Units.WriteUnit(ctx, "racksail-site-blog-www.service", []byte("[Service]\nSlice=racksail-accounts-blog.slice\nExecStart=/bin/true\n")); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.WriteUnit(ctx, "plain.service", []byte("[Service]\nExecStart=/bin/true\n")); err != nil {
		t.Fatal(err)
	}
	site, err := b.Units.Status(ctx, "racksail-site-blog-www.service")
	if err != nil || site.Slice != "racksail-accounts-blog.slice" {
		t.Fatalf("site = %+v, %v", site, err)
	}
	if !site.InSlice("racksail-accounts-blog.slice") || !site.InSlice("racksail-accounts.slice") || site.InSlice("racksail-accounts-blo.slice") || site.InSlice("racksail-accounts-blogs.slice") {
		t.Errorf("the site's slice %s is wrongly placed", site.Slice)
	}
	if plain, _ := b.Units.Status(ctx, "plain.service"); plain.Slice != "system.slice" {
		t.Errorf("plain = %+v", plain)
	}
	if missing, _ := b.Units.Status(ctx, "missing.service"); missing.Slice != "" || missing.InSlice("system.slice") {
		t.Errorf("missing = %+v", missing)
	}
}

// A module that registers a systemd-run of its own after this package's
// doesn't take the units other modules simulate: those still reach their
// simulation, while every other unit runs the module's program.
func TestTransientUnitsOutliveAnotherSystemdRun(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	programsMu.RLock()
	generic := programs[systemdRunPath]
	programsMu.RUnlock()
	RegisterProgram(systemdRunPath, func(context.Context, *Machine, system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("replaced\n")}, nil
	})
	RegisterTransient("racksail-other-", func(context.Context, *Machine, TransientUnit) (system.Output, error) {
		return system.Output{Stdout: []byte("simulated\n")}, nil
	})
	defer func() {
		RegisterProgram(systemdRunPath, generic)
		transientsMu.Lock()
		delete(transients, "racksail-other-")
		transientsMu.Unlock()
	}()
	run := func(args ...string) string {
		t.Helper()
		out, err := b.Exec.Run(ctx, system.Command{Path: systemdRunPath, Args: args})
		if err != nil {
			t.Fatal(err)
		}
		return string(out.Stdout)
	}
	if got := run("--wait", "--unit=racksail-other-1.service", "--", "/bin/true"); got != "simulated\n" {
		t.Errorf("a simulated unit ran %q", got)
	}
	if got := run("--wait", "--unit=racksail-deploy-1.service", "--", "/bin/true"); got != "replaced\n" {
		t.Errorf("another unit ran %q", got)
	}
}

// A unit that a systemd-run waits for is there while it runs. It outlives one
// that is ended before it, as the real one does, and is stopped then.
func TestTransientUnitsThatAreGivenUp(t *testing.T) {
	m, b := newMachine(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var during []system.UnitState
	RegisterTransient("racksail-long-", func(ctx context.Context, m *Machine, u TransientUnit) (system.Output, error) {
		var err error
		if during, err = m.Backend().Units.List(ctx, "racksail-long-*"); err != nil {
			t.Error(err)
		}
		// The name is taken until it ends.
		if _, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/systemd-run", Args: []string{"--wait", "--unit=" + u.Unit, "/usr/bin/true"}}); err == nil || !strings.Contains(err.Error(), "already loaded") {
			t.Errorf("a second unit of the same name: %v", err)
		}
		if u.Property("Nice") == "" {
			return system.Output{}, nil
		}
		cancel()
		<-ctx.Done()
		return system.Output{}, ctx.Err()
	})
	defer RegisterTransient("racksail-long-", nil)
	stopped := func() bool {
		return slices.ContainsFunc(m.Calls(), func(c Call) bool {
			return c.Area == "units" && c.Op == "stop" && c.Target == "racksail-long-1.service"
		})
	}
	run := func(args ...string) error {
		_, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/systemd-run", Args: append(append([]string{"--wait", "--unit=racksail-long-1", "--slice=racksail-backups.slice"}, args...), "/usr/bin/true")})
		return err
	}
	if err := run(); err != nil || stopped() {
		t.Errorf("a unit that ended: %v, stopped %v", err, stopped())
	}
	if len(during) != 1 || !during[0].Active() || during[0].Slice != "racksail-backups.slice" {
		t.Errorf("while it ran: %+v", during)
	}
	if err := run("--property=Nice=19"); !errors.Is(err, context.Canceled) || !stopped() {
		t.Errorf("a unit that was given up: %v, stopped %v", err, stopped())
	}
	if left, err := b.Units.List(context.Background(), "racksail-long-*"); err != nil || len(left) > 0 {
		t.Errorf("left: %+v, %v", left, err)
	}
}
