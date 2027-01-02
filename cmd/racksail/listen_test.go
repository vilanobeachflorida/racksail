package main

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// The panel's port holds so many connections. Once there are as many, the one
// that was quiet for the longest makes room for the next, and none the panel
// answers a request on does.
func TestThePortMakesRoom(t *testing.T) {
	for _, version := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(version, func(t *testing.T) {
			inner, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ln := guard(inner)
			// The server's own addresses get four times as many.
			ln.places = auth.NewPlaces(2, 100)
			const room = 8
			waiting, answer := make(chan struct{}, room), make(chan struct{})
			done := sync.OnceFunc(func() { close(answer) })
			srv := &httptest.Server{Listener: ln, EnableHTTP2: version == "HTTP/2.0", Config: newHTTPServer("",
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/wait" {
						waiting <- struct{}{}
						<-answer
					}
					_, _ = io.WriteString(w, r.Proto)
				}), (*api.Server)(nil), slog.New(slog.DiscardHandler))}
			srv.StartTLS()
			defer srv.Close()
			defer done()

			// Each client has a connection of its own. ask says whether it is
			// still the one the client had.
			client := func() *http.Client {
				tr := srv.Client().Transport.(*http.Transport).Clone()
				t.Cleanup(tr.CloseIdleConnections)
				return &http.Client{Transport: tr}
			}
			ask := func(c *http.Client, path string) (kept bool, err error) {
				ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
					GotConn: func(info httptrace.GotConnInfo) { kept = info.Reused },
				})
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
				if err != nil {
					return false, err
				}
				resp, err := c.Do(req)
				if err != nil {
					return false, err
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err == nil && string(body) != version {
					err = fmt.Errorf("the answer is %q", body)
				}
				return kept, err
			}
			var clients []*http.Client
			for i := range room {
				clients = append(clients, client())
				if _, err := ask(clients[i], "/"); err != nil {
					t.Fatalf("connection %d isn't answered: %v", i+1, err)
				}
			}
			next := client()
			if _, err := ask(next, "/"); err != nil {
				t.Fatalf("the next connection isn't answered: %v", err)
			}
			for i, c := range append(slices.Clone(clients[1:]), next, clients[0]) {
				if kept, err := ask(c, "/"); err != nil || kept != (i < room) {
					t.Errorf("connection %d of %d is kept: %v, %v", i+2, room+1, kept, err)
				}
			}

			answers := make(chan error, room)
			for _, c := range clients {
				go func() {
					_, err := ask(c, "/wait")
					answers <- err
				}()
			}
			for range room {
				select {
				case <-waiting:
				case err := <-answers:
					t.Fatalf("one has to go while it asks: %v", err)
				}
			}
			if _, err := ask(client(), "/"); err == nil {
				t.Error("there is room for another while the panel answers all it has")
			}
			done()
			for range room {
				if err := <-answers; err != nil {
					t.Errorf("one had to go before its answer: %v", err)
				}
			}
			if _, err := ask(client(), "/"); err != nil {
				t.Errorf("once all are answered, the next one isn't: %v", err)
			}
		})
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
