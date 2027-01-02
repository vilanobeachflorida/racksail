package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// headerAuth signs in the requests that say so in a header.
type headerAuth struct{}

func (headerAuth) Authenticate(_ context.Context, r *http.Request) (*auth.Actor, error) {
	if r.Header.Get("X-Signed-In") == "" {
		return nil, nil
	}
	return &auth.Actor{Type: auth.ActorUser, ID: "user_ann", Name: "ann"}, nil
}

// readAll is a route that isn't an operation, and reads all it is sent.
func readAll(got chan<- error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		got <- err
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
	})
}

// Whatever answers a request, someone who isn't signed in sends no more than
// the panel needs of them.
func TestStrangersSendOnlySoMuch(t *testing.T) {
	got := make(chan error, 1)
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: readAll(got)})
	s.mux.Handle("/api/v1/anything", readAll(got))
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	post := func(path string, signedIn bool, size int) error {
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(strings.Repeat("x", size)))
		if err != nil {
			t.Fatal(err)
		}
		if signedIn {
			req.Header.Set("X-Signed-In", "yes")
		}
		// The answer may not reach a client that is still sending.
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
		return <-got
	}
	for _, tt := range []struct {
		who, path string
		signedIn  bool
		size      int
		ok        bool
	}{
		{"a stranger's request larger than any", "/anything", false, strangerBody + 1, false},
		{"a webhook's largest", "/api/v1/anything", false, 4 << 20, true},
		{"someone's who is signed in", "/api/v1/anything", true, strangerBody + 1, true},
		// The panel's files take nothing from anybody.
		{"theirs for one of the panel's files", "/anything", true, strangerBody + 1, false},
	} {
		err := post(tt.path, tt.signedIn, tt.size)
		var tooLarge *http.MaxBytesError
		if (err == nil) != tt.ok || err != nil && !errors.As(err, &tooLarge) {
			t.Errorf("%s: %v", tt.who, err)
		}
	}
}

// slowly sends a request whose body comes in parts, each a while after the
// last, and returns the answer's status, or 0 when the panel hung up.
func slowly(t *testing.T, addr, path, header string, parts int, every time.Duration) int {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(conn, "PUT "+path+" HTTP/1.1\r\nHost: panel\r\n"+header+"Content-Type: application/octet-stream\r\nContent-Length: "+itoa(parts)+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	for range parts {
		time.Sleep(every)
		if _, err := conn.Write([]byte("x")); err != nil {
			break
		}
	}
	answer := make([]byte, 12)
	if _, err := io.ReadFull(conn, answer); err != nil {
		return 0
	}
	var status int
	for _, c := range answer[9:] {
		status = status*10 + int(c-'0')
	}
	return status
}

func itoa(n int) string {
	b := []byte{}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// An upload takes as long as the connection it comes over needs, and the
// panel waits for it for as long as it keeps coming. It waits for strangers
// only so long, however steadily they send.
func TestBodiesKeepComing(t *testing.T) {
	type upload struct{ RawBody []byte }
	type out struct{ Body struct{ Size int } }
	var cancelled atomic.Bool
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler)})
	s.patience = patience{stranger: 300 * time.Millisecond, pause: 300 * time.Millisecond, take: time.Minute}
	// The operation works on for longer than the panel waits for a part,
	// which mustn't look to it as if the client had gone.
	work := func(ctx context.Context, in *upload) (*out, error) {
		select {
		case <-ctx.Done():
			cancelled.Store(true)
		case <-time.After(500 * time.Millisecond):
		}
		o := &out{}
		o.Body.Size = len(in.RawBody)
		return o, nil
	}
	huma.Register(s.API(), huma.Operation{OperationID: "upload", Method: http.MethodPut, Path: "/api/v1/upload", Summary: "Upload", Security: Protected, BodyReadTimeout: 400 * time.Millisecond}, work)
	huma.Register(s.API(), huma.Operation{OperationID: "post", Method: http.MethodPut, Path: "/api/v1/post", Summary: "Post", BodyReadTimeout: time.Minute}, work)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	const signedIn = "X-Signed-In: yes\r\n"
	if got := slowly(t, addr, "/api/v1/upload", signedIn, 12, 80*time.Millisecond); got != http.StatusOK || cancelled.Load() {
		t.Errorf("an upload that takes a while answers %d, and its request ended early: %v", got, cancelled.Load())
	}
	if got := slowly(t, addr, "/api/v1/upload", signedIn, 2, 600*time.Millisecond); got == http.StatusOK {
		t.Error("an upload that stops coming is waited for")
	}
	if got := slowly(t, addr, "/api/v1/post", "", 2, 20*time.Millisecond); got != http.StatusOK || cancelled.Load() {
		t.Errorf("a stranger's request answers %d, and ended early: %v", got, cancelled.Load())
	}
	if got := slowly(t, addr, "/api/v1/post", "", 12, 80*time.Millisecond); got == http.StatusOK {
		t.Error("the panel waits for a stranger for as long as they send")
	}
}

// A body nothing reads doesn't keep its connection either.
func TestBodiesNobodyReads(t *testing.T) {
	s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: http.NotFoundHandler()})
	s.patience = patience{stranger: 200 * time.Millisecond, pause: 200 * time.Millisecond, take: time.Minute}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "POST /nothing HTTP/1.1\r\nHost: panel\r\nContent-Length: 10\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, conn); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Error("the panel keeps the connection of a request whose body never comes")
	}
}

// Someone who asks for a file and doesn't take it gives up on it, over HTTP/1
// as over HTTP/2, while an event stream that has nothing to say for a while
// goes on.
func TestAnswersAreTaken(t *testing.T) {
	ended := make(chan error, 1)
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/quiet" {
			rc := http.NewResponseController(w)
			_, err := io.WriteString(w, "one ")
			if err == nil {
				err = rc.Flush()
			}
			time.Sleep(500 * time.Millisecond)
			if err == nil {
				_, err = io.WriteString(w, "two")
			}
			ended <- err
			return
		}
		// More than any buffer on the way holds.
		_, err := w.Write(make([]byte, 64<<20))
		ended <- err
	})
	for _, version := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(version, func(t *testing.T) {
			s := New(Options{Auth: headerAuth{}, Log: slog.New(slog.DiscardHandler), UI: ui})
			s.patience = patience{stranger: 200 * time.Millisecond, pause: 200 * time.Millisecond, take: 200 * time.Millisecond}
			srv := httptest.NewUnstartedServer(s.Handler())
			srv.EnableHTTP2 = version == "HTTP/2.0"
			srv.StartTLS()
			defer srv.Close()
			for _, signedIn := range []bool{false, true} {
				get := func(path string) *http.Response {
					req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
					if err != nil {
						t.Fatal(err)
					}
					if signedIn {
						req.Header.Set("X-Signed-In", "yes")
					}
					resp, err := srv.Client().Do(req)
					if err != nil {
						t.Fatal(err)
					}
					if resp.Proto != version {
						t.Fatalf("the test asks over %s", resp.Proto)
					}
					return resp
				}
				resp := get("/large")
				select {
				case err := <-ended:
					if err == nil {
						t.Errorf("signed in %v: a file nobody takes is sent", signedIn)
					}
				case <-time.After(10 * time.Second):
					t.Errorf("signed in %v: the panel waits for a client that takes nothing", signedIn)
				}
				resp.Body.Close()
				resp = get("/quiet")
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if werr := <-ended; werr != nil || err != nil || string(body) != "one two" {
					t.Errorf("signed in %v: a stream that is quiet for a while gets to %q: %v, %v", signedIn, body, err, werr)
				}
			}
		})
	}
}
