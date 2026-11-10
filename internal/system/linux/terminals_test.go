package linux

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The sign-in prompt starts as login(1) on a terminal of its own, told
// where the person connected from and nothing else.
func TestRootTerminal(t *testing.T) {
	ctx := context.Background()
	var started []PTYCommand
	term := &terminals{h: &host{root: t.TempDir()}, start: func(c PTYCommand) (system.Console, error) {
		started = append(started, c)
		ptm, pts := socketPair(t)
		pts.Close()
		t.Cleanup(func() { ptm.Close() })
		return &PTY{ptm: ptm, done: make(chan struct{})}, nil
	}}
	if _, err := term.Root(ctx, system.TerminalOptions{From: "203.0.113.9", Cols: 132, Rows: 43}); err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 {
		t.Fatalf("started %+v", started)
	}
	c := started[0]
	if c.Path != "/bin/login" || strings.Join(c.Args, " ") != "-h 203.0.113.9" || c.Dir != "/" || c.Cols != 132 || c.Rows != 43 {
		t.Errorf("login started as %+v", c)
	}
	if strings.Join(c.Env, " ") != "TERM=xterm-256color LANG=C.UTF-8 PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" {
		t.Errorf("login's environment = %q", c.Env)
	}
	// Without an address it isn't told one; with options a terminal can't
	// have, nothing starts.
	if _, err := term.Root(ctx, system.TerminalOptions{}); err != nil || len(started) != 2 || len(started[1].Args) != 0 || started[1].Cols != 80 || started[1].Rows != 24 {
		t.Errorf("a prompt from nowhere = %+v, %v", started, err)
	}
	for _, opts := range []system.TerminalOptions{{From: "-f root"}, {Cols: 5000}, {Term: "x;y"}} {
		if _, err := term.Root(ctx, opts); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("%+v = %v", opts, err)
		}
	}
	if len(started) != 2 {
		t.Errorf("started %d prompts", len(started))
	}
}

// shortRoot is a machine root whose path leaves room for a socket's name
// below it, which is at most 104 bytes long on some systems.
func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// An account's terminal is a session with its shell host, through the
// socket systemd starts the host from.
func TestAccountTerminal(t *testing.T) {
	ctx := context.Background()
	root := shortRoot(t)
	term := &terminals{h: &host{root: root}}
	if _, err := term.Account(ctx, "acme", system.TerminalOptions{}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("without a shell host = %v", err)
	}
	sock := filepath.Join(root, "run/racksail-shell/acme.sock")
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := term.Account(ctx, "acme", system.TerminalOptions{}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a file where the socket would be = %v", err)
	}
	os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	hellos := make(chan system.ShellHello, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		h, err := system.ReadShellHello(r)
		if err != nil {
			t.Error(err)
			return
		}
		hellos <- h
		typ, data, err := system.ReadShellFrame(r, make([]byte, system.MaxShellFrame))
		if err != nil || typ != system.ShellFrameInput {
			t.Errorf("frame = %q, %v", typ, err)
			return
		}
		_ = system.WriteShellFrame(conn, system.ShellFrameOutput, append([]byte("you typed "), data...))
		_ = system.WriteShellFrame(conn, system.ShellFrameExit, system.ShellExitCode(0))
	}()
	con, err := term.Account(ctx, "acme", system.TerminalOptions{Cols: 100, Rows: 30, Dir: "sites/a"})
	if err != nil {
		t.Fatal(err)
	}
	defer con.Close()
	if _, err := con.Write([]byte("ls")); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(con)
	if err != nil || string(out) != "you typed ls" {
		t.Errorf("the terminal showed %q, %v", out, err)
	}
	h := <-hellos
	if !h.PTY || h.Cols != 100 || h.Rows != 30 || h.Dir != "sites/a" || h.Term != "xterm-256color" || h.Lang != "C.UTF-8" || h.Command != "" {
		t.Errorf("the host was asked for %+v", h)
	}
	if _, err := term.Account(ctx, "../etc", system.TerminalOptions{}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a slug that climbs out = %v", err)
	}
	if _, err := term.Account(ctx, "acme", system.TerminalOptions{Dir: "../other"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a folder outside the account = %v", err)
	}
}
