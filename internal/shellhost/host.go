// Package shellhost runs accounts' shells. Its host is a service in an
// account's sandbox, which systemd starts from the account's shell socket
// when someone connects: the panel's terminal, through the agent, or an SSH
// sign-in of the account's shell login, through the command its ForceCommand
// runs. Every session is a shell as the account's user, with what its
// sites see, never anything outside the sandbox.
//
// A program host is the same for one program of one person instead of an
// account's shell (ServeProgram): its sessions run that program and nothing
// else, in a sandbox of the person's own, and can reach the tools the panel
// offers it for as long as the panel keeps them open.
package shellhost

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
)

// Options say how a host runs.
type Options struct {
	// Account is the account's slug, and Home its directory, where shells
	// start.
	Account string
	Home    string
	// Shell is the shell sessions run, /bin/bash.
	Shell string
	// Idle is how long the host waits for a connection once its last
	// session ended before it exits, which lets systemd stop it.
	Idle time.Duration
	Log  *slog.Logger

	// hello is how long a connection may take to say what it is for;
	// tests shorten it.
	hello time.Duration
}

// DefaultShell is what sessions run.
const DefaultShell = "/bin/bash"

// DefaultIdle is how long a host without sessions stays.
const DefaultIdle = 10 * time.Minute

// helloWait is how long a connection may take to say what it is for, which
// what connects does at once, so nothing keeps a host going by saying
// nothing.
const helloWait = 10 * time.Second

// Serve serves sessions on the listener systemd passed until the host has
// been idle for o.Idle or ctx ends.
func Serve(ctx context.Context, ln net.Listener, o Options) error {
	if o.Shell == "" {
		o.Shell = DefaultShell
	}
	if o.Idle <= 0 {
		o.Idle = DefaultIdle
	}
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if o.hello <= 0 {
		o.hello = helloWait
	}
	h := &host{o: o}
	return serve(ctx, ln, o.Idle, o.Idle, o.Log, h.session)
}

// serve runs a session for each connection the listener takes, until ctx
// ends, no session has run for the idle time since the last one ended, or
// none came at all in the time the first has. Only its loop takes
// connections, and it alone decides that it is over, so one that comes
// just then stays on systemd's socket, which starts the host anew for it.
func serve(ctx context.Context, ln net.Listener, first, idle time.Duration, log *slog.Logger, session func(context.Context, net.Conn)) error {
	timed, ok := ln.(deadliner)
	if !ok {
		return fmt.Errorf("a host serves a socket, not a %T: %w", ln, system.ErrInvalid)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	defer ln.Close()
	if err := timed.SetDeadline(time.Now().Add(first)); err != nil {
		return err
	}
	s := &sessions{ln: timed, idle: idle}
	for {
		conn, err := ln.Accept()
		switch {
		case err == nil:
			s.begin()
			go func() {
				defer s.end()
				session(ctx, conn)
			}()
		case ctx.Err() != nil:
			s.wg.Wait()
			return nil
		case errors.Is(err, os.ErrDeadlineExceeded):
			// The deadline is set as the last session ends, and sessions
			// begin nowhere else, so none runs now.
			log.Info("no session left; stopping", "idle", idle)
			return nil
		default:
			return err
		}
	}
}

// deadliner is a listener that can stop waiting for a connection.
type deadliner interface{ SetDeadline(t time.Time) error }

type host struct{ o Options }

// sessions counts a host's sessions, and has its listener wait no longer
// than the idle time once the last one ended.
type sessions struct {
	ln     deadliner
	idle   time.Duration
	mu     sync.Mutex
	active int
	wg     sync.WaitGroup
}

func (s *sessions) begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active++
	s.wg.Add(1)
	_ = s.ln.SetDeadline(time.Time{})
}

func (s *sessions) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
	s.wg.Done()
	if s.active == 0 {
		_ = s.ln.SetDeadline(time.Now().Add(s.idle))
	}
}

// readHello reads what a connection is for, which it has to say in time.
func readHello(conn net.Conn, r *bufio.Reader, wait time.Duration) (system.ShellHello, error) {
	if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		return system.ShellHello{}, err
	}
	hello, err := system.ReadShellHello(r)
	if err != nil {
		return hello, err
	}
	return hello, conn.SetReadDeadline(time.Time{})
}

// frames writes frames to a connection, one at a time.
type frames struct {
	mu   sync.Mutex
	conn io.Writer
}

func (f *frames) send(typ byte, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for len(data) > system.MaxShellFrame {
		if err := system.WriteShellFrame(f.conn, typ, data[:system.MaxShellFrame]); err != nil {
			return err
		}
		data = data[system.MaxShellFrame:]
	}
	return system.WriteShellFrame(f.conn, typ, data)
}

// session runs one connection's shell.
func (h *host) session(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReaderSize(conn, 64<<10)
	out := &frames{conn: conn}
	hello, err := readHello(conn, r, h.o.hello)
	if err != nil {
		_ = out.send(system.ShellFrameError, []byte("racksail: "+err.Error()+"\n"))
		_ = out.send(system.ShellFrameExit, system.ShellExitCode(1))
		return
	}
	dir := h.startDir(hello)
	env := h.environment(hello)
	var args []string
	arg0 := ""
	if hello.Command == "" {
		// A login shell, as a sign-in starts.
		arg0 = "-" + path.Base(h.o.Shell)
	} else {
		args = []string{"-c", hello.Command}
	}
	h.o.Log.Info("shell started", "pty", hello.PTY, "command", hello.Command != "")
	var code int
	if hello.PTY {
		code = h.runPTY(ctx, r, out, hello, args, arg0, env, dir)
	} else {
		code = h.runPipes(ctx, r, out, args, arg0, env, dir)
	}
	_ = out.send(system.ShellFrameExit, system.ShellExitCode(code))
}

// startDir is where a session starts: the folder the hello asks for, when
// it is one within the account's directory, or the account's directory.
func (h *host) startDir(hello system.ShellHello) string {
	dir := path.Join(h.o.Home, hello.StartDir())
	if info, err := os.Lstat(dir); err == nil && info.IsDir() {
		return dir
	}
	return h.o.Home
}

// environment is what a session's shell starts with.
func (h *host) environment(hello system.ShellHello) []string {
	term := hello.Term
	if term == "" {
		term = "xterm-256color"
	}
	lang := hello.Lang
	if lang == "" {
		lang = "C.UTF-8"
	}
	// Racksail's sendmail comes first, since Postfix's can't run in the
	// sandbox, and PHP reads that it sends with it after its own settings,
	// those PHP has built in coming first, as the empty name before the
	// colon has it. A login shell's profile sets the path again, but not
	// what PHP reads.
	return []string{
		"HOME=" + h.o.Home, "USER=" + h.o.Account, "LOGNAME=" + h.o.Account, "SHELL=" + h.o.Shell,
		"PATH=" + system.ShellBinDir(h.o.Account) + ":/usr/local/bin:/usr/bin:/bin", "LANG=" + lang, "TERM=" + term,
		"PHP_INI_SCAN_DIR=:" + system.ShellPHPDir(h.o.Account),
	}
}

// runPTY runs a shell on a pseudo-terminal of its own.
func (h *host) runPTY(ctx context.Context, r io.Reader, out *frames, hello system.ShellHello, args []string, arg0 string, env []string, dir string) int {
	return runPTY(ctx, r, out, "the shell", linux.PTYCommand{Path: h.o.Shell, Args: args, Arg0: arg0, Env: env, Dir: dir, Cols: hello.Cols, Rows: hello.Rows})
}

// typedAhead is how many frames of what is typed wait for a program that
// doesn't read them just then.
const typedAhead = 64

// runPTY runs what on a pseudo-terminal of its own until it ends, the
// other end goes or ctx ends, and returns how it exited.
func runPTY(ctx context.Context, r io.Reader, out *frames, what string, cmd linux.PTYCommand) int {
	p, err := linux.StartPTY(cmd)
	if err != nil {
		_ = out.send(system.ShellFrameError, []byte("racksail: "+what+" can't start: "+err.Error()+"\n"))
		return 1
	}
	defer p.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 32<<10)
		for {
			n, err := p.Read(buf)
			if n > 0 && out.send(system.ShellFrameOutput, buf[:n]) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()
	// What is typed goes to the program apart from reading it, so one that
	// hangs and reads nothing doesn't hide that the other end went.
	typed := make(chan []byte, typedAhead)
	go func() {
		for data := range typed {
			_, _ = p.Write(data)
		}
	}()
	go func() {
		defer close(typed)
		buf := make([]byte, system.MaxShellFrame)
		for {
			typ, data, err := system.ReadShellFrame(r, buf)
			if err != nil {
				// The other end went: the shell goes too.
				p.Close()
				return
			}
			switch typ {
			case system.ShellFrameInput:
				select {
				case typed <- bytes.Clone(data):
				case <-p.Done():
					return
				}
			case system.ShellFrameResize:
				if cols, rows, ok := system.ParseShellSize(data); ok {
					_ = p.Resize(cols, rows)
				}
			}
		}
	}()
	select {
	case <-p.Done():
	case <-ctx.Done():
		p.Close()
	}
	<-done
	return p.ExitCode()
}

// runPipes runs a command, or a shell reading its commands, with pipes,
// as scp, rsync and SFTP need.
func (h *host) runPipes(ctx context.Context, r io.Reader, out *frames, args []string, arg0 string, env []string, dir string) int {
	cmd := exec.Command(h.o.Shell, args...)
	if arg0 != "" {
		cmd.Args[0] = arg0
	}
	cmd.Env, cmd.Dir = env, dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 1
	}
	cmd.Stdout = writerFunc(func(p []byte) (int, error) { return len(p), out.send(system.ShellFrameOutput, p) })
	cmd.Stderr = writerFunc(func(p []byte) (int, error) { return len(p), out.send(system.ShellFrameError, p) })
	if err := cmd.Start(); err != nil {
		_ = out.send(system.ShellFrameError, []byte("racksail: the shell can't start: "+err.Error()+"\n"))
		return 1
	}
	stopped := make(chan struct{})
	go func() {
		buf := make([]byte, system.MaxShellFrame)
		for {
			typ, data, err := system.ReadShellFrame(r, buf)
			if err != nil {
				stdin.Close()
				// The other end went: what runs goes too.
				select {
				case <-stopped:
				case <-time.After(2 * time.Second):
					_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				}
				return
			}
			switch typ {
			case system.ShellFrameInput:
				if _, err := stdin.Write(data); err != nil {
					continue
				}
			case system.ShellFrameEOF:
				stdin.Close()
			}
		}
	}()
	go func() {
		select {
		case <-ctx.Done():
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
		case <-stopped:
		}
	}()
	err = cmd.Wait()
	close(stopped)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	}
	return 1
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// cleanEnvWord keeps what an SSH client sends of its terminal type and
// language only when the protocol takes it.
func cleanEnvWord(v string, ok func(string) bool) string {
	v = strings.TrimSpace(v)
	if v == "" || !ok(v) {
		return ""
	}
	return v
}
