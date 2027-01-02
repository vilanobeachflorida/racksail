package main

import (
	"bytes"
	"crypto/tls"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
)

// syncBuffer is a buffer the server's goroutines may write to while the
// test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Clients can have the panel's servers complain as often as they like. The
// log takes only some of it.
func TestConnectionsDontFillThePanelsLog(t *testing.T) {
	out := &syncBuffer{}
	srv := newHTTPServer("", http.NotFoundHandler(), (*api.Server)(nil), slog.New(slog.NewTextHandler(out, nil)))
	for range 2000 {
		srv.ErrorLog.Print("http2: server connection error from 203.0.113.7:4242: PROTOCOL_ERROR")
	}
	if n := strings.Count(out.String(), "PROTOCOL_ERROR"); n < 500 || n > 650 {
		t.Errorf("2,000 broken connections log %d lines", n)
	}
}

// A browser that doesn't trust the panel's certificate yet ends its TLS
// handshake, which the panel's server logs only at debug level; its other
// errors stay warnings.
func TestThePanelLogsFailedHandshakesQuietly(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelDebug} {
		out := &syncBuffer{}
		log := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: level}))
		ts := httptest.NewUnstartedServer(http.NotFoundHandler())
		ts.Config = newHTTPServer("", http.NotFoundHandler(), (*api.Server)(nil), log)
		ts.StartTLS()
		// The client checks the certificate, as a browser does, and refuses it.
		conn, err := tls.Dial("tcp", ts.Listener.Addr().String(), &tls.Config{ServerName: "panel.racksail.com"})
		if err == nil {
			conn.Close()
			t.Fatal("the client trusted the certificate")
		}
		// A client the certificate is fine for gets its answer, after the
		// failed handshake was logged, if it was.
		if res, err := ts.Client().Get(ts.URL); err != nil {
			t.Fatal(err)
		} else {
			res.Body.Close()
		}
		deadline := time.Now().Add(5 * time.Second)
		for level == slog.LevelDebug && !strings.Contains(out.String(), "TLS handshake error") && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		ts.Config.ErrorLog.Print("http: superfluous response.WriteHeader call")
		ts.Close()
		logged := out.String()
		if !strings.Contains(logged, `level=WARN msg="http: superfluous`) {
			t.Errorf("at %s, another error isn't a warning: %s", level, logged)
		}
		switch {
		case level == slog.LevelInfo && strings.Contains(logged, "TLS handshake error"):
			t.Errorf("at info, the handshake was logged: %s", logged)
		case level == slog.LevelDebug && !strings.Contains(logged, `level=DEBUG msg="http: TLS handshake error`):
			t.Errorf("at debug, the handshake wasn't logged as debug: %s", logged)
		}
	}
}
