package webterm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// CheckEvery is how often an open terminal looks whether it is idle and
// may stay open.
const CheckEvery = 15 * time.Second

// SettleAfterChange is how long an open terminal waits after the panel's
// identity announces a change before it looks whether it may stay open,
// as live streams wait: changes come in bursts, such as when every user
// is reconciled.
const SettleAfterChange = time.Second

// Why a terminal ended by itself.
const (
	ReasonClosed  = "closed"
	ReasonExited  = "exited"
	ReasonError   = "error"
	ReasonStopped = "stopped"
	MsgStopping   = "The panel is stopping."
)

// Session joins a browser's WebSocket to a terminal: binary frames carry
// what the terminal shows, and JSON messages what is typed, what the
// browser's terminal answers a program by itself, and its size. It ends
// when either side does, when the panel stops, and as soon as Look finds a
// reason.
type Session struct {
	// Now is the clock it keeps time by, Check how often it looks whether
	// it may stay open, and Settle how long it waits to look after
	// Changed announced something.
	Now           func() time.Time
	Check, Settle time.Duration
	// Closing is closed when the panel stops.
	Closing <-chan struct{}
	// Changed returns a channel closed at the next change that may decide
	// whether the terminal stays open; nil when nothing announces any.
	Changed func() <-chan struct{}
	// Look says why the terminal can't stay open, given when someone last
	// typed in it, and "" while it may.
	Look func(ctx context.Context, typed time.Time) (reason, message string)
	// Shown gets what the terminal shows, and at the end nil.
	Shown func(data []byte)
	// Exited is what is said when what runs in the terminal ends.
	Exited string

	mu              sync.Mutex
	typed           time.Time
	in, out         int64
	reason, message string
	stop            func()
}

// Result is how a terminal's session went.
type Result struct {
	Reason  string
	Message string
	// In and Out are how many bytes were typed and shown.
	In, Out int64
}

// message is what the browser's terminal sends.
type message struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// Stop ends the session for a reason of the panel's.
func (s *Session) Stop(reason, message string) {
	s.mu.Lock()
	if s.reason == "" || s.reason == ReasonClosed || reason != ReasonClosed {
		s.reason, s.message = reason, message
	}
	stop := s.stop
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// Serve joins the WebSocket to the terminal until the session ends, and
// closes both.
func (s *Session) Serve(ctx context.Context, ws *websocket.Conn, con system.Console) Result {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.typed = s.Now()
	s.stop = func() {
		cancel()
		con.Close()
	}
	stopped := s.reason != ""
	s.mu.Unlock()
	if stopped {
		s.stop()
	}
	changes := func() <-chan struct{} {
		if s.Changed == nil {
			return nil
		}
		return s.Changed()
	}
	// Taken before the terminal shows anything, so no change announced
	// once it does is missed.
	changed := changes()
	go func() {
		ticker := time.NewTicker(s.Check)
		defer ticker.Stop()
		var settled <-chan time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.Closing:
				s.Stop(ReasonStopped, MsgStopping)
				return
			case <-changed:
				changed, settled = nil, time.After(s.Settle)
				continue
			case <-settled:
			case <-ticker.C:
			}
			// Taken before looking, so a change while it looks is seen
			// next.
			changed, settled = changes(), nil
			s.mu.Lock()
			typed := s.typed
			s.mu.Unlock()
			if why, msg := s.Look(ctx, typed); why != "" {
				s.Stop(why, msg)
				return
			}
		}
	}()

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.show(ctx, ws, con)
	}()
	go s.read(ws, con)
	<-ctx.Done()
	con.Close()
	<-done
	s.mu.Lock()
	res := Result{Reason: s.reason, Message: s.message, In: s.in, Out: s.out}
	s.mu.Unlock()
	if res.Reason == "" {
		res.Reason = ReasonClosed
	}
	if res.Message != "" {
		_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, CloseReason(res.Message)), time.Now().Add(time.Second))
	}
	return res
}

// show sends the browser what the terminal shows.
func (s *Session) show(ctx context.Context, ws *websocket.Conn, con system.Console) {
	if s.Shown != nil {
		defer s.Shown(nil)
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := con.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.out += int64(n)
			s.mu.Unlock()
			if s.Shown != nil {
				s.Shown(buf[:n])
			}
			if werr := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
				return
			}
		}
		// A program that ends by itself says why; one closed for a reason
		// of the panel's, such as the idle time, keeps that reason.
		if err != nil {
			switch {
			case ctx.Err() != nil:
			case errors.Is(err, io.EOF):
				s.Stop(ReasonExited, s.Exited)
			default:
				s.Stop(ReasonError, i18n.From(err).Message)
			}
			return
		}
	}
}

// read hands the terminal what the browser sends.
func (s *Session) read(ws *websocket.Conn, con system.Console) {
	// typing counts what was typed, which alone keeps the terminal open.
	typing := func(n int) {
		s.mu.Lock()
		if n > 0 {
			s.typed = s.Now()
		}
		s.in += int64(n)
		s.mu.Unlock()
	}
	for {
		typ, data, err := ws.ReadMessage()
		if err != nil {
			s.Stop(ReasonClosed, "")
			return
		}
		if typ == websocket.BinaryMessage {
			typing(len(data))
			if _, err := con.Write(data); err != nil {
				return
			}
			continue
		}
		var msg message
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "input":
			typing(len(msg.Data))
			if _, err := con.Write([]byte(msg.Data)); err != nil {
				return
			}
		case "answer":
			// Programs ask terminals things, such as where the cursor is,
			// as often as they like, so nobody typed this.
			if _, err := con.Write([]byte(msg.Data)); err != nil {
				return
			}
		case "resize":
			if msg.Cols > 0 && msg.Rows > 0 && msg.Cols <= 1000 && msg.Rows <= 1000 {
				_ = con.Resize(msg.Cols, msg.Rows)
			}
		}
	}
}

// Upgrade turns a request into the WebSocket of a terminal, for the
// panel's own pages alone.
func Upgrade(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	up := websocket.Upgrader{CheckOrigin: sameOrigin, ReadBufferSize: 64 << 10, WriteBufferSize: 64 << 10}
	return up.Upgrade(hijacker(w), r, nil)
}

// Refuse closes a WebSocket whose terminal didn't open, saying why.
func Refuse(ws *websocket.Conn, err error) {
	_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseTryAgainLater, CloseReason(i18n.From(err).Message)))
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

// CloseReason fits a message in the 123 bytes a WebSocket's close frame
// has for it.
func CloseReason(msg string) string {
	if len(msg) > 120 {
		msg = msg[:117] + "..."
	}
	return msg
}

// Current is the person a terminal was opened for as signing in again with
// what it was opened with would make them now, which the panel's identity
// answers as it does for live streams (auth.SignInFollower): nobody once
// that sign-in ended, they were turned off or removed, or an address rule
// keeps them out of the panel from where the terminal was opened, and
// otherwise with the grants they have now. What keeps that from being
// told just now is the error, so the caller tells it from their being
// gone. Without the panel's identity to ask, they are as they were.
func Current(ctx context.Context, identity any, actor *auth.Actor) (*auth.Actor, error) {
	follower, ok := identity.(auth.SignInFollower)
	if !ok || actor.Person() == "" {
		return actor, nil
	}
	return follower.Current(ctx, actor)
}

// Changes is what a session's Changed asks: the changes the panel's
// identity announces, such as a sign-out or a new sign-in policy.
func Changes(identity any) func() <-chan struct{} {
	follower, ok := identity.(auth.SignInFollower)
	if !ok {
		return nil
	}
	return follower.Changed
}

// Why a terminal closes once the sign-in it was opened with is gone.
const (
	ReasonIdle      = "idle"
	ReasonSignedOut = "signed_out"
	ReasonKeptOut   = "kept_out"
	ReasonDenied    = "denied"
	MsgSignedOut    = "The sign-in this terminal was opened with ended."
	MsgDenied       = "You may no longer open this terminal."
)

// KeptOut says an address rule keeps out the address a terminal was
// opened from, as the sign-in policy's or its person's allowed addresses
// do once they leave it out.
func KeptOut(address string) string {
	if address == "" {
		return "Signing in from where this terminal was opened isn't allowed any more."
	}
	return "Signing in from " + address + " isn't allowed any more."
}

// Gone says why a person Current no longer answers with can't keep a
// terminal: a sign-in that still works but would no longer sign its
// person in from where the terminal was opened is kept out by an address
// rule, and any other has ended.
func Gone(ctx context.Context, identity any, actor *auth.Actor) (reason, message string) {
	if checker, ok := identity.(auth.SignInChecker); ok && checker.SignedIn(ctx, actor) {
		return ReasonKeptOut, KeptOut(actor.IP)
	}
	return ReasonSignedOut, MsgSignedOut
}
