package linux

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// lockVar has the test binary be another process that takes a lock, as locks
// don't keep a process from its own.
const lockVar = "RACKSAIL_TEST_LOCK"

// TestAnotherProcess is that process. It says whether it got the lock, and
// has it until its input ends.
func TestAnotherProcess(t *testing.T) {
	name := os.Getenv(lockVar)
	if name == "" {
		t.Skip("only for the tests that start it")
	}
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	switch err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK}); {
	case err == nil:
		fmt.Println("locked")
	case errors.Is(err, unix.EAGAIN), errors.Is(err, unix.EACCES):
		fmt.Println("busy")
	default:
		t.Fatal(err)
	}
	io.Copy(io.Discard, os.Stdin)
}

// takeElsewhere has another process take a file's lock, and reports whether
// it got it. The process ends with done.
func takeElsewhere(t *testing.T, name string) (got bool, done func()) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAnotherProcess$")
	cmd.Env = append(os.Environ(), lockVar+"="+name)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "locked\n" && line != "busy\n" {
		t.Fatalf("the other process said %q, %v", line, err)
	}
	return line == "locked\n", func() {
		t.Helper()
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
}

// withLocks is a server that has dpkg, and the paths of its locks.
func withLocks(t *testing.T) (p *packages, locks []string) {
	t.Helper()
	p = &packages{h: &host{root: t.TempDir()}}
	if err := os.MkdirAll(p.h.path("/var/lib/dpkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range packageLocks {
		locks = append(locks, p.h.path(name))
	}
	return p, locks
}

func isChanging(t *testing.T, p *packages, when string, want bool) {
	t.Helper()
	if got, err := system.PackageWatcher(p).Changing(t.Context()); err != nil || got != want {
		t.Errorf("%s: changing = %v, %v", when, got, err)
	}
}

// Whoever changes the server's packages is seen by the lock they hold, which
// asking about leaves with them.
func TestPackagesChanging(t *testing.T) {
	isChanging(t, &packages{h: &host{root: t.TempDir()}}, "without dpkg", false)
	p, locks := withLocks(t)
	isChanging(t, p, "before anything took a lock", false)
	for _, name := range locks {
		if err := os.WriteFile(name, nil, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	isChanging(t, p, "with nothing under way", false)
	for _, name := range locks {
		got, done := takeElsewhere(t, name)
		if !got {
			t.Fatalf("the other process didn't get %s", name)
		}
		isChanging(t, p, "while another has "+name, true)
		isChanging(t, p, "asked again", true)
		done()
		isChanging(t, p, "once it is done", false)
	}
}

// While the packages are held nobody gets the lock that apt and dpkg take
// first, and who has either of their locks keeps the packages from being
// held.
func TestHoldPackages(t *testing.T) {
	hold := func(p *packages) (func(), error) { return system.PackageWatcher(p).Hold(t.Context()) }
	if release, err := hold(&packages{h: &host{root: t.TempDir()}}); err != nil {
		t.Errorf("without dpkg: %v", err)
	} else {
		release()
	}
	p, locks := withLocks(t)
	elsewhere := func(when string, want bool) {
		t.Helper()
		got, done := takeElsewhere(t, locks[0])
		defer done()
		if got != want {
			t.Errorf("%s: another process got the lock: %v", when, got)
		}
	}
	first, err := hold(p)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere("while the packages are held", false)
	// Its own hold is nobody changing them, and looking leaves it alone.
	isChanging(t, p, "while they are held", false)
	elsewhere("after a look", false)
	second, err := hold(p)
	if err != nil {
		t.Fatal(err)
	}
	first()
	first()
	elsewhere("while one of two still holds them", false)
	second()
	elsewhere("once they are free", true)

	for _, name := range locks {
		_, done := takeElsewhere(t, name)
		if _, err := hold(p); !errors.Is(err, system.ErrChanging) {
			t.Errorf("while another has %s: %v", name, err)
		}
		done()
		elsewhere("after that", true)
	}
	third, err := hold(p)
	if err != nil {
		t.Fatalf("afterwards: %v", err)
	}
	defer third()
	// One who only looks at dpkg's own lock is seen all the same.
	_, done := takeElsewhere(t, locks[1])
	defer done()
	isChanging(t, p, "while they are held and dpkg runs by itself", true)
}
