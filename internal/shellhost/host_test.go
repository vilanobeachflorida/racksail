package shellhost

import (
	"bufio"
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// testHost serves sessions on a socket in a temporary directory, as
// systemd would pass it, with an account's directory of its own.
type testHost struct {
	sock, home string
	cancel     context.CancelFunc
	done       chan error
}

// shortDir is a temporary directory whose path leaves room for a socket's
// name below it, which is at most 104 bytes long on some systems.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	// The shell reports where it is without links, so the test does too.
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func startHost(t *testing.T, idle time.Duration) *testHost {
	t.Helper()
	dir := shortDir(t)
	h := &testHost{sock: filepath.Join(dir, "acme.sock"), home: filepath.Join(dir, "home"), done: make(chan error, 1)}
	if err := os.MkdirAll(filepath.Join(h.home, "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", h.sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- Serve(ctx, ln, Options{Account: "acme", Home: h.home, Shell: "/bin/sh", Idle: idle}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(10 * time.Second):
			t.Error("the host didn't stop")
		}
	})
	return h
}

// joined is a sign-in joined to the test host, with what it showed.
func (h *testHost) join(t *testing.T, s JoinIO) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	s.Stdout, s.Stderr = &out, &errs
	if s.Stdin == nil {
		s.Stdin = strings.NewReader("")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code = join(ctx, h.sock, s)
	return code, out.String(), errs.String()
}

// A sign-in that runs a command with pipes, as scp, rsync and SFTP do,
// gets its output and errors apart and its exit code, with what it sends
// on the command's input.
func TestPipeSessions(t *testing.T) {
	h := startHost(t, time.Minute)
	code, out, errs := h.join(t, JoinIO{Command: `echo out; echo err >&2; cat; exit 5`, Stdin: strings.NewReader("piped\n")})
	if code != 5 || out != "out\npiped\n" || errs != "err\n" {
		t.Errorf("command = %d %q %q", code, out, errs)
	}
	// The command runs as the account would see it: in its directory, or
	// the folder asked for, with its own environment.
	code, out, _ = h.join(t, JoinIO{Command: `pwd; echo "$HOME $USER $LOGNAME $SHELL $TERM $LANG"`, Term: "vt100", Lang: "en_US.UTF-8"})
	if want := h.home + "\n" + h.home + " acme acme /bin/sh vt100 en_US.UTF-8\n"; code != 0 || out != want {
		t.Errorf("environment = %d %q, want %q", code, out, want)
	}
	// Racksail's sendmail comes first on the path, and PHP reads that it
	// sends with it after what it has built in.
	code, out, _ = h.join(t, JoinIO{Command: `echo "$PATH $PHP_INI_SCAN_DIR"`})
	if want := "/etc/racksail/generated/shell-acme/bin:/usr/local/bin:/usr/bin:/bin :/etc/racksail/generated/shell-acme/php.d\n"; code != 0 || out != want {
		t.Errorf("sendmail = %d %q, want %q", code, out, want)
	}
	// What an SSH client sends that the protocol doesn't take is dropped.
	code, out, _ = h.join(t, JoinIO{Command: `echo "$TERM $LANG"`, Term: "xterm; rm -rf ~", Lang: "C;id"})
	if code != 0 || out != "xterm-256color C.UTF-8\n" {
		t.Errorf("the client's words = %d %q", code, out)
	}
	// A login shell without a terminal reads its commands from its input.
	code, out, _ = h.join(t, JoinIO{Stdin: strings.NewReader("echo shell $0\nexit 2\n")})
	if code != 2 || !strings.Contains(out, "shell -sh") {
		t.Errorf("login shell = %d %q", code, out)
	}
}

// Where a session starts is the folder asked for when it is one, and the
// account's directory otherwise.
func TestSessionsStartWhereAsked(t *testing.T) {
	h := startHost(t, time.Minute)
	for dir, want := range map[string]string{"site": "site", "missing": "", "": ""} {
		conn, err := net.Dial("unix", h.sock)
		if err != nil {
			t.Fatal(err)
		}
		client, err := system.DialShell(conn, system.ShellHello{Command: "pwd", Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if _, err := out.ReadFrom(client); err != nil {
			t.Fatal(err)
		}
		client.Close()
		if got := strings.TrimSpace(out.String()); got != filepath.Join(h.home, want) {
			t.Errorf("starting in %q = %q", dir, got)
		}
	}
}

// A connection that doesn't start with a hello the host takes is told why
// and ends.
func TestBadHello(t *testing.T) {
	h := startHost(t, time.Minute)
	conn, err := net.Dial("unix", h.sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write([]byte(`{"version":1,"dir":"../../etc"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	buf := make([]byte, system.MaxShellFrame)
	typ, data, err := system.ReadShellFrame(r, buf)
	if err != nil || typ != system.ShellFrameError || !strings.HasPrefix(string(data), "racksail: ") {
		t.Fatalf("first frame = %q %q, %v", typ, data, err)
	}
	typ, data, err = system.ReadShellFrame(r, buf)
	if err != nil || typ != system.ShellFrameExit || !bytes.Equal(data, system.ShellExitCode(1)) {
		t.Errorf("last frame = %q %v, %v", typ, data, err)
	}
}

// What a session runs goes when its connection does, and the host stops
// once it has had no session for a while.
func TestSessionsEndWithTheirConnection(t *testing.T) {
	h := startHost(t, 300*time.Millisecond)
	conn, err := net.Dial("unix", h.sock)
	if err != nil {
		t.Fatal(err)
	}
	client, err := system.DialShell(conn, system.ShellHello{Command: "echo started; sleep 60"})
	if err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 8)
	if n, err := client.Read(line); err != nil || string(line[:n]) != "started\n" {
		t.Fatalf("read = %q, %v", line[:n], err)
	}
	client.Close()
	// With the sleep gone, the host has nothing left and stops by itself.
	select {
	case err := <-h.done:
		if err != nil {
			t.Errorf("the host stopped with %v", err)
		}
		h.done <- nil
	case <-time.After(10 * time.Second):
		t.Fatal("the host kept running with no session")
	}
}

// fakeHost is a shell host played by a test, which tells what it was
// asked for.
func fakeHost(t *testing.T) (string, <-chan system.ShellHello) {
	t.Helper()
	sock := filepath.Join(shortDir(t), "fake.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hellos := make(chan system.ShellHello, 4)
	var wg sync.WaitGroup
	// Cleanups run last first: the listener closes, then its loop ends.
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { ln.Close() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			h, err := system.ReadShellHello(bufio.NewReader(conn))
			if err == nil {
				hellos <- h
			}
			_ = system.WriteShellFrame(conn, system.ShellFrameExit, system.ShellExitCode(0))
			conn.Close()
		}
	}()
	return sock, hellos
}

// SFTP asked of the shell login runs Debian's SFTP server in the sandbox,
// since the SSH server's own can't reach it.
func TestJoinAsksForWhatTheClientRuns(t *testing.T) {
	sock, hellos := fakeHost(t)
	var out, errs bytes.Buffer
	if code := join(context.Background(), sock, JoinIO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errs, Command: "internal-sftp"}); code != 0 {
		t.Fatalf("join = %d %q", code, errs.String())
	}
	if h := <-hellos; h.Command != "/usr/lib/openssh/sftp-server" || h.PTY {
		t.Errorf("an SFTP sign-in asked for %+v", h)
	}
	if code := join(context.Background(), sock, JoinIO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errs, Command: "rsync --server -vlogDtpre.iLsfxCIvu . site/"}); code != 0 {
		t.Fatalf("join = %d %q", code, errs.String())
	}
	if h := <-hellos; h.Command != "rsync --server -vlogDtpre.iLsfxCIvu . site/" {
		t.Errorf("rsync asked for %+v", h)
	}
}

// Without its host, or for something that isn't an account, a sign-in is
// told so and ends.
func TestJoinWithoutAHost(t *testing.T) {
	var errs bytes.Buffer
	if code := join(context.Background(), filepath.Join(shortDir(t), "none.sock"), JoinIO{Stdin: strings.NewReader(""), Stdout: &errs, Stderr: &errs}); code != 1 ||
		!strings.Contains(errs.String(), "isn't available") {
		t.Errorf("no host = %d %q", code, errs.String())
	}
	errs.Reset()
	if code := Join(context.Background(), "../etc", JoinIO{Stdin: strings.NewReader(""), Stdout: &errs, Stderr: &errs}); code != 1 || !strings.Contains(errs.String(), "isn't an account") {
		t.Errorf("not an account = %d %q", code, errs.String())
	}
}
