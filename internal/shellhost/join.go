package shellhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An SSH sign-in of an account's shell login runs Join, as the SSH
// server's ForceCommand, whatever the client asked for. It joins the
// sign-in to the account's shell host: what the client asked to run, or a
// login shell, runs there, in the account's sandbox, and Join only carries
// bytes between the two.

// sftpServer is Debian's SFTP server, which the account's sandbox runs for
// an SFTP sign-in of its shell login.
const sftpServer = "/usr/lib/openssh/sftp-server"

var (
	termPattern = lazyregexp.New(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,63}$`)
	langPattern = lazyregexp.New(`^[A-Za-z0-9_.@-]{1,64}$`)
)

// JoinIO is where a joined sign-in reads and writes.
type JoinIO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Command is what the client asked to run, SSH_ORIGINAL_COMMAND.
	Command string
	Term    string
	Lang    string
	// TTY is the terminal the sign-in has, when it has one.
	TTY *os.File
}

// shellSocket is where an account's shell host listens.
var shellSocket = system.ShellSocket

// Join joins a sign-in to an account's shell host and returns how the
// shell exited. The SSH server's command guards the process first.
func Join(ctx context.Context, slug string, s JoinIO) int {
	if !system.ValidAccountSlug(slug) {
		fmt.Fprintf(s.Stderr, "racksail: %q isn't an account\n", slug)
		return 1
	}
	return join(ctx, shellSocket(slug), s)
}

// join joins a sign-in to the shell host listening on the socket sock.
func join(ctx context.Context, sock string, s JoinIO) int {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
	if err != nil {
		fmt.Fprintln(s.Stderr, "racksail: the account's shell isn't available now; try again in a moment.")
		return 1
	}
	defer conn.Close()
	hello := system.ShellHello{
		PTY: s.TTY != nil, Command: s.Command,
		Term: cleanEnvWord(s.Term, termPattern.MatchString), Lang: cleanEnvWord(s.Lang, langPattern.MatchString),
	}
	if hello.Command == "internal-sftp" {
		hello.Command = sftpServer
	}
	var restore func()
	if s.TTY != nil {
		fd := int(s.TTY.Fd())
		if cols, rows, err := term.GetSize(fd); err == nil {
			hello.Cols, hello.Rows = min(cols, 1000), min(rows, 1000)
		}
		if state, err := term.MakeRaw(fd); err == nil {
			restore = func() { _ = term.Restore(fd, state) }
		}
	}
	client, err := system.DialShell(conn, hello)
	if err != nil {
		if restore != nil {
			restore()
		}
		fmt.Fprintln(s.Stderr, "racksail: "+err.Error())
		return 1
	}
	if restore != nil {
		defer restore()
	} else {
		client.Stderr = s.Stderr
	}
	if s.TTY != nil {
		resized := make(chan os.Signal, 1)
		signal.Notify(resized, syscall.SIGWINCH)
		defer signal.Stop(resized)
		go func() {
			fd := int(s.TTY.Fd())
			for range resized {
				if cols, rows, err := term.GetSize(fd); err == nil {
					_ = client.Resize(cols, rows)
				}
			}
		}()
	}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := s.Stdin.Read(buf)
			if n > 0 {
				if _, werr := client.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				_ = client.CloseInput()
				return
			}
		}
	}()
	if _, err := copyOut(s.Stdout, client); err != nil && !errors.Is(err, net.ErrClosed) {
		return 1
	}
	code, exited := client.ExitCode()
	if !exited {
		return 1
	}
	return code
}

// copyOut copies what the shell writes until it exits.
func copyOut(w io.Writer, r io.Reader) (int64, error) {
	n, err := io.Copy(w, r)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return n, err
}
