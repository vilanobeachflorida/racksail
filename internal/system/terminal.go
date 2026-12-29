package system

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Terminals open the shells of the panel's web terminal: the server's own
// sign-in prompt, for its admins, a shell in an account's sandbox, which
// the account's shell host starts, and a program of one person of the
// panel, which its program host starts.
type Terminals interface {
	// Root starts the server's sign-in prompt, login(1), on a new
	// pseudo-terminal. Whoever uses it signs in with a user of the server,
	// root or one who may use sudo, so Racksail never holds a root shell
	// for anyone itself.
	Root(ctx context.Context, opts TerminalOptions) (Console, error)
	// Account connects to the shell host of an account, which starts a
	// login shell as the account's user in its sandbox. An account whose
	// shell host isn't set up is ErrNotFound.
	Account(ctx context.Context, slug string, opts TerminalOptions) (Console, error)
	// Program connects to the program host that runs as user, for a
	// terminal with the person's program or, with ProgramTools, for what
	// the program asks of the panel's tools, which the console then reads
	// and answers as lines of ProgramMessage. A user without a program
	// host is ErrNotFound.
	Program(ctx context.Context, user string, start ProgramStart, opts TerminalOptions) (Console, error)
}

// TerminalOptions say how a terminal starts.
type TerminalOptions struct {
	// Cols and Rows are the terminal's size; 80 by 24 when zero.
	Cols int `json:"cols,omitempty"`
	Rows int `json:"rows,omitempty"`
	// Term is the terminal type the shell is told, xterm-256color when
	// empty.
	Term string `json:"term,omitempty"`
	// Dir is where an account's shell starts, relative to the account's
	// directory; its home when empty or not a directory.
	Dir string `json:"dir,omitempty"`
	// From is the address the person connected from, which the sign-in
	// prompt records as login -h does.
	From string `json:"from,omitempty"`
}

var termPattern = lazyregexp.New(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,63}$`)

// Validate checks the options.
func (o TerminalOptions) Validate() error {
	switch {
	case o.Cols < 0 || o.Cols > 1000 || o.Rows < 0 || o.Rows > 1000:
		return fmt.Errorf("a terminal of %d by %d: %w", o.Cols, o.Rows, ErrInvalid)
	case o.Term != "" && !termPattern.MatchString(o.Term):
		return fmt.Errorf("terminal type %q: %w", o.Term, ErrInvalid)
	}
	if o.Dir != "" {
		if _, err := CleanTreeName(o.Dir); err != nil {
			return err
		}
	}
	if o.From != "" {
		if _, err := netip.ParseAddr(o.From); err != nil {
			return fmt.Errorf("address %q: %w", o.From, ErrInvalid)
		}
	}
	return nil
}

// Size returns the terminal's size with the defaults filled in.
func (o TerminalOptions) Size() (cols, rows int) {
	cols, rows = o.Cols, o.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	return cols, rows
}

// TermType returns the terminal type with the default filled in.
func (o TerminalOptions) TermType() string {
	if o.Term == "" {
		return "xterm-256color"
	}
	return o.Term
}

// ProgLogin is the server's sign-in prompt, which the root terminal runs.
const ProgLogin = "/bin/login"
