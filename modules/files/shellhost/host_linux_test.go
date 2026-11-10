//go:build linux

package shellhost

import (
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An interactive session, as the web terminal and an SSH sign-in with a
// terminal open, is a login shell on a pseudo-terminal of its own, sized
// as the client says.
func TestTerminalSessions(t *testing.T) {
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skip("no pseudo-terminals here")
	}
	h := startHost(t, time.Minute)
	conn, err := net.Dial("unix", h.sock)
	if err != nil {
		t.Fatal(err)
	}
	client, err := system.DialShell(conn, system.ShellHello{PTY: true, Cols: 100, Rows: 40, Term: "dumb", Dir: "site"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var shown strings.Builder
	read := make(chan error, 1)
	lines := make(chan string, 64)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := client.Read(buf)
			if n > 0 {
				lines <- string(buf[:n])
			}
			if err != nil {
				read <- err
				return
			}
		}
	}()
	waitFor := func(want string) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for !strings.Contains(shown.String(), want) {
			select {
			case s := <-lines:
				shown.WriteString(s)
			case <-deadline:
				t.Fatalf("waited for %q; the terminal shows %q", want, shown.String())
			}
		}
	}
	if _, err := client.Write([]byte("stty size; pwd; tty\n")); err != nil {
		t.Fatal(err)
	}
	waitFor("40 100")
	waitFor(h.home + "/site")
	waitFor("/dev/pts/")
	if err := client.Resize(120, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write([]byte("stty size\n")); err != nil {
		t.Fatal(err)
	}
	waitFor("50 120")
	if _, err := client.Write([]byte("exit 4\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for ended := false; !ended; {
		select {
		case <-read:
			ended = true
		case s := <-lines:
			shown.WriteString(s)
		case <-deadline:
			t.Fatal("the session didn't end")
		}
	}
	if code, exited := client.ExitCode(); !exited || code != 4 {
		t.Errorf("exit = %d, %v", code, exited)
	}
}
