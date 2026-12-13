package vms

import (
	"bytes"
	"context"
	"encoding/binary"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func consoleURL(srvURL string, id store.ID, kind string) string {
	u := "ws" + strings.TrimPrefix(srvURL, "http") + "/api/v1/vms/machines/" + string(id) + "/console"
	if kind != "" {
		u += "?kind=" + kind
	}
	return u
}

// readUntil reads a console's frames until what it showed holds want.
func readUntil(t *testing.T, ws *websocket.Conn, want string) string {
	t.Helper()
	var got strings.Builder
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for !strings.Contains(got.String(), want) {
		typ, data, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for %q: %v; the console showed %q", want, err, got.String())
		}
		if typ != websocket.BinaryMessage {
			t.Fatalf("a %d frame", typ)
		}
		got.Write(data)
	}
	return got.String()
}

// A running machine's serial console is a WebSocket: what the guest shows
// arrives in binary frames and what is typed reaches it. Opening it is
// recorded once, a page of another site can't open it, and a stopped
// machine has none.
func TestSerialConsole(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	obj := te.create(t, debian("con"))
	srv := te.apiServer(t, te.Admin)
	ws, resp, err := websocket.DefaultDialer.Dial(consoleURL(srv.URL, obj.ID, ""), http.Header{"Origin": {srv.URL}})
	if err != nil {
		t.Fatalf("dial: %v %v", err, resp)
	}
	readUntil(t, ws, "con login: ")
	if err := ws.WriteJSON(terminalMessage{Type: "resize", Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteJSON(terminalMessage{Type: "input", Data: "root\r"}); err != nil {
		t.Fatal(err)
	}
	readUntil(t, ws, "root\r\nPassword: ")
	ws.Close()

	// A second connection a moment later is the same session.
	again, _, err := websocket.DefaultDialer.Dial(consoleURL(srv.URL, obj.ID, "serial"), nil)
	if err != nil {
		t.Fatal(err)
	}
	readUntil(t, again, "login: ")
	again.Close()
	eventually(t, "the console's audit record", func() bool {
		recs, _, err := te.Events.QueryAudit(ctx, events.Query{Subject: obj.ID, Types: []string{string(PermConsole)}})
		return err == nil && len(recs) > 0
	})
	recs, _, _ := te.Events.QueryAudit(ctx, events.Query{Subject: obj.ID, Types: []string{string(PermConsole)}})
	opened, _, _ := te.Events.QueryEvents(ctx, events.Query{Subject: obj.ID, Types: []string{string(EventConsoleOpened)}})
	if len(recs) != 1 || len(opened) != 1 || !strings.Contains(recs[0].Summary, "serial console of con") {
		t.Errorf("records = %+v, events = %+v", recs, opened)
	}

	if _, resp, err := websocket.DefaultDialer.Dial(consoleURL(srv.URL, obj.ID, ""), http.Header{"Origin": {"https://elsewhere.example"}}); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("a console opened from another site: %v %v", err, resp)
	}
	// Someone who can't see the machine is told it isn't there.
	if _, resp, err := websocket.DefaultDialer.Dial(consoleURL(te.apiServer(t, nobody()).URL, obj.ID, ""), nil); err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("a console opened without the permission: %v %v", err, resp)
	}

	te.action(t, obj.ID, "stop", StopInput{Force: true})
	stopped, _, err := websocket.DefaultDialer.Dial(consoleURL(srv.URL, obj.ID, ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stopped.Close()
	_ = stopped.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, err = stopped.ReadMessage()
	var closed *websocket.CloseError
	if !asClose(err, &closed) || closed.Code != websocket.CloseTryAgainLater || !strings.Contains(closed.Text, "isn't running") {
		t.Errorf("the console of a stopped machine: %v", err)
	}

	c := te.create(t, MachineSpec{Name: "box", Type: TypeContainer, OS: "linux", Source: Source{Type: "image", Image: "debian/13"}, CPUs: 1, MemoryMB: 512, Disks: []Disk{{Name: "root", SizeGB: 4}}, State: StateRunning})
	if _, resp, err := websocket.DefaultDialer.Dial(consoleURL(srv.URL, c.ID, "vga"), nil); err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Errorf("a container's screen: %v %v", err, resp)
	}
}

func asClose(err error, out **websocket.CloseError) bool {
	ce, ok := err.(*websocket.CloseError)
	if ok {
		*out = ce
	}
	return ok
}

// A virtual machine's screen speaks SPICE over the WebSocket: the link
// handshake of a channel, then the main channel's first message.
func TestScreenConsole(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	obj := te.create(t, debian("screen"))
	srv := te.apiServer(t, te.Admin)
	dialer := websocket.Dialer{Subprotocols: []string{"binary"}}
	ws, resp, err := dialer.Dial(consoleURL(srv.URL, obj.ID, "vga"), nil)
	if err != nil {
		t.Fatalf("dial: %v %v", err, resp)
	}
	defer ws.Close()
	if ws.Subprotocol() != "binary" {
		t.Errorf("subprotocol = %q", ws.Subprotocol())
	}
	le := binary.LittleEndian
	// The link message of the main channel: no session yet, channel 1, one
	// common capability word.
	var link bytes.Buffer
	binary.Write(&link, le, uint32(0))
	link.Write([]byte{1, 0})
	binary.Write(&link, le, [3]uint32{1, 0, 18})
	binary.Write(&link, le, uint32(1<<0|1<<1|1<<3))
	var msg bytes.Buffer
	binary.Write(&msg, le, [4]uint32{0x51444552, 2, 2, uint32(link.Len())})
	msg.Write(link.Bytes())
	if err := ws.WriteMessage(websocket.BinaryMessage, msg.Bytes()); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	need := func(n int) []byte {
		t.Helper()
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		for got.Len() < n {
			_, data, err := ws.ReadMessage()
			if err != nil {
				t.Fatalf("reading %d bytes: %v", n, err)
			}
			got.Write(data)
		}
		return got.Next(n)
	}
	head := need(16)
	if le.Uint32(head) != 0x51444552 || le.Uint32(head[4:]) != 2 {
		t.Fatalf("the reply's header = %x", head)
	}
	reply := need(int(le.Uint32(head[12:])))
	if le.Uint32(reply) != 0 || len(reply) < 4+162+12 {
		t.Fatalf("the link reply = %x", reply)
	}
	// SPICE authentication, with an empty ticket.
	auth := append(le.AppendUint32(nil, 1), make([]byte, 128)...)
	if err := ws.WriteMessage(websocket.BinaryMessage, auth); err != nil {
		t.Fatal(err)
	}
	if res := need(4); le.Uint32(res) != 0 {
		t.Fatalf("the link result = %x", res)
	}
	mini := need(6)
	if typ := le.Uint16(mini); typ != 103 {
		t.Errorf("the main channel's first message is %d, not its init", typ)
	}
}

// closesWith waits for a console to close with why.
func closesWith(t *testing.T, ws *websocket.Conn, why string) {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, _, err := ws.ReadMessage()
		if err == nil {
			continue
		}
		var closed *websocket.CloseError
		if !asClose(err, &closed) || closed.Code != websocket.CloseGoingAway || closed.Text != why {
			t.Errorf("the console closed with %v, want %q", err, why)
		}
		return
	}
}

// A console acts for whoever opened it, as a live stream does: once they
// couldn't open it again, as when they signed out or their grants changed,
// it closes and tells them why. It closes when the panel stops too, as the
// API's streams end then.
func TestConsolesFollowTheirSignIn(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	obj := te.create(t, debian("con"))

	// What api.Following returns ends with its request, which ends here as
	// the panel's sign-in check ends a stream.
	mux := http.NewServeMux()
	te.mod.RegisterAPI(humago.New(mux, httpapi.Config("test", "1.0.0")), te.Services)
	signedOut := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rctx, end := context.WithCancelCause(auth.WithActor(r.Context(), te.Admin))
		defer end(nil)
		go func() {
			select {
			case <-signedOut:
				end(api.ErrSignInEnded)
			case <-rctx.Done():
			}
		}()
		mux.ServeHTTP(w, r.WithContext(rctx))
	}))
	defer srv.Close()
	ws, resp, err := websocket.DefaultDialer.Dial(consoleURL(srv.URL, obj.ID, ""), nil)
	if err != nil {
		t.Fatalf("dial: %v %v", err, resp)
	}
	defer ws.Close()
	readUntil(t, ws, "con login: ")
	close(signedOut)
	closesWith(t, ws, signInEnded)

	panel := api.New(api.Options{Auth: auth.DevAuthenticator{}, Log: slog.New(slog.DiscardHandler)})
	te.mod.RegisterAPI(panel.API(), te.Services)
	served := httptest.NewServer(panel.Handler())
	defer served.Close()
	open, resp, err := websocket.DefaultDialer.Dial(consoleURL(served.URL, obj.ID, ""), nil)
	if err != nil {
		t.Fatalf("dial: %v %v", err, resp)
	}
	defer open.Close()
	readUntil(t, open, "login: ")
	panel.Close()
	closesWith(t, open, "The panel is stopping.")
}
