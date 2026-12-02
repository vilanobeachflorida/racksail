package web

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// facts builds what detection reads from a release's files.
func facts(files map[string]string) fileFacts {
	f := fileFacts{Exists: map[string]bool{}, Contents: map[string]string{}}
	for name, content := range files {
		f.Exists[name] = true
		if slices.Contains(manifestFiles, name) {
			f.Contents[name] = content
		}
	}
	return f
}

// Every preset is detected from the files its projects have.
func TestDetectEveryFramework(t *testing.T) {
	cases := map[string]map[string]string{
		"wordpress": {"wp-config-sample.php": "", "index.php": ""},
		"laravel":   {"artisan": "", "composer.json": `{"require":{"laravel/framework":"^12.0"}}`},
		"symfony":   {"composer.json": `{"require":{"symfony/framework-bundle":"7.3.*"}}`},
		"drupal":    {"composer.json": `{"require":{"drupal/core-recommended":"^11"}}`},
		"joomla":    {"administrator/manifests/files/joomla.xml": "", "index.php": ""},
		"magento":   {"bin/magento": "", "composer.json": `{}`},
		"nextjs":    {"package.json": `{"dependencies":{"next":"16.0.0","react":"19"}}`},
		"nuxt":      {"package.json": `{"dependencies":{"nuxt":"^4"}}`},
		"astro":     {"package.json": `{"dependencies":{"astro":"^5"}}`},
		"sveltekit": {"package.json": `{"devDependencies":{"@sveltejs/kit":"^2"}}`},
		"nestjs":    {"package.json": `{"dependencies":{"@nestjs/core":"^11"}}`},
		"express":   {"package.json": `{"dependencies":{"express":"^5"}}`},
		"django":    {"manage.py": `os.environ.setdefault("DJANGO_SETTINGS_MODULE", "shop.settings")`, "requirements.txt": "django"},
		"fastapi":   {"pyproject.toml": "[project]\ndependencies = [\"fastapi\", \"uvicorn\"]"},
		"flask":     {"requirements.txt": "Flask==3.1", "app.py": ""},
		"rails":     {"Gemfile": "gem 'rails', '~> 8.0'", "config/application.rb": ""},
		"hugo":      {"hugo.toml": "", "content": ""},
		"jekyll":    {"Gemfile": "gem \"jekyll\"", "_config.yml": ""},
		"eleventy":  {"package.json": `{"devDependencies":{"@11ty/eleventy":"^3"}}`},
	}
	if len(cases) != len(Presets) {
		t.Fatalf("%d cases for %d presets", len(cases), len(Presets))
	}
	for _, p := range Presets {
		files, ok := cases[p.ID]
		if !ok {
			t.Errorf("no case for %s", p.ID)
			continue
		}
		d := detect(facts(files))
		if d.Framework != p.ID || d.Stack != p.Stack {
			t.Errorf("%s detected as %q on %q", p.ID, d.Framework, d.Stack)
		}
	}
	if d := detect(facts(map[string]string{"manage.py": `os.environ.setdefault("DJANGO_SETTINGS_MODULE", "shop.settings")`})); d.Hints["wsgi"] != "shop.wsgi" {
		t.Errorf("Django's WSGI module is %q", d.Hints["wsgi"])
	}
}

// Files of no framework still say which stack they need.
func TestDetectStacks(t *testing.T) {
	for want, files := range map[Stack]map[string]string{
		StackApache: {".htaccess": "", "index.php": ""},
		StackPHP:    {"index.php": ""},
		StackDeno:   {"deno.json": "{}"},
		StackBun:    {"bun.lock": ""},
		StackNode:   {"package.json": "{}"},
		StackPython: {"requirements.txt": "requests"},
		StackRuby:   {"Gemfile": "gem 'sinatra'"},
		StackStatic: {"index.html": ""},
	} {
		if d := detect(facts(files)); d.Stack != want || d.Framework != "" {
			t.Errorf("%v: %q %q", files, d.Framework, d.Stack)
		}
	}
}

// Commands are split as a shell would, without a shell's operators.
func TestCommands(t *testing.T) {
	words, err := checkCommand(`php artisan queue:work --sleep=3 --queue="high,default"`)
	if err != nil || !slices.Equal(words, []string{"php", "artisan", "queue:work", "--sleep=3", "--queue=high,default"}) {
		t.Errorf("%q %v", words, err)
	}
	for _, bad := range []string{"npm ci && npm run build", "echo hi > out", "cat a | grep b", "sleep 1; rm -rf /", "`id`", "$(id)", `"unclosed`} {
		if _, err := checkCommand(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if got := expand([]string{"--port={port}", "{socket}"}, map[string]string{"port": "8080", "socket": "/run/s.sock"}); !slices.Equal(got, []string{"--port=8080", "/run/s.sock"}) {
		t.Errorf("expanded to %q", got)
	}
}

// Crontab lines become the calendar events systemd runs them at.
func TestCronToCalendar(t *testing.T) {
	cases := map[string][]string{
		"*/15 * * * *":       {"*-*-* *:00/15:00"},
		"0 3 * * *":          {"*-*-* 03:00:00"},
		"30 2 * * mon-fri":   {"Mon,Tue,Wed,Thu,Fri *-*-* 02:30:00"},
		"0 0 1,15 * *":       {"*-*-01,15 00:00:00"},
		"0 12 1 * sun":       {"*-*-01 12:00:00", "Sun *-*-* 12:00:00"},
		"@daily":             {"*-*-* 00:00:00"},
		"Mon *-*-* 04:00:00": {"Mon *-*-* 04:00:00"},
	}
	for when, want := range cases {
		got, err := calendarEvents(when)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %q %v, want %q", when, got, err, want)
		}
	}
	for _, bad := range []string{"61 * * * *", "* * * * 8", "every day", "* * *"} {
		if _, err := calendarEvents(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// A site's rules become the edge's: redirects, headers, access and the
// page cache with the framework's cookies.
func TestEdgeRules(t *testing.T) {
	rules := SiteRules{
		Redirects: []RedirectRule{{From: "/old", To: "/new", Code: 301}},
		Access:    []AccessRule{{Path: "/admin", Allow: []string{"203.0.113.0/24"}}},
		Cache:     &CacheRule{Enabled: true, TTLSeconds: 300},
		WAF:       "block",
		Bots:      &BotRules{AI: "block"},
	}
	wp, _ := presetByID("wordpress")
	r, err := edgeRules(rules, ruleContext{SiteName: "Shop", Preset: &wp, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("the edge refuses the rules: %v", err)
	}
	if len(r.Redirects) != 1 || r.WAF != edge.WAFBlock || r.Cache == nil || r.Cache.TTL == 0 {
		t.Errorf("rules: %+v", r)
	}
	if !slices.Contains(r.Cache.BypassCookies, "wordpress_logged_in_") {
		t.Errorf("WordPress's sign-in cookie doesn't bypass the cache: %v", r.Cache.BypassCookies)
	}
	if r.Bots == nil || len(r.Access) != 1 {
		t.Errorf("bots %+v, access %+v", r.Bots, r.Access)
	}
}

// Bots a site counts in a class besides those Racksail knows reach the
// edge, which tells clients apart by them, and those counted as AI
// crawlers are asked to stay out by robots.txt's block-ai mode, once each.
func TestEdgeRulesAddedBots(t *testing.T) {
	rules := SiteRules{
		Bots:   &BotRules{UserAgents: BotUserAgents{AI: []string{"Helper-User", "gptbot"}, Other: []string{"Fetcher/2"}}},
		Robots: &RobotsRule{Mode: "block-ai"},
	}
	r, err := edgeRules(rules, ruleContext{SiteName: "Shop", Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("the edge refuses the rules: %v", err)
	}
	if r.Bots == nil || !slices.Equal(r.Bots.UserAgents.AI, []string{"Helper-User", "gptbot"}) || !slices.Equal(r.Bots.UserAgents.Other, []string{"Fetcher/2"}) {
		t.Fatalf("the edge's bot policy = %+v", r.Bots)
	}
	if got := r.Bots.UserAgents.Classify("Helper-User/1.0; +helper-user@example.com"); got != edge.BotAI {
		t.Errorf("the added crawler is %s at the edge", got)
	}
	var robots string
	for _, a := range r.Answers {
		if a.Path == "/robots.txt" {
			robots = a.Body
		}
	}
	if !strings.Contains(robots, "User-agent: Helper-User\n") || strings.Count(strings.ToLower(robots), "user-agent: gptbot\n") != 1 || strings.Contains(robots, "Fetcher/2") {
		t.Errorf("robots.txt keeping AI crawlers out:\n%s", robots)
	}
	if !strings.HasSuffix(robots, "Disallow: /\n\nUser-agent: *\nAllow: /\n") {
		t.Errorf("robots.txt lets everyone else in:\n%s", robots)
	}
	if got := robotsTxt(&RobotsRule{Mode: "block-all"}, []string{"Helper-User"}); got != "User-agent: *\nDisallow: /\n" {
		t.Errorf("robots.txt keeping every crawler out = %q", got)
	}
}

// Specs that can't work are refused before anything is planned.
func TestValidateSite(t *testing.T) {
	ok := SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackNode, Port: 30000,
		Processes: []Process{{Name: "web", Command: "node server.js"}}}
	check := func(change func(*SiteSpec)) error {
		spec := ok
		spec.Domains = slices.Clone(ok.Domains)
		change(&spec)
		obj := &store.Object[SiteSpec, SiteStatus]{Spec: spec}
		if err := defaultSite(context.Background(), obj); err != nil {
			return err
		}
		return validateSite(context.Background(), obj, nil)
	}
	if err := check(func(*SiteSpec) {}); err != nil {
		t.Fatalf("a good site is refused: %v %+v", err, i18n.From(err).Fields)
	}
	for name, change := range map[string]func(*SiteSpec){
		"a bad domain":      func(s *SiteSpec) { s.Domains = []SiteDomain{{Name: "not a domain"}} },
		"a shell command":   func(s *SiteSpec) { s.Processes = []Process{{Name: "web", Command: "node a.js && node b.js"}} },
		"two web processes": func(s *SiteSpec) { s.Processes = append(s.Processes, Process{Name: "web", Command: "node b.js"}) },
		"a bad schedule":    func(s *SiteSpec) { s.Schedules = []Schedule{{Name: "x", When: "every day", Command: "node x.js"}} },
		"an unknown line":   func(s *SiteSpec) { s.Runtime.Version = "7" },
		"a bad repository":  func(s *SiteSpec) { s.Source = SiteSource{Type: SourceGit, Git: GitSource{URL: "file:///etc"}} },
		"a bot's bad name": func(s *SiteSpec) {
			s.Rules.Bots = &BotRules{UserAgents: BotUserAgents{AI: []string{"Helper\nDisallow: /"}}}
		},
	} {
		if err := check(change); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// Legacy runtimes are the lines past their end of life.
func TestLegacyLines(t *testing.T) {
	info, _ := runtimeInfo(RuntimePHP)
	var legacy []string
	now := time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)
	for _, l := range info.Lines {
		if l.Legacy(now) {
			legacy = append(legacy, l.Version)
		}
	}
	if !slices.Contains(legacy, "7.4") || !slices.Contains(legacy, "5.6") || slices.Contains(legacy, "8.4") {
		t.Errorf("legacy PHP lines: %v", legacy)
	}
	if info.defaultLine().Version != "8.4" {
		t.Errorf("the default PHP is %s", info.defaultLine().Version)
	}
	if !strings.HasPrefix(nodeArchive("24.22.0", "amd64").URL, "https://nodejs.org/dist/v24.22.0/") {
		t.Errorf("Node's archive: %s", nodeArchive("24.22.0", "amd64").URL)
	}
}
