package api

import (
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
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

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
		if g, ok := c.enter(ip, []int64{-1, largeBody + 1}[i%2], func(bool) {}); ok {
			large++
			all = append(all, g)
		}
		if g, ok := c.enter(ip, largeBody, func(bool) {}); ok {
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

// port is a listener whose connections count, as those of the panel's do.
type port struct {
	net.Listener
	connections *auth.Connections
}

type counted struct {
	net.Conn
	at *auth.Connection
}

func (p port) Accept() (net.Conn, error) {
	conn, err := p.Listener.Accept()
	if err != nil {
		return nil, err
	}
	at, _ := p.connections.Open("192.0.2.1", func() { _ = conn.Close() })
	return counted{conn, at}, nil
}

// served serves the panel over HTTP/1.1 or HTTP/2.
func served(t *testing.T, s *Server, version string) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.Listener = port{srv.Listener, auth.NewConnections(auth.NewPlaces(100, 100), auth.NewPlaces(100, 100))}
	srv.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return auth.WithConnection(ctx, conn.(*tls.Conn).NetConn().(counted).at)
	}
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
			s.patience.stranger, s.patience.linger = time.Hour, map[string]time.Duration{"HTTP/1.1": time.Hour, "HTTP/2.0": 2 * time.Second}[version]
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
			status, begun := 0, time.Now()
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
			if version == "HTTP/2.0" {
				// The one that had to go is gone, and the others that came over
				// the same connection stay.
				time.Sleep(s.patience.linger + 200*time.Millisecond)
			} else if took := time.Since(begun); took > 4*time.Second {
				t.Errorf("the one that had to go took %v, as long as TLS waits at the end", took)
			}
			if cut != 1 || done != 1 || s.crowd.any.Taken() != 3 {
				t.Errorf("%d had to go, %d got their answer, and %d are left", cut, done, s.crowd.any.Taken())
			}
		})
	}
}

// A client that takes nothing of its connection, whichever of its requests
// that is for, doesn't even get to know that some had to go, and they would
// stay. The panel hangs up on it, which ends them all: after a while, or at
// once when many linger.
func TestStuckConnectionsAreHungUpOn(t *testing.T) {
	for places, linger := range map[int]time.Duration{4: 200 * time.Millisecond, 1: time.Hour} {
		t.Run(fmt.Sprintf("%d places", places), func(t *testing.T) { hungUpOn(t, places, linger) })
	}
}

func hungUpOn(t *testing.T, places int, linger time.Duration) {
	var running, written atomic.Int64
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		defer running.Add(-1)
		for part := make([]byte, 16<<10); ; {
			if _, err := w.Write(part); err != nil {
				return
			}
			written.Add(1)
		}
	})})
	s.patience.stranger, s.patience.linger = time.Hour, linger
	s.crowd.any = auth.NewPlaces(places, places)
	srv := served(t, s, "HTTP/2.0")
	conn, err := tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var block bytes.Buffer
	enc := hpack.NewEncoder(&block)
	ask := func(id uint32) error {
		block.Reset()
		for _, f := range [][2]string{{":method", "GET"}, {":scheme", "https"}, {":authority", "panel"}, {":path", "/"}} {
			_ = enc.WriteField(hpack.HeaderField{Name: f[0], Value: f[1]})
		}
		return http2.NewFramer(conn, nil).WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block.Bytes(), EndStream: true, EndHeaders: true})
	}
	fr := http2.NewFramer(conn, nil)
	_, err = io.WriteString(conn, http2.ClientPreface)
	if err = errors.Join(err, fr.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1<<31 - 1}), fr.WriteWindowUpdate(0, 1<<31-1-65535)); err != nil {
		t.Fatal(err)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d requests are there, and %d have a place", what, running.Load(), s.crowd.any.Taken())
			}
		}
	}
	for i := range places {
		if err := ask(uint32(2*i + 1)); err != nil {
			t.Fatal(err)
		}
	}
	until("at first", func() bool { return running.Load() == int64(places) })
	// Until its connection takes no more: one of them that had to go before
	// would hear of it, and leave the others where they are.
	for before := int64(-1); before != written.Load(); time.Sleep(500 * time.Millisecond) {
		before = written.Load()
	}
	// Then the next one has one of them go.
	until("one more", func() bool {
		resp, err := srv.Client().Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	until("after that", func() bool { return running.Load() == 0 })
}

// The answer of a stranger has its place until they took it, also when there
// is so little of it that it is only sent once all is said.
func TestAnswersOnTheirWayHaveAPlace(t *testing.T) {
	said := make(chan struct{})
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, 100))
		close(said)
	})})
	s.patience.stranger, s.patience.refused = time.Hour, time.Hour
	elsewhere := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: http.NotFoundHandler(),
		AllowFrom: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}})
	elsewhere.patience = s.patience
	for _, tt := range []struct {
		what   string
		s      *Server
		places *auth.Places
		status int
	}{
		{"an answer", s, s.crowd.any, http.StatusOK},
		{"a refusal", elsewhere, elsewhere.refused, http.StatusForbidden},
	} {
		srv := served(t, tt.s, "HTTP/2.0")
		resp, err := takesNothing(t, srv).Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		if tt.s == s {
			<-said
		}
		time.Sleep(100 * time.Millisecond)
		if n := tt.places.Taken(); n != 1 || resp.StatusCode != tt.status || resp.Proto != "HTTP/2.0" {
			t.Errorf("%s that isn't taken, %d over %s, has %d places", tt.what, resp.StatusCode, resp.Proto, n)
		}
		if _, err := io.ReadAll(resp.Body); err != nil {
			t.Errorf("%s: %v", tt.what, err)
		}
		resp.Body.Close()
		for deadline := time.Now().Add(20 * time.Second); tt.places.Taken() != 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s that was taken still has a place", tt.what)
			}
		}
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

// A large body that keeps coming isn't what the panel waits for, however long
// it takes, while there are some that don't come.
func TestBodiesThatComeStay(t *testing.T) {
	got := make(chan error, 3)
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: readAll(got)})
	s.patience.stranger = time.Hour
	s.crowd.large = auth.NewPlaces(2, 2)
	srv := httptest.NewServer(s.Handler())
	// It closes after the connections do, as it waits for their requests.
	t.Cleanup(srv.Close)
	post := func(body string) net.Conn {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
		if _, err := io.WriteString(conn, "POST /hook HTTP/1.1\r\nHost: panel\r\nContent-Length: 2000000\r\n\r\n"+body); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	taken := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); s.crowd.large.Taken() != n; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d large ones count, want %d", s.crowd.large.Taken(), n)
			}
		}
	}
	part := strings.Repeat("x", 50_000)
	coming := post(part)
	taken(1)
	post("")
	taken(2)
	for i := range 39 {
		time.Sleep(20 * time.Millisecond)
		if _, err := io.WriteString(coming, part); err != nil {
			t.Fatalf("one that keeps coming has to go after %d parts: %v", i+1, err)
		}
		if i == 20 {
			post("")
		}
	}
	answer := make([]byte, 12)
	if _, err := io.ReadFull(coming, answer); err != nil || string(answer[9:]) != "200" {
		t.Errorf("one that kept coming answers %q: %v", answer, err)
	}
	if a, b := <-got, <-got; a == nil || b != nil {
		t.Errorf("the first to end is read with %v, the next with %v", a, b)
	}

	begun := time.Now()
	for _, tt := range []struct {
		got         int64
		after, want time.Duration
	}{
		{0, 10 * time.Second, 0},
		{steadyBody, 10 * time.Second, time.Second},
		{steadyBody * 9 / 2, 10 * time.Second, 4500 * time.Millisecond},
		{steadyBody * 20, 10 * time.Second, 10 * time.Second},
		{1 << 50, time.Hour, time.Hour},
	} {
		b := timedBody{begun: begun, got: tt.got}
		if since := b.since(begun.Add(tt.after)).Sub(begun); since != tt.want {
			t.Errorf("%v after it began, with %d bytes there, a body is waited for since %v, want %v", tt.after, tt.got, since, tt.want)
		}
	}
}

// Once a request has to go, nothing it does gets it more time.
func TestRequestsThatHaveToGo(t *testing.T) {
	for _, version := range []string{"HTTP/1.1", "HTTP/2.0"} {
		read, sent := make(chan error, 1), make(chan error, 1)
		ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = r.Body.Read(make([]byte, 1))
			w.(*statusRecorder).end(false)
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

// Who is signed in works on, however many strangers there are: with what the
// panel does for them, and with its own files, for which they have places as
// well, though others than strangers.
func TestSignedInBesidesACrowd(t *testing.T) {
	busy, done := make(chan struct{}, 2), make(chan struct{})
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/busy" {
			busy <- struct{}{}
			<-done
		}
	})
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: ui})
	huma.Register(s.API(), huma.Operation{OperationID: "ask", Method: http.MethodGet, Path: "/api/v1/ask", Summary: "Ask"},
		func(context.Context, *struct{}) (*struct{}, error) { return nil, nil })
	s.crowd.any, s.people.any = auth.NewPlaces(1, 1), auth.NewPlaces(1, 1)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	defer close(done)
	ask := func(path string, signedIn bool) int {
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Error(err)
			return 0
		}
		if signedIn {
			req.Header.Set("X-Signed-In", "yes")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, tt := range []struct {
		busy                                bool
		file, strangersFile, ask, strangers int
	}{
		{false, http.StatusOK, http.StatusTooManyRequests, http.StatusNoContent, http.StatusTooManyRequests},
		{true, http.StatusTooManyRequests, http.StatusTooManyRequests, http.StatusNoContent, http.StatusTooManyRequests},
	} {
		// The panel is busy for a stranger, and then for somebody it knows
		// as well.
		go ask("/busy", tt.busy)
		select {
		case <-busy:
		case <-time.After(20 * time.Second):
			t.Fatalf("the panel doesn't work for somebody it knows %v", tt.busy)
		}
		if got := [...]int{ask("/", true), ask("/", false), ask("/api/v1/ask", true), ask("/api/v1/ask", false)}; got != [...]int{tt.file, tt.strangersFile, tt.ask, tt.strangers} {
			t.Errorf("busy for somebody it knows %v: the panel answers %v, want %v", tt.busy, got, tt)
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

	// When too many are on their way out already, it hangs up, unless it is
	// the edge that asks, which takes its answers.
	elsewhere.refused = auth.NewPlaces(0, 0)
	direct := served(t, elsewhere, "HTTP/2.0")
	if resp, err := direct.Client().Get(direct.URL); err == nil {
		resp.Body.Close()
		t.Errorf("one refusal too many answers %d", resp.StatusCode)
	}
	edge := httptest.NewServer(elsewhere.Handler())
	defer edge.Close()
	if resp, err := http.Get(edge.URL); err != nil {
		t.Errorf("one refusal too many to the edge: %v", err)
	} else if resp.Body.Close(); resp.StatusCode != http.StatusForbidden {
		t.Errorf("one refusal too many to the edge answers %d", resp.StatusCode)
	}
	elsewhere.refused = auth.NewPlaces(10, 10)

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
