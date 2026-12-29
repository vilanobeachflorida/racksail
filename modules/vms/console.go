package vms

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A machine's console reaches the browser over a WebSocket. The serial
// console speaks as the panel's terminals do: what the console shows
// arrives as binary frames, and the browser sends what is typed and its
// size as small JSON messages. The screen speaks SPICE: every frame is
// the protocol's bytes, as SPICE clients for the browser send them, and
// each of SPICE's channels is a connection of its own.

type consoleInput struct {
	ID store.ID `path:"id" doc:"The machine"`
	// Kind is serial or vga.
	Kind string `query:"kind" enum:"serial,vga" doc:"serial for the serial console, or vga for the screen; serial when left out"`
}

// terminalMessage is what the browser's terminal sends.
type terminalMessage struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// consoleIdle closes a console nobody typed into or read from for an
// hour.
const consoleIdle = time.Hour

// closeWait is how long a console the panel closed waits for the browser
// to answer its close message.
const closeWait = 5 * time.Second

// signInEnded is what a console closed because whoever opened it couldn't
// open it again tells them.
const signInEnded = "Your sign-in ended or what you may do changed."

func (m *Module) registerConsole(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "openVmsMachineConsole", Method: http.MethodGet, Path: api.Prefix + "/vms/machines/{id}/console", Tags: []string{tag}, Security: api.Protected,
		Summary: "Open a machine's console",
		Description: "Upgrades the request to a WebSocket connected to a running machine's console: its serial console, where binary frames carry " +
			"what it shows and JSON messages what is typed and the terminal's size, or a virtual machine's screen, speaking SPICE with the " +
			"subprotocol binary, one connection per SPICE channel. Opening a console is recorded in the audit log, and it closes once the sign-in it was " +
			"opened with stops working, as its close message says.",
		Responses: map[string]*huma.Response{"101": {Description: "The console, on the WebSocket"}},
	}
	api.Describe(&op, api.Info{Kind: Machine.Name(), Operation: "console", Permission: string(PermConsole), Risk: store.RiskMedium, Session: true})
	huma.Register(a, op, func(ctx context.Context, in *consoleInput) (*huma.StreamResponse, error) {
		obj, err := Machine.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, obj.Meta); err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, PermConsole, auth.Target{Scope: obj.Scope, Object: obj.ID}); err != nil {
			return nil, err
		}
		kind := system.ConsoleSerial
		if in.Kind == "vga" {
			kind = system.ConsoleVGA
		}
		if obj.Spec.Type != TypeVM && kind == system.ConsoleVGA {
			return nil, ErrConsole.New("machine", obj.Spec.Name, "console", in.Kind, "reason", "a system container has no screen")
		}
		consoles, err := m.consoles(ctx, svc, obj.Server)
		if err != nil {
			return nil, err
		}
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			r, w := humago.Unwrap(hc)
			m.serveConsole(w, r, svc, consoles, obj, kind, actor)
		}}, nil
	})
}

// consoles reaches the consoles of the machines on a server: the panel's
// own agent's, or another server's through the cluster module.
func (m *Module) consoles(ctx context.Context, svc *modules.Services, server store.ID) (agent.Consoles, error) {
	client := svc.Agent
	if server != "" {
		servers, err := m.cluster()
		if err != nil {
			return nil, err
		}
		if client, err = servers.Agent(ctx, server); err != nil {
			return nil, err
		}
	}
	c, ok := client.(agent.Consoles)
	if !ok {
		return nil, errors.New("vms: the agent can't open consoles")
	}
	return c, nil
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
// signed in to the panel opens a console: the operation refuses tokens.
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

func (m *Module) serveConsole(w http.ResponseWriter, r *http.Request, svc *modules.Services, consoles agent.Consoles, obj *store.Object[MachineSpec, MachineStatus], kind system.ConsoleKind, actor *auth.Actor) {
	up := websocket.Upgrader{CheckOrigin: sameOrigin, ReadBufferSize: 64 << 10, WriteBufferSize: 64 << 10}
	if kind == system.ConsoleVGA {
		up.Subprotocols = []string{"binary"}
	}
	ws, err := up.Upgrade(hijacker(w), r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	// The console acts for whoever opened it, as a live stream does, so it
	// lasts only while they could open it again, and until the panel stops.
	follow, unfollow := api.Following(r.Context())
	defer unfollow()
	ctx, cancel := context.WithCancel(context.WithoutCancel(follow))
	defer cancel()
	con, err := consoles.Console(ctx, agent.ConsoleInput{Instance: instanceName(obj.Scope, obj.Spec.Name), Owner: string(obj.ID), Kind: kind})
	if err != nil {
		_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseTryAgainLater, closeReason(err)))
		return
	}
	defer con.Close()
	if m.opened.first(actor.String(), obj.ID, time.Now()) {
		m.recordConsole(ctx, svc, obj, kind, actor)
	}
	// end closes the console for a reason of the panel's, which the first
	// close message says. The browser answers it with its own, which ends
	// the loop reading what it sends, or the read gives up a little later.
	end := func(why string) {
		_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, why), time.Now().Add(time.Second))
		cancel()
		con.Close()
		_ = ws.NetConn().SetReadDeadline(time.Now().Add(closeWait))
	}
	unwatch := context.AfterFunc(follow, func() {
		if errors.Is(context.Cause(follow), api.ErrSignInEnded) {
			end(signInEnded)
			return
		}
		end("The panel is stopping.")
	})
	defer unwatch()
	var mu sync.Mutex
	last := time.Now()
	touch := func() {
		mu.Lock()
		last = time.Now()
		mu.Unlock()
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				mu.Lock()
				idle := time.Since(last) > consoleIdle
				mu.Unlock()
				if idle {
					end("The console was idle for an hour.")
					return
				}
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 32<<10)
		for {
			n, err := con.Read(buf)
			if n > 0 {
				touch()
				if werr := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				reason := "The console closed."
				if !errors.Is(err, io.EOF) {
					reason = closeReason(err)
				}
				_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, reason), time.Now().Add(time.Second))
				return
			}
		}
	}()
	for {
		typ, data, err := ws.ReadMessage()
		if err != nil {
			break
		}
		touch()
		if kind == system.ConsoleVGA {
			if _, err := con.Write(data); err != nil {
				break
			}
			continue
		}
		if typ == websocket.BinaryMessage {
			if _, err := con.Write(data); err != nil {
				break
			}
			continue
		}
		var msg terminalMessage
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "input", "answer":
			if _, err := con.Write([]byte(msg.Data)); err != nil {
				return
			}
		case "resize":
			if msg.Cols > 0 && msg.Rows > 0 && msg.Cols < 1000 && msg.Rows < 1000 {
				_ = con.Resize(msg.Cols, msg.Rows)
			}
		}
	}
	cancel()
	con.Close()
	<-done
}

// openings remembers when each person last opened each machine's console,
// so the connections of one SPICE session, one per channel, are recorded
// once.
type openings struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// first reports whether a connection opens a console rather than joining
// one the person opened a moment ago.
func (o *openings) first(who string, machine store.ID, now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := who + "/" + string(machine)
	if o.last == nil {
		o.last = map[string]time.Time{}
	}
	prev, seen := o.last[key]
	o.last[key] = now
	for k, t := range o.last {
		if now.Sub(t) > time.Minute {
			delete(o.last, k)
		}
	}
	return !seen || now.Sub(prev) > 30*time.Second
}

// closeReason says why a console closed, in the 123 bytes a WebSocket's
// close frame has for it.
func closeReason(err error) string {
	msg := err.Error()
	if len(msg) > 120 {
		msg = msg[:117] + "..."
	}
	return msg
}

// recordConsole records in the audit log and the timeline that someone
// opened a machine's console.
func (m *Module) recordConsole(ctx context.Context, svc *modules.Services, obj *store.Object[MachineSpec, MachineStatus], kind system.ConsoleKind, actor *auth.Actor) {
	if svc.Audit != nil {
		if err := svc.Audit.Record(ctx, events.AuditRecord{
			Actor: *actor, Action: string(PermConsole), Kind: Machine.Name(), Subject: obj.ID, Scope: obj.Scope,
			Outcome: events.OutcomeSuccess, Summary: "Opened the " + string(kind) + " console of " + obj.Spec.Name,
		}); err != nil && svc.Log != nil {
			svc.Log.Warn("recording an opened console", "machine", obj.Spec.Name, "error", err)
		}
	}
	m.publish(ctx, events.Event{
		Type: EventConsoleOpened, Severity: events.SeverityInfo, Subject: obj.ID, Kind: Machine.Name(), Scope: obj.Scope, Actor: actor,
		Message: actor.Name + " opened the " + string(kind) + " console of " + obj.Spec.Name + ".",
		Data:    json.RawMessage(`{"console":"` + string(kind) + `"}`),
	})
}
