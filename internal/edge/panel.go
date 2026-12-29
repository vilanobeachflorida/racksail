package edge

import (
	"fmt"
	"net"
	"slices"
	"uuid"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// PanelOwner owns the route that serves the panel under its hostname and
// at the server's addresses.
var PanelOwner = store.FromUUID("panel", uuid.UUID{})

// PanelRouteID is the ID of every route that leads to the panel: its own,
// and those that serve it under resellers' host names. No other gets the
// panel's cookies.
const PanelRouteID = "panel"

// PanelEdgePaths are the panel's paths that answer the edge alone: its
// checks of requests to routes with Auth, and the browser coming back from
// signing in to one, which the edge reaches at Auth.Check and
// Auth.SignInTo. The routes that lead to the panel answer 404 for them
// rather than passing them on, so nobody else reaches them over the
// panel's socket.
const PanelEdgePaths = "/_racksail/edge/"

// PanelRoute serves the panel on the edge under its own hostname. The route
// is passive: the panel keeps its own port and never starts the edge, but
// once modules route sites, the panel is reachable on 443 too. When socket is
// set, the edge reaches the panel over that Unix socket, so the panel can tell
// the edge's requests from a site's and believe their forwarded client
// address; otherwise it proxies to listen, the panel's own address, over
// HTTPS when secure says so (the in-process edge in development).
func PanelRoute(hostname, listen, socket string, secure bool) (Route, error) {
	return PanelRouteAt([]string{hostname}, listen, socket, secure)
}

// PanelRouteAt is PanelRoute for several hosts: the panel's hostname and
// the server's addresses. Being served at an address is what has the edge
// keep a short-lived certificate for it, which the panel's own port serves
// too.
func PanelRouteAt(hosts []string, listen, socket string, secure bool) (Route, error) {
	upstream, err := PanelUpstream(listen, socket, secure)
	if err != nil {
		return Route{}, err
	}
	r := Route{
		ID: PanelRouteID, Owner: PanelOwner, Hosts: slices.Clone(hosts), Passive: true,
		Handler: Handler{Type: HandleProxy, Upstreams: []Upstream{upstream}},
	}
	return r, r.Validate()
}

// PanelUpstream is where the edge reaches the panel: over its socket when
// it has one, otherwise at listen, the panel's own address, over HTTPS
// when secure says so.
func PanelUpstream(listen, socket string, secure bool) (Upstream, error) {
	if socket != "" {
		return Upstream{Network: "unix", Address: socket}, nil
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return Upstream{}, fmt.Errorf("the panel's address %q: %w", listen, err)
	}
	// A panel listening on every address is reached on loopback; one on a
	// single address there, which must be a loopback one when it speaks
	// HTTPS.
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return Upstream{Network: "tcp", Address: net.JoinHostPort(host, port), TLS: secure}, nil
}
