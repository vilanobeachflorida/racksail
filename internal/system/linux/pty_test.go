package linux

import (
	"errors"
	"io"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// socketPair returns two connected sockets as files, which stand in for a
// pseudo-terminal's sides where what is tested doesn't need a terminal.
func socketPair(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	return os.NewFile(uintptr(fds[0]), "ptm"), os.NewFile(uintptr(fds[1]), "pts")
}

// startTest starts a shell command the way StartPTY starts a program, on a
// socket pair.
func startTest(t *testing.T, script string) *PTY {
	t.Helper()
	ptm, term := socketPair(t)
	p, err := startOn(ptm, term, PTYCommand{Path: "/bin/sh", Args: []string{"-c", script}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: "/"},
		&syscall.SysProcAttr{Setsid: true})
	term.Close()
	if err != nil {
		ptm.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

// readAll reads what a program writes until it ends, or fails the test
// after a while.
func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(r)
		done <- result{data, err}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatal(res.err)
		}
		return string(res.data)
	case <-time.After(10 * time.Second):
		t.Fatal("the program didn't end")
		return ""
	}
}

// A program started on a terminal reads what is typed and writes what is
// read back, until it exits with its own code.
func TestPTYCarriesAProgramsInputAndOutput(t *testing.T) {
	p := startTest(t, `read line; echo "got $line"; exit 7`)
	if _, err := p.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	if out := readAll(t, p); out != "got hello\n" {
		t.Errorf("output = %q", out)
	}
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the program didn't end")
	}
	if code := p.ExitCode(); code != 7 {
		t.Errorf("exit code = %d", code)
	}
	// Reading once it ended and closing it again are no errors.
	if n, err := p.Read(make([]byte, 8)); n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("reading after the end = %d, %v", n, err)
	}
	if err := p.Close(); err != nil {
		t.Error(err)
	}
}

// Closing a terminal whose program keeps running ends the program and
// everything it started in its session.
func TestPTYCloseEndsTheSession(t *testing.T) {
	p := startTest(t, `sleep 60 & sleep 60; echo never`)
	start := time.Now()
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the program outlived its terminal")
	}
	if code := p.ExitCode(); code == 0 {
		t.Error("a killed program exited as if it finished")
	}
	if took := time.Since(start); took > 8*time.Second {
		t.Errorf("closing took %s", took)
	}
	// What the program started in its session went with it, once it is
	// reaped.
	deadline := time.Now().Add(5 * time.Second)
	for err := syscall.Kill(-p.cmd.Process.Pid, 0); !errors.Is(err, syscall.ESRCH); err = syscall.Kill(-p.cmd.Process.Pid, 0) {
		if time.Now().After(deadline) {
			t.Fatalf("the session's processes are still there: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A program that can't start is an error, not a terminal.
func TestPTYStartFails(t *testing.T) {
	ptm, term := socketPair(t)
	defer ptm.Close()
	defer term.Close()
	if _, err := startOn(ptm, term, PTYCommand{Path: "/nonexistent/shell"}, &syscall.SysProcAttr{Setsid: true}); err == nil {
		t.Error("a program that isn't there started")
	}
}
