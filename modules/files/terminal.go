package files

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The panel's web terminal opens in two steps. A person asks for a
// terminal with a request that checks what they may do, which for the
// server's sign-in prompt includes confirming it's them, and gets a ticket
// that only their session can use, once, within a minute. The browser then
// opens a WebSocket with the ticket, which the panel joins to a shell
// through the agent: binary frames carry what the terminal shows, and JSON
// messages what is typed and the terminal's size, as the panel's other
// terminals speak. Every terminal is logged with who opened it, from where
// and for how long, and closes after the idle time the settings give; what
// a root terminal shows is kept too. An open terminal closes as soon as
// it couldn't be opened any more: the sign-in it was opened with ended or
// no longer works from the address it was opened from, its person lost the
// permission, the root terminal was turned off or the account's shell
// access went. It closes when the panel stops too.

// ticketTTL is how long a ticket waits to be used.
const ticketTTL = time.Minute

// Limits on tickets waiting, so nobody's many requests crowd out others'.
const (
	maxTicketsPerActor = 16
	maxTickets         = 1000
)

// Terminal kinds.
const (
	terminalRoot    = "root"
	terminalAccount = "account"
)

type ticket struct {
	actor   *auth.Actor
	kind    string
	account store.ID
	slug    string
	dir     string
	cols    int
	rows    int
	expires time.Time
}

// liveTerminal is a terminal open now.
type liveTerminal struct {
	id      string
	kind    string
	account store.ID
	stop    func(reason, message string)
}

// terminals are the tickets waiting and the terminals open.
type terminals struct {
	mu      sync.Mutex
	tickets map[string]ticket
	open    map[string]*liveTerminal
	// now is the clock open terminals keep time by, idleCheck how often
	// they look whether someone still types in them and whether they may
	// stay open, and settle how long they wait to look after the panel's
	// identity announces a change.
	now       func() time.Time
	idleCheck time.Duration
	settle    time.Duration
}

// idleCheckEvery is how often an open terminal looks whether it is idle
// and may stay open.
const idleCheckEvery = 15 * time.Second

// settleAfterChange is how long an open terminal waits after the panel's
// identity announces a change before it looks whether it may stay open,
// as live streams wait: changes come in bursts, such as when every user
// is reconciled.
const settleAfterChange = time.Second

func newTerminals() *terminals {
	return &terminals{tickets: map[string]ticket{}, open: map[string]*liveTerminal{}, now: time.Now, idleCheck: idleCheckEvery, settle: settleAfterChange}
}

// issue keeps a ticket and returns its secret.
func (t *terminals) issue(tk ticket, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	mine := 0
	var oldest string
	for id, other := range t.tickets {
		if now.After(other.expires) {
			delete(t.tickets, id)
			continue
		}
		if sameActor(other.actor, tk.actor) {
			mine++
			if oldest == "" || other.expires.Before(t.tickets[oldest].expires) {
				oldest = id
			}
		}
	}
	if mine >= maxTicketsPerActor && oldest != "" {
		delete(t.tickets, oldest)
	}
	for len(t.tickets) >= maxTickets {
		for id := range t.tickets {
			delete(t.tickets, id)
			break
		}
	}
	id := randomToken()
	tk.expires = now.Add(ticketTTL)
	t.tickets[id] = tk
	return id
}

// take hands a ticket over once, to the session that asked for it.
func (t *terminals) take(id string, actor *auth.Actor, now time.Time) (ticket, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tk, ok := t.tickets[id]
	if !ok || now.After(tk.expires) || !sameActor(tk.actor, actor) {
		return ticket{}, false
	}
	delete(t.tickets, id)
	return tk, true
}

// sameActor reports whether two actors are one person in one session.
func sameActor(a, b *auth.Actor) bool {
	return a != nil && b != nil && a.Type == b.Type && a.ID == b.ID && a.SessionID == b.SessionID && a.Impersonator == b.Impersonator
}

func (t *terminals) add(l *liveTerminal) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.open[l.id] = l
}

func (t *terminals) remove(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.open, id)
}

// closeWhere closes the open terminals keep picks.
func (t *terminals) closeWhere(keep func(*liveTerminal) bool, reason, message string) int {
	t.mu.Lock()
	var stops []*liveTerminal
	for _, l := range t.open {
		if keep(l) {
			stops = append(stops, l)
		}
	}
	t.mu.Unlock()
	for _, l := range stops {
		l.stop(reason, message)
	}
	return len(stops)
}

// closeAccount closes the shells of an account.
func (t *terminals) closeAccount(acct store.ID, reason, message string) int {
	return t.closeWhere(func(l *liveTerminal) bool { return l.kind == terminalAccount && l.account == acct }, reason, message)
}

// closeAll closes every terminal.
func (t *terminals) closeAll(message string) int {
	return t.closeWhere(func(*liveTerminal) bool { return true }, reasonStopped, message)
}

// count returns how many terminals of each kind are open.
func (t *terminals) count() map[string]int {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string]int{terminalRoot: 0, terminalAccount: 0}
	for _, l := range t.open {
		out[l.kind]++
	}
	return out
}

func randomToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// TerminalTicket lets the session that asked for a terminal open it.
type TerminalTicket struct {
	Ticket string `json:"ticket" doc:"The terminal's ticket: it works once, for the session that asked for it, within a minute"`
	// URL is the WebSocket to open.
	URL     string    `json:"url" doc:"The WebSocket to open with the ticket"`
	Expires time.Time `json:"expires" doc:"When the ticket stops working if it isn't used"`
	// Session is the terminal's entry in the log, once it opens.
	Kind string `json:"kind" enum:"root,account" doc:"root for the server's sign-in prompt, account for a shell in an account's sandbox"`
}

type ticketOutput struct {
	Body TerminalTicket
}

// TerminalSize is a terminal's size.
type TerminalSize struct {
	Cols int `json:"cols,omitempty" minimum:"0" maximum:"1000" doc:"The terminal's width in columns; 80 when left out"`
	Rows int `json:"rows,omitempty" minimum:"0" maximum:"1000" doc:"The terminal's height in rows; 24 when left out"`
}

type filesOpenShellInput struct {
	Body struct {
		Account store.ID `json:"account" doc:"The account whose shell opens"`
		Dir     string   `json:"dir,omitempty" maxLength:"1024" doc:"Where the shell starts, within the account's files; its folder when left out"`
		TerminalSize
	}
}

type filesOpenRootInput struct {
	Body struct {
		TerminalSize
	}
}

type connectInput struct {
	Ticket string `path:"ticket" maxLength:"64" doc:"The terminal's ticket"`
}

// terminalMessage is what the browser's terminal sends.
type terminalMessage struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

func (m *Module) registerTerminals(a huma.API) {
	open := huma.Operation{
		OperationID: "openFilesTerminal", Method: http.MethodPost, Path: api.Prefix + "/files/terminals", Tags: []string{tag}, Security: api.Protected,
		Summary: "Open a shell in an account's sandbox",
		Description: "Asks for a terminal with a shell of an account with shell access, as its user and in its sandbox, and answers with a ticket " +
			"that opens it with connectFilesTerminal, once and within a minute, for the same session. Opening it is recorded in the audit log " +
			"and the terminal log; it closes after the idle time the module's settings give.",
	}
	api.Describe(&open, api.Info{Kind: kindShell, Operation: "terminal", Permission: string(PermTerminal), Risk: store.RiskMedium, Session: true})
	huma.Register(a, open, func(ctx context.Context, in *filesOpenShellInput) (*ticketOutput, error) {
		svc := m.services()
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		acct, err := m.accountFor(ctx, svc, in.Body.Account, PermTerminal)
		if err != nil {
			return nil, err
		}
		dir, err := cleanDir(in.Body.Dir)
		if err != nil || inTrash(dir) {
			return nil, i18n.Invalid(i18n.Field("body.dir", ErrBadPath, "path", in.Body.Dir))
		}
		if _, err := m.shellOf(ctx, svc.Store, acct.ID); err != nil {
			return nil, err
		}
		if err := m.checkHeld(ctx, svc, acct.ID); err != nil {
			return nil, err
		}
		tk := ticket{actor: actor.Clone(), kind: terminalAccount, account: acct.ID, slug: acct.Spec.Slug, dir: dir, cols: in.Body.Cols, rows: in.Body.Rows}
		id := m.terminals.issue(tk, time.Now())
		return &ticketOutput{Body: TerminalTicket{Ticket: id, URL: api.Prefix + "/files/terminals/" + id, Expires: time.Now().Add(ticketTTL), Kind: terminalAccount}}, nil
	})

	root := huma.Operation{
		OperationID: "openFilesRootTerminal", Method: http.MethodPost, Path: api.Prefix + "/files/terminals/root", Tags: []string{tag}, Security: api.Protected,
		Summary: "Open the server's sign-in prompt",
		Description: "Asks for a terminal at the server's own sign-in prompt, where an admin signs in with a user of the server, root or one " +
			"who may use sudo, and answers with a ticket that opens it with connectFilesRootTerminal, once and within a minute, for the same " +
			"session. It takes confirming it's you, and the module's settings can turn it off. What the terminal shows is kept in the terminal " +
			"log, without what is typed, so no password is.",
	}
	api.Describe(&root, api.Info{Operation: "root terminal", Permission: string(PermRootTerminal), Risk: store.RiskCritical, Session: true, StepUp: true})
	huma.Register(a, root, func(ctx context.Context, in *filesOpenRootInput) (*ticketOutput, error) {
		svc := m.services()
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, PermRootTerminal, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		if !m.settingsOf(ctx).RootTerminal {
			return nil, ErrRootTerminal.New()
		}
		tk := ticket{actor: actor.Clone(), kind: terminalRoot, cols: in.Body.Cols, rows: in.Body.Rows}
		id := m.terminals.issue(tk, time.Now())
		return &ticketOutput{Body: TerminalTicket{Ticket: id, URL: api.Prefix + "/files/terminals/root/" + id, Expires: time.Now().Add(ticketTTL), Kind: terminalRoot}}, nil
	})

	for _, c := range []struct {
		id, path, kind, summary string
		perm                    auth.Permission
		info                    api.Info
	}{
		{"connectFilesTerminal", "/files/terminals/{ticket}", terminalAccount, "Connect to a shell in an account's sandbox", PermTerminal,
			api.Info{Kind: kindShell, Operation: "connect terminal", Permission: string(PermTerminal), Risk: store.RiskMedium, Session: true}},
		{"connectFilesRootTerminal", "/files/terminals/root/{ticket}", terminalRoot, "Connect to the server's sign-in prompt", PermRootTerminal,
			api.Info{Operation: "connect root terminal", Permission: string(PermRootTerminal), Risk: store.RiskCritical, Session: true}},
	} {
		op := huma.Operation{
			OperationID: c.id, Method: http.MethodGet, Path: api.Prefix + c.path, Tags: []string{tag}, Security: api.Protected,
			Summary: c.summary,
			Description: "Upgrades the request to a WebSocket joined to the terminal a ticket opens: binary frames carry what it shows, and JSON " +
				"messages what is typed, {\"type\":\"input\",\"data\":\"...\"}, and its size, {\"type\":\"resize\",\"cols\":120,\"rows\":32}. " +
				"The ticket works once, for the session that asked for it. The terminal closes once it couldn't be opened any more, " +
				"as when that sign-in ends or no longer works from where it was opened, and when the panel stops, saying why in its close message.",
			Responses: map[string]*huma.Response{"101": {Description: "The terminal, on the WebSocket"}},
		}
		api.Describe(&op, c.info)
		kind, perm := c.kind, c.perm
		huma.Register(a, op, func(ctx context.Context, in *connectInput) (*huma.StreamResponse, error) {
			svc := m.services()
			actor, err := api.Actor(ctx)
			if err != nil {
				return nil, err
			}
			// Someone who may open no such terminal anywhere hears so from
			// the authorizer before any ticket is looked at.
			if err := holdsAnywhere(ctx, svc.Authorizer, actor, perm); err != nil {
				return nil, err
			}
			tk, ok := m.terminals.take(in.Ticket, actor, time.Now())
			if !ok || tk.kind != kind {
				return nil, ErrTicket.New()
			}
			target := auth.Target{Scope: store.ServerScope()}
			if kind == terminalAccount {
				target = auth.Target{Scope: store.AccountScope(tk.account)}
			}
			if err := api.Authorize(ctx, svc.Authorizer, perm, target); err != nil {
				return nil, err
			}
			// An account's terminal opens on the server its files are on.
			on := svc.Agent
			if kind == terminalAccount {
				acct, err := account.Kind.Get(ctx, svc.Store, tk.account)
				if err != nil {
					return nil, err
				}
				if on, err = agentFor(ctx, svc, acct); err != nil {
					return nil, err
				}
			}
			client, ok := on.(agent.Terminals)
			if !ok {
				return nil, ErrTerminalAgent.New("reason", "it is reached in a way that can't carry a terminal")
			}
			return &huma.StreamResponse{Body: func(hc huma.Context) {
				r, w := humago.Unwrap(hc)
				m.serveTerminal(w, r, svc, client, tk, actor)
			}}, nil
		})
	}
}

// holdsAnywhere answers as the authorizer does unless the actor holds perm
// on a scope one of their grants names, the server's included.
func holdsAnywhere(ctx context.Context, authz auth.Authorizer, actor *auth.Actor, perm auth.Permission) error {
	if authz != nil {
		for _, g := range actor.Grants {
			if g.Object == "" && authz.Authorize(ctx, actor, perm, auth.Target{Scope: g.Scope}) == nil {
				return nil
			}
		}
	}
	return api.Authorize(ctx, authz, perm, auth.Target{Scope: store.ServerScope()})
}

// accountFor reads an account the caller may use with perm, answering one
// they can't see as not found.
func (m *Module) accountFor(ctx context.Context, svc *modules.Services, id store.ID, perm auth.Permission) (*store.Object[account.AccountSpec, account.AccountStatus], error) {
	acct, err := account.Kind.Get(ctx, svc.Store, id)
	if err != nil {
		return nil, err
	}
	if acct.Deleted() {
		return nil, store.ErrNotFound.New("what", string(id))
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, acct.Meta); err != nil {
		return nil, err
	}
	if err := api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: store.AccountScope(acct.ID)}); err != nil {
		return nil, err
	}
	return acct, nil
}

// shellOf returns an account's shell access.
func (m *Module) shellOf(ctx context.Context, rd store.Reader, acct store.ID) (*store.Object[ShellSpec, ShellStatus], error) {
	scope := store.AccountScope(acct)
	page, err := rd.List(ctx, store.Query{Kind: kindShell, Scope: &scope, Limit: 1})
	if err != nil {
		return nil, err
	}
	for _, r := range page.Items {
		if obj, err := Shell.Decode(r); err == nil && !obj.Deleted() {
			return obj, nil
		}
	}
	return nil, ErrNoShell.New()
}

// checkHeld refuses an account the hosting module holds back.
func (m *Module) checkHeld(ctx context.Context, svc *modules.Services, acct store.ID) error {
	s, err := capabilities.Suspensions.Get(m.caps())
	if err != nil {
		return nil
	}
	held, ok, err := s.Suspension(ctx, svc.Store, acct)
	if err != nil || !ok {
		return nil
	}
	return ErrSuspended.New("state", held.State)
}

// hijacker finds the response writer under the panel's that can take the
// connection over.
func hijacker(w http.ResponseWriter) http.ResponseWriter {
	for {
		if _, ok := w.(http.Hijacker); ok {
			return w
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		w = u.Unwrap()
	}
}

// sameOrigin lets in WebSockets the panel's own pages open, and clients
// that aren't browsers, which send no origin. Either way only a person
// signed in to the panel opens a terminal: the operations refuse tokens.
func sameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "":
	default:
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host == r.Host
}

// closeReason fits a message in the 123 bytes a WebSocket's close frame
// has for it.
func closeReason(msg string) string {
	if len(msg) > 120 {
		msg = msg[:117] + "..."
	}
	return msg
}

// flushEvery is how often what a root terminal showed is kept, at most.
const flushEvery = 2 * time.Second

func (m *Module) serveTerminal(w http.ResponseWriter, r *http.Request, svc *modules.Services, client agent.Terminals, tk ticket, actor *auth.Actor) {
	up := websocket.Upgrader{CheckOrigin: sameOrigin, ReadBufferSize: 64 << 10, WriteBufferSize: 64 << 10}
	ws, err := up.Upgrade(hijacker(w), r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	closing := api.Closing(r.Context())
	con, err := client.Terminal(ctx, agent.TerminalInput{
		Account: tk.slug, Cols: tk.cols, Rows: tk.rows, Term: "xterm-256color", Dir: tk.dir, From: actor.IP,
	})
	if err != nil {
		_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseTryAgainLater, closeReason(i18n.From(err).Message)))
		return
	}
	defer con.Close()

	clock := m.terminals.now
	session := TerminalSession{
		ID: randomHex(16), Kind: tk.kind, Account: tk.account, Slug: tk.slug, Actor: actor.String(), ActorName: actorName(actor),
		From: actor.IP, Started: clock().UTC(), Logged: tk.kind == terminalRoot,
	}
	log := m.sessionLog()
	if err := log.Start(ctx, session); err != nil {
		m.log().Warn("logging a terminal", "error", err)
	}
	m.recordOpened(ctx, svc, tk, actor, session)
	m.counts.opened(tk.kind)

	var mu sync.Mutex
	// typed is when someone last typed in the terminal.
	typed := clock()
	var in, out int64
	reason, message := "closed", ""
	end := func(why, msg string) {
		mu.Lock()
		if reason == "closed" || why != "closed" {
			reason, message = why, msg
		}
		mu.Unlock()
		cancel()
		con.Close()
	}
	m.terminals.add(&liveTerminal{id: session.ID, kind: tk.kind, account: tk.account, stop: end})
	defer m.terminals.remove(session.ID)

	// Every little while, and soon after the panel's identity announces a
	// change, such as a sign-out or a new sign-in policy, the terminal
	// looks whether it may stay open. It closes once nobody has typed in
	// it for the idle time the settings give now: what it shows doesn't
	// count, nor does resizing it, as a program that keeps drawing, as top
	// or tail -f do, would keep a terminal someone walked away from open
	// for ever. It closes too once it couldn't be opened any more
	// (mayKeep), and when the panel stops. Typing counts as the session's
	// activity while it may stay open, so someone working in the terminal
	// alone isn't signed out for being idle.
	follower, _ := svc.Identity.(auth.SignInFollower)
	changes := func() <-chan struct{} {
		if follower == nil {
			return nil
		}
		return follower.Changed()
	}
	checked := typed
	look := func() (reason, message string) {
		now := clock()
		mu.Lock()
		last := typed
		mu.Unlock()
		// Settings that can't be read just now say nothing of the idle
		// time; the next look reads them again.
		settings, err := m.readSettings(ctx)
		if err != nil {
			m.log().Warn("reading the idle time of an open terminal", "error", err)
		} else if now.Sub(last) >= settings.idleTimeout() {
			return reasonIdle, fmt.Sprintf("The terminal was idle for %d minutes.", settings.TerminalIdleMinutes)
		}
		if why, msg := m.mayKeep(ctx, svc, tk, actor); why != "" {
			return why, msg
		}
		if rec, ok := svc.Identity.(auth.ActivityRecorder); ok && last.After(checked) {
			rec.RecordActivity(ctx, actor)
		}
		checked = now
		return "", ""
	}
	// Taken before the terminal shows anything, so no change announced
	// once it does is missed.
	changed := changes()
	go func() {
		ticker := time.NewTicker(m.terminals.idleCheck)
		defer ticker.Stop()
		var settled <-chan time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-closing:
				end(reasonStopped, msgStopping)
				return
			case <-changed:
				changed, settled = nil, time.After(m.terminals.settle)
				continue
			case <-settled:
			case <-ticker.C:
			}
			// Taken before looking, so a change while it looks is seen
			// next.
			changed, settled = changes(), nil
			if why, msg := look(); why != "" {
				end(why, msg)
				return
			}
		}
	}()

	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 32<<10)
		var pending []byte
		flushed := time.Now()
		flush := func() {
			if len(pending) > 0 {
				if err := log.Append(context.WithoutCancel(ctx), session.ID, pending); err != nil {
					m.log().Warn("keeping what a root terminal showed", "error", err)
				}
				pending = pending[:0]
			}
			flushed = time.Now()
		}
		defer flush()
		for {
			n, err := con.Read(buf)
			if n > 0 {
				mu.Lock()
				out += int64(n)
				mu.Unlock()
				if session.Logged {
					pending = append(pending, buf[:n]...)
					if len(pending) >= 64<<10 || time.Since(flushed) > flushEvery {
						flush()
					}
				}
				if werr := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
					return
				}
			}
			// A shell that ends by itself says why; one closed for a reason
			// of the panel's, such as the idle time, keeps that reason.
			if err != nil {
				switch {
				case ctx.Err() != nil:
				case errors.Is(err, io.EOF):
					end("exited", "The shell ended.")
				default:
					end("error", i18n.From(err).Message)
				}
				return
			}
		}
	}()
	// typing counts what was typed, which alone keeps the terminal open.
	typing := func(n int) {
		mu.Lock()
		if n > 0 {
			typed = clock()
		}
		in += int64(n)
		mu.Unlock()
	}
	go func() {
		for {
			typ, data, err := ws.ReadMessage()
			if err != nil {
				end("closed", "")
				return
			}
			if typ == websocket.BinaryMessage {
				typing(len(data))
				if _, err := con.Write(data); err != nil {
					return
				}
				continue
			}
			var msg terminalMessage
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "input":
				typing(len(msg.Data))
				if _, err := con.Write([]byte(msg.Data)); err != nil {
					return
				}
			case "resize":
				if msg.Cols > 0 && msg.Rows > 0 && msg.Cols <= 1000 && msg.Rows <= 1000 {
					_ = con.Resize(msg.Cols, msg.Rows)
				}
			}
		}
	}()
	<-ctx.Done()
	con.Close()
	<-done
	mu.Lock()
	why, msg, bytesIn, bytesOut := reason, message, in, out
	mu.Unlock()
	if msg != "" {
		_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, closeReason(msg)), time.Now().Add(time.Second))
	}
	ended := clock().UTC()
	if err := log.End(context.WithoutCancel(ctx), session.ID, ended, why, bytesIn, bytesOut); err != nil {
		m.log().Warn("logging a terminal", "error", err)
	}
	scope := store.ServerScope()
	if tk.kind == terminalAccount {
		scope = store.AccountScope(tk.account)
	}
	m.publish(context.WithoutCancel(ctx), events.Event{
		Type: EventTerminalClosed, Severity: events.SeverityInfo, Scope: scope, Actor: actor,
		Message: "A terminal " + actorName(actor) + " opened closed.",
	}, TerminalEvent{Session: session.ID, Kind: tk.kind, Account: tk.account, Reason: why, Seconds: int64(ended.Sub(session.Started).Seconds())})
}

// Why an open terminal closes, besides being closed or the shell ending.
const (
	reasonIdle    = "idle"
	reasonStopped = "stopped"
	msgStopping   = "The panel is stopping."
)

// Why an open terminal closes once it couldn't be opened any more.
const (
	reasonSignedOut   = "signed_out"
	reasonKeptOut     = "kept_out"
	reasonDenied      = "denied"
	reasonRootOff     = "root_off"
	reasonNoShell     = "no_shell"
	reasonSuspended   = "suspended"
	msgSignedOut      = "The sign-in this terminal was opened with ended."
	msgDenied         = "You may no longer open this terminal."
	msgRootOff        = "The root terminal was turned off in the settings of Files and terminal."
	msgNoShell        = "The account's shell access was turned off."
	msgSuspendedShell = "The account was suspended."
)

// msgKeptOut says an address rule keeps out the address a terminal was
// opened from, as the sign-in policy's or its person's allowed addresses
// do once they leave it out.
func msgKeptOut(address string) string {
	if address == "" {
		return "Signing in from where this terminal was opened isn't allowed any more."
	}
	return "Signing in from " + address + " isn't allowed any more."
}

// mayKeep says why an open terminal can't stay open, and "" while it may:
// the session it was opened with still works, from the address it was
// opened from, its person still holds the permission it takes, with the
// grants they have now, the root terminal is still on, and an account's
// shell access is still there and the account not held back. What can't
// be told just now, as when the panel's database is busy for a moment,
// says nothing of whether they may keep it: the terminal stays open and
// the next look asks again.
func (m *Module) mayKeep(ctx context.Context, svc *modules.Services, tk ticket, actor *auth.Actor) (reason, message string) {
	now, err := current(ctx, svc, actor)
	if err != nil {
		m.log().Warn("checking whether an open terminal may stay open", "error", err)
		return "", ""
	}
	if now == nil {
		// A sign-in that still works but would no longer sign its person
		// in from where the terminal was opened is kept out by an address
		// rule.
		if checker, ok := svc.Identity.(auth.SignInChecker); ok && checker.SignedIn(ctx, actor) {
			return reasonKeptOut, msgKeptOut(actor.IP)
		}
		return reasonSignedOut, msgSignedOut
	}
	perm, target := PermRootTerminal, auth.Target{Scope: store.ServerScope()}
	if tk.kind == terminalAccount {
		perm, target = PermTerminal, auth.Target{Scope: store.AccountScope(tk.account)}
	}
	if svc.Authorizer != nil {
		switch err := svc.Authorizer.Authorize(ctx, now, perm, target); {
		case i18n.ErrForbidden.Is(err):
			return reasonDenied, msgDenied
		case err != nil:
			// Such as what a reseller's grant reaches, when their accounts
			// can't be read.
			m.log().Warn("checking whether an open terminal may stay open", "error", err)
			return "", ""
		}
	}
	if tk.kind == terminalRoot {
		if settings, err := m.readSettings(ctx); err == nil && !settings.RootTerminal {
			return reasonRootOff, msgRootOff
		}
		return "", ""
	}
	if svc.Store != nil {
		if _, err := m.shellOf(ctx, svc.Store, tk.account); ErrNoShell.Is(err) {
			return reasonNoShell, msgNoShell
		}
	}
	if ErrSuspended.Is(m.checkHeld(ctx, svc, tk.account)) {
		return reasonSuspended, msgSuspendedShell
	}
	return "", ""
}

// current is the person a terminal was opened for as signing in again with
// what it was opened with would make them now, which the panel's identity
// answers as it does for live streams (auth.SignInFollower): nobody once
// that sign-in ended, they were turned off or removed, or an address rule
// keeps them out of the panel from where the terminal was opened, and
// otherwise with the grants they have now. What keeps that from being
// told just now is the error, so the caller tells it from their being
// gone. Without the panel's identity to ask, they are as they were.
func current(ctx context.Context, svc *modules.Services, actor *auth.Actor) (*auth.Actor, error) {
	follower, ok := svc.Identity.(auth.SignInFollower)
	if !ok || actor.Person() == "" {
		return actor, nil
	}
	return follower.Current(ctx, actor)
}

// actorName is the username the logs show.
func actorName(a *auth.Actor) string {
	if a.UserName != "" {
		return a.UserName
	}
	return a.Name
}

// recordOpened records in the audit log and the timeline that someone
// opened a terminal.
func (m *Module) recordOpened(ctx context.Context, svc *modules.Services, tk ticket, actor *auth.Actor, session TerminalSession) {
	scope, perm, summary := store.ServerScope(), PermRootTerminal, "Opened the server's sign-in prompt in the panel's terminal"
	if tk.kind == terminalAccount {
		scope, perm, summary = store.AccountScope(tk.account), PermTerminal, "Opened a shell of "+tk.slug+" in the panel's terminal"
	}
	if svc.Audit != nil {
		if err := svc.Audit.Record(ctx, events.AuditRecord{
			Actor: *actor, Action: string(perm), Kind: kindShell, Scope: scope, Outcome: events.OutcomeSuccess, Summary: summary,
		}); err != nil {
			m.log().Warn("recording an opened terminal", "error", err)
		}
	}
	m.publish(ctx, events.Event{
		Type: EventTerminalOpened, Severity: events.SeverityInfo, Scope: scope, Actor: actor, Message: actorName(actor) + " opened a terminal.",
	}, TerminalEvent{Session: session.ID, Kind: tk.kind, Account: tk.account})
}
