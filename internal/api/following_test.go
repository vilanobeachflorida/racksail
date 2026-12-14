package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// A stream a module serves itself ends when the server closes, as the
// API's own streams do, so shutting down isn't held up by it.
func TestFollowingEndsWhenTheServerCloses(t *testing.T) {
	s := New(Options{Auth: auth.DevAuthenticator{}, Log: slog.New(slog.DiscardHandler)})
	ended := make(chan struct{})
	var cause error
	huma.Register(s.API(), huma.Operation{OperationID: "followSomething", Method: http.MethodGet, Path: Prefix + "/test/follow",
		Summary: "Follow something", Description: "Waits until the stream ends."}, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			ctx, stop := Following(hc.Context())
			defer stop()
			hc.SetStatus(http.StatusOK)
			<-ctx.Done()
			cause = context.Cause(ctx)
			close(ended)
		}}, nil
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, Prefix+"/test/follow", nil))
	}()
	select {
	case <-ended:
		t.Fatal("the stream ended before the server closed")
	case <-time.After(50 * time.Millisecond):
	}
	s.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived the server")
	}
	<-done
	// Nobody's sign-in ended.
	if errors.Is(cause, ErrSignInEnded) {
		t.Errorf("the stream ended with %v", cause)
	}

	// Outside a request of the server, it ends with its own context.
	parent, cancel := context.WithCancel(context.Background())
	ctx, stop := Following(parent)
	defer stop()
	cancel()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("the context outlived its parent")
	}
}

// What follows the sign-in of whoever opened it by itself, as a terminal
// does, learns when the server serving its request closes, so it can say
// the panel is stopping.
func TestClosingSaysWhenTheServerCloses(t *testing.T) {
	s := New(Options{Auth: auth.DevAuthenticator{}, Log: slog.New(slog.DiscardHandler)})
	closing := make(chan (<-chan struct{}), 1)
	huma.Register(s.API(), huma.Operation{OperationID: "watchClosing", Method: http.MethodGet, Path: Prefix + "/test/closing",
		Summary: "Watch the server close", Description: "Hands over the channel that says the server closes."}, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		closing <- Closing(ctx)
		return nil, nil
	})
	s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, Prefix+"/test/closing", nil))
	ch := <-closing
	if ch == nil {
		t.Fatal("a request of the server can't tell when it closes")
	}
	select {
	case <-ch:
		t.Fatal("the server said it closed before it did")
	case <-time.After(50 * time.Millisecond):
	}
	s.Close()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the server wasn't said")
	}
	// Outside a request of the server, it never says so.
	if Closing(context.Background()) != nil {
		t.Error("a context outside the server's requests can tell when it closes")
	}
}
