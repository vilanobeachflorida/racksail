package main

import (
	"crypto/tls"
	"net"
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// How many connections the panel's port holds at once: from one address, and
// altogether. A browser opens one, or six without HTTP/2, and a whole office
// may come from one address. Each takes some memory for as long as it is
// open, whoever it is from. Visitors who come by the panel's name are the
// edge's, which has a socket of its own.
const (
	connectionsEach = 256
	connectionsAll  = 4096
)

// guardedListener takes only so many connections at once. Once there are as
// many, it hangs up on the one nobody has asked anything over for the longest
// before it takes the next.
type guardedListener struct {
	net.Listener
	places *auth.Places
}

func guard(ln net.Listener) *guardedListener {
	return &guardedListener{Listener: ln, places: auth.NewPlaces(connectionsEach, connectionsAll)}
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
		place, ok := l.places.Take(host, func() { _ = tcp.Close() })
		if !ok {
			// Nothing of it is to linger here.
			_ = tcp.SetLinger(0)
			_ = tcp.Close()
			continue
		}
		place.Idle(time.Now())
		return &guardedConn{TCPConn: tcp, place: place}, nil
	}
}

// guardedConn is a connection that makes room for another once it closes.
type guardedConn struct {
	*net.TCPConn
	place *auth.Place
}

func (c *guardedConn) Close() error {
	c.place.Leave()
	return c.TCPConn.Close()
}

// connState keeps note of which connections of the panel's port there is a
// request on. The others can go.
func connState(conn net.Conn, state http.ConnState) {
	if t, ok := conn.(*tls.Conn); ok {
		conn = t.NetConn()
	}
	c, ok := conn.(*guardedConn)
	if !ok {
		return
	}
	switch state {
	case http.StateActive, http.StateHijacked:
		c.place.Busy()
	case http.StateIdle:
		c.place.Idle(time.Now())
	}
}

// bounds gives a server of the panel the limits each of them has: how long a
// client may take over the headers of a request, how long those are, and how
// long it may leave a connection be.
func bounds(srv *http.Server) *http.Server {
	srv.ConnState = connState
	srv.ReadHeaderTimeout = 10 * time.Second
	srv.IdleTimeout = 2 * time.Minute
	// The cookies of every app at a port of the server come along, and still
	// fit well.
	srv.MaxHeaderBytes = 32 << 10
	srv.HTTP2 = &http.HTTP2Config{
		MaxConcurrentStreams: 100,
		// A connection closes once its client is gone without a word, as a
		// laptop that sleeps is, or takes nothing any more.
		SendPingTimeout:  30 * time.Second,
		PingTimeout:      15 * time.Second,
		WriteByteTimeout: 30 * time.Second,
	}
	return srv
}
