package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A terminal stream connects the panel's web terminal to a shell for as
// long as someone has it open: the server's sign-in prompt, where an admin
// signs in with a user of the server, a shell in an account's sandbox, or
// a program of one person of the panel in a sandbox of the person's own.
// It speaks as a console stream does: the agent sends what the terminal
// shows, and the panel sends frames of what is typed and of the
// terminal's size.

// terminalProtocol is what a terminal stream's Upgrade header names.
const terminalProtocol = "racksail-terminal"

// Terminals open the web terminal's shells. The agent's local client and
// its HTTP client implement it.
type Terminals interface {
	Terminal(ctx context.Context, in TerminalInput) (system.Console, error)
}

// TerminalInput names a terminal and how it starts.
type TerminalInput struct {
	// Account is the slug of the account whose shell opens; empty opens
	// the server's sign-in prompt.
	Account string `json:"account,omitempty" doc:"The slug of the account whose shell opens; empty for the server's sign-in prompt"`
	Cols    int    `json:"cols,omitempty" doc:"The terminal's width in columns"`
	Rows    int    `json:"rows,omitempty" doc:"The terminal's height in rows"`
	Term    string `json:"term,omitempty" doc:"The terminal type the shell is told, xterm-256color when empty"`
	// Dir is where an account's shell starts, relative to its directory.
	Dir string `json:"dir,omitempty" doc:"Where an account's shell starts, relative to the account's directory"`
	// From is where the person connected from, which the sign-in prompt
	// records.
	From string `json:"from,omitempty" doc:"The address the person connected from"`
	// Program is the system user of a person's program, which opens
	// instead of a shell, as Start says, for the terminal Session names.
	Program string `json:"program,omitempty" doc:"The system user of the person's program that opens instead of a shell"`
	Start   string `json:"start,omitempty" enum:"new,continue,tools" doc:"How a program opens: new, continue where it was left, or tools for what it asks of the panel's tools"`
	Session string `json:"session,omitempty" doc:"The terminal a program opens for, which its session with the panel's tools names too"`
}

// Options returns how the terminal starts.
func (in TerminalInput) Options() system.TerminalOptions {
	return system.TerminalOptions{Cols: in.Cols, Rows: in.Rows, Term: in.Term, Dir: in.Dir, From: in.From}
}

// Validate implements Input.
func (in TerminalInput) Validate() error {
	switch {
	case in.Program != "":
		if in.Account != "" || in.Dir != "" {
			return fmt.Errorf("a program opens in its own person's sandbox, not an account's")
		}
		if !system.ValidProgramUser(in.Program) {
			return fmt.Errorf("%q isn't a program's user", in.Program)
		}
		if err := (system.ProgramStart{Mode: in.Start, Session: in.Session}).Validate(); err != nil {
			return err
		}
	case in.Start != "" || in.Session != "":
		return fmt.Errorf("only a program starts one way or another")
	case in.Account != "" && !system.ValidAccountSlug(in.Account):
		return fmt.Errorf("account %q isn't an account's slug", in.Account)
	case in.Account == "" && in.Dir != "":
		return fmt.Errorf("the sign-in prompt starts where whoever signs in has their home")
	}
	return in.Options().Validate()
}

// openTerminal checks, opens and audits a terminal.
func openTerminal(ctx context.Context, env *Env, in TerminalInput) (system.Console, error) {
	start := time.Now()
	const op = "streams/Terminal"
	markAudited(ctx)
	if err := in.Validate(); err != nil {
		err = ErrInvalidInput.Wrap(err, "op", op, "reason", err.Error())
		env.audit(op, in, nil, nil, err, start)
		return nil, err
	}
	con, err := func() (system.Console, error) {
		if in.Program != "" {
			// The program runs as a system user of its own, which has no
			// UID an account could have.
			u, err := env.System.Users.LookupUser(ctx, in.Program)
			if err != nil {
				return nil, err
			}
			if u.UID <= 0 || u.UID >= system.AccountUIDMin {
				return nil, fmt.Errorf("%s isn't a program's user: %w", in.Program, system.ErrInvalid)
			}
			return env.System.Terminals.Program(ctx, in.Program, system.ProgramStart{Mode: in.Start, Session: in.Session}, in.Options())
		}
		if in.Account == "" {
			return env.System.Terminals.Root(ctx, in.Options())
		}
		// The shell is an account's: its user, with its home where accounts
		// have theirs, never a system user's.
		u, err := env.System.Users.LookupUser(ctx, in.Account)
		if err != nil {
			return nil, err
		}
		if u.UID < system.AccountUIDMin || u.UID > system.AccountUIDMax || u.Home != system.AccountDir(in.Account) {
			return nil, fmt.Errorf("%s isn't an account's user: %w", in.Account, system.ErrInvalid)
		}
		return env.System.Terminals.Account(ctx, in.Account, in.Options())
	}()
	if err != nil {
		err = failed(op, err)
	}
	env.audit(op, in, nil, Result{}, err, start)
	return con, err
}

// Terminal implements Terminals.
func (l *Local) Terminal(ctx context.Context, in TerminalInput) (system.Console, error) {
	return openTerminal(ctx, l.env(), in)
}

// registerTerminal adds the terminal stream, documented with the others.
func (s *Server) registerTerminal() {
	doc := s.api.OpenAPI()
	problem := map[string]*huma.MediaType{"application/problem+json": {Schema: doc.Components.Schemas.Schema(reflect.TypeFor[problemDoc](), true, "")}}
	str := func(name, description string) *huma.Param {
		return &huma.Param{Name: name, In: "query", Description: description, Schema: &huma.Schema{Type: "string"}}
	}
	num := func(name, description string) *huma.Param {
		return &huma.Param{Name: name, In: "query", Description: description, Schema: &huma.Schema{Type: "integer"}}
	}
	doc.AddOperation(&huma.Operation{
		OperationID: "streamTerminal", Method: http.MethodPost, Path: "/v1/streams/Terminal",
		Summary: "Open a terminal",
		Description: "Upgrades the connection, with Upgrade: " + terminalProtocol + ", to a shell in an account's sandbox, which the account's " +
			"shell host starts as its user, to a person's program in a sandbox of the person's own, or with neither to the server's sign-in " +
			"prompt, where an admin signs in with a user of the server. The agent then sends what the terminal shows; the panel sends frames of a type byte, i for what is typed or r for " +
			"the terminal's size as two big-endian 16-bit numbers, columns then rows, after the frame's length as a big-endian 32-bit number.",
		Tags: []string{"streams"},
		Parameters: []*huma.Param{
			str("account", "The slug of the account whose shell opens; empty for the server's sign-in prompt"),
			num("cols", "The terminal's width in columns"),
			num("rows", "The terminal's height in rows"),
			str("term", "The terminal type, xterm-256color when empty"),
			str("dir", "Where an account's shell starts, relative to the account's directory"),
			str("from", "The address the person connected from"),
			str("program", "The system user of the person's program that opens instead of a shell"),
			str("start", "How a program opens: new, continue where it was left, or tools for what it asks of the panel's tools, a line of JSON for each message"),
			str("session", "The terminal a program opens for, which its session with the panel's tools names too"),
		},
		Responses: map[string]*huma.Response{
			"101":     {Description: "The terminal, on the upgraded connection"},
			"default": {Description: "Error", Content: problem},
		},
	})
	s.mux.HandleFunc("POST /v1/streams/Terminal", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		in := TerminalInput{
			Account: q.Get("account"), Term: q.Get("term"), Dir: q.Get("dir"), From: q.Get("from"),
			Program: q.Get("program"), Start: q.Get("start"), Session: q.Get("session"),
		}
		in.Cols, _ = strconv.Atoi(q.Get("cols"))
		in.Rows, _ = strconv.Atoi(q.Get("rows"))
		if !strings.EqualFold(r.Header.Get("Upgrade"), terminalProtocol) {
			markAudited(r.Context())
			err := ErrInvalidInput.New("op", "streams/Terminal", "reason", "the connection must be upgraded to "+terminalProtocol)
			s.env(r.Context(), false, "").audit("streams/Terminal", in, nil, nil, err, time.Now())
			writeProblem(w, err)
			return
		}
		con, err := openTerminal(r.Context(), s.env(r.Context(), false, ""), in)
		if err != nil {
			writeProblem(w, err)
			return
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			con.Close()
			writeProblem(w, ErrFailed.Wrap(err, "op", "streams/Terminal", "reason", err.Error()))
			return
		}
		_ = conn.SetDeadline(time.Time{})
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + terminalProtocol + "\r\n\r\n")
		if err := buf.Flush(); err != nil {
			con.Close()
			conn.Close()
			return
		}
		serveConsole(buf.Reader, conn, con)
		conn.Close()
	})
}

// Terminal implements Terminals over the agent's HTTP API. ctx bounds the
// request; the terminal stays open until it is closed.
func (c *HTTPClient) Terminal(ctx context.Context, in TerminalInput) (system.Console, error) {
	q := url.Values{}
	for k, v := range map[string]string{
		"account": in.Account, "term": in.Term, "dir": in.Dir, "from": in.From,
		"program": in.Program, "start": in.Start, "session": in.Session,
	} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if in.Cols > 0 {
		q.Set("cols", strconv.Itoa(in.Cols))
	}
	if in.Rows > 0 {
		q.Set("rows", strconv.Itoa(in.Rows))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/streams/Terminal?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", terminalProtocol)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ErrUnreachable.Wrap(err, "reason", err.Error())
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, problemError(req.URL.Path, resp.Status, data)
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		resp.Body.Close()
		return nil, ErrFailed.New("op", "streams/Terminal", "reason", "the connection wasn't upgraded")
	}
	return &framedConsole{rwc: rwc}, nil
}
