package files

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// drawingConsole is a shell running a program that keeps drawing, as top
// or tail -f does, which hands on what is typed in it.
type drawingConsole struct {
	closed chan struct{}
	once   sync.Once
	typed  chan string
}

func newDrawingConsole() *drawingConsole {
	return &drawingConsole{closed: make(chan struct{}), typed: make(chan string, 16)}
}

func (c *drawingConsole) Read(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, io.EOF
	case <-time.After(2 * time.Millisecond):
	}
	return copy(p, "\x1b[H\x1b[2Jtop - 12:00:00 up 3 days, load average: 0.08, 0.03, 0.01\r\n"), nil
}

func (c *drawingConsole) Write(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, io.ErrClosedPipe
	case c.typed <- string(p):
	}
	return len(p), nil
}

func (c *drawingConsole) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *drawingConsole) Resize(cols, rows int) error { return nil }

// oneConsole opens the same console for every terminal.
type oneConsole struct{ con system.Console }

func (o oneConsole) Terminal(context.Context, agent.TerminalInput) (system.Console, error) {
	return o.con, nil
}

// handClock is a clock a test moves by hand.
type handClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *handClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *handClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// A terminal nobody types in closes after the idle time the settings give,
// whatever it keeps showing: a program that keeps drawing would otherwise
// keep a root terminal someone walked away from open for ever. Resizing it
// and messages that aren't typing don't count; typing does.
func TestIdleTerminalsClose(t *testing.T) {
	m := New()
	clock := &handClock{now: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	m.terminals.now, m.terminals.idleCheck = clock.Now, 5*time.Millisecond
	con := newDrawingConsole()
	actor := &auth.Actor{Type: auth.ActorUser, ID: "user_ada", Name: "ada", UserName: "ada", SessionID: "s1"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.serveTerminal(w, r, &modules.Services{}, oneConsole{con}, ticket{kind: terminalRoot, cols: 80, rows: 24}, actor)
	}))
	defer srv.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	shown := make(chan struct{}, 1)
	closed := make(chan error, 1)
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				closed <- err
				return
			}
			select {
			case shown <- struct{}{}:
			default:
			}
		}
	}()
	send := func(msg string) {
		t.Helper()
		if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	stillOpen := func(when string) {
		t.Helper()
		<-shown
		select {
		case err := <-closed:
			t.Fatalf("%s, the terminal closed: %v", when, err)
		case <-time.After(60 * time.Millisecond):
		}
	}
	stillOpen("at first")

	// Ten minutes of drawing, a resize and a message that isn't typing.
	send(`{"type":"resize","cols":120,"rows":40}`)
	send(`not a message`)
	clock.Add(10 * time.Minute)
	stillOpen("ten minutes in")

	// Typing keeps it open for another idle time.
	send(`{"type":"input","data":"q"}`)
	select {
	case got := <-con.typed:
		if got != "q" {
			t.Fatalf("typed %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("what was typed never reached the shell")
	}
	clock.Add(10 * time.Minute)
	stillOpen("ten minutes after typing")
	send(`{"type":"resize","cols":100,"rows":30}`)
	clock.Add(5*time.Minute + time.Second)

	select {
	case err := <-closed:
		var ce *websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != websocket.CloseNormalClosure || !strings.Contains(ce.Text, "idle for 15 minutes") {
			t.Errorf("the terminal closed with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal stayed open fifteen minutes after anyone typed")
	}
	var log []TerminalSession
	for deadline := time.Now().Add(5 * time.Second); ; {
		if log, err = m.sessionLog().List(ctx, sessionQuery{All: true}); err != nil {
			t.Fatal(err)
		}
		if len(log) == 1 && !log[0].Ended.IsZero() || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(log) != 1 || log[0].Reason != "idle" || log[0].In != 1 || log[0].Out == 0 || log[0].Ended.Sub(log[0].Started) != 25*time.Minute+time.Second {
		t.Errorf("log = %+v", log)
	}
}

// openTerminal opens a terminal at target over a WebSocket and returns it
// once it shows something, with a channel that carries why it closed.
func openTerminal(t *testing.T, target string) (*websocket.Conn, <-chan error) {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(target, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	shown := make(chan struct{})
	closed := make(chan error, 1)
	go func() {
		first := true
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				closed <- err
				return
			}
			if first {
				close(shown)
				first = false
			}
		}
	}()
	select {
	case <-shown:
	case err := <-closed:
		t.Fatalf("the terminal closed at once: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal showed nothing")
	}
	return conn, closed
}

// closesWith waits for a terminal to close with why, and for the log to
// say reason.
func closesWith(t *testing.T, m *Module, closed <-chan error, why, reason string) {
	t.Helper()
	select {
	case err := <-closed:
		var ce *websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != websocket.CloseNormalClosure || ce.Text != why {
			t.Errorf("the terminal closed with %v, want %q", err, why)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the terminal stayed open, want it closed with %q", why)
	}
	var log []TerminalSession
	for deadline := time.Now().Add(5 * time.Second); ; {
		var err error
		if log, err = m.sessionLog().List(ctx, sessionQuery{All: true}); err != nil {
			t.Fatal(err)
		}
		if len(log) == 1 && !log[0].Ended.IsZero() || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(log) != 1 || log[0].Reason != reason {
		t.Errorf("log = %+v, want it closed as %s", log, reason)
	}
}

// A terminal acts for whoever opened it, as a live stream does: once they
// couldn't open it again, as when they signed out or their token was
// revoked, it closes and tells them why. It closes when the panel stops
// too, as the API's streams end then.
func TestTerminalsFollowTheirSignIn(t *testing.T) {
	actor := &auth.Actor{Type: auth.ActorUser, ID: "user_ada", Name: "ada", UserName: "ada", SessionID: "s1"}
	tk := ticket{kind: terminalRoot, cols: 80, rows: 24}

	t.Run("signed out", func(t *testing.T) {
		m := New()
		signedOut := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// What api.Following returns ends with its request, which ends
			// here as the panel's sign-in check ends a stream.
			rctx, end := context.WithCancelCause(r.Context())
			defer end(nil)
			go func() {
				select {
				case <-signedOut:
					end(api.ErrSignInEnded)
				case <-rctx.Done():
				}
			}()
			m.serveTerminal(w, r.WithContext(rctx), &modules.Services{}, oneConsole{newDrawingConsole()}, tk, actor)
		}))
		defer srv.Close()
		_, closed := openTerminal(t, srv.URL)
		close(signedOut)
		closesWith(t, m, closed, signInEnded, "signed_out")
	})

	t.Run("panel stopping", func(t *testing.T) {
		m := New()
		panel := api.New(api.Options{Auth: auth.DevAuthenticator{}, Log: slog.New(slog.DiscardHandler)})
		huma.Register(panel.API(), huma.Operation{OperationID: "openTestTerminal", Method: http.MethodGet, Path: api.Prefix + "/test/terminal",
			Summary: "Open a terminal", Description: "Opens a terminal over a WebSocket."}, func(context.Context, *struct{}) (*huma.StreamResponse, error) {
			return &huma.StreamResponse{Body: func(hc huma.Context) {
				r, w := humago.Unwrap(hc)
				m.serveTerminal(w, r, &modules.Services{}, oneConsole{newDrawingConsole()}, tk, actor)
			}}, nil
		})
		srv := httptest.NewServer(panel.Handler())
		defer srv.Close()
		_, closed := openTerminal(t, srv.URL+api.Prefix+"/test/terminal")
		panel.Close()
		closesWith(t, m, closed, "The panel is stopping.", "stopped")
	})
}
