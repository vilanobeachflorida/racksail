package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/webterm"
)

// openTerminal is what a ticket opens: a person's assistant terminal.
type openTerminal struct {
	terminal   store.ID
	program    string
	start      string
	cols, rows int
}

// terminals are the assistant terminals that are open and the tickets
// that may open one.
type terminals struct {
	tickets *webterm.Tickets[openTerminal]
	// check is how often an open terminal looks whether it may stay open,
	// and settle how long it waits to look after the panel's identity
	// announced a change; tests shorten them.
	check, settle time.Duration

	mu   sync.Mutex
	open map[string]*webterm.Session
}

func newTerminals() *terminals {
	return &terminals{
		tickets: webterm.NewTickets[openTerminal](), check: webterm.CheckEvery, settle: webterm.SettleAfterChange,
		open: map[string]*webterm.Session{},
	}
}

func (t *terminals) add(id string, s *webterm.Session) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.open[id] = s
}

func (t *terminals) remove(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.open, id)
}

// stopAll closes every open terminal, saying why.
func (t *terminals) stopAll(reason, message string) {
	t.mu.Lock()
	open := make([]*webterm.Session, 0, len(t.open))
	for _, s := range t.open {
		open = append(open, s)
	}
	t.mu.Unlock()
	for _, s := range open {
		s.Stop(reason, message)
	}
}

const (
	reasonModuleOff = "module_off"
	msgModuleOff    = "The assistant was turned off."
)

// NewTerminalSession says how someone opens their assistant terminal.
type NewTerminalSession struct {
	Start string `json:"start,omitempty" enum:"new,continue" doc:"new for a new conversation, as when left out, or continue to go on with the last one, which starts a new one when there is none"`
	Cols  int    `json:"cols,omitempty" minimum:"0" maximum:"1000" doc:"The terminal's width in columns; 80 when left out"`
	Rows  int    `json:"rows,omitempty" minimum:"0" maximum:"1000" doc:"The terminal's height in rows; 24 when left out"`
}

// TerminalTicket lets the session that asked for an assistant terminal
// open it.
type TerminalTicket struct {
	Ticket  string    `json:"ticket" doc:"The terminal's ticket: it works once, for the session that asked for it, within a minute"`
	URL     string    `json:"url" doc:"The WebSocket to open with the ticket"`
	Expires time.Time `json:"expires" doc:"When the ticket stops working if it isn't used"`
}

type aiOpenTerminalInput struct{ Body NewTerminalSession }

type aiTerminalTicketOutput struct{ Body TerminalTicket }

type aiConnectInput struct {
	Ticket string `path:"ticket" maxLength:"64" doc:"The terminal's ticket"`
}

func (m *Module) registerTerminals(a huma.API, svc *modules.Services, base string) {
	open := huma.Operation{
		OperationID: "openAiTerminal", Method: http.MethodPost, Path: base + "/terminal-sessions", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Open your assistant terminal",
		Description: "Asks for a terminal with the program of your assistant terminal, such as Claude Code, in its sandbox, and answers with a ticket " +
			"that opens it with connectAiTerminal, once and within a minute, for the same session. You sign in to the program there with your own " +
			"account at its vendor, which the panel never sees. The program reaches the server through the API's tools, as far as your own " +
			"permissions go and as long as the terminal is open: changes that need your approval are only previewed, for you to apply in the panel. " +
			"Opening it is recorded in the audit log.",
	}
	api.Describe(&open, api.Info{Kind: Terminal.Name(), Operation: "open", Permission: string(PermTerminal), Risk: store.RiskMedium, Session: true})
	huma.Register(a, open, func(ctx context.Context, in *aiOpenTerminalInput) (*aiTerminalTicketOutput, error) {
		actor, err := mayOpenTerminal(ctx, svc)
		if err != nil {
			return nil, err
		}
		obj, err := terminalOf(ctx, svc.Store, actor.Person())
		if err != nil {
			return nil, err
		}
		if obj == nil {
			return nil, ErrTerminalNone.New()
		}
		if m.settingsOf(ctx).LocalOnly {
			return nil, ErrLocalOnly.New("model", terminalPrograms[obj.Spec.Program].Title)
		}
		if !terminalReady(obj) {
			return nil, ErrTerminalNotReady.New()
		}
		start := in.Body.Start
		if start == "" {
			start = system.ProgramNew
		}
		id := m.terminals.tickets.Issue(actor.Clone(), openTerminal{
			terminal: obj.ID, program: obj.Spec.Program, start: start, cols: in.Body.Cols, rows: in.Body.Rows,
		}, time.Now())
		return &aiTerminalTicketOutput{Body: TerminalTicket{Ticket: id, URL: base + "/terminal-sessions/" + id, Expires: time.Now().Add(webterm.TicketTTL)}}, nil
	})

	connect := huma.Operation{
		OperationID: "connectAiTerminal", Method: http.MethodGet, Path: base + "/terminal-sessions/{ticket}", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Connect to your assistant terminal",
		Description: "Upgrades the request to a WebSocket joined to the terminal a ticket opens: binary frames carry what it shows, and JSON " +
			"messages what is typed, {\"type\":\"input\",\"data\":\"...\"}, what the browser's terminal answers the program by itself, such as where its " +
			"cursor is, {\"type\":\"answer\",\"data\":\"...\"}, which doesn't count as typing, and its size, {\"type\":\"resize\",\"cols\":120,\"rows\":32}. " +
			"The ticket works once, for the session that asked for it. The program ends with the terminal, which closes once it couldn't be " +
			"opened any more, as when that sign-in ends, and when the panel stops, saying why in its close message.",
		Responses: map[string]*huma.Response{"101": {Description: "The terminal, on the WebSocket"}},
	}
	api.Describe(&connect, api.Info{Kind: Terminal.Name(), Operation: "connect", Permission: string(PermTerminal), Risk: store.RiskMedium, Session: true})
	huma.Register(a, connect, func(ctx context.Context, in *aiConnectInput) (*huma.StreamResponse, error) {
		actor, err := mayOpenTerminal(ctx, svc)
		if err != nil {
			return nil, err
		}
		tk, ok := m.terminals.tickets.Take(in.Ticket, actor, time.Now())
		if !ok {
			return nil, ErrTerminalTicket.New()
		}
		client, ok := svc.Agent.(agent.Terminals)
		if !ok {
			return nil, ErrTerminalAgent.New("reason", "it is reached in a way that can't carry a terminal")
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			r, w := humago.Unwrap(hc)
			m.serveTerminal(w, r, svc, client, tk, actor)
		}}, nil
	})
}

// mayOpenTerminal checks who asks may open assistant terminals. Theirs is
// signed in with their own account at the program's vendor, so nobody who
// views the panel as them opens it.
func mayOpenTerminal(ctx context.Context, svc *modules.Services) (*auth.Actor, error) {
	actor, err := api.Actor(ctx)
	if err != nil {
		return nil, err
	}
	if err := api.Authorize(ctx, svc.Authorizer, PermTerminal, auth.Target{Scope: store.ServerScope()}); err != nil {
		return nil, err
	}
	if actor.Impersonator != "" {
		return nil, auth.ErrImpersonating.New("user", actor.Name, "action", "open your own assistant terminal")
	}
	return actor, nil
}

// terminalOf is someone's assistant terminal, or nil.
func terminalOf(ctx context.Context, rd store.Reader, person store.ID) (*store.Object[TerminalSpec, TerminalStatus], error) {
	if person == "" {
		return nil, nil
	}
	list, _, err := Terminal.List(ctx, rd, store.Query{Kind: Terminal.Name(), Index: map[string]string{"user": string(person)}, Limit: 1})
	if err != nil || len(list) == 0 || list[0].Deleted() {
		return nil, err
	}
	return list[0], nil
}

// terminalReady reports whether a terminal can be opened: its program was
// installed once, which a later try that failed doesn't take away.
func terminalReady(obj *store.Object[TerminalSpec, TerminalStatus]) bool {
	return obj.Status.Version != ""
}

func (m *Module) serveTerminal(w http.ResponseWriter, r *http.Request, svc *modules.Services, client agent.Terminals, tk openTerminal, actor *auth.Actor) {
	ws, err := webterm.Upgrade(w, r)
	if err != nil {
		return
	}
	defer ws.Close()
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	in := agent.TerminalInput{Program: terminalUser(tk.terminal), Session: webterm.RandomToken(), From: actor.IP}
	// The way to the tools opens first, so they are there once the program
	// starts.
	in.Start = system.ProgramTools
	tools, err := client.Terminal(ctx, in)
	if err != nil {
		webterm.Refuse(ws, err)
		return
	}
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		m.serveTools(ctx, svc, tools, actor, tk.terminal)
	}()
	defer func() {
		cancel()
		tools.Close()
		<-answered
	}()
	in.Start, in.Cols, in.Rows, in.Term = tk.start, tk.cols, tk.rows, "xterm-256color"
	con, err := client.Terminal(ctx, in)
	if err != nil {
		webterm.Refuse(ws, err)
		return
	}
	defer con.Close()

	started := m.clock()
	m.recordTerminalOpened(ctx, svc, tk, actor)
	// Every little while, and soon after the panel's identity announces a
	// change, the terminal looks whether it may stay open. How long it may
	// go without typing is its sign-in's own limit, which typing puts off
	// as working elsewhere in the panel does.
	checked := m.clock()
	live := &webterm.Session{
		Now: m.clock, Check: m.terminals.check, Settle: m.terminals.settle, Closing: api.Closing(r.Context()),
		Changed: webterm.Changes(svc.Identity), Exited: "The program ended.",
		Look: func(ctx context.Context, typed time.Time) (reason, message string) {
			now := m.clock()
			_, reason, message, err := m.terminalPerson(ctx, svc, actor, tk.terminal)
			if err != nil {
				m.logger().Warn("checking whether an open assistant terminal may stay open", "error", err)
				return "", ""
			}
			if reason != "" {
				return reason, message
			}
			if rec, ok := svc.Identity.(auth.ActivityRecorder); ok && typed.After(checked) {
				rec.RecordActivity(ctx, actor)
			}
			checked = now
			return "", ""
		},
	}
	m.terminals.add(in.Session, live)
	defer m.terminals.remove(in.Session)
	res := live.Serve(ctx, ws, con)
	m.publishTerminal(context.WithoutCancel(ctx), svc, events.Event{
		Type: EventTerminalClosed, Severity: events.SeverityInfo, Subject: tk.terminal, Kind: Terminal.Name(), Scope: store.ServerScope(), Actor: actor,
		Message: "The assistant terminal " + personName(actor) + " opened closed.",
	}, TerminalEvent{Program: tk.program, Reason: res.Reason, Seconds: int64(m.clock().Sub(started).Seconds())})
}

// personName is the username the activity shows.
func personName(a *auth.Actor) string {
	if a.UserName != "" {
		return a.UserName
	}
	return a.Name
}

// recordTerminalOpened records in the audit log and the activity that
// someone opened their assistant terminal.
func (m *Module) recordTerminalOpened(ctx context.Context, svc *modules.Services, tk openTerminal, actor *auth.Actor) {
	title := terminalPrograms[tk.program].Title
	if svc.Audit != nil {
		if err := svc.Audit.Record(ctx, events.AuditRecord{
			Actor: *actor, Action: string(PermTerminal), Kind: Terminal.Name(), Subject: tk.terminal, Scope: store.ServerScope(),
			Outcome: events.OutcomeSuccess, Summary: "Opened " + title + " in their assistant terminal",
		}); err != nil {
			m.logger().Warn("recording an opened assistant terminal", "error", err)
		}
	}
	m.publishTerminal(ctx, svc, events.Event{
		Type: EventTerminalOpened, Severity: events.SeverityInfo, Subject: tk.terminal, Kind: Terminal.Name(), Scope: store.ServerScope(), Actor: actor,
		Message: personName(actor) + " opened " + title + " in their assistant terminal.",
	}, TerminalEvent{Program: tk.program})
}

func (m *Module) publishTerminal(ctx context.Context, svc *modules.Services, e events.Event, data TerminalEvent) {
	if svc.Events == nil {
		return
	}
	raw, err := json.Marshal(data)
	if err == nil {
		e.Data = raw
		err = svc.Events.Publish(ctx, e)
	}
	if err != nil {
		m.logger().Warn("publishing an event", "type", e.Type, "error", err)
	}
}
