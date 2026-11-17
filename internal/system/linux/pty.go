package linux

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// PTY is a program running on a pseudo-terminal of its own, as a terminal
// emulator runs a shell: reading returns what it writes to the terminal,
// writing types into it. It implements system.Console.
type PTY struct {
	ptm  *os.File
	cmd  *exec.Cmd
	done chan struct{}
	// code is how the program exited, once done is closed.
	code int

	closeOnce sync.Once
}

// PTYCommand is a program to start on a pseudo-terminal.
type PTYCommand struct {
	// Path is the program, and Args what follows it; Arg0 replaces the
	// name it is told it was run as, such as -bash for a login shell.
	Path string
	Args []string
	Arg0 string
	Env  []string
	Dir  string
	// Cols and Rows are the terminal's size.
	Cols, Rows int
}

// StartPTY starts a program in a session of its own, with a new
// pseudo-terminal as its controlling terminal and its standard input,
// output and error.
func StartPTY(c PTYCommand) (*PTY, error) {
	ptm, pts, err := openPTY()
	if err != nil {
		return nil, err
	}
	defer pts.Close()
	if err := setWinsize(ptm, c.Cols, c.Rows); err != nil {
		ptm.Close()
		return nil, err
	}
	p, err := startOn(ptm, pts, c, ptyProcAttr())
	if err != nil {
		ptm.Close()
		return nil, err
	}
	return p, nil
}

// startOn starts a program with term as its standard input, output and
// error, and returns it read and written through ptm: the two sides of a
// pseudo-terminal, or in tests of what doesn't need one, of a socket pair.
// The caller closes its own copy of term.
func startOn(ptm, term *os.File, c PTYCommand, attr *syscall.SysProcAttr) (*PTY, error) {
	cmd := &exec.Cmd{Path: c.Path, Args: append([]string{c.Path}, c.Args...), Env: c.Env, Dir: c.Dir}
	if c.Arg0 != "" {
		cmd.Args[0] = c.Arg0
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = term, term, term
	cmd.SysProcAttr = attr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &PTY{ptm: ptm, cmd: cmd, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		var exit *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &exit):
			p.code = exit.ExitCode()
		default:
			p.code = -1
		}
		close(p.done)
	}()
	return p, nil
}

// Read returns what the program writes; io.EOF once it exited and
// everything it wrote was read.
func (p *PTY) Read(b []byte) (int, error) {
	n, err := p.ptm.Read(b)
	if err != nil && (isHangup(err) || errors.Is(err, os.ErrClosed)) {
		err = io.EOF
	}
	return n, err
}

// Write types into the terminal.
func (p *PTY) Write(b []byte) (int, error) { return p.ptm.Write(b) }

// Resize tells the program the terminal's new size.
func (p *PTY) Resize(cols, rows int) error { return setWinsize(p.ptm, cols, rows) }

// Done is closed once the program exited.
func (p *PTY) Done() <-chan struct{} { return p.done }

// ExitCode returns how the program exited, once Done is closed.
func (p *PTY) ExitCode() int {
	<-p.done
	return p.code
}

// Close hangs the terminal up, which ends the session's programs, and
// kills what is left of it a moment later.
func (p *PTY) Close() error {
	p.closeOnce.Do(func() {
		p.ptm.Close()
		select {
		case <-p.done:
			return
		case <-time.After(2 * time.Second):
		}
		killSession(p.cmd.Process.Pid)
		<-p.done
	})
	return nil
}

// killSession kills every process of the session the program leads.
func killSession(pid int) {
	if pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}
