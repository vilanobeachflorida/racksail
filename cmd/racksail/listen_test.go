package main

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// The panel's port hangs up on an address that has all the connections it
// gets, and takes its next one once another is closed.
func TestThePortTakesSoManyConnections(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := guard(inner)
	// The server's own addresses get four times as many.
	ln.places = auth.NewPlaces(2, 100)
	srv := newHTTPServer("", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello")
	}), (*api.Server)(nil), slog.New(slog.DiscardHandler))
	go srv.Serve(ln)
	defer srv.Close()

	// ask says whether the panel answers on a connection.
	ask := func(conn net.Conn) bool {
		t.Helper()
		if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: panel.racksail.com\r\n\r\n"); err != nil {
			return false
		}
		answer := make([]byte, 15)
		_, err := io.ReadFull(conn, answer)
		return err == nil && string(answer) == "HTTP/1.1 200 OK"
	}
	dial := func() net.Conn {
		t.Helper()
		conn, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	var open []net.Conn
	for range 8 {
		conn := dial()
		defer conn.Close()
		if !ask(conn) {
			t.Fatalf("connection %d isn't answered", len(open)+1)
		}
		open = append(open, conn)
	}
	extra := dial()
	defer extra.Close()
	if ask(extra) {
		t.Error("the ninth connection is answered")
	}
	open[0].Close()
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn := dial()
		ok := ask(conn)
		conn.Close()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no connection is taken after one closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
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
