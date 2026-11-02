package web

import (
	"context"
	"path"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A site asks the builder for its runtime only where the builder builds
// it, never with a build it names itself, at a version the builder can
// name, and with extensions the builder checks by name.
func TestValidateBuilderSites(t *testing.T) {
	ok := SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "5.6", Builder: true}, PHP: PHPSettings{Extensions: []string{"mcrypt", "redis"}}}
	check := func(change func(*SiteSpec)) error {
		spec := ok
		spec.PHP.Extensions = slices.Clone(ok.PHP.Extensions)
		change(&spec)
		obj := &store.Object[SiteSpec, SiteStatus]{Spec: spec}
		if err := defaultSite(context.Background(), obj); err != nil {
			return err
		}
		return validateSite(context.Background(), obj, nil)
	}
	for name, change := range map[string]func(*SiteSpec){
		"an old line no package has": func(*SiteSpec) {},
		"an exact release":           func(s *SiteSpec) { s.Runtime.Version = "8.4.26" },
		"Node.js's major line": func(s *SiteSpec) {
			*s = SiteSpec{Name: "app", Stack: StackNode, Port: 30000, Runtime: RuntimeRef{Version: "24", Builder: true}}
		},
		"no version, the default": func(s *SiteSpec) { s.Runtime.Version = "" },
	} {
		if err := check(change); err != nil {
			t.Errorf("%s is refused: %v %+v", name, err, i18n.From(err).Fields)
		}
	}
	for name, tc := range map[string]struct {
		change func(*SiteSpec)
		field  string
	}{
		"a runtime the builder doesn't build": {func(s *SiteSpec) {
			*s = SiteSpec{Name: "app", Stack: StackBun, Port: 30000, Runtime: RuntimeRef{Builder: true}}
		}, "spec.runtime.builder"},
		"a stack without a runtime": {func(s *SiteSpec) { *s = SiteSpec{Name: "docs", Stack: StackStatic, Runtime: RuntimeRef{Builder: true}} }, "spec.runtime"},
		"a build it names as well": {func(s *SiteSpec) {
			s.Runtime.Build = "1aa4210709c2eca3f6288662ccfdd38f2662038ad8d8dbf32ee0da0b7714cd74"
		}, "spec.runtime.build"},
		"a version that isn't one":       {func(s *SiteSpec) { s.Runtime.Version = "latest" }, "spec.runtime.version"},
		"an extension that isn't a name": {func(s *SiteSpec) { s.PHP.Extensions = []string{"Redis 6"} }, "spec.php.extensions[0]"},
	} {
		err := check(tc.change)
		if !slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return f.Path == tc.field }) {
			t.Errorf("%s: %v, not at %s", name, err, tc.field)
		}
	}
	// Without the builder, extensions are those Racksail installs.
	if err := check(func(s *SiteSpec) { s.Runtime = RuntimeRef{Version: "8.4"} }); err == nil {
		t.Error("mcrypt was accepted for the packaged PHP")
	}
}

// What a site asks the builder for: its version, a Node.js major line as
// the builder's newest line of it, and for PHP the extensions every PHP
// site gets where its version has them, with its own.
func TestBuildRecipes(t *testing.T) {
	offers := []capabilities.RuntimeOffer{
		{Runtime: "php", Versions: []capabilities.RuntimeVersion{
			{Version: "5.6.40", Line: "5.6", Latest: true, Extensions: []capabilities.RuntimeOption{
				{Name: "mysqli", Available: true}, {Name: "opcache", Available: true}, {Name: "intl", Available: false, Reason: "needs_package"},
			}},
			{Version: "8.4.25", Line: "8.4"},
			{Version: "8.4.26", Line: "8.4", Latest: true, Extensions: []capabilities.RuntimeOption{
				{Name: "mysqli", Available: true}, {Name: "intl", Available: true}, {Name: "redis", Available: true},
			}},
		}},
		{Runtime: "node", Versions: []capabilities.RuntimeVersion{
			{Version: "22.21.1", Line: "22.21", Latest: true}, {Version: "24.10.0", Line: "24.10", Latest: true}, {Version: "24.11.1", Line: "24.11", Latest: true},
		}},
	}
	names := func(r capabilities.RuntimeRecipe) []string {
		var out []string
		for _, e := range r.Extensions {
			out = append(out, e.Name)
		}
		return out
	}
	php := SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4", Builder: true}, PHP: PHPSettings{Extensions: []string{"redis", "intl"}}}
	if r := buildRecipe(offers, php); r.Runtime != "php" || r.Version != "8.4" || !slices.Equal(names(r), []string{"intl", "mysqli", "redis"}) {
		t.Errorf("PHP 8.4: %+v", r)
	}
	php.Runtime.Version = "5.6"
	php.PHP.Extensions = nil
	if r := buildRecipe(offers, php); !slices.Equal(names(r), []string{"mysqli", "opcache"}) {
		t.Errorf("PHP 5.6 asks for %v", names(r))
	}
	node := SiteSpec{Name: "app", Stack: StackNode, Runtime: RuntimeRef{Version: "24", Builder: true}}
	if r := buildRecipe(offers, node); r.Runtime != "node" || r.Version != "24.11" || len(r.Extensions) != 0 {
		t.Errorf("Node.js 24: %+v", r)
	}
	node.Runtime.Version = "24.10.0"
	if r := buildRecipe(offers, node); r.Version != "24.10.0" {
		t.Errorf("Node.js 24.10.0: %+v", r)
	}
}

// What restarts on a new build, and what checks it: the services that run
// the site's runtime, checked where they keep running.
func TestBuildUses(t *testing.T) {
	c := &siteConfig{Stack: StackPHP, Base: "racksail-site-acme-shop", Processes: []procConfig{{Name: "queue", Type: ProcessWorker, Instances: 2}}}
	restart, checks := buildUses(c)
	if !slices.Equal(restart, []string{"racksail-site-acme-shop.service", "racksail-site-acme-shop-worker-queue-1.service", "racksail-site-acme-shop-worker-queue-2.service"}) {
		t.Errorf("a sleeping PHP site restarts %v", restart)
	}
	for _, ch := range checks {
		if ch.Type != reconcile.CheckUnit || ch.Target == "racksail-site-acme-shop.service" {
			t.Errorf("a sleeping site's PHP is checked: %+v", ch)
		}
	}
	if len(checks) != 2 {
		t.Errorf("the workers' checks: %+v", checks)
	}
	c.AlwaysOn = true
	if _, checks := buildUses(c); !slices.ContainsFunc(checks, func(ch reconcile.HealthCheck) bool { return ch.Target == "racksail-site-acme-shop.service" }) {
		t.Errorf("an always-on site's PHP isn't checked: %+v", checks)
	}
	node := &siteConfig{Stack: StackNode, Base: "racksail-site-acme-app", Processes: []procConfig{{Name: "web", Type: ProcessWeb, Instances: 20}}}
	if restart, _ := buildUses(node); len(restart) != maxBuildRestarts || restart[1] != "racksail-site-acme-app-web-2.service" {
		t.Errorf("twenty copies restart %v", restart)
	}
}

// What the builder refuses of a site's build is said at the site's own
// settings.
func TestBuildFields(t *testing.T) {
	spec := SiteSpec{Runtime: RuntimeRef{Version: "8.4", Builder: true}, PHP: PHPSettings{Extensions: []string{"redis", "imap"}}}
	err := i18n.Invalid(
		i18n.FieldError{Path: "spec.version", Code: "builder.unknown_version", Message: "no such version"},
		i18n.FieldError{Path: "spec.extensions[3].name", Code: "builder.needs_package", Message: "imap needs c-client", Params: map[string]any{"extension": "imap"}},
		i18n.FieldError{Path: "spec.flags[0]", Code: "builder.unknown_flag", Message: "no flag"},
	)
	var paths []string
	for _, f := range i18n.From(buildFields(err, spec)).Fields {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, []string{"spec.runtime.version", "spec.php.extensions[1]", "spec.runtime.builder"}) {
		t.Errorf("the fields: %v", paths)
	}
	other := i18n.ErrInternal.New()
	if got := buildFields(other, spec); got != error(other) {
		t.Errorf("another error became %v", got)
	}
}

// A site asks the builder for something else when its runtime, version or
// extensions change, or it starts or stops asking.
func TestBuildKeys(t *testing.T) {
	php := SiteSpec{Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4", Builder: true}, PHP: PHPSettings{Extensions: []string{"redis", "intl"}}}
	same := php
	same.PHP.Extensions = []string{"intl", "redis", "intl"}
	same.AlwaysOn = true
	if buildKey(php) != buildKey(same) {
		t.Errorf("%q and %q differ", buildKey(php), buildKey(same))
	}
	for name, change := range map[string]func(*SiteSpec){
		"another version":   func(s *SiteSpec) { s.Runtime.Version = "8.3" },
		"another extension": func(s *SiteSpec) { s.PHP.Extensions = []string{"redis"} },
		"the packaged PHP":  func(s *SiteSpec) { s.Runtime.Builder = false },
	} {
		next := php
		change(&next)
		if buildKey(next) == buildKey(php) {
			t.Errorf("%s keeps the key %q", name, buildKey(php))
		}
	}
	if buildKey(SiteSpec{Stack: StackStatic}) != "" {
		t.Error("a static site asks for a build")
	}
}

// A runtime the builder makes runs from its link, with its programs where
// a build has them: PHP, Ruby and Python in the build's bin, and not
// where Racksail's packages or uv put them.
func TestBuiltRuntimePrograms(t *testing.T) {
	link := "/opt/racksail/runtimes/current/brcp_01k70000000000000000000001"
	for _, tc := range []struct {
		runtime, version, word, want string
	}{
		{RuntimePHP, "8.4", "php", link + "/bin/php"},
		{RuntimeRuby, "3.3", "ruby", link + "/bin/ruby"},
		{RuntimePython, "3.13", "python", link + "/bin/python3"},
		{RuntimeNode, "24", "npm", link + "/bin/npm"},
	} {
		c := &siteConfig{Runtime: &resolvedRuntime{Name: tc.runtime, Version: tc.version, Dir: link, Build: "aa", Recipe: "brcp_01k70000000000000000000001", Active: "aa"}}
		if got := c.resolveArgv([]string{tc.word, "--version"}); got[0] != tc.want || got[1] != "--version" {
			t.Errorf("%s runs %v, want %s", tc.word, got, tc.want)
		}
		if got := programsOf(c)[tc.word]; len(got) == 0 || got[0] != tc.want {
			t.Errorf("the programs table has %s at %v, want %s", tc.word, got, tc.want)
		}
	}
	uv := &siteConfig{Runtime: stockRuntime(RuntimePython, "3.13", "", time.Now())}
	if got := uv.resolveArgv([]string{"python"}); got[0] != path.Join(uv.Runtime.Dir, "current", "bin", "python3") {
		t.Errorf("uv's Python runs %v", got)
	}
}
