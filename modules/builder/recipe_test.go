package builder

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to write it)", err)
	}
	if string(want) != string(got) {
		t.Errorf("%s differs from what is rendered now (run go test -update after an intended change):\n%s", name, got)
	}
}

func TestNormalizingFillsInWhatRecipesLeaveOut(t *testing.T) {
	s := RecipeSpec{Runtime: " PHP ", Version: "7.4", Extensions: []RecipeExtension{{Name: "redis"}, {Name: "mailparse"}, {Name: "intl"}}, Flags: []string{"zts", "debug"}}
	normalizeRecipe(&s)
	// A line stays a line, and builds its newest release.
	if s.Runtime != PHP || s.Version != "7.4" || s.Content().Version != "7.4.33" {
		t.Errorf("runtime %q version %q builds %q", s.Runtime, s.Version, s.Content().Version)
	}
	// An extension from PECL gets the release that its build for the line
	// starts with, which new releases go before.
	php, _ := LookupRelease(PHP, "7.4.33")
	first := func(name string) string {
		ext, _ := LookupExtension(name)
		build, _ := ExtensionBuildFor(ext, php)
		return build.PECL[0].Version
	}
	var names []string
	for _, e := range s.Extensions {
		names = append(names, e.Name+"@"+e.Version)
	}
	if got, want := strings.Join(names, " "), "intl@ mailparse@"+first("mailparse")+" mbstring@ redis@"+first("redis"); got != want || first("redis") == "" {
		t.Errorf("extensions: %s, not %s", got, want)
	}
	if strings.Join(s.Flags, ",") != "debug,zts" {
		t.Errorf("flags: %v", s.Flags)
	}
	// The same recipe, written another way, is the same build.
	other := RecipeSpec{Runtime: PHP, Version: "7.4.33", Extensions: []RecipeExtension{{Name: "mbstring"}, {Name: "intl"}, {Name: "redis", Version: first("redis")}, {Name: "mailparse"}}, Flags: []string{"zts", "debug"}}
	if s.Hash() != other.Hash() {
		t.Error("two ways of writing a recipe have different hashes")
	}
	changed := other
	changed.Ini = map[string]string{"memory_limit": "256M"}
	if changed.Hash() == other.Hash() {
		t.Error("php.ini defaults don't change the hash")
	}
	use := other
	use.Restart = []string{"racksail-site-a-php.service"}
	if use.Hash() != other.Hash() {
		t.Error("what restarts on a build changes its hash")
	}
	if !ValidHash(other.Hash()) {
		t.Errorf("hash %q", other.Hash())
	}
}

// The hash of a recipe is its identity across servers: a release of
// Racksail that changes it has every server build the recipe again, and
// the builds workflow publish it again, so the golden file shows when a
// change does.
func TestHashIsStable(t *testing.T) {
	s := RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "redis", Version: "6.3.0"}}}
	golden(t, "hash-php-8.4.txt", []byte(s.Hash()+"\n"))
	newest, _ := LatestRelease(PHP, "8.4")
	release := RecipeSpec{Runtime: PHP, Version: newest.Version, Extensions: []RecipeExtension{{Name: "intl"}, {Name: "redis"}}}
	line := RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "redis"}}}
	if line.Hash() != release.Hash() {
		t.Error("a recipe that names a line doesn't build its newest release")
	}
}

// What builds a recipe is part of its hash: options of the configure
// scripts, the packages of its build root and the build scripts, so a fix
// there builds the recipe again everywhere.
func TestHashCoversHowRecipesBuild(t *testing.T) {
	s := RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "redis"}, {Name: "gd"}}}
	normalizeRecipe(&s)
	before := s.Hash()
	ext, _ := LookupExtension("redis")
	saved := ext.Builds[len(ext.Builds)-1].PECL[0].Configure
	ext.Builds[len(ext.Builds)-1].PECL[0].Configure = append(slices.Clone(saved), "--enable-redis-igbinary")
	if s.Hash() == before {
		t.Error("the options a PECL package is configured with don't change the hash")
	}
	ext.Builds[len(ext.Builds)-1].PECL[0].Configure = saved
	if s.Hash() != before {
		t.Fatal("the hash didn't come back with the options")
	}
	savedRoot := slices.Clone(rootPackages)
	rootPackages = append(rootPackages, "libfoo-dev")
	if s.Hash() == before {
		t.Error("the packages of the build root don't change the hash")
	}
	rootPackages = savedRoot
	gd, _ := LookupExtension("gd")
	b := &gd.Builds[len(gd.Builds)-1]
	savedConfigure := b.Configure
	b.Configure = append(slices.Clone(savedConfigure), "--with-xpm")
	if s.Hash() == before {
		t.Error("the configure options of an extension PHP comes with don't change the hash")
	}
	b.Configure = savedConfigure
	if s.Hash() != before {
		t.Error("the hash didn't come back")
	}
}

func fieldPaths(err error) []string {
	var e *i18n.Error
	if !errors.As(err, &e) {
		return nil
	}
	var out []string
	for _, f := range e.Fields {
		out = append(out, f.Path+" "+string(f.Code))
	}
	return out
}

func TestValidation(t *testing.T) {
	ctx := context.Background()
	check := func(s RecipeSpec) []string {
		obj := &store.Object[RecipeSpec, RecipeStatus]{Spec: s}
		obj.Scope = store.ServerScope()
		return fieldPaths(validateRecipe(ctx, obj, nil))
	}
	cases := []struct {
		name string
		spec RecipeSpec
		want []string
	}{
		{"fine", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "redis", Version: "6.3.0"}}}, nil},
		{"unknown runtime", RecipeSpec{Runtime: "perl", Version: "5.40.0"}, []string{"spec.runtime core.bad_value"}},
		{"unknown version", RecipeSpec{Runtime: PHP, Version: "4.4.9"}, []string{"spec.version builder.unknown_version"}},
		{"a line", RecipeSpec{Runtime: PHP, Version: "8.4"}, nil},
		{"a line the builder lacks", RecipeSpec{Runtime: PHP, Version: "4.4"}, []string{"spec.version builder.unknown_version"}},
		{"neither", RecipeSpec{Runtime: PHP, Version: "8"}, []string{"spec.version builder.version_form"}},
		{"unknown extension", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "nope"}}}, []string{"spec.extensions[0].name builder.unknown_extension"}},
		{"unavailable extension", RecipeSpec{Runtime: PHP, Version: "8.5.11", Extensions: []RecipeExtension{{Name: "imap", Version: "1.0.3"}}}, []string{"spec.extensions[0].name builder.needs_package"}},
		{"not in the line", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "mysql"}}}, []string{"spec.extensions[0].name builder.not_in_line"}},
		{"library too old", RecipeSpec{Runtime: PHP, Version: "7.1.33", Extensions: []RecipeExtension{{Name: "rdkafka", Version: "6.0.5"}}}, []string{"spec.extensions[0].name builder.needs_library"}},
		{"wrong release", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "redis", Version: "4.3.0"}}}, []string{"spec.extensions[0].version builder.unknown_release"}},
		{"no release", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "redis"}}}, []string{"spec.extensions[0].version builder.unknown_release"}},
		{"version of a bundled one", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl", Version: "1.0"}}}, []string{"spec.extensions[0].version builder.no_version"}},
		{"twice", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "intl"}}}, []string{"spec.extensions[1].name builder.duplicate"}},
		{"missing requirement", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "mailparse", Version: "3.2.0"}}}, []string{"spec.extensions[0].name builder.needs_extension"}},
		{"extensions of node", RecipeSpec{Runtime: Node, Version: "24.22.0", Extensions: []RecipeExtension{{Name: "intl"}}}, []string{"spec.extensions builder.php_only"}},
		{"ini of ruby", RecipeSpec{Runtime: Ruby, Version: "3.4.11", Ini: map[string]string{"a": "b"}}, []string{"spec.ini builder.php_only"}},
		{"unknown flag", RecipeSpec{Runtime: Node, Version: "24.22.0", Flags: []string{"zts"}}, []string{"spec.flags[0] builder.unknown_flag"}},
		{"flag too early", RecipeSpec{Runtime: PHP, Version: "7.1.33", Flags: []string{"argon2"}}, []string{"spec.flags[0] builder.not_in_line"}},
		{"bad ini key", RecipeSpec{Runtime: PHP, Version: "8.4.26", Ini: map[string]string{"bad key": "1"}}, []string{"spec.ini.bad key builder.bad_ini_key"}},
		{"bad ini value", RecipeSpec{Runtime: PHP, Version: "8.4.26", Ini: map[string]string{"error_log": "a\"\nb"}}, []string{"spec.ini.error_log builder.bad_ini_value"}},
		{"bad unit", RecipeSpec{Runtime: PHP, Version: "8.4.26", Restart: []string{"not a unit"}}, []string{"spec.restart[0] builder.bad_unit"}},
		{"not Racksail's", RecipeSpec{Runtime: PHP, Version: "8.4.26", Restart: []string{"ssh.service"}}, []string{"spec.restart[0] builder.bad_unit"}},
		{"the platform's", RecipeSpec{Runtime: PHP, Version: "8.4.26", Restart: []string{"racksail-edge.service", "racksail-build-0123456789ab.service"}},
			[]string{"spec.restart[0] builder.platform_unit", "spec.restart[1] builder.platform_unit"}},
		{"a site's", RecipeSpec{Runtime: PHP, Version: "8.4.26", Restart: []string{"racksail-site-blog-www.service"}}, nil},
		{"bad check", RecipeSpec{Runtime: PHP, Version: "8.4.26", Checks: []reconcile.HealthCheck{{Name: "site", Type: "ftp", Target: "x"}}}, []string{"spec.checks[0] builder.bad_check"}},
		{"check too long", RecipeSpec{Runtime: PHP, Version: "8.4.26", Checks: []reconcile.HealthCheck{{Name: "site", Type: reconcile.CheckHTTP, Target: "http://127.0.0.1/", Timeout: 2 * time.Minute}}},
			[]string{"spec.checks[0].timeout builder.check_timeout"}},
		{"a unit the server's recipe checks", RecipeSpec{Runtime: PHP, Version: "8.4.26", Checks: []reconcile.HealthCheck{{Name: "edge", Type: reconcile.CheckUnit, Target: "racksail-edge.service"}}}, nil},
	}
	for _, c := range cases {
		if got := check(c.spec); strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// On a recipe of an account, a check of a unit checks one it restarts.
	account := func(s RecipeSpec) []string {
		obj := &store.Object[RecipeSpec, RecipeStatus]{Spec: s}
		obj.Scope = store.AccountScope(store.NewID("acct"))
		return fieldPaths(validateRecipe(ctx, obj, nil))
	}
	own := RecipeSpec{Runtime: PHP, Version: "8.4.26", Restart: []string{"racksail-site-blog-www.service"},
		Checks: []reconcile.HealthCheck{{Name: "php", Type: reconcile.CheckUnit, Target: "racksail-site-blog-www.service"}}}
	if got := account(own); len(got) != 0 {
		t.Errorf("an account's recipe checking its own unit: %v", got)
	}
	own.Checks[0].Target = "racksail-edge.service"
	if got := account(own); strings.Join(got, "|") != "spec.checks[0].target builder.unit_check" {
		t.Errorf("an account's recipe checking another unit: %v", got)
	}
}

// Messages say why something can't be built with the parameters screens
// translate them with.
func TestValidationSpeaksInCodes(t *testing.T) {
	obj := &store.Object[RecipeSpec, RecipeStatus]{Spec: RecipeSpec{Runtime: Ruby, Version: "3.1.7", Flags: []string{"yjit"}}}
	var e *i18n.Error
	if !errors.As(validateRecipe(context.Background(), obj, nil), &e) || len(e.Fields) != 1 {
		t.Fatalf("validation: %v", e)
	}
	f := e.Fields[0]
	if f.Code != ErrNotInLine.Code || f.Params["runtime"] != "Ruby" || f.Params["line"] != "3.1" || f.Params["extension"] != "yjit" ||
		f.Message != "yjit isn't available for Ruby 3.1." {
		t.Errorf("field error: %+v", f)
	}
}

func TestDefaultsOfANewRecipe(t *testing.T) {
	obj := &store.Object[RecipeSpec, RecipeStatus]{Spec: RecipeSpec{Runtime: PHP, Version: "5.4", Extensions: []RecipeExtension{{Name: "opcache"}, {Name: "redis"}}}}
	if err := defaultRecipe(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
	if obj.Spec.Version != "5.4" || obj.Spec.Content().Version != "5.4.45" || obj.Spec.Extensions[0].Version != "7.0.5" || obj.Spec.Extensions[1].Version != "4.3.0" {
		t.Errorf("defaults: %+v", obj.Spec)
	}
	if err := validateRecipe(context.Background(), obj, nil); err != nil {
		t.Error(err)
	}
}

// Settings that leave the days out keep the defaults, while a zero
// someone wrote stays.
func TestCacheSettingsDefaults(t *testing.T) {
	for _, c := range []struct {
		json          string
		unused, roots int
	}{
		{`{}`, 14, 30},
		{`{"localOnly":true}`, 14, 30},
		{`{"keepUnusedDays":0}`, 0, 30},
		{`{"keepUnusedDays":0,"keepRootsDays":0}`, 0, 0},
		{`{"keepUnusedDays":3,"keepRootsDays":7}`, 3, 7},
	} {
		r := &store.Resource{Spec: json.RawMessage(c.json)}
		r.Kind = Cache.Name()
		if err := Cache.Default(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		got, err := Cache.Decode(r)
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.KeepUnusedDays != c.unused || got.Spec.KeepRootsDays != c.roots {
			t.Errorf("%s: keeps %d and %d days", c.json, got.Spec.KeepUnusedDays, got.Spec.KeepRootsDays)
		}
	}
}
