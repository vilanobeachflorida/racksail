package web

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// testID is a site's ID that stays the same between runs.
func testID(n int) store.ID { return store.ID(fmt.Sprintf("site_01k7%022d", n)) }

var update = flag.Bool("update", false, "rewrite the golden files")

// goldenNow is when golden renders are made, so end-of-life dates stay
// put.
var goldenNow = time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)

// golden compares a render with its file under testdata, or rewrites it.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v; run go test -update to write it", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the render; run go test -update if the change is meant:\n%s", file, got)
	}
}

// renderAll is a site's render as one document: every file, every unit
// and the routes, in a fixed order.
func renderAll(t *testing.T, c *siteConfig) []byte {
	t.Helper()
	out, err := renderSite(c)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	for _, f := range out.Files {
		fmt.Fprintf(&b, "=== file %s (%o, group %q)\n%s\n", f.Path, f.Mode, f.Group, f.Content)
	}
	for _, name := range slices.Sorted(mapsKeys(out.Units)) {
		fmt.Fprintf(&b, "=== unit %s\n%s\n", name, out.Units[name])
	}
	fmt.Fprintf(&b, "=== enable %s\n=== start %s\n", strings.Join(out.Enable, " "), strings.Join(out.Start, " "))
	routes, err := json.MarshalIndent(out.Routes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&b, "=== routes\n%s\n", routes)
	return b.Bytes()
}

// configFor resolves a site as the reconciler would, with stock runtimes.
func configFor(t *testing.T, id store.ID, spec SiteSpec, st SiteStatus, adjust ...func(*siteInputs)) *siteConfig {
	t.Helper()
	obj := &store.Object[SiteSpec, SiteStatus]{Spec: spec}
	if err := defaultSite(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
	if err := validateSite(context.Background(), obj, nil); err != nil {
		t.Fatal(err, i18n.From(err).Fields)
	}
	spec = obj.Spec
	in := siteInputs{Account: "acme", Runtimes: map[string]*resolvedRuntime{}, FQDN: "web1.racksail.com", Address: "203.0.113.10", Now: goldenNow, Binary: system.PackagedRacksail,
		Secrets: map[string]string{"STRIPE_KEY": "sk_test_123"}}
	if name := runtimeNameOf(spec); name != "" {
		in.Runtimes[runtimeRef(name, spec.Runtime.Version, spec.Runtime.Build)] = stockRuntime(name, spec.Runtime.Version, spec.Runtime.Build, goldenNow)
	}
	p, _ := presetByID(spec.Framework)
	for _, tool := range siteTools(spec, &p) {
		in.Runtimes[runtimeRef(tool.Name, tool.Version, "")] = stockRuntime(tool.Name, tool.Version, "", goldenNow)
	}
	for _, f := range adjust {
		f(&in)
	}
	c, err := resolveSite(id, spec, st, in)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// verified marks a site's domains verified, as its status would.
func verified(names ...string) SiteStatus {
	var st SiteStatus
	for _, n := range names {
		st.Domains = append(st.Domains, DomainStatus{Name: n, Verified: true, Method: "dns"})
	}
	return st
}

func TestRenderNodeSite(t *testing.T) {
	c := configFor(t, testID(1), SiteSpec{
		Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}, {Name: "old-shop.example.com", Redirect: true}}, Stack: StackNode,
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: "https://git.example.com/acme/shop.git"}}, Release: "r3",
		Processes: []Process{{Name: "web", Command: "node server.js"}, {Name: "queue", Command: "node worker.js", Instances: 2}},
		Schedules: []Schedule{{Name: "report", When: "0 6 * * mon", Command: "node report.js"}},
		Env:       map[string]string{"NODE_ENV": "production"}, SecretNames: []string{"STRIPE_KEY"}, Secrets: "secret_01k70000000000000000000000/value",
		Rules: SiteRules{Redirects: []RedirectRule{{From: "/blog/*", To: "https://blog.example.com{uri}"}}, HSTS: &HSTSRule{}},
	}, verified("shop.example.com", "old-shop.example.com"))
	golden(t, "node-site.txt", renderAll(t, c))
}

func TestRenderNodeAlwaysOn(t *testing.T) {
	c := configFor(t, testID(2), SiteSpec{
		Name: "api", Domains: []SiteDomain{{Name: "api.example.com"}}, Stack: StackNode, AlwaysOn: true,
		Processes: []Process{{Name: "web", Command: "node server.js"}},
	}, verified("api.example.com"))
	golden(t, "node-always-on.txt", renderAll(t, c))
}

func TestRenderWordPress(t *testing.T) {
	c := configFor(t, testID(3), SiteSpec{
		Name: "blog", Domains: []SiteDomain{{Name: "example.org"}}, WWW: WWWBoth, Stack: StackPHP, Framework: "wordpress",
		Runtime: RuntimeRef{Version: "8.4"}, PHP: PHPSettings{UploadMaxMB: 64, PostMaxMB: 64, Extensions: []string{"imagick", "redis"}, INI: "max_input_time = 120\n"},
		Rules: SiteRules{Cache: &CacheRule{Enabled: true}, WAF: "block", Bots: &BotRules{AI: "block"}},
	}, verified("example.org"))
	golden(t, "wordpress.txt", renderAll(t, c))
}

// A PHP site runs its framework's workers beside PHP-FPM, as Laravel's
// queue worker, and the ones it adds.
func TestRenderPHPWorkers(t *testing.T) {
	c := configFor(t, testID(9), SiteSpec{
		Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackPHP, Framework: "laravel", Runtime: RuntimeRef{Version: "8.4"},
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: "https://git.example.com/acme/app.git"}}, Release: "r1",
		Processes: []Process{{Name: "reverb", Command: "php artisan reverb:start"}},
	}, verified("app.example.com"))
	out, err := renderSite(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct{ unit, command string }{
		{"racksail-site-acme-app-worker-queue.service", "artisan queue:work"},
		{"racksail-site-acme-app-worker-reverb.service", "artisan reverb:start"},
	} {
		unit, ok := out.Units[w.unit]
		if !ok || !strings.Contains(string(unit), w.command) {
			t.Errorf("%s isn't rendered to run %q:\n%s", w.unit, w.command, unit)
		}
		if !slices.Contains(out.Enable, w.unit) || !slices.Contains(out.Start, w.unit) {
			t.Errorf("%s isn't enabled and started: %v %v", w.unit, out.Enable, out.Start)
		}
	}
	if _, ok := out.Units[c.Base+".service"]; !ok {
		t.Errorf("PHP-FPM isn't rendered: %v", slices.Sorted(mapsKeys(out.Units)))
	}
}

func TestRenderLegacyPHP(t *testing.T) {
	c := configFor(t, testID(4), SiteSpec{
		Name: "old", Domains: []SiteDomain{{Name: "old.example.net"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "7.4"},
	}, SiteStatus{})
	golden(t, "legacy-php.txt", renderAll(t, c))
}

func TestRenderPython(t *testing.T) {
	st := verified("app.example.com")
	st.EntryPoints = map[string]string{"wsgi": "shop.wsgi", "asgi": "shop.asgi:application"}
	c := configFor(t, testID(5), SiteSpec{
		Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackPython, Framework: "django", Runtime: RuntimeRef{Version: "3.13"},
		Source: SiteSource{Type: SourceUpload}, Release: "r1",
	}, st)
	golden(t, "django.txt", renderAll(t, c))
}

func TestRenderStaticWithRules(t *testing.T) {
	c := configFor(t, testID(6), SiteSpec{
		Name: "docs", Domains: []SiteDomain{{Name: "docs.example.com"}}, Stack: StackStatic,
		Rules: SiteRules{
			Headers:    []HeaderRule{{Name: "X-Robots-Tag", Value: "noarchive"}},
			Protected:  []ProtectedPath{{Path: "/internal", Users: []string{"ann"}}},
			Access:     []AccessRule{{Path: "/internal", Allow: []string{"198.51.100.0/24"}}},
			CORS:       &CORSRule{Origins: []string{"https://app.example.com"}},
			Hotlink:    &HotlinkRule{},
			ErrorPages: []ErrorPage{{Status: 404, Body: "<h1>Not here</h1>"}},
		},
	}, verified("docs.example.com"), func(in *siteInputs) {
		in.Credentials = credentials{"/internal": {"ann": "$2a$10$7EqJtq98hPqEX7fNZaFWoOhi5BWgeQ0Q6nKkS7LmTQ5Q5yYQZj1Wy"}}
	})
	golden(t, "static-rules.txt", renderAll(t, c))
}

// The edge serves a framework's own files itself, such as Next.js's
// /_next/static, apart from the app, so the site's rules hold for them as
// for the rest of it: who may reach them, its protected paths, bots and
// firewall, and the look of the edge's pages there.
func TestFrameworkFilesKeepTheSitesRules(t *testing.T) {
	for _, fw := range []struct {
		stack                    Stack
		framework, version, path string
	}{
		{StackNode, "nextjs", "", "/_next/static"},
		{StackPython, "django", "3.13", "/static"},
		{StackRuby, "rails", "3.3", "/assets"},
	} {
		st := verified("app.example.com")
		st.EntryPoints = map[string]string{"wsgi": "app.wsgi"}
		c := configFor(t, testID(40), SiteSpec{
			Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: fw.stack, Framework: fw.framework,
			Runtime: RuntimeRef{Version: fw.version}, Source: SiteSource{Type: SourceUpload}, Release: "r1",
			Rules: SiteRules{
				Protected: []ProtectedPath{{Path: "/", Users: []string{"ann"}}},
				Access:    []AccessRule{{Deny: []string{"192.0.2.0/24"}}},
				Bots:      &BotRules{AI: "block"}, WAF: "block",
			},
		}, st, func(in *siteInputs) {
			in.Credentials = credentials{"/": {"ann": "$2a$10$7EqJtq98hPqEX7fNZaFWoOhi5BWgeQ0Q6nKkS7LmTQ5Q5yYQZj1Wy"}}
		})
		routes, err := siteRoutes(c)
		if err != nil {
			t.Fatal(err)
		}
		var main *edge.Rules
		static := 0
		for _, r := range routes {
			switch {
			case r.ID == "main":
				main = r.Rules
			case r.Handler.Type == edge.HandleStatic && r.Path == fw.path:
				static++
				if r.Rules == nil || len(r.Rules.Protected) != 1 || len(r.Rules.Access) != 1 || r.Rules.Bots == nil || r.Rules.WAF != edge.WAFBlock || r.Rules.ErrorTemplate == "" {
					t.Errorf("%s: the route %s serves %s without the site's rules: %+v", fw.framework, r.ID, fw.path, r.Rules)
				}
			}
		}
		if static == 0 || main == nil {
			t.Fatalf("%s: no route serves %s, or the site has no main route: %+v", fw.framework, fw.path, routes)
		}
	}
}

// The edge reads every account's sites, and an account can make anything
// below its own directory a link, so every route the edge serves a site's
// files on keeps them within the account's directory.
func TestSitesFilesStayInTheirAccount(t *testing.T) {
	sites := []SiteSpec{
		{Name: "docs", Domains: []SiteDomain{{Name: "docs.example.com"}}, Stack: StackStatic},
		{Name: "blog", Domains: []SiteDomain{{Name: "example.org"}}, Stack: StackPHP, Framework: "wordpress", Runtime: RuntimeRef{Version: "8.4"}},
		{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackPython, Framework: "django", Runtime: RuntimeRef{Version: "3.13"},
			Source: SiteSource{Type: SourceUpload}, Release: "r1"},
	}
	for i, spec := range sites {
		st := verified(spec.Domains[0].Name)
		st.EntryPoints = map[string]string{"wsgi": "shop.wsgi", "asgi": "shop.asgi:application"}
		c := configFor(t, testID(20+i), spec, st)
		routes, err := siteRoutes(c)
		if err != nil {
			t.Fatal(err)
		}
		files := 0
		for _, r := range routes {
			h := r.Handler
			if h.Type != edge.HandleStatic && h.Type != edge.HandleFastCGI {
				continue
			}
			files++
			if h.Within != system.AccountDir("acme") || !strings.HasPrefix(h.Root, h.Within+"/") {
				t.Errorf("%s: route %s serves %s within %q", spec.Name, r.ID, h.Root, h.Within)
			}
		}
		if files == 0 {
			t.Errorf("%s: no route serves its files: %+v", spec.Name, routes)
		}
	}
}

func TestRenderApache(t *testing.T) {
	a := configFor(t, testID(7), SiteSpec{Name: "legacy", Domains: []SiteDomain{{Name: "legacy.example.com"}}, Stack: StackApache, Runtime: RuntimeRef{Version: "8.3"}}, verified("legacy.example.com"))
	b := configFor(t, testID(8), SiteSpec{Name: "forum", Domains: []SiteDomain{{Name: "forum.example.com"}}, Stack: StackApache, Runtime: RuntimeRef{Version: "8.2"}}, verified("forum.example.com"))
	conf := apacheConfig{Account: "acme", Port: apachePort([]*siteConfig{a, b}), Sites: []*siteConfig{a, b}, Binary: system.PackagedRacksail}
	units, enable, err := apacheUnits(conf)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "=== %s\n%s\n", apacheConfPath("acme"), renderApacheConf(conf))
	for _, name := range slices.Sorted(mapsKeys(units)) {
		fmt.Fprintf(&out, "=== unit %s\n%s\n", name, units[name])
	}
	fmt.Fprintf(&out, "=== enable %s\n", strings.Join(enable, " "))
	golden(t, "apache.txt", out.Bytes())
}
