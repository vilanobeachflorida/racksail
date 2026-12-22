// Package shellhost runs accounts' shells. Its host is a service in an
// account's sandbox, which systemd starts from the account's shell socket
// when someone connects: the panel's terminal, through the agent, or an SSH
// sign-in of the account's shell login, through the command its ForceCommand
// runs. Every session is a shell as the account's user, with what its
// sites see, never anything outside the sandbox.
package shellhost

import (
	"bufio"
	"context"
	"errors"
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
}

// DefaultShell is what sessions run.
const DefaultShell = "/bin/bash"

// DefaultIdle is how long a host without sessions stays.
const DefaultIdle = 10 * time.Minute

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
	h := &host{o: o, idle: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	go h.watchIdle(ctx, cancel)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				h.wg.Wait()
				return nil
			}
			return err
		}
		h.begin()
		go func() {
			defer h.end()
			h.session(ctx, conn)
		}()
	}
}

type host struct {
	o      Options
	mu     sync.Mutex
	active int
	wg     sync.WaitGroup
	idle   chan struct{}
}

func (h *host) begin() {
	h.mu.Lock()
	h.active++
	h.mu.Unlock()
	h.wg.Add(1)
}

func (h *host) end() {
	h.mu.Lock()
	h.active--
	left := h.active
	h.mu.Unlock()
	h.wg.Done()
	if left == 0 {
		select {
		case h.idle <- struct{}{}:
		default:
		}
	}
}

// watchIdle stops the host once it has had no session for the idle time.
func (h *host) watchIdle(ctx context.Context, stop context.CancelFunc) {
	timer := time.NewTimer(h.o.Idle)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.idle:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(h.o.Idle)
		case <-timer.C:
			h.mu.Lock()
			busy := h.active > 0
			h.mu.Unlock()
			if !busy {
				h.o.Log.Info("no shell for a while; stopping", "idle", h.o.Idle)
				stop()
				return
			}
			timer.Reset(h.o.Idle)
		}
	}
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
	hello, err := system.ReadShellHello(r)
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
	p, err := linux.StartPTY(linux.PTYCommand{Path: h.o.Shell, Args: args, Arg0: arg0, Env: env, Dir: dir, Cols: hello.Cols, Rows: hello.Rows})
	if err != nil {
		_ = out.send(system.ShellFrameError, []byte("racksail: the shell can't start: "+err.Error()+"\n"))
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
	go func() {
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
				if _, err := p.Write(data); err != nil {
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
