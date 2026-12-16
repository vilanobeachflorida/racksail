package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A recipe's health checks visit the names this server serves at its own
// edge, so an app installs under a private name, whose certificate comes
// from the edge's local CA and whose DNS may not be set up, as well as
// under a public one. Everything else is visited where it is.
func TestHealthChecksVisitTheServersOwnSites(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	e, err := edge.New(edge.Options{StateDir: filepath.Join(dir, "state"), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "edge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, ln) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("the edge: %v", err)
		}
	}()
	// An app's own port on the server, at an address the edge serves too.
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "the app itself") }))
	defer app.Close()

	admin := edge.DialAdmin(sock)
	if err := admin.SetRoutes(ctx, store.NewID("site"), []edge.Route{
		{ID: "cloud", Hosts: []string{"cloud.lan", "127.0.0.1"}, Handler: edge.Handler{Type: edge.HandleRespond, Body: "from the edge"}},
		{ID: "moved", Hosts: []string{"old.lan"}, Handler: edge.Handler{Type: edge.HandleRedirect, To: "https://cloud.lan{uri}", Code: 301}},
	}); err != nil {
		t.Fatal(err)
	}
	client := visitClient(servedHere(admin))
	check := reconcile.AgentChecker{HTTP: client, Interval: 20 * time.Millisecond}
	for _, hc := range []reconcile.HealthCheck{
		{Target: "https://cloud.lan/", Expect: "200"},
		{Target: "https://old.lan/status", Expect: "301"},
		{Target: "https://127.0.0.1/", Expect: "200"},
	} {
		hc.Name, hc.Type, hc.Timeout = hc.Target, reconcile.CheckHTTP, 15*time.Second
		if err := check.Check(ctx, "", hc); err != nil {
			t.Errorf("%s: %v", hc.Target, err)
		}
	}
	get := func(url string) string {
		t.Helper()
		resp, err := client.Get(url)
		if err != nil {
			t.Errorf("GET %s: %v", url, err)
			return ""
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Error(err)
		}
		return string(body)
	}
	_, httpsAddr := e.Addrs()
	_, httpsPort, err := net.SplitHostPort(httpsAddr)
	if err != nil {
		t.Fatal(err)
	}
	for url, want := range map[string]string{
		"https://cloud.lan/":                   "from the edge",
		"https://cloud.lan:" + httpsPort + "/": "from the edge",
		app.URL + "/":                          "the app itself",
		strings.Replace(app.URL, "127.0.0.1", "localhost", 1) + "/": "the app itself",
	} {
		if got := get(url); got != want {
			t.Errorf("GET %s = %q, want %q", url, got, want)
		}
	}
	// A certificate nobody vouches for is still refused.
	other := httptest.NewTLSServer(http.NotFoundHandler())
	defer other.Close()
	if resp, err := client.Get(other.URL); err == nil {
		resp.Body.Close()
		t.Errorf("a certificate nobody vouches for was taken: %d", resp.StatusCode)
	}
}
