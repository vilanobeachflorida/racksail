package api

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// lockedBuffer collects log lines written from the server's goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A request whose client went away, so its handler fails with the end of
// its context, is recorded as the client's cancel, 499, and nothing logs it
// as the server's failure.
func TestARequestWhoseClientWentAwayIsNoFailure(t *testing.T) {
	var access, defaults lockedBuffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&defaults, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	reg := modules.NewRegistry()
	if err := reg.Add(newOpsModule(t, "gone", func(a huma.API, svc *modules.Services) {
		op := huma.Operation{OperationID: "listGoneThings", Method: http.MethodGet, Path: Prefix + "/gone/things",
			Summary: "List things", Description: "Lists things while the client waits.", Security: Protected}
		Describe(&op, Info{Risk: store.RiskRead})
		huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}), nil); err != nil {
		t.Fatal(err)
	}
	admin := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "admin", Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	srv := New(Options{Modules: reg, Auth: fixedActor{admin}, Services: &modules.Services{Kinds: store.NewKindRegistry()},
		Log: slog.New(slog.NewTextHandler(&access, nil))})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, Prefix+"/gone/things", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if !strings.Contains(access.String(), "status=499") {
		t.Errorf("the access log = %s, want status 499", access.String())
	}
	for _, logged := range []string{access.String(), defaults.String()} {
		if strings.Contains(logged, "request failed") || strings.Contains(logged, "level=ERROR") {
			t.Errorf("a client going away was logged as a failure: %s", logged)
		}
	}
}

// fixedActor signs every request in as one actor.
type fixedActor struct{ actor *auth.Actor }

func (f fixedActor) Authenticate(ctx context.Context, r *http.Request) (*auth.Actor, error) {
	return f.actor, nil
}

// countingWriter counts the status lines a response writer is asked for.
type countingWriter struct {
	*httptest.ResponseRecorder
	headers int
}

func (c *countingWriter) WriteHeader(code int) {
	c.headers++
	c.ResponseRecorder.WriteHeader(code)
}

// Once an answer has started, a later status, as Huma sets 499 when the
// client goes away while the body is written, only reaches the access log,
// never the writer, which would complain of a superfluous status.
func TestTheStatusLineGoesOutOnce(t *testing.T) {
	w := &countingWriter{ResponseRecorder: httptest.NewRecorder()}
	rec := &statusRecorder{ResponseWriter: w}
	rec.WriteHeader(http.StatusOK)
	rec.Write([]byte("{"))
	rec.WriteHeader(499)
	if w.headers != 1 || w.Code != http.StatusOK || rec.status != 499 {
		t.Errorf("headers written = %d, code %d, recorded %d; want 200 once, and 499 recorded", w.headers, w.Code, rec.status)
	}
	w = &countingWriter{ResponseRecorder: httptest.NewRecorder()}
	rec = &statusRecorder{ResponseWriter: w}
	rec.Write([]byte("{}"))
	rec.WriteHeader(http.StatusInternalServerError)
	if w.headers != 0 || rec.status != http.StatusInternalServerError {
		t.Errorf("a status after the body = %d headers, recorded %d", w.headers, rec.status)
	}
}
