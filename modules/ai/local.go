package ai

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// localHTTP is the client of the local model service, which listens on
// its socket: the first question starts it, and it may take a while to
// load the model before it answers.
func localHTTP() *http.Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", llamaSocket)
		},
		ResponseHeaderTimeout: localTimeout,
		MaxIdleConns:          2,
	}
	return &http.Client{Transport: tr}
}

// localChatter is the local model service's client. llama.cpp answers
// that it is loading the model, as at the first question after it was
// started, so the question waits as long as the service may take to
// start, asking again every wait. A question the service doesn't answer,
// as when llama.cpp can't start, says the service didn't answer rather
// than how the connection broke off, which the person can't act on.
type localChatter struct {
	*openAI
	// wait and limit are a second and localTimeout when zero.
	wait, limit time.Duration
}

func (l localChatter) Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResult, error) {
	wait, limit := l.wait, l.limit
	if wait <= 0 {
		wait = time.Second
	}
	if limit <= 0 {
		limit = localTimeout
	}
	deadline := time.Now().Add(limit)
	for {
		res, err := l.openAI.Chat(ctx, req, onText)
		var pe *ProviderError
		if errors.As(err, &pe) && pe.Status == http.StatusServiceUnavailable && time.Now().Add(wait).Before(deadline) {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return ChatResult{}, ctx.Err()
			case <-t.C:
				continue
			}
		}
		if err != nil && ctx.Err() == nil && !errors.As(err, &pe) && i18n.CodeOf(err) == "" {
			err = ErrLocalUnavailable.Wrap(err)
		}
		return res, err
	}
}
