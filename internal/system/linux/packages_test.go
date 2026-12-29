package linux

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Whoever changes the server's packages is seen by the lock they hold, which
// asking about leaves with them.
func TestPackagesChanging(t *testing.T) {
	const lockVar = "RACKSAIL_TEST_LOCK"
	if name := os.Getenv(lockVar); name != "" {
		// Another process, as locks don't keep one from its own.
		f, err := os.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK}); err != nil {
			t.Fatal(err)
		}
		fmt.Println("locked")
		io.Copy(io.Discard, os.Stdin)
		return
	}
	root := t.TempDir()
	p := &packages{h: &host{root: root}}
	changing := func(when string, want bool) {
		t.Helper()
		if got, err := system.PackageWatcher(p).Changing(t.Context()); err != nil || got != want {
			t.Errorf("%s: changing = %v, %v", when, got, err)
		}
	}
	changing("without dpkg", false)
	if err := os.MkdirAll(filepath.Join(root, "var/lib/dpkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range packageLocks {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	changing("with nothing under way", false)
	for _, name := range packageLocks {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPackagesChanging$")
		cmd.Env = append(os.Environ(), lockVar+"="+filepath.Join(root, name))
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
		if line, err := bufio.NewReader(out).ReadString('\n'); line != "locked\n" {
			t.Fatalf("the other process said %q, %v", line, err)
		}
		changing("while another has "+name, true)
		changing("asked again", true)
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		changing("once it is done", false)
	}
}
