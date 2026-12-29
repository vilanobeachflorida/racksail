package sim

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A person's program on the simulated server is a stand-in that knows a
// few words of its own: it signs in with anything, and lists and calls the
// panel's tools the way a real program does, over the session the panel
// opened beside its terminal, so that path works in development and in
// tests without the program itself.

// programStandIn is what the simulated programs of a machine share: the
// tool sessions the panel opened, by terminal, and who has signed in.
type programStandIn struct {
	mu       sync.Mutex
	tools    map[string]*simTools
	signedIn map[string]bool
}

// Program implements system.Terminals. A person's program host is there
// once its socket unit is.
func (t simTerminals) Program(ctx context.Context, user string, start system.ProgramStart, opts system.TerminalOptions) (system.Console, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if !system.ValidProgramUser(user) {
		return nil, invalid("program user %q", user)
	}
	if err := start.Validate(); err != nil {
		return nil, err
	}
	m := t.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	_, hasUnit := m.unitFile(system.ProgramSocketUnit(user))
	u, hasUser := m.users[user]
	host := m.hostname
	var err error
	if hasUnit && hasUser {
		err = m.record("terminals", "program", user+" "+start.Mode)
	}
	m.mu.Unlock()
	switch {
	case !hasUnit || !hasUser:
		return nil, notFound("the program host of " + user)
	case err != nil:
		return nil, err
	}
	p := &m.standIn
	if start.Mode == system.ProgramTools {
		return p.open(start.Session)
	}
	cols, rows := opts.Size()
	sh := newSimTerminal(m, simTerminalOptions{host: host, root: u.Home, user: user, home: u.Home, cwd: u.Home, cols: cols, rows: rows})
	sh.program = &simProgram{shared: p, user: user, session: start.Session}
	sh.write("Simulated program on " + host + "\r\n\r\n")
	if start.Mode == system.ProgramContinue {
		sh.write("Going on where you left off.\r\n")
	}
	sh.prompt()
	return sh, nil
}

// open starts a session with the panel's tools for a terminal.
func (p *programStandIn) open(session string) (system.Console, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tools == nil {
		p.tools = map[string]*simTools{}
	}
	if p.tools[session] != nil {
		return nil, fmt.Errorf("the tools of terminal %s: %w", session, system.ErrExists)
	}
	r, w := io.Pipe()
	t := &simTools{PipeReader: r, asks: w, waiting: map[uint64]chan json.RawMessage{}}
	t.closed = func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.tools[session] == t {
			delete(p.tools, session)
		}
	}
	p.tools[session] = t
	return t, nil
}

func (p *programStandIn) toolsOf(session string) *simTools {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tools[session]
}

// signIn reports whether the person signed in already, and has them signed
// in when now is set.
func (p *programStandIn) signIn(user string, now bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.signedIn == nil {
		p.signedIn = map[string]bool{}
	}
	if now {
		p.signedIn[user] = true
	}
	return p.signedIn[user]
}

// simTools is a session with the panel's tools: what the stand-in asks is
// read from it, a line for each message, and what is written to it are the
// answers.
type simTools struct {
	*io.PipeReader
	asks   *io.PipeWriter
	closed func()

	mu      sync.Mutex
	next    uint64
	line    []byte
	waiting map[uint64]chan json.RawMessage
	ended   bool
}

// Write takes the panel's answers.
func (t *simTools) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return 0, io.ErrClosedPipe
	}
	t.line = append(t.line, b...)
	for {
		line, rest, whole := strings.Cut(string(t.line), "\n")
		if !whole {
			return len(b), nil
		}
		t.line = []byte(rest)
		var msg system.ProgramMessage
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		if ch := t.waiting[msg.Client]; ch != nil {
			delete(t.waiting, msg.Client)
			ch <- msg.Message
		}
	}
}

// Resize implements system.Console.
func (t *simTools) Resize(int, int) error { return nil }

// Close implements system.Console.
func (t *simTools) Close() error {
	t.mu.Lock()
	ended := t.ended
	t.ended = true
	for id, ch := range t.waiting {
		delete(t.waiting, id)
		close(ch)
	}
	t.mu.Unlock()
	if !ended {
		t.closed()
	}
	t.asks.Close()
	return t.PipeReader.Close()
}

// ask sends the panel a request and waits for its answer. Each request
// comes from a connection of its own.
func (t *simTools) ask(method string, params any) (json.RawMessage, error) {
	t.mu.Lock()
	if t.ended {
		t.mu.Unlock()
		return nil, io.ErrClosedPipe
	}
	t.next++
	id, ch := t.next, make(chan json.RawMessage, 1)
	t.waiting[id] = ch
	t.mu.Unlock()
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	line, err := json.Marshal(system.ProgramMessage{Client: id, Message: req})
	if err != nil {
		return nil, err
	}
	if _, err := t.asks.Write(append(line, '\n')); err != nil {
		return nil, err
	}
	raw, ok := <-ch
	if !ok {
		return nil, io.ErrClosedPipe
	}
	var res struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	if res.Error != nil {
		return nil, fmt.Errorf("%s", res.Error.Message)
	}
	return res.Result, nil
}

// simProgram is the stand-in in one terminal.
type simProgram struct {
	shared        *programStandIn
	user, session string
}

// prompt is what the stand-in asks with.
func (p *simProgram) prompt() string {
	if !p.shared.signIn(p.user, false) {
		return "Sign in at https://racksail.com/simulated-sign-in and paste the code here: "
	}
	return "> "
}

// run answers a line typed to the stand-in, through out, and reports
// whether it ended.
func (p *simProgram) run(line string, out func(format string, a ...any)) bool {
	line = strings.TrimSpace(line)
	if line == "exit" || line == "/exit" {
		return true
	}
	if !p.shared.signIn(p.user, false) {
		if line != "" {
			p.shared.signIn(p.user, true)
			out("Signed in with your own account. Type help to see what the stand-in knows.\n")
		}
		return false
	}
	word, rest, _ := strings.Cut(line, " ")
	switch word {
	case "":
	case "help":
		out("This stand-in knows tools, call TOOL {\"argument\": ...}, signout and exit.\n")
	case "signout":
		p.shared.mu.Lock()
		delete(p.shared.signedIn, p.user)
		p.shared.mu.Unlock()
	case "tools", "call":
		t := p.shared.toolsOf(p.session)
		if t == nil {
			out("The panel offers no tools to this terminal.\n")
			return false
		}
		p.ask(t, word, strings.TrimSpace(rest), out)
	default:
		out("The simulated server has no model to answer with. Type help.\n")
	}
	return false
}

func (p *simProgram) ask(t *simTools, word, rest string, out func(format string, a ...any)) {
	if word == "tools" {
		raw, err := t.ask("tools/list", map[string]any{})
		if err != nil {
			out("The panel's tools can't be listed: %v\n", err)
			return
		}
		var list struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		_ = json.Unmarshal(raw, &list)
		out("The panel offers %d tools.\n", len(list.Tools))
		return
	}
	name, args, _ := strings.Cut(rest, " ")
	arguments := map[string]any{}
	if args != "" {
		if err := json.Unmarshal([]byte(args), &arguments); err != nil {
			out("The arguments aren't JSON: %v\n", err)
			return
		}
	}
	raw, err := t.ask("tools/call", map[string]any{"name": name, "arguments": arguments})
	if err != nil {
		out("%s: %v\n", name, err)
		return
	}
	var res struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	_ = json.Unmarshal(raw, &res)
	for _, c := range res.Content {
		out("%s\n", c.Text)
	}
}
