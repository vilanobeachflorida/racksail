package webterm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var start = time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)

func person(id, session string) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.ID("user_" + id), SessionID: "sess_" + session}
}

// A ticket opens one terminal, once, in the session that asked for it, and
// not for long.
func TestTickets(t *testing.T) {
	ann, bob := person("ann", "1"), person("bob", "2")
	b := NewTickets[string]()
	id := b.Issue(ann, "shell", start)
	for name, take := range map[string]func() (string, bool){
		"someone else's":                 func() (string, bool) { return b.Take(id, bob, start) },
		"their other session's":          func() (string, bool) { return b.Take(id, person("ann", "3"), start) },
		"nobody's":                       func() (string, bool) { return b.Take(id, nil, start) },
		"another ticket":                 func() (string, bool) { return b.Take(RandomToken(), ann, start) },
		"theirs, once it is out of date": func() (string, bool) { return b.Take(id, ann, start.Add(TicketTTL+time.Second)) },
	} {
		if what, ok := take(); ok {
			t.Errorf("%s: %q", name, what)
		}
	}
	if what, ok := b.Take(id, ann, start.Add(time.Second)); !ok || what != "shell" {
		t.Errorf("theirs: %q %t", what, ok)
	}
	if _, ok := b.Take(id, ann, start.Add(time.Second)); ok {
		t.Error("a ticket was used twice")
	}

	// Many tickets of one session push out its own oldest, not others'.
	other := b.Issue(bob, "his", start)
	first := b.Issue(ann, "first", start)
	for i := range maxTicketsPerActor {
		b.Issue(ann, "more", start.Add(time.Duration(i+1)*time.Millisecond))
	}
	if _, ok := b.Take(first, ann, start.Add(time.Second)); ok {
		t.Error("the oldest of too many tickets still works")
	}
	if _, ok := b.Take(other, bob, start.Add(time.Second)); !ok {
		t.Error("someone's many tickets pushed out another's")
	}
}

// console is a terminal a test plays: what it is sent to show comes from
// shows, and what is typed goes to typed.
type console struct {
	*io.PipeReader
	shows *io.PipeWriter

	mu         sync.Mutex
	typed      strings.Builder
	cols, rows int
}

func newConsole() *console {
	r, w := io.Pipe()
	return &console{PipeReader: r, shows: w}
}

func (c *console) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.typed.Write(b)
}

func (c *console) Resize(cols, rows int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cols, c.rows = cols, rows
	return nil
}

func (c *console) has() (string, int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.typed.String(), c.cols, c.rows
}

// serve joins a WebSocket to con as s says, and returns the browser's end
// and how the session went, once it has ended.
func serve(t *testing.T, s *Session, con *console) (*websocket.Conn, <-chan Result) {
	t.Helper()
	ended := make(chan Result, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := Upgrade(w, r)
		if err != nil {
			ended <- Result{Reason: err.Error()}
			return
		}
		defer ws.Close()
		ended <- s.Serve(context.Background(), ws, con)
	}))
	t.Cleanup(ts.Close)
	ws, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	t.Cleanup(func() { ws.Close() })
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	return ws, ended
}

func session() *Session {
	return &Session{
		Now: time.Now, Check: 5 * time.Millisecond, Settle: time.Millisecond, Closing: make(chan struct{}),
		Look:   func(context.Context, time.Time) (string, string) { return "", "" },
		Exited: "The shell ended.",
	}
}

func result(t *testing.T, ended <-chan Result) Result {
	t.Helper()
	select {
	case r := <-ended:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the session didn't end")
		return Result{}
	}
}

// The browser gets what the terminal shows and sends what is typed and the
// terminal's size, until what runs there ends.
func TestSession(t *testing.T) {
	con := newConsole()
	s := session()
	var shown []string
	s.Shown = func(b []byte) { shown = append(shown, string(b)) }
	ws, ended := serve(t, s, con)
	if _, err := con.shows.Write([]byte("$ ")); err != nil {
		t.Fatal(err)
	}
	if typ, data, err := ws.ReadMessage(); err != nil || typ != websocket.BinaryMessage || string(data) != "$ " {
		t.Fatalf("the browser got %d %q, %v", typ, data, err)
	}
	for _, msg := range []string{`{"type":"input","data":"ls\n"}`, `{"type":"answer","data":"\u001b[1;1R"}`, `{"type":"resize","cols":120,"rows":40}`, `{"type":"resize","cols":-1,"rows":40}`, "not JSON"} {
		if err := ws.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.WriteMessage(websocket.BinaryMessage, []byte{3}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		typed, cols, rows := con.has()
		if typed == "ls\n\x1b[1;1R\x03" && cols == 120 && rows == 40 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the terminal got %q at %dx%d", typed, cols, rows)
		}
	}
	con.shows.Close()
	r := result(t, ended)
	if r.Reason != ReasonExited || r.Message != "The shell ended." || r.In != 4 || r.Out != 2 {
		t.Errorf("the session ended as %+v", r)
	}
	if len(shown) != 2 || shown[0] != "$ " || shown[1] != "" {
		t.Errorf("Shown got %q", shown)
	}
	var closed *websocket.CloseError
	if _, _, err := ws.ReadMessage(); !errors.As(err, &closed) || closed.Text != "The shell ended." {
		t.Errorf("the browser is told %v", err)
	}
}

// What the browser's terminal answers a program by itself reaches the
// program, but isn't someone typing.
func TestAnswersArentTyping(t *testing.T) {
	con := newConsole()
	s := session()
	looks := make(chan time.Time)
	s.Look = func(ctx context.Context, typed time.Time) (string, string) {
		select {
		case looks <- typed:
		case <-ctx.Done():
		}
		return "", ""
	}
	ws, ended := serve(t, s, con)
	send := func(msg, all string) {
		t.Helper()
		if err := ws.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			typed, _, _ := con.has()
			if typed == all {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the program got %q, want %q", typed, all)
			}
		}
	}
	opened := <-looks
	send(`{"type":"answer","data":"\u001b[1;1R"}`, "\x1b[1;1R")
	// The first look may have begun before the answer came.
	<-looks
	if typed := <-looks; !typed.Equal(opened) {
		t.Error("an answer counts as typing")
	}
	send(`{"type":"input","data":"q"}`, "\x1b[1;1Rq")
	<-looks
	if typed := <-looks; !typed.After(opened) {
		t.Error("typing doesn't count")
	}
	ws.Close()
	if r := result(t, ended); r.In != 1 {
		t.Errorf("%d bytes were typed, want 1", r.In)
	}
}

// A terminal ends as soon as there is a reason it can't stay open, when
// the panel stops, and when its page closes, and says which.
func TestSessionEnds(t *testing.T) {
	for name, c := range map[string]struct {
		begin func(s *Session, ws func() *websocket.Conn) func()
		want  Result
	}{
		"idle": {func(s *Session, _ func() *websocket.Conn) func() {
			s.Look = func(_ context.Context, typed time.Time) (string, string) {
				if time.Since(typed) > 30*time.Millisecond {
					return ReasonIdle, "Nobody typed."
				}
				return "", ""
			}
			return nil
		}, Result{Reason: ReasonIdle, Message: "Nobody typed."}},
		"a change that denies it": {func(s *Session, _ func() *websocket.Conn) func() {
			changed := make(chan struct{})
			s.Check = time.Hour
			s.Changed = func() <-chan struct{} { return changed }
			s.Look = func(context.Context, time.Time) (string, string) { return ReasonDenied, MsgDenied }
			return func() { close(changed) }
		}, Result{Reason: ReasonDenied, Message: MsgDenied}},
		"the panel stopping": {func(s *Session, _ func() *websocket.Conn) func() {
			closing := make(chan struct{})
			s.Closing = closing
			return func() { close(closing) }
		}, Result{Reason: ReasonStopped, Message: MsgStopping}},
		"the page closing": {func(_ *Session, ws func() *websocket.Conn) func() {
			return func() { ws().Close() }
		}, Result{Reason: ReasonClosed}},
	} {
		t.Run(name, func(t *testing.T) {
			s, con := session(), newConsole()
			var ws *websocket.Conn
			then := c.begin(s, func() *websocket.Conn { return ws })
			var ended <-chan Result
			ws, ended = serve(t, s, con)
			if then != nil {
				then()
			}
			if r := result(t, ended); r != c.want {
				t.Errorf("the session ended as %+v, want %+v", r, c.want)
			}
			if _, err := con.shows.Write([]byte("more")); err == nil {
				t.Error("the terminal is still open")
			}
		})
	}
}

// Only the panel's own pages, and clients that aren't browsers, open a
// terminal's WebSocket.
func TestSameOrigin(t *testing.T) {
	for _, c := range []struct {
		site, origin string
		want         bool
	}{
		{"same-origin", "", true}, {"none", "", true}, {"cross-site", "https://panel.example.com", false}, {"same-site", "", false},
		{"", "", true}, {"", "https://panel.example.com", true}, {"", "https://elsewhere.example.com", false}, {"", "://", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "https://panel.example.com/", nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if got := sameOrigin(r); got != c.want {
			t.Errorf("site %q, origin %q: %t", c.site, c.origin, got)
		}
	}
}
