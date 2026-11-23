package ai

import (
	"context"
	"net"
	"net/http"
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
