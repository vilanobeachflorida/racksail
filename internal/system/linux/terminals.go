package linux

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

type terminals struct {
	h *host
	// start starts a program on a pseudo-terminal of its own.
	start func(PTYCommand) (system.Console, error)
}

// startConsole is how terminals start programs, as a Console.
func startConsole(c PTYCommand) (system.Console, error) {
	p, err := StartPTY(c)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// Root starts login(1) on a new pseudo-terminal, which asks for a user of
// the server and its password before any shell starts. -h records where
// the person connected from, as for any remote sign-in.
func (t *terminals) Root(ctx context.Context, opts system.TerminalOptions) (system.Console, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	cols, rows := opts.Size()
	var args []string
	if opts.From != "" {
		args = append(args, "-h", opts.From)
	}
	p, err := t.start(PTYCommand{
		Path: system.ProgLogin, Args: args, Dir: "/",
		Env:  []string{"TERM=" + opts.TermType(), "LANG=C.UTF-8", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
		Cols: cols, Rows: rows,
	})
	if err != nil {
		return nil, fmt.Errorf("starting the sign-in prompt: %w", err)
	}
	return p, nil
}

// Account connects to the socket of the account's shell host, which
// systemd starts in the account's sandbox when the first connection comes.
func (t *terminals) Account(ctx context.Context, slug string, opts system.TerminalOptions) (system.Console, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if !system.ValidAccountSlug(slug) {
		return nil, fmt.Errorf("account %q: %w", slug, system.ErrInvalid)
	}
	cols, rows := opts.Size()
	return t.dial(ctx, system.ShellSocket(slug), "the shell host of "+slug, system.ShellHello{
		PTY: true, Term: opts.TermType(), Cols: cols, Rows: rows, Dir: opts.Dir, Lang: "C.UTF-8",
	})
}

// Program connects to the socket of a person's program host, which systemd
// starts in the person's sandbox when the first connection comes.
func (t *terminals) Program(ctx context.Context, user string, start system.ProgramStart, opts system.TerminalOptions) (system.Console, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if !system.ValidProgramUser(user) {
		return nil, fmt.Errorf("program user %q: %w", user, system.ErrInvalid)
	}
	if err := start.Validate(); err != nil {
		return nil, err
	}
	hello := system.ShellHello{Command: start.Command(), Lang: "C.UTF-8"}
	if start.Mode != system.ProgramTools {
		hello.PTY, hello.Term = true, opts.TermType()
		hello.Cols, hello.Rows = opts.Size()
	}
	return t.dial(ctx, system.ProgramSocket(user), "the program host of "+user, hello)
}

// dial starts a session with a host on its socket.
func (t *terminals) dial(ctx context.Context, socket, what string, hello system.ShellHello) (system.Console, error) {
	sock := t.h.path(socket)
	info, err := os.Lstat(sock)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%s: %w", what, system.ErrNotFound)
	case err != nil:
		return nil, mapErr("stat", socket, err)
	case info.Mode()&fs.ModeSocket == 0:
		return nil, fmt.Errorf("%s isn't a socket: %w", socket, system.ErrInvalid)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, fmt.Errorf("reaching %s: %w", what, err)
	}
	client, err := system.DialShell(conn, hello)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return client, nil
}
