package edge

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The edge counts the bytes it sends for each owner, files sent with
// sendfile and error pages included, and the requests it answers.
func TestTrafficCountsWhatEachOwnerServed(t *testing.T) {
	ctx := context.Background()
	dir := shortTemp(t)
	root := filepath.Join(dir, "www")
	os.MkdirAll(root, 0o755)
	big := strings.Repeat("x", 300_000)
	os.WriteFile(filepath.Join(root, "big.bin"), []byte(big), 0o644)

	te := startEdge(t, Options{Dev: true})
	site, shop := store.NewID("site"), store.NewID("site")
	if err := te.admin.SetRoutes(ctx, site, []Route{
		{ID: "files", Hosts: []string{"files.test"}, Handler: Handler{Type: HandleStatic, Root: root}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, shop, []Route{
		{ID: "hello", Hosts: []string{"shop.test"}, Handler: Handler{Type: HandleRespond, Body: "hello"}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	if _, b := get(t, c, "https://files.test/big.bin"); len(b) != len(big) {
		t.Fatalf("the file came back with %d bytes", len(b))
	}
	if r, _ := get(t, c, "https://files.test/missing"); r.StatusCode != http.StatusNotFound {
		t.Errorf("a missing file = %d", r.StatusCode)
	}
	for range 3 {
		if _, b := get(t, c, "https://shop.test/"); b != "hello" {
			t.Fatalf("shop = %q", b)
		}
	}
	// A name nobody serves is nobody's traffic.
	get(t, c, "http://nowhere.test/")

	tr, err := te.admin.Traffic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Since.IsZero() || time.Since(tr.Since) > time.Minute {
		t.Errorf("since = %v", tr.Since)
	}
	byOwner := map[store.ID]OwnerTraffic{}
	for _, o := range tr.Owners {
		byOwner[o.Owner] = o
	}
	if len(byOwner) != 2 {
		t.Errorf("owners = %+v", tr.Owners)
	}
	// The file and the error page, whose body is small.
	if got := byOwner[site]; got.Requests != 2 || got.Bytes < int64(len(big)) || got.Bytes > int64(len(big))+4096 {
		t.Errorf("the site's traffic = %+v", got)
	}
	if got := byOwner[shop]; got.Requests != 3 || got.Bytes != 3*int64(len("hello")) {
		t.Errorf("the shop's traffic = %+v", got)
	}
	// Counts only grow while the edge runs, also once a route went.
	if err := te.admin.DeleteRoutes(ctx, shop); err != nil {
		t.Fatal(err)
	}
	again := te.Traffic()
	if !again.Since.Equal(tr.Since) || len(again.Owners) != 2 {
		t.Errorf("traffic after a route went = %+v", again)
	}
}

// A link reads the traffic of an edge that runs and doesn't start one that
// doesn't.
func TestLinkReadsTrafficOnlyFromARunningEdge(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e, err := New(Options{StateDir: t.TempDir(), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	client, requests := countingAdmin(t, e)
	running := false
	link := NewLink(ctx, LinkOptions{
		Client: client, Log: slog.New(slog.DiscardHandler),
		Running: func(context.Context) (bool, error) { return running, nil },
	})
	defer link.Close()
	var _ TrafficReader = link
	tr, err := link.Traffic(ctx)
	if err != nil || len(tr.Owners) != 0 || requests.Load() != 0 {
		t.Errorf("the traffic of a stopped edge = %+v, %v, after %d requests", tr, err, requests.Load())
	}
	running = true
	tr, err = link.Traffic(ctx)
	if err != nil || requests.Load() != 1 || !tr.Since.Equal(e.Traffic().Since) {
		t.Errorf("the traffic of a running edge = %+v, %v", tr, err)
	}
}
