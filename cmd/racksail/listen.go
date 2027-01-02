package main

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// How many connections the panel's port holds at once: from one address, and
// altogether, of people it doesn't know and of those who are signed in. A
// browser opens one, or six without HTTP/2, and a whole office may come from
// one address. Each takes some memory for as long as it is open, and the more
// the more a client asks over it at once. Visitors who come by the panel's
// name are the edge's, which has a socket of its own.
const (
	strangersEach, strangersAll = 64, 1024
	peopleEach, peopleAll       = 256, 4096
)

// guardedListener takes only so many connections at once. Once there are as
// many, it hangs up on the one the panel has waited on for the longest before
// it takes the next.
type guardedListener struct {
	net.Listener
	connections *auth.Connections
}

func guard(ln net.Listener) *guardedListener {
	return &guardedListener{Listener: ln, connections: auth.NewConnections(
		auth.NewPlaces(strangersEach, strangersAll), auth.NewPlaces(peopleEach, peopleAll))}
}

func (l *guardedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		tcp, ok := conn.(*net.TCPConn)
		if !ok {
			return conn, nil
		}
		host, _, _ := net.SplitHostPort(tcp.RemoteAddr().String())
		open, ok := l.connections.Open(host, func() { _ = tcp.Close() })
		if !ok {
			// Nothing of it is to linger here.
			_ = tcp.SetLinger(0)
			_ = tcp.Close()
			continue
		}
		return &guardedConn{TCPConn: tcp, open: open}, nil
	}
}

// guardedConn is a connection that makes room for another once it closes.
type guardedConn struct {
	*net.TCPConn
	open *auth.Connection
}

func (c *guardedConn) Close() error {
	c.open.Close()
	return c.TCPConn.Close()
}

// connectionOf is what the panel counts a connection of a server's as, and
// nil for one that doesn't come from a guardedListener.
func connectionOf(conn net.Conn) *auth.Connection {
	if t, ok := conn.(*tls.Conn); ok {
		conn = t.NetConn()
	}
	if c, ok := conn.(*guardedConn); ok {
		return c.open
	}
	return nil
}

// bounds gives a server of the panel the limits each of them has: how long a
// client may take over the headers of a request, how long those are, and how
// long it may leave a connection be.
//
// The HTTP server answers some requests by itself, such as those whose
// headers are wrong, and the time they have is all that holds for them. The
// API takes over from there for those that reach it (api.Server.Handler).
func bounds(srv *http.Server) *http.Server {
	srv.ReadHeaderTimeout = 10 * time.Second
	srv.ReadTimeout, srv.WriteTimeout = srv.ReadHeaderTimeout, srv.ReadHeaderTimeout
	srv.IdleTimeout = 2 * time.Minute
	srv.DisableGeneralOptionsHandler = true
	// The cookies of every app at a port of the server come along, and still
	// fit well.
	srv.MaxHeaderBytes = 32 << 10
	srv.HTTP2 = &http.HTTP2Config{
		// Each tab of the panel has a few streams open all the time.
		MaxConcurrentStreams: 64,
		// A connection closes once its client is gone without a word, as a
		// laptop that sleeps is, or takes nothing any more.
		SendPingTimeout:  30 * time.Second,
		PingTimeout:      15 * time.Second,
		WriteByteTimeout: 30 * time.Second,
	}
	srv.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return auth.WithConnection(ctx, connectionOf(conn))
	}
	srv.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateHijacked {
			// Whoever took it over works on it until it closes.
			connectionOf(conn).Begin()
		}
	}
	return srv
}
