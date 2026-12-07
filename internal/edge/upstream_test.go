package edge

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// In development the edge dials apps where MapUpstream says the simulated
// server's answer, and the panel where it listens.
func TestMappedUpstreams(t *testing.T) {
	ctx := context.Background()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "the app saw %s", r.Host)
	}))
	defer app.Close()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "the panel")
	}))
	defer panel.Close()
	var mu sync.Mutex
	var asked []Upstream
	te := startEdge(t, Options{Dev: true, MapUpstream: func(u Upstream) Upstream {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, u)
		return Upstream{Network: "tcp", Address: strings.TrimPrefix(app.URL, "http://"), Weight: u.Weight}
	}})
	route, err := PanelRoute("panel.test", strings.TrimPrefix(panel.URL, "http://"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, PanelOwner, []Route{route}); err != nil {
		t.Fatal(err)
	}
	upstreams := []Upstream{{Network: "tcp", Address: "127.0.0.1:8732"}, {Network: "unix", Address: "/run/app.sock", Weight: 2}}
	if err := te.admin.SetRoutes(ctx, store.NewID("site"), []Route{
		{ID: "app", Hosts: []string{"app.test"}, Handler: Handler{Type: HandleProxy, Upstreams: upstreams}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	if r, b := get(t, c, "https://app.test/"); r.StatusCode != http.StatusOK || b != "the app saw app.test" {
		t.Errorf("the app = %d %q", r.StatusCode, b)
	}
	if r, b := get(t, c, "https://panel.test/api/v1/health"); r.StatusCode != http.StatusOK || b != "the panel" {
		t.Errorf("the panel = %d %q", r.StatusCode, b)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) < 2 {
		t.Fatalf("mapped %+v", asked)
	}
	for _, u := range asked {
		if u != upstreams[0] && u != upstreams[1] {
			t.Errorf("mapped %+v, which only the app's route has", u)
		}
	}
	// The route keeps its own upstreams.
	routes, err := te.table.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if r.ID == "app" && (r.Handler.Upstreams[0] != upstreams[0] || r.Handler.Upstreams[1] != upstreams[1]) {
			t.Errorf("the route's upstreams became %+v", r.Handler.Upstreams)
		}
	}
}
