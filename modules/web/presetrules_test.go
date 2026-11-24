package web

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A Magento site keeps everyone out of what Magento's own nginx sample
// closes, whatever its own rules say: cron's web entry point, customers'
// uploads, downloadable products, imports, custom options' files and the
// XML of theme customizations. The edge serves the rules here, so what is
// checked is what visitors get, in any case and spelling of the path.
func TestMagentoPresetClosesMagentosPrivateFiles(t *testing.T) {
	magento, ok := presetByID("magento")
	if !ok {
		t.Fatal("no Magento preset")
	}
	// The recipe's site closes some of the same paths itself, and the
	// person opened the admin to an office.
	own := SiteRules{Access: []AccessRule{
		{Path: "/cron.php", Deny: everyone()},
		{Path: "/media/customer", Deny: everyone()},
		{Path: "/admin", Allow: []string{"203.0.113.0/24"}},
	}}
	rules, err := edgeRules(own, ruleContext{SiteName: "Shop", Preset: &magento, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, a := range rules.Access {
		seen[a.Path]++
	}
	for _, p := range magentoPrivate {
		if seen[p] != 1 {
			t.Errorf("%s is closed %d times", p, seen[p])
		}
	}
	if seen["/admin"] != 1 {
		t.Errorf("the site's own rule went: %+v", rules.Access)
	}
	// A site of another framework closes none of them.
	wp, _ := presetByID("wordpress")
	if r, err := edgeRules(SiteRules{}, ruleContext{SiteName: "Blog", Preset: &wp, Now: time.Now()}); err != nil || len(r.Access) != 0 {
		t.Errorf("WordPress's rules close %+v: %v", r.Access, err)
	}

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "the site's %s", r.URL.Path)
	}))
	defer backend.Close()
	addr := serveRules(t, rules, strings.TrimPrefix(backend.URL, "http://"))
	client := &http.Client{Timeout: 30 * time.Second}
	status := func(p string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://"+addr+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "shop.test"
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, p := range []string{
		"/cron.php", "/media/customer/a/b/c.jpg", "/MEDIA/Customer/a.jpg", "/media//customer/a.jpg",
		"/media/downloadable/files/links/s/o/song.mp3", "/media/import/products.csv", "/media/custom_options/quote/f/i/file.pdf",
		"/media/theme_customization/view.xml", "/media/theme_customization/12/view.xml", "/media/theme_customization/12/js/a/b.XML",
		"/media/theme_customization/1/2/3/4.xml",
	} {
		if got := status(p); got != http.StatusForbidden {
			t.Errorf("%s answered %d", p, got)
		}
	}
	for _, p := range []string{
		"/", "/media/catalog/product/p/h/photo.jpg", "/media/customers.jpg", "/media/theme_customization/12/css/custom.css",
	} {
		if got := status(p); got != http.StatusOK {
			t.Errorf("%s answered %d", p, got)
		}
	}
}

// A Magento site sends what doesn't exist below /media/ to get.php, which
// makes a product image of a size not made yet, as Magento's own server
// settings do, and the rest to index.php; a site of another framework
// sends everything missing to index.php.
func TestMagentoMakesMissingImagesWithGetPHP(t *testing.T) {
	handler := func(framework string) edge.Handler {
		t.Helper()
		c := configFor(t, testID(40), SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackPHP, Framework: framework,
			Runtime: RuntimeRef{Version: "8.4"}}, verified("shop.example.com"))
		routes, err := siteRoutes(c)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(routes, func(r edge.Route) bool { return r.ID == "main" })
		if i < 0 {
			t.Fatalf("routes: %+v", routes)
		}
		return routes[i].Handler
	}
	if h := handler("magento"); h.Index != "index.php" || !slices.Equal(h.Fronts, []edge.Front{{Path: "/media/", Index: "get.php"}}) {
		t.Errorf("Magento's handler: index %q, fronts %+v", h.Index, h.Fronts)
	}
	if h := handler("wordpress"); h.Index != "index.php" || len(h.Fronts) != 0 {
		t.Errorf("WordPress's handler: index %q, fronts %+v", h.Index, h.Fronts)
	}
}

// The paths a framework closes count toward the edge's limits as the
// site's own rules do, so a site's own rules leave room for them: rules a
// Magento site couldn't be served with are refused when it is checked, as
// are those of a site whose framework is detected, which may turn out to
// be Magento, while a site of no framework has the whole limit.
func TestSiteRulesLeaveRoomForWhatTheFrameworkCloses(t *testing.T) {
	access := func(n int) []AccessRule {
		out := make([]AccessRule, n)
		for i := range out {
			out[i] = AccessRule{Path: fmt.Sprintf("/area%d", i), Allow: []string{"203.0.113.0/24"}}
		}
		return out
	}
	// The most address rules the edge takes.
	most := 0
	for n := 1; n <= 1000; n++ {
		if _, err := edgeRules(SiteRules{Access: access(n)}, ruleContext{SiteName: "site", Now: time.Now()}); err != nil {
			break
		}
		most = n
	}
	if most == 0 || most == 1000 {
		t.Fatalf("the edge takes %d address rules", most)
	}
	check := func(framework string, n int) error {
		spec := SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackPHP, Framework: framework,
			Rules: SiteRules{Access: access(n)}}
		obj := &store.Object[SiteSpec, SiteStatus]{Spec: spec}
		if err := defaultSite(context.Background(), obj); err != nil {
			return err
		}
		return validateSite(context.Background(), obj, nil)
	}
	room := most - len(magentoPrivate)
	for _, c := range []struct {
		framework string
		rules     int
		ok        bool
	}{
		{"magento", room, true}, {"magento", room + 1, false},
		{"auto", room, true}, {"auto", room + 1, false},
		{"", most, true}, {"wordpress", most, true}, {"", most + 1, false},
	} {
		err := check(c.framework, c.rules)
		switch {
		case err != nil && c.ok:
			t.Errorf("a site of framework %q with %d rules of its own is refused: %v %+v", c.framework, c.rules, err, i18n.From(err).Fields)
		case err == nil && !c.ok:
			t.Errorf("a site of framework %q with %d rules of its own is accepted", c.framework, c.rules)
		}
	}
}

// serveRules runs an edge on loopback whose one site, shop.test, follows
// the rules in front of a backend, and returns its HTTP address.
func serveRules(t *testing.T, rules *edge.Rules, backend string) string {
	t.Helper()
	// Unix socket paths are limited to about 100 bytes, so avoid t.TempDir.
	dir, err := os.MkdirTemp("", "rs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	// Caddy keeps an instance ID in the data directory; not the home of
	// whoever runs the tests.
	t.Setenv("XDG_DATA_HOME", dir)
	e, err := edge.New(edge.Options{
		StateDir: filepath.Join(dir, "state"), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Dev: true,
		Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "edge.sock"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("edge run: %v", err)
		}
	})
	owner := store.NewID("site")
	if err := e.Table().SetRoutes(ctx, owner, []edge.Route{{
		ID: "main", Hosts: []string{"shop.test"}, TLS: edge.TLS{Mode: edge.TLSOff}, Rules: rules,
		Handler: edge.Handler{Type: edge.HandleProxy, Upstreams: []edge.Upstream{{Network: "tcp", Address: backend}}},
	}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for !e.Running() {
		if time.Now().After(deadline) {
			t.Fatal("the edge never served")
		}
		time.Sleep(10 * time.Millisecond)
	}
	addr, _ := e.Addrs()
	return addr
}
