package builder

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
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
	if s.Runtime != PHP || s.Version != "7.4.33" {
		t.Errorf("runtime %q version %q", s.Runtime, s.Version)
	}
	var names []string
	for _, e := range s.Extensions {
		names = append(names, e.Name+"@"+e.Version)
	}
	if got := strings.Join(names, " "); got != "intl@ mailparse@3.2.0 mbstring@ redis@6.3.0" {
		t.Errorf("extensions: %s", got)
	}
	if strings.Join(s.Flags, ",") != "debug,zts" {
		t.Errorf("flags: %v", s.Flags)
	}
	// The same recipe, written another way, is the same build.
	other := RecipeSpec{Runtime: PHP, Version: "7.4.33", Extensions: []RecipeExtension{{Name: "mbstring"}, {Name: "intl"}, {Name: "redis", Version: "6.3.0"}, {Name: "mailparse"}}, Flags: []string{"zts", "debug"}}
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

// The hash of a recipe is its identity across servers and releases of
// Racksail: it may only change with the bundle format.
func TestHashIsStable(t *testing.T) {
	s := RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "redis", Version: "6.3.0"}}}
	golden(t, "hash-php-8.4.txt", []byte(s.Hash()+"\n"))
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
		{"a line on update", RecipeSpec{Runtime: PHP, Version: "8.4"}, []string{"spec.version builder.exact_version"}},
		{"unknown extension", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "nope"}}}, []string{"spec.extensions[0].name builder.unknown_extension"}},
		{"unavailable extension", RecipeSpec{Runtime: PHP, Version: "8.5.11", Extensions: []RecipeExtension{{Name: "imap", Version: "1.0.3"}}}, []string{"spec.extensions[0].name builder.unavailable"}},
		{"wrong release", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "redis", Version: "4.3.0"}}}, []string{"spec.extensions[0].version builder.unknown_release"}},
		{"no release", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "redis"}}}, []string{"spec.extensions[0].version builder.unknown_release"}},
		{"version of a bundled one", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl", Version: "1.0"}}}, []string{"spec.extensions[0].version builder.no_version"}},
		{"twice", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "intl"}}}, []string{"spec.extensions[1].name builder.duplicate"}},
		{"missing requirement", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "mailparse", Version: "3.2.0"}}}, []string{"spec.extensions[0].name builder.unavailable"}},
		{"extensions of node", RecipeSpec{Runtime: Node, Version: "24.22.0", Extensions: []RecipeExtension{{Name: "intl"}}}, []string{"spec.extensions builder.php_only"}},
		{"ini of ruby", RecipeSpec{Runtime: Ruby, Version: "3.4.11", Ini: map[string]string{"a": "b"}}, []string{"spec.ini builder.php_only"}},
		{"unknown flag", RecipeSpec{Runtime: Node, Version: "24.22.0", Flags: []string{"zts"}}, []string{"spec.flags[0] builder.unknown_flag"}},
		{"flag too early", RecipeSpec{Runtime: PHP, Version: "7.1.33", Flags: []string{"argon2"}}, []string{"spec.flags[0] builder.unavailable"}},
		{"bad ini key", RecipeSpec{Runtime: PHP, Version: "8.4.26", Ini: map[string]string{"bad key": "1"}}, []string{"spec.ini.bad key builder.bad_ini"}},
		{"bad ini value", RecipeSpec{Runtime: PHP, Version: "8.4.26", Ini: map[string]string{"error_log": "a\"\nb"}}, []string{"spec.ini.error_log builder.bad_ini"}},
		{"bad unit", RecipeSpec{Runtime: PHP, Version: "8.4.26", Restart: []string{"not a unit"}}, []string{"spec.restart[0] builder.bad_unit"}},
		{"bad check", RecipeSpec{Runtime: PHP, Version: "8.4.26", Checks: nil}, nil},
	}
	for _, c := range cases {
		if got := check(c.spec); strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestDefaultsOfANewRecipe(t *testing.T) {
	obj := &store.Object[RecipeSpec, RecipeStatus]{Spec: RecipeSpec{Runtime: PHP, Version: "5.4", Extensions: []RecipeExtension{{Name: "opcache"}, {Name: "redis"}}}}
	if err := defaultRecipe(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
	if obj.Spec.Version != "5.4.45" || obj.Spec.Extensions[0].Version != "7.0.5" || obj.Spec.Extensions[1].Version != "4.3.0" {
		t.Errorf("defaults: %+v", obj.Spec)
	}
	if err := validateRecipe(context.Background(), obj, nil); err != nil {
		t.Error(err)
	}
}
