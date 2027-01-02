package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// Few of the requests strangers have at once may have a large body, or one
// that doesn't say how large it is.
func TestCrowd(t *testing.T) {
	c := newCrowd()
	large, small := 0, 0
	var all []guest
	for i := range 100 {
		ip := fmt.Sprintf("198.51.100.%d", i%50)
		if g, ok := c.enter(ip, []int64{-1, largeBody + 1}[i%2], func() {}); ok {
			large++
			all = append(all, g)
		}
		if g, ok := c.enter(ip, largeBody, func() {}); ok {
			small++
			all = append(all, g)
		}
	}
	if large != crowdLargeAll || small != 100 {
		t.Errorf("%d large ones and %d small ones are worked on at once", large, small)
	}
	for _, g := range all {
		g.leave()
	}
	if c.any.Taken() != 0 || c.large.Taken() != 0 {
		t.Errorf("once all are done, %d are counted, %d of them large", c.any.Taken(), c.large.Taken())
	}
}

// ofSize answers with as many bytes as the path says, and tells how sending
// them ended.
func ofSize(ended chan<- error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var size int
		_, _ = fmt.Sscanf(r.URL.Path, "/%d", &size)
		_, err := w.Write(make([]byte, size))
		if err == nil {
			err = http.NewResponseController(w).Flush()
		}
		ended <- err
	})
}

// served serves the panel over HTTP/1.1 or HTTP/2.
func served(t *testing.T, s *Server, version string) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.EnableHTTP2 = version == "HTTP/2.0"
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// takesNothing is a client of a server that takes nothing of an answer until
// it is read, as far as that is up to it.
func takesNothing(t *testing.T, srv *httptest.Server) *http.Client {
	t.Helper()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: 1}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

// Strangers who don't take their answers keep nobody else from theirs,
// however small they are: once there is no more room, the slowest has to go.
func TestSlowStrangersMakeRoom(t *testing.T) {
	for version, size := range map[string]int{
		// More than any buffer on the way holds, and over HTTP/2 what one
		// stream may send at first is up to the client.
		"HTTP/1.1": 64 << 20,
		"HTTP/2.0": 100,
	} {
		t.Run(version, func(t *testing.T) {
			ended := make(chan error, 100)
			s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: ofSize(ended)})
			s.patience.stranger = time.Hour
			s.crowd.any = auth.NewPlaces(4, 4)
			srv := served(t, s, version)
			slow := takesNothing(t, srv)
			for range 4 {
				resp, err := slow.Get(fmt.Sprintf("%s/%d", srv.URL, size))
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.Proto != version {
					t.Fatalf("the test asks over %s", resp.Proto)
				}
			}
			// They may still be on their way to being slow.
			status := 0
			for deadline := time.Now().Add(20 * time.Second); status != http.StatusOK && time.Now().Before(deadline); {
				resp, err := srv.Client().Get(srv.URL + "/100")
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if status = resp.StatusCode; status != http.StatusOK {
					time.Sleep(10 * time.Millisecond)
				} else if err != nil || len(body) != 100 {
					t.Errorf("the next one gets %d bytes, %v", len(body), err)
				}
			}
			if status != http.StatusOK {
				t.Fatalf("while four keep the panel waiting, the next one gets %d", status)
			}
			var cut, done int
			for range 2 {
				select {
				case err := <-ended:
					if err != nil {
						cut++
					} else {
						done++
					}
				case <-time.After(20 * time.Second):
				}
			}
			if cut != 1 || done != 1 || s.crowd.any.Taken() != 3 {
				t.Errorf("%d had to go, %d got their answer, and %d are left", cut, done, s.crowd.any.Taken())
			}
		})
	}
}

// Nor does a large body that doesn't come keep others from sending theirs.
func TestBodiesThatDontComeMakeRoom(t *testing.T) {
	got := make(chan error, 2)
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: readAll(got)})
	s.patience.stranger = time.Hour
	s.crowd.large = auth.NewPlaces(1, 1)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "POST /hook HTTP/1.1\r\nHost: panel\r\nContent-Length: 100000\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); s.crowd.large.Taken() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first one doesn't count")
		}
	}
	status := 0
	for deadline := time.Now().Add(20 * time.Second); status != http.StatusOK && time.Now().Before(deadline); {
		resp, err := http.Post(srv.URL+"/hook", "text/plain", strings.NewReader(strings.Repeat("x", 100000)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if status = resp.StatusCode; status != http.StatusOK {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if status != http.StatusOK {
		t.Fatalf("while one keeps the panel waiting, the next one gets %d", status)
	}
	if a, b := <-got, <-got; (a == nil) == (b == nil) {
		t.Errorf("their bodies are read with %v and %v", a, b)
	}
}

// Once a request has to go, nothing it does gets it more time.
func TestRequestsThatHaveToGo(t *testing.T) {
	for _, version := range []string{"HTTP/1.1", "HTTP/2.0"} {
		read, sent := make(chan error, 1), make(chan error, 1)
		ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = r.Body.Read(make([]byte, 1))
			w.(*statusRecorder).end()
			_, err := r.Body.Read(make([]byte, 1))
			read <- err
			_, _ = io.WriteString(w, "an answer")
			sent <- http.NewResponseController(w).Flush()
		})
		s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: ui})
		srv := served(t, s, version)
		body, more := io.Pipe()
		go func() { _, _ = more.Write([]byte("x")) }()
		go func() {
			if resp, err := srv.Client().Post(srv.URL, "text/plain", body); err == nil {
				resp.Body.Close()
			}
		}()
		for what, ended := range map[string]chan error{"read": read, "answered": sent} {
			select {
			case err := <-ended:
				if err == nil {
					t.Errorf("%s: a request that has to go is %s on", version, what)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("%s: a request that has to go is waited for", version)
			}
		}
		more.Close()
	}
}

// Everyone is a stranger to the panel's own files, which are the same for
// all. Who is signed in works on, however many strangers there are.
func TestSignedInBesidesACrowd(t *testing.T) {
	busy, done := make(chan struct{}), make(chan struct{})
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(busy)
		<-done
	})
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: ui})
	huma.Register(s.API(), huma.Operation{OperationID: "ask", Method: http.MethodGet, Path: "/api/v1/ask", Summary: "Ask"},
		func(context.Context, *struct{}) (*struct{}, error) { return nil, nil })
	s.crowd.any = auth.NewPlaces(1, 1)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	defer close(done)
	go func() {
		if resp, err := http.Get(srv.URL + "/"); err == nil {
			resp.Body.Close()
		}
	}()
	<-busy
	for _, tt := range []struct {
		path     string
		signedIn bool
		want     int
	}{
		{"/", true, http.StatusTooManyRequests},
		{"/api/v1/ask", false, http.StatusTooManyRequests},
		{"/api/v1/ask", true, http.StatusNoContent},
	} {
		req, err := http.NewRequest(http.MethodGet, srv.URL+tt.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tt.signedIn {
			req.Header.Set("X-Signed-In", "yes")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tt.want {
			t.Errorf("%s, signed in %v, answers %d, want %d", tt.path, tt.signedIn, resp.StatusCode, tt.want)
		}
	}
}

// The panel waits for nothing of those it refuses before it did anything for
// them: neither for the rest of a request, nor for long for them to take the
// answer. Nothing else bounds how many there are.
func TestRefusedOnesDontStay(t *testing.T) {
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: http.NotFoundHandler(),
		RateLimit: RateLimit{PerActor: 1, PerAddress: 1}})
	s.patience = patience{stranger: time.Hour, refused: 100 * time.Millisecond, pause: 100 * time.Millisecond, take: time.Hour}
	elsewhere := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: http.NotFoundHandler(),
		AllowFrom: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}})
	elsewhere.patience = s.patience
	full := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: http.NotFoundHandler()})
	full.patience = s.patience
	full.crowd.any = auth.NewPlaces(0, 0)
	for _, tt := range []struct {
		why    string
		s      *Server
		header string
		want   string
	}{
		{"an address that isn't let in", elsewhere, "", "403"},
		{"a page of another site", s, "Sec-Fetch-Site: cross-site\r\n", "403"},
		{"one too many", full, "", "429"},
		// Those the panel knows have the time a body usually has.
		{"more than someone may ask for", s, "X-Signed-In: yes\r\n", "429"},
	} {
		srv := httptest.NewServer(tt.s.Handler())
		answer := make([]byte, 12)
		for range 20 {
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
			if _, err := io.WriteString(conn, "POST /api/v1/ask HTTP/1.1\r\nHost: panel\r\n"+tt.header+"Content-Length: 10\r\n\r\nx"); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(conn, answer); err != nil {
				t.Fatalf("%s: no answer to a request that isn't all there: %v", tt.why, err)
			}
			if _, err := io.Copy(io.Discard, conn); err != nil {
				t.Errorf("%s: the connection stays: %v", tt.why, err)
			}
			conn.Close()
			if string(answer[9:]) == tt.want {
				break
			}
		}
		srv.Close()
		if string(answer[9:]) != tt.want {
			t.Errorf("%s: the answer is %q, want %s", tt.why, answer, tt.want)
		}
	}

	states := make(chan http.ConnState, 100)
	srv := httptest.NewUnstartedServer(elsewhere.Handler())
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) { states <- state }
	srv.StartTLS()
	defer srv.Close()
	resp, err := takesNothing(t, srv).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Proto != "HTTP/2.0" || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("%s %d", resp.Proto, resp.StatusCode)
	}
	// Once as the connection opens, once for the request, and once it ends.
	deadline := time.After(20 * time.Second)
	for active := 0; ; {
		select {
		case state := <-states:
			if state == http.StateActive {
				active++
			}
			if state == http.StateIdle && active == 2 {
				return
			}
		case <-deadline:
			t.Fatal("a refused request stays until its client takes the answer")
		}
	}
}

// A proxy may still read the body of a request it answered already.
func TestBodiesReadAfterTheAnswer(t *testing.T) {
	answered, read := make(chan struct{}), make(chan error, 1)
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		go func() {
			<-answered
			_, err := r.Body.Read(make([]byte, 1))
			read <- err
		}()
		_, _ = io.WriteString(w, "no more, thanks")
	})
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: ui})
	srv := served(t, s, "HTTP/2.0")
	body, more := io.Pipe()
	defer more.Close()
	resp, err := srv.Client().Post(srv.URL, "text/plain", body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(resp.Body); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	resp.Body.Close()
	time.Sleep(50 * time.Millisecond)
	close(answered)
	if err := <-read; err == nil {
		t.Error("the body of a request that is over is read on")
	}
}
