package edge

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/vilanobeachflorida/racksail/internal/logspace"
)

// Visitors can have the edge log as many lines as they like, with whatever
// they send. It writes some of them, and the start of what they sent, so
// its other lines stay in the journal: what the bans count among them.
func TestVisitorsDontFillTheEdgesLog(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	z := zap.New(&caddyLogs{log: log, requests: slog.New(logspace.Sparing(log.Handler()))})
	lines := func() []string {
		defer out.Reset()
		if out.Len() == 0 {
			return nil
		}
		return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	}

	r := httptest.NewRequest("GET", "/"+strings.Repeat("p", 10000), nil)
	r.Header.Set("User-Agent", strings.Repeat("u", 10000))
	proxy := z.Named("http.handlers.reverse_proxy").With(zap.Object("request", caddyhttp.LoggableHTTPRequest{Request: r}))
	proxy.Warn("aborting with incomplete response", zap.String("upstream", "127.0.0.1:8080"), zap.Error(errors.New("write: broken pipe")))
	got := lines()
	if len(got) != 1 || len(got[0]) > 1500 || strings.Contains(got[0], "uuu") {
		t.Errorf("a long request logs %d lines: %.600q", len(got), got)
	}
	for _, part := range []string{"logger=http.handlers.reverse_proxy", "uri:/ppp", "host:example.com", `error="write: broken pipe"`, "upstream=127.0.0.1:8080"} {
		if len(got) > 0 && !strings.Contains(got[0], part) {
			t.Errorf("the line doesn't say %s: %s", part, got[0])
		}
	}

	for range 2000 {
		proxy.Warn("aborting with incomplete response")
	}
	if got := lines(); len(got) < 500 || len(got) > 650 {
		t.Errorf("2,000 requests log %d lines", len(got))
	}
	for range 20 {
		z.Named("tls.obtain").Info("certificate obtained successfully", zap.String("identifier", "www.example.com"))
	}
	if got := lines(); len(got) != 20 {
		t.Errorf("20 certificates log %d lines then", len(got))
	}
}
