package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
)

// visitClient is what recipes' HTTP health checks visit sites with. A URL
// at says is the edge's is asked of the edge itself, under its own name and
// trusting what the certificates of private names lead to besides the
// system's authorities; for an error that matches fs.ErrNotExist the request
// goes out as any other does.
// Like the checks' own client, it doesn't follow redirects, so a check can
// expect one.
func visitClient(at func(ctx context.Context, u *url.URL) (edge.Visit, error)) *http.Client {
	return &http.Client{
		Transport:     visits(at),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type visits func(ctx context.Context, u *url.URL) (edge.Visit, error)

// RoundTrip implements http.RoundTripper.
func (at visits) RoundTrip(req *http.Request) (*http.Response, error) {
	v, err := at(req.Context(), req.URL)
	if errors.Is(err, fs.ErrNotExist) {
		return http.DefaultTransport.RoundTrip(req)
	}
	if err != nil {
		return nil, err
	}
	listener := v.HTTP
	if req.URL.Scheme == "https" {
		listener = v.HTTPS
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	roots.AppendCertsFromPEM([]byte(v.LocalRoot))
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	edgeOnly := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, listener)
		},
		TLSClientConfig:     &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 10 * time.Second,
		// The next visit asks where the edge is again.
		DisableKeepAlives: true,
	}
	return edgeOnly.RoundTrip(req)
}

// servedHere says which URLs are the edge's on a server: those of names it
// serves, at the ports it listens on. Asking the edge itself for them works
// before a name's DNS leads to the server, behind a home router that
// doesn't let the server reach its own public address, and for private
// names, whose certificates the system's authorities know nothing of.
func servedHere(v edge.Visitor) func(ctx context.Context, u *url.URL) (edge.Visit, error) {
	return func(ctx context.Context, u *url.URL) (edge.Visit, error) {
		at, err := v.Visit(ctx, u.Hostname())
		if err != nil {
			return edge.Visit{}, err
		}
		listener := at.HTTP
		if u.Scheme == "https" {
			listener = at.HTTPS
		}
		// A URL without a port is a site's. One that names another port
		// than the edge's is of something else on the server, such as an
		// app's own port at the server's address.
		if _, port, err := net.SplitHostPort(listener); u.Port() != "" && (err != nil || u.Port() != port) {
			return edge.Visit{}, fmt.Errorf("the edge doesn't serve port %s: %w", u.Port(), fs.ErrNotExist)
		}
		return at, nil
	}
}
