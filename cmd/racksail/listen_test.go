package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// byHeader signs in whoever says who they are.
type byHeader struct{}

func (byHeader) Authenticate(_ context.Context, r *http.Request) (*auth.Actor, error) {
	if who := r.Header.Get("X-Signed-In"); who != "" {
		return &auth.Actor{Type: auth.ActorUser, ID: "user_ann", Name: who}, nil
	}
	return nil, nil
}

// onPort serves the panel at a port of its own, with these files and with
// room for so many connections, a quarter of which one address may have. The
// server's own addresses get four times as many as any other.
func onPort(t *testing.T, version string, room int, files http.Handler, change func(*http.Server)) *httptest.Server {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := guard(inner)
	ln.connections = auth.NewConnections(auth.NewPlaces(room/4, room), auth.NewPlaces(room/4, room))
	log := slog.New(slog.DiscardHandler)
	panel := api.New(api.Options{Auth: byHeader{}, Log: log, UI: files})
	srv := &httptest.Server{Listener: ln, EnableHTTP2: version == "HTTP/2.0", Config: newHTTPServer("", panel.Handler(), panel, log)}
	if change != nil {
		change(srv.Config)
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// asks are clients with a connection of their own each.
type asks struct {
	t   *testing.T
	srv *httptest.Server
}

func (a asks) client() *http.Client {
	tr := a.srv.Client().Transport.(*http.Transport).Clone()
	a.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

// ask has one of them ask for a file, as somebody or as a stranger, and says
// whether its connection is still the one it had.
func (a asks) ask(c *http.Client, who, path string) (kept bool, err error) {
	ctx := httptrace.WithClientTrace(a.t.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { kept = info.Reused },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.srv.URL+path, nil)
	if err != nil {
		return false, err
	}
	if who != "" {
		req.Header.Set("X-Signed-In", who)
	}
	resp, err := c.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if version := map[bool]string{true: "HTTP/2.0", false: "HTTP/1.1"}[a.srv.EnableHTTP2]; err == nil && string(body) != version {
		err = fmt.Errorf("the answer is %q", body)
	}
	return kept, err
}

// The panel's port holds so many connections. Once there are as many, the one
// that was quiet for the longest makes room for the next, and none the panel
// answers a request on does.
func TestThePortMakesRoom(t *testing.T) {
	for _, version := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(version, func(t *testing.T) {
			const room = 8
			waiting, answer := make(chan struct{}, room), make(chan struct{})
			done := sync.OnceFunc(func() { close(answer) })
			srv := onPort(t, version, room, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/wait" {
					waiting <- struct{}{}
					<-answer
				}
				_, _ = io.WriteString(w, r.Proto)
			}), nil)
			t.Cleanup(done)
			a := asks{t, srv}
			var clients []*http.Client
			for i := range room {
				clients = append(clients, a.client())
				if _, err := a.ask(clients[i], "", "/"); err != nil {
					t.Fatalf("connection %d isn't answered: %v", i+1, err)
				}
			}
			next := a.client()
			if _, err := a.ask(next, "", "/"); err != nil {
				t.Fatalf("the next connection isn't answered: %v", err)
			}
			for i, c := range append(slices.Clone(clients[1:]), next, clients[0]) {
				if kept, err := a.ask(c, "", "/"); err != nil || kept != (i < room) {
					t.Errorf("connection %d of %d is kept: %v, %v", i+2, room+1, kept, err)
				}
			}

			// Whoever signs in leaves theirs to the next stranger.
			ann := a.client()
			if _, err := a.ask(ann, "ann", "/"); err != nil {
				t.Fatalf("somebody who signs in isn't answered: %v", err)
			}
			// The second and the third have lost their connections by now, so
			// they ask last, and each asks once the panel has the request
			// before: one that was still quiet would have to go for the next,
			// with its own request on the way.
			answers := make(chan error, room)
			for _, c := range append(slices.Clone(clients[3:]), clients[:3]...) {
				go func() {
					_, err := a.ask(c, "", "/wait")
					answers <- err
				}()
				select {
				case <-waiting:
				case err := <-answers:
					t.Fatalf("one has to go while it asks: %v", err)
				}
			}
			if _, err := a.ask(a.client(), "", "/"); err == nil {
				t.Error("there is room for another while the panel answers all it has")
			}
			if kept, err := a.ask(ann, "ann", "/"); err != nil || !kept {
				t.Errorf("somebody who is signed in, while strangers have all the places: kept %v, %v", kept, err)
			}
			done()
			for range room {
				if err := <-answers; err != nil {
					t.Errorf("one had to go before its answer: %v", err)
				}
			}
			if _, err := a.ask(a.client(), "", "/"); err != nil {
				t.Errorf("once all are answered, the next one isn't: %v", err)
			}
		})
	}
}

// stubborn opens a connection to a server and sends it a request, over
// HTTP/1.1 as it is written and over HTTP/2 with these headers. It takes no
// more of the answer than its status, and waits for that unless it is 0.
func stubborn(t *testing.T, srv *httptest.Server, request string, headers [][2]string, status int) *tls.Conn {
	t.Helper()
	proto := map[bool]string{true: "h2", false: "http/1.1"}[srv.EnableHTTP2]
	conn, err := tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{proto}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	got := 0
	if !srv.EnableHTTP2 {
		_, err = io.WriteString(conn, request)
		if err == nil && status != 0 {
			var resp *http.Response
			if resp, err = http.ReadResponse(bufio.NewReader(iotest.OneByteReader(conn)), nil); err == nil {
				got = resp.StatusCode
			}
		}
	} else {
		var block bytes.Buffer
		enc := hpack.NewEncoder(&block)
		for _, f := range append([][2]string{{":method", "GET"}, {":scheme", "https"}, {":authority", "panel"}, {":path", "/"}}, headers...) {
			_ = enc.WriteField(hpack.HeaderField{Name: f[0], Value: f[1]})
		}
		fr := http2.NewFramer(conn, conn)
		fr.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
		_, err = io.WriteString(conn, http2.ClientPreface)
		err = errors.Join(err, fr.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: 0}),
			fr.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: block.Bytes(), EndStream: true, EndHeaders: true}))
		for err == nil && got == 0 {
			var f http2.Frame
			if f, err = fr.ReadFrame(); err == nil {
				if h, ok := f.(*http2.MetaHeadersFrame); ok {
					got, err = strconv.Atoi(h.PseudoValue("status"))
				}
			}
		}
	}
	if err != nil || got != status {
		t.Fatalf("a request like this answers %d: %v", got, err)
	}
	return conn
}

// A client that leaves the panel waiting in the middle of a request holds its
// connection no longer than one that asks for nothing, and nor does one whose
// request the HTTP server answers by itself.
func TestStubbornClientsMakeRoom(t *testing.T) {
	files := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, r.Proto)
	})
	unexpected := "POST / HTTP/1.1\r\nHost: panel\r\nExpect: anything\r\nContent-Length: 10\r\n\r\n"
	for name, tt := range map[string]struct {
		http2   bool
		request string
		headers [][2]string
		status  int
	}{
		"who don't send the rest":             {request: "POST / HTTP/1.1\r\nHost: panel\r\nContent-Length: 10\r\n\r\n"},
		"who don't take the answer":           {http2: true, status: http.StatusOK},
		"who expect what nobody knows":        {request: unexpected, status: http.StatusExpectationFailed},
		"who ask about the server itself":     {request: "OPTIONS * HTTP/1.1\r\nHost: panel\r\nContent-Length: 10\r\n\r\n", status: http.StatusBadRequest},
		"who send headers nobody may":         {http2: true, headers: [][2]string{{"connection", "close"}}, status: http.StatusBadRequest},
		"who send more headers than they may": {http2: true, headers: slices.Repeat([][2]string{{"cookie", strings.Repeat("a", 4000)}}, 10), status: http.StatusRequestHeaderFieldsTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			version := map[bool]string{true: "HTTP/2.0", false: "HTTP/1.1"}[tt.http2]
			srv := onPort(t, version, 4, files, nil)
			for range 4 {
				stubborn(t, srv, tt.request, tt.headers, tt.status)
			}
			// They may still be on their way to being slow.
			a := asks{t, srv}
			var err error
			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				if _, err = a.ask(a.client(), "", "/"); err == nil {
					return
				}
			}
			t.Errorf("there is no room for anybody else: %v", err)
		})
	}

	short := func(srv *http.Server) {
		if srv.ReadTimeout <= 0 || srv.WriteTimeout <= 0 {
			t.Errorf("the HTTP server waits for as long as %v and %v", srv.ReadTimeout, srv.WriteTimeout)
		}
		srv.ReadTimeout, srv.WriteTimeout = 100*time.Millisecond, 100*time.Millisecond
	}
	t.Run("and have to go over HTTP/1.1", func(t *testing.T) {
		conn := stubborn(t, onPort(t, "HTTP/1.1", 4, files, short), unexpected, nil, http.StatusExpectationFailed)
		if _, err := io.ReadAll(conn); err != nil {
			t.Errorf("the server doesn't hang up: %v", err)
		}
	})
	t.Run("and have to go over HTTP/2", func(t *testing.T) {
		conn := stubborn(t, onPort(t, "HTTP/2.0", 4, files, short), "", [][2]string{{"connection", "close"}}, http.StatusBadRequest)
		for fr := http2.NewFramer(conn, conn); ; {
			f, err := fr.ReadFrame()
			if err != nil {
				t.Fatalf("the server doesn't end the request: %v", err)
			}
			if f.Header().Type == http2.FrameRSTStream {
				return
			}
		}
	})
	// Those that do get there have the time the panel gives them.
	for _, version := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run("and none of that holds for the panel over "+version, func(t *testing.T) {
			srv := onPort(t, version, 4, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				time.Sleep(300 * time.Millisecond)
				if err != nil || r.Context().Err() != nil || len(body) != int(r.ContentLength) {
					t.Errorf("the panel reads %d bytes: %v, %v", len(body), err, r.Context().Err())
				}
				_, _ = io.WriteString(w, r.Proto)
			}), short)
			if _, err := (asks{t, srv}).ask(srv.Client(), "", "/"); err != nil {
				t.Errorf("an answer that takes its time: %v", err)
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/", &slowly{parts: 5, each: 60 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			req.ContentLength = 5
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatalf("a body that takes its time: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("a body that takes its time answers %d", resp.StatusCode)
			}
		})
	}
}

// What took a connection over, as a terminal does, keeps it until it is done.
func TestConnectionsTakenOverStay(t *testing.T) {
	taken := make(chan net.Conn, 1)
	srv := onPort(t, "HTTP/1.1", 4, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/terminal" {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
			}
			taken <- conn
			return
		}
		_, _ = io.WriteString(w, r.Proto)
	}), nil)
	client := stubborn(t, srv, "GET /terminal HTTP/1.1\r\nHost: panel\r\n\r\n", nil, 0)
	conn := <-taken
	defer conn.Close()
	a := asks{t, srv}
	for range 8 {
		if _, err := a.ask(a.client(), "", "/"); err != nil {
			t.Fatal(err)
		}
	}
	got := make([]byte, 5)
	_, err := io.WriteString(conn, "hello")
	if err == nil {
		_, err = io.ReadFull(client, got)
	}
	if err != nil || string(got) != "hello" {
		t.Errorf("after eight others the terminal says %q: %v", got, err)
	}
}

// slowly is a body of so many bytes, each of which takes a while to come.
type slowly struct {
	parts int
	each  time.Duration
}

func (s *slowly) Read(p []byte) (int, error) {
	if s.parts == 0 {
		return 0, io.EOF
	}
	time.Sleep(s.each)
	s.parts--
	p[0] = 'a'
	return 1, nil
}

// A request whose headers go on and on is refused before they are all read.
func TestHeadersHaveAnEnd(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newHTTPServer("", http.NotFoundHandler(), (*api.Server)(nil), slog.New(slog.DiscardHandler))
	go srv.Serve(guard(ln))
	defer srv.Close()
	for _, tt := range []struct{ length, status int }{
		{16 << 10, http.StatusNotFound},
		{64 << 10, http.StatusRequestHeaderFieldsTooLarge},
	} {
		req, err := http.NewRequest(http.MethodGet, "http://"+ln.Addr().String()+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", "a="+strings.Repeat("b", tt.length))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tt.status {
			t.Errorf("%d bytes of cookies answer %d", tt.length, resp.StatusCode)
		}
	}
}
