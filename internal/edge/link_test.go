package edge

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// countingAdmin serves an edge's admin API on a socket and counts the
// requests, which on a server would each start the edge.
func countingAdmin(t *testing.T, e *Edge) (*AdminClient, *atomic.Int64) {
	t.Helper()
	sock := filepath.Join(shortTemp(t), "edge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int64
	admin := e.AdminHandler()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		admin.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return DialAdmin(sock), &n
}

func TestLinkReachesTheEdgeOnlyWhenItIsNeeded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e, err := New(Options{StateDir: t.TempDir(), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	client, requests := countingAdmin(t, e)
	var mu sync.Mutex
	running := false
	var boots []bool
	panel, err := PanelRoute("panel.example.test", "127.0.0.1:8443", "", true)
	if err != nil {
		t.Fatal(err)
	}
	link := NewLink(ctx, LinkOptions{
		Client: client, Responder: &fakePanel{allowed: map[string]bool{}}, Panel: &panel, Log: slog.New(slog.DiscardHandler),
		Running: func(context.Context) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			return running, nil
		},
		Boot: func(_ context.Context, start bool) error {
			mu.Lock()
			defer mu.Unlock()
			boots = append(boots, start)
			return nil
		},
	})
	defer link.Close()

	// Nothing the edge serves: changes wait and the edge isn't touched.
	passive, gone, site := store.NewID("site"), store.NewID("site"), store.NewID("site")
	if err := link.SetRoutes(ctx, passive, []Route{{ID: "p", Hosts: []string{"p.test"}, Passive: true, Handler: Handler{Type: HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	if err := link.DeleteRoutes(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if routes, err := link.Routes(ctx); err != nil || len(routes) != 0 {
		t.Errorf("routes of a stopped edge = %+v, %v", routes, err)
	}
	if certs, err := link.Certificates(ctx); err != nil || len(certs) != 0 {
		t.Errorf("certificates of a stopped edge = %+v, %v", certs, err)
	}
	if err := link.RenewCertificate(ctx, "site.test"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("renewing on a stopped edge = %v", err)
	}
	if _, err := link.Visit(ctx, "p.test"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("visiting a name at a stopped edge = %v", err)
	}
	if err := link.SetRoutes(ctx, site, []Route{{ID: "bad", Hosts: []string{"bad host"}}}); err == nil {
		t.Error("a bad route is refused before it waits")
	}
	if n := requests.Load(); n != 0 || link.Answering() || link.Active() {
		t.Fatalf("the edge was reached %d times before anything needed it", n)
	}

	// The first route the edge serves sends everything and starts answering.
	if err := link.SetRoutes(ctx, site, []Route{{ID: "main", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	if !link.Active() || !link.Answering() || requests.Load() == 0 {
		t.Fatal("the first route should reach the edge and start answering")
	}
	asked := requests.Load()
	if _, err := link.Certificates(ctx); err != nil || requests.Load() == asked {
		t.Errorf("certificates of a running edge = %v, after %d requests", err, requests.Load()-asked)
	}
	// A running edge is asked, and refuses what it can't renew.
	asked = requests.Load()
	if err := link.RenewCertificate(ctx, "elsewhere.test"); err == nil || requests.Load() == asked {
		t.Errorf("renewing a name the edge keeps nothing for = %v, after %d requests", err, requests.Load()-asked)
	}
	served, _ := e.table.Routes(ctx)
	owners := map[store.ID]bool{}
	for _, r := range served {
		owners[r.Owner] = true
	}
	if !owners[passive] || !owners[site] || !owners[PanelOwner] || e.table.Active() != 1 {
		t.Errorf("the edge's table = %+v", served)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !e.Health().Answered {
		if time.Now().After(deadline) {
			t.Fatal("the panel never polled for questions")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The last one stops it all again.
	if err := link.DeleteRoutes(ctx, site); err != nil {
		t.Fatal(err)
	}
	if link.Active() || link.Answering() {
		t.Error("without routes the link stops answering")
	}
	served, _ = e.table.Routes(ctx)
	for _, r := range served {
		if r.Owner == PanelOwner {
			t.Error("the panel's route stays only while sites are routed")
		}
	}
	mu.Lock()
	if len(boots) != 2 || !boots[0] || boots[1] {
		t.Errorf("boot = %v", boots)
	}
	mu.Unlock()
	link.Close()
	before := requests.Load()
	if err := link.SetRoutes(ctx, passive, nil); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != before {
		t.Error("a stopped edge isn't reached for a change it doesn't need")
	}

	// A running edge gets changes at once, along with what waited.
	waited := store.NewID("site")
	if err := link.SetRoutes(ctx, waited, []Route{{ID: "w", Hosts: []string{"w.test"}, Passive: true, Handler: Handler{Type: HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	running = true
	mu.Unlock()
	if err := link.SetRoutes(ctx, passive, []Route{{ID: "p", Hosts: []string{"p.test"}, Passive: true, Handler: Handler{Type: HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	if requests.Load() == before {
		t.Error("a running edge should get changes at once")
	}
	served, _ = e.table.Routes(ctx)
	owners = map[store.ID]bool{}
	for _, r := range served {
		owners[r.Owner] = true
	}
	if !owners[waited] || !owners[passive] {
		t.Errorf("the edge's table = %+v", served)
	}
}

// The panel's route follows the names and addresses the panel is reached
// at: a stopped edge isn't started for it, an active link sends it at once,
// and the route that went is the one a later activation sends.
func TestLinkChangesThePanelsRoute(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e, err := New(Options{StateDir: t.TempDir(), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	client, requests := countingAdmin(t, e)
	link := NewLink(ctx, LinkOptions{
		Client: client, Log: slog.New(slog.DiscardHandler),
		Running: func(context.Context) (bool, error) { return false, nil },
	})
	defer link.Close()
	panelHosts := func() []string {
		t.Helper()
		served, _ := e.table.Routes(ctx)
		for _, r := range served {
			if r.Owner == PanelOwner {
				return r.Hosts
			}
		}
		return nil
	}
	at := func(hosts ...string) *Route {
		t.Helper()
		r, err := PanelRouteAt(hosts, "127.0.0.1:8443", "/run/racksail/panel.sock", true)
		if err != nil {
			t.Fatal(err)
		}
		return &r
	}

	if err := link.SetPanel(ctx, at("203.0.113.10")); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatal("the panel's route started the edge")
	}
	site := store.NewID("site")
	if err := link.SetRoutes(ctx, site, []Route{{ID: "main", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	if hosts := panelHosts(); !slices.Equal(hosts, []string{"203.0.113.10"}) {
		t.Errorf("the panel's route activation sent is at %v", hosts)
	}
	if err := link.SetPanel(ctx, at("panel.example.test", "203.0.113.10", "2001:db8::10")); err != nil {
		t.Fatal(err)
	}
	if hosts := panelHosts(); !slices.Equal(hosts, []string{"panel.example.test", "203.0.113.10", "2001:db8::10"}) {
		t.Errorf("the panel's route is at %v", hosts)
	}
	if err := link.SetPanel(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if hosts := panelHosts(); hosts != nil {
		t.Errorf("the panel's route stays at %v", hosts)
	}
	// Only the panel's own passive route is taken for it.
	for _, bad := range []Route{
		{ID: "panel", Owner: site, Hosts: []string{"203.0.113.10"}, Passive: true, Handler: Handler{Type: HandleRespond}},
		{ID: "panel", Owner: PanelOwner, Hosts: []string{"203.0.113.10"}, Handler: Handler{Type: HandleRespond}},
		{ID: "panel", Owner: PanelOwner, Hosts: []string{"bad host"}, Passive: true, Handler: Handler{Type: HandleRespond}},
	} {
		if err := link.SetPanel(ctx, &bad); err == nil {
			t.Errorf("%+v was taken for the panel's route", bad)
		}
	}
	if err := link.SetPanel(ctx, at("198.51.100.20")); err != nil {
		t.Fatal(err)
	}
	if err := link.DeleteRoutes(ctx, site); err != nil {
		t.Fatal(err)
	}
	if hosts := panelHosts(); hosts != nil {
		t.Errorf("the panel's route stays without sites, at %v", hosts)
	}
	if err := link.SetRoutes(ctx, site, []Route{{ID: "main", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	if hosts := panelHosts(); !slices.Equal(hosts, []string{"198.51.100.20"}) {
		t.Errorf("the panel's route came back at %v", hosts)
	}
}

// The look of the edge's pages waits, as routes do, for the first route
// the edge serves, and reaches the edge before it; then it goes at once,
// and only when it changes.
func TestLinkSendsTheLookWhenTheEdgeNeedsIt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e, err := New(Options{StateDir: t.TempDir(), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(shortTemp(t), "edge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	admin := e.AdminHandler()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.Path)
		mu.Unlock()
		admin.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	requests := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
	link := NewLink(ctx, LinkOptions{
		Client: DialAdmin(sock), Log: slog.New(slog.DiscardHandler),
		Running: func(context.Context) (bool, error) { return false, nil },
	})
	defer link.Close()

	look := "<!doctype html><title>" + MarkTitle + "</title><p>Server Brand</p>"
	if err := link.SetLook(ctx, look); err != nil {
		t.Fatal(err)
	}
	if err := link.SetLook(ctx, strings.Repeat("x", MaxPage+1)); err == nil {
		t.Error("a look larger than a page was taken")
	}
	if got := requests(); len(got) != 0 || e.table.Look() != "" {
		t.Fatalf("the look reached a stopped edge: %v", got)
	}
	site := store.NewID("site")
	if err := link.SetRoutes(ctx, site, []Route{{ID: "main", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	got := requests()
	if e.table.Look() != look || len(got) < 2 || got[0] != "PUT /look" || got[1] != "PUT /routes/"+string(site) {
		t.Fatalf("activation sent %v, with the look %q", got, e.table.Look())
	}
	if err := link.SetLook(ctx, look); err != nil || len(requests()) != len(got) {
		t.Errorf("the same look went to the edge again: %v, %v", err, requests()[len(got):])
	}
	if err := link.SetLook(ctx, ""); err != nil || e.table.Look() != "" {
		t.Errorf("an active link sends a new look at once: %v, %q", err, e.table.Look())
	}
}

// A link sends a look only once it was given one, and a look the edge
// doesn't take, such as through a server's agent that doesn't pass it on,
// holds back no route: it goes along with the next change instead. Sites
// on the cluster's other servers once stayed off their edges as the links
// sent a look nobody set, which their agents didn't pass on.
func TestLinkHoldsNoRouteBackForTheLook(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e, err := New(Options{StateDir: t.TempDir(), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(shortTemp(t), "edge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	var refuse atomic.Bool
	admin := e.AdminHandler()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/look" && refuse.Load() {
			http.Error(w, `{"error":"the agent doesn't pass PUT /look on to the edge"}`, http.StatusUnprocessableEntity)
			return
		}
		admin.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	since := 0
	requests := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := slices.Clone(asked[since:])
		since = len(asked)
		return out
	}
	stopped := func(context.Context) (bool, error) { return false, nil }
	set := func(l *Link, host string) store.ID {
		t.Helper()
		owner := store.NewID("site")
		if err := l.SetRoutes(ctx, owner, []Route{{ID: "main", Hosts: []string{host}, Handler: Handler{Type: HandleRespond}}}); err != nil {
			t.Fatalf("routes for %s: %v", host, err)
		}
		return owner
	}

	bare := NewLink(ctx, LinkOptions{Client: DialAdmin(sock), Log: slog.New(slog.DiscardHandler), Running: stopped})
	defer bare.Close()
	if look, ok := bare.KeptLook(); ok || look != "" {
		t.Errorf("a link given no look keeps %q", look)
	}
	one := set(bare, "one.test")
	if got := requests(); !slices.Equal(got, []string{"PUT /routes/" + string(one)}) {
		t.Errorf("a link given no look sent %v", got)
	}

	refuse.Store(true)
	look := "<!doctype html><title>" + MarkTitle + "</title><p>Server Brand</p>"
	given := NewLink(ctx, LinkOptions{Client: DialAdmin(sock), Log: slog.New(slog.DiscardHandler), Running: stopped, Look: &look})
	defer given.Close()
	if kept, ok := given.KeptLook(); !ok || kept != look {
		t.Errorf("a link given a look keeps %q, %v", kept, ok)
	}
	two := set(given, "two.test")
	if got := requests(); !slices.Equal(got, []string{"PUT /look", "PUT /routes/" + string(two)}) || e.table.Look() != "" {
		t.Errorf("activation with a look the edge doesn't take sent %v, and the edge has %q", got, e.table.Look())
	}
	if err := given.SetLook(ctx, look); err == nil {
		t.Error("setting a look the edge doesn't take said nothing")
	}
	requests()
	refuse.Store(false)
	three := set(given, "three.test")
	if got := requests(); !slices.Equal(got, []string{"PUT /look", "PUT /routes/" + string(three)}) || e.table.Look() != look {
		t.Errorf("the next change sent %v, and the edge has %q", got, e.table.Look())
	}
	four := set(given, "four.test")
	if got := requests(); !slices.Equal(got, []string{"PUT /routes/" + string(four)}) {
		t.Errorf("a look the edge has went again: %v", got)
	}
	routes, err := e.table.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var owners []store.ID
	for _, r := range routes {
		owners = append(owners, r.Owner)
	}
	for _, owner := range []store.ID{one, two, three, four} {
		if !slices.Contains(owners, owner) {
			t.Errorf("the edge doesn't serve %s; it serves %v", owner, owners)
		}
	}
}

func TestIdleEdgeExits(t *testing.T) {
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	e, err := New(Options{StateDir: filepath.Join(dir, "state"), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Dev: true,
		IdleExit: 300 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "edge.sock"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, ln) }()
	client := DialAdmin(filepath.Join(dir, "edge.sock"))
	// A route keeps the edge running past its idle time.
	owner := store.NewID("site")
	if err := client.SetRoutes(ctx, owner, []Route{{ID: "main", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("an edge with routes exited: %v", err)
	case <-time.After(time.Second):
	}
	if err := client.DeleteRoutes(ctx, owner); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an edge with nothing to serve kept running")
	}
	if e.Running() {
		t.Error("Caddy should have stopped")
	}
}
