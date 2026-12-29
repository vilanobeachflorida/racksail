//go:build linux

package shellhost

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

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

// The command the SSH server runs for a sign-in makes itself non-dumpable
// before it joins the host: it runs as the account's user outside the
// sandbox, and the account's programs, as the same user, mustn't be able
// to write its memory and run code there. The sign-in runs in a process of
// its own, as the SSH server starts it, and the host checks it from outside
// while it waits.
func TestSignInIsNotDumpable(t *testing.T) {
	sock := filepath.Join(shortDir(t), "acme.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	checked := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			checked <- err
			return
		}
		defer conn.Close()
		checked <- checkPeerGuarded(conn.(*net.UnixConn))
		if _, err := system.ReadShellHello(bufio.NewReader(conn)); err == nil {
			_ = system.WriteShellFrame(conn, system.ShellFrameExit, system.ShellExitCode(0))
		}
	}()
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignInProcess$", "-test.v")
	cmd.Env = append(os.Environ(), signInSocketEnv+"="+sock)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the sign-in: %v\n%s", err, out)
	}
	select {
	case err := <-checked:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the sign-in never reached the host")
	}
	if !strings.Contains(string(out), "guarded=true code=0") {
		t.Errorf("the sign-in reported %s", out)
	}
}

// signInSocketEnv tells TestSignInProcess where the test's host listens.
const signInSocketEnv = "RACKSAIL_TEST_SHELL_SOCKET"

// TestSignInProcess is the sign-in TestSignInIsNotDumpable starts.
func TestSignInProcess(t *testing.T) {
	sock := os.Getenv(signInSocketEnv)
	if sock == "" {
		t.Skip("started by TestSignInIsNotDumpable")
	}
	shellSocket = func(string) string { return sock }
	env := map[string]string{"SSH_ORIGINAL_COMMAND": "true"}
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	code := signIn(context.Background(), "acme", func(k string) string { return env[k] }, devNull, io.Discard, os.Stderr)
	ok, err := guarded()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("guarded=%v code=%d\n", ok, code)
}

// checkPeerGuarded checks, from outside, that the process at the other
// end of a connection can't be got at by another process of its user:
// /proc/<pid>/mem doesn't open for writing. Root may open it anyway, so
// the check only means something for a user who isn't.
func checkPeerGuarded(conn *net.UnixConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if credErr != nil {
		return credErr
	}
	if os.Geteuid() == 0 {
		return nil
	}
	mem := fmt.Sprintf("/proc/%d/mem", cred.Pid)
	f, err := os.OpenFile(mem, os.O_RDWR, 0)
	if err == nil {
		f.Close()
		return fmt.Errorf("%s opened for writing: the sign-in is dumpable", mem)
	}
	if !errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("opening %s: %v", mem, err)
	}
	return nil
}

// A program's session runs that program alone, on a terminal of its own,
// in the person's directory, and tells it how it reaches the panel's
// tools. It goes on where it was left only when it left something.
func TestProgramSessions(t *testing.T) {
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skip("no pseudo-terminals here")
	}
	h := startProgram(t, Program{
		Name: "test", Path: "/bin/sh", Dir: "work", Env: []string{"EXTRA=yes"},
		Args: func(s ProgramSession) []string {
			return []string{"-c", `stty size; pwd; echo "$HOME $USER $TERM $EXTRA"; echo "$@"; exit 3`, "program", fmt.Sprint(s.Continue), strings.Join(s.Tools, " ")}
		},
		Left: func(home string) bool {
			_, err := os.Stat(filepath.Join(home, "left"))
			return err == nil
		},
	})
	run := func(mode string) string {
		t.Helper()
		c := h.dial(t, system.ShellHello{Command: mode + " terminal-one", PTY: true, Term: "vt100", Cols: 90, Rows: 30})
		out, err := io.ReadAll(c)
		if err != nil {
			t.Fatal(err)
		}
		if code, ended := c.ExitCode(); !ended || code != 3 {
			t.Errorf("%s ended %v with %d", mode, ended, code)
		}
		return strings.ReplaceAll(string(out), "\r\n", "\n")
	}
	tools := "/usr/bin/racksail program tools --socket " + h.tools + " --session terminal-one"
	want := "30 90\n" + h.home + "/work\n" + h.home + " racksail-term-0123456789ab vt100 yes\n"
	if got := run("new"); got != want+"false "+tools+"\n" {
		t.Errorf("a new session showed %q", got)
	}
	if got := run("continue"); got != want+"false "+tools+"\n" {
		t.Errorf("going on with nothing left showed %q", got)
	}
	if err := os.WriteFile(filepath.Join(h.home, "left"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run("continue"); got != want+"true "+tools+"\n" {
		t.Errorf("going on showed %q", got)
	}
	if got := run("new"); got != want+"false "+tools+"\n" {
		t.Errorf("a new session after that showed %q", got)
	}
}

// A program that doesn't read what is typed ends with its connection all
// the same, and its host with it.
func TestProgramsThatReadNothingEnd(t *testing.T) {
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skip("no pseudo-terminals here")
	}
	h := startProgram(t, Program{
		Name: "test", Path: "/bin/sh",
		Args: func(ProgramSession) []string { return []string{"-c", "stty raw -echo; echo up; exec sleep 600"} },
	})
	c := h.dial(t, system.ShellHello{Command: "new terminal-one", PTY: true, Term: "vt100", Cols: 80, Rows: 24})
	if line, err := bufio.NewReader(c).ReadString('\n'); err != nil || strings.TrimSpace(line) != "up" {
		t.Fatalf("the program showed %q, %v", line, err)
	}
	// More than a terminal holds for its program.
	if _, err := c.Write(bytes.Repeat([]byte("x"), 8*system.MaxShellFrame)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	select {
	case <-h.ended:
		t.Fatal("the host ended before its connection")
	default:
	}
	c.Close()
	select {
	case <-h.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the program goes on without its connection")
	}
}
