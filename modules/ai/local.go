package ai

import (
	"context"
	"errors"
	"net"
	"net/http"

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

// localChatter is the local model service's client. A question the
// service doesn't answer, as when llama.cpp can't start, says the service
// didn't answer rather than how the connection broke off, which the
// person can't act on.
type localChatter struct{ *openAI }

func (l localChatter) Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResult, error) {
	res, err := l.openAI.Chat(ctx, req, onText)
	var pe *ProviderError
	if err != nil && ctx.Err() == nil && !errors.As(err, &pe) && i18n.CodeOf(err) == "" {
		err = ErrLocalUnavailable.Wrap(err)
	}
	return res, err
}
