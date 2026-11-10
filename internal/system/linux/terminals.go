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
	sock := t.h.path(system.ShellSocket(slug))
	info, err := os.Lstat(sock)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("the shell host of %s: %w", slug, system.ErrNotFound)
	case err != nil:
		return nil, mapErr("stat", system.ShellSocket(slug), err)
	case info.Mode()&fs.ModeSocket == 0:
		return nil, fmt.Errorf("%s isn't a socket: %w", system.ShellSocket(slug), system.ErrInvalid)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, fmt.Errorf("reaching the shell host of %s: %w", slug, err)
	}
	cols, rows := opts.Size()
	client, err := system.DialShell(conn, system.ShellHello{
		PTY: true, Term: opts.TermType(), Cols: cols, Rows: rows, Dir: opts.Dir, Lang: "C.UTF-8",
	})
	if err != nil {
		conn.Close()
		return nil, err
	}
	return client, nil
}
