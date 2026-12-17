package builder

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// renderedBuild is a build whose script is kept as a golden file.
type renderedBuild struct {
	file   string
	recipe RecipeSpec
	arch   string
}

// plan plans the build from a copy of its recipe, normalized as the
// builder's check leaves it.
func (r renderedBuild) plan(t *testing.T) BuildPlan {
	t.Helper()
	s := r.recipe
	s.Extensions, s.Flags = slices.Clone(s.Extensions), slices.Clone(s.Flags)
	normalizeRecipe(&s)
	p, err := planBuild(s.Content(), r.arch)
	if err != nil {
		t.Fatalf("%s: %v", r.file, err)
	}
	return p
}

// renderedBuilds name the releases of PECL's extensions too: those a build
// gets by default change when new ones come out.
var renderedBuilds = []renderedBuild{
	{"php-8.4.sh", RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{
		{Name: "intl"}, {Name: "gd"}, {Name: "opcache"}, {Name: "redis", Version: "6.3.0"}, {Name: "xdebug", Version: "3.5.3"}, {Name: "pdo_mysql"},
	}, Flags: []string{"argon2"}, Ini: map[string]string{"memory_limit": "256M", "upload_max_filesize": "64M"}}, AMD64},
	{"php-5.4.sh", RecipeSpec{Runtime: PHP, Version: "5.4.45", Extensions: []RecipeExtension{
		{Name: "mysql"}, {Name: "opcache"}, {Name: "gmp"}, {Name: "mcrypt"},
	}}, AMD64},
	{"php-8.5.sh", RecipeSpec{Runtime: PHP, Version: "8.5.11", Extensions: []RecipeExtension{{Name: "opcache"}, {Name: "xhprof", Version: "2.3.10"}}, Flags: []string{"zts"}}, ARM64},
	{"node-24.sh", RecipeSpec{Runtime: Node, Version: "24.22.0"}, ARM64},
	{"python-3.13.sh", RecipeSpec{Runtime: Python, Version: "3.13.16", Flags: []string{"lto", "optimizations"}}, AMD64},
	{"ruby-3.4.sh", RecipeSpec{Runtime: Ruby, Version: "3.4.11", Flags: []string{"yjit"}}, AMD64},
}

// The scripts, the build's unit and mmdebstrap's arguments are rendered
// without asking the machine, so they are kept as golden files.
func TestRenderedBuilds(t *testing.T) {
	for _, c := range renderedBuilds {
		p := c.plan(t)
		golden(t, c.file, []byte(RenderScript(p)))
		if c.file == "php-8.4.sh" {
			cmd := BuildCommand(p, 4, 2048, 240)
			golden(t, "unit-php-8.4.txt", []byte(cmd.Path+"\n"+strings.Join(cmd.Args, "\n")+"\n"))
		}
	}
}

func TestBuildPlans(t *testing.T) {
	s := RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "redis"}, {Name: "intl"}, {Name: "opcache"}}}
	normalizeRecipe(&s)
	p, err := planBuild(s.Content(), AMD64)
	if err != nil {
		t.Fatal(err)
	}
	if p.Prefix != "/opt/racksail/runtimes/builds/"+p.Hash || p.Debian != "bookworm" || !strings.HasPrefix(p.Root, "bookworm-amd64-") {
		t.Errorf("plan: %+v", p)
	}
	if names := strings.Join(p.sourceNames(), " "); names != "pecl-redis php" {
		t.Errorf("sources: %s", names)
	}
	for _, e := range p.Extensions {
		switch e.Name {
		case "redis":
			if e.Module != "redis" || e.Source == "" || e.Zend {
				t.Errorf("redis: %+v", e)
			}
		case "opcache":
			if e.Module != "opcache" || !e.Zend || len(e.Configure) == 0 {
				t.Errorf("opcache: %+v", e)
			}
		case "intl":
			if e.Module != "" || len(e.Configure) == 0 {
				t.Errorf("intl: %+v", e)
			}
		}
	}
	node, _ := planBuild(RecipeSpec{Runtime: Node, Version: "22.23.3"}.Content(), ARM64)
	if !node.Binary || len(node.Sources) != 1 || !strings.HasSuffix(node.Sources[0].URL, "-linux-arm64.tar.xz") || node.Sources[0].Format != "tar.xz" || node.Sources[0].Strip != 1 {
		t.Errorf("node: %+v", node)
	}
	if _, err := planBuild(s.Content(), "riscv64"); err == nil {
		t.Error("a build for riscv64 was planned")
	}
	bad := s.Content()
	bad.Extensions = append(bad.Extensions, RecipeExtension{Name: "nope"})
	if _, err := planBuild(bad, AMD64); err == nil {
		t.Error("a recipe with an unknown extension was planned")
	}
}

func TestBuildRootsAreNamedByWhatTheyHold(t *testing.T) {
	deb, _ := Debian("jessie")
	name := rootName(deb, AMD64)
	if !strings.HasPrefix(name, "jessie-amd64-") || name != rootName(deb, AMD64) {
		t.Errorf("root %q", name)
	}
	if rootName(deb, ARM64) == name {
		t.Error("roots of two architectures share a name")
	}
	pkgs := rootPackagesFor(deb)
	for _, want := range []string{"build-essential", "patchelf", "libpng12-dev", "libc-client2007e-dev"} {
		if !strings.Contains(strings.Join(pkgs, " "), want) {
			t.Errorf("the jessie root lacks %s", want)
		}
	}
	trixie, _ := Debian("trixie")
	if strings.Contains(strings.Join(rootPackagesFor(trixie), " "), "c-client") {
		t.Error("the trixie root names a package trixie doesn't have")
	}
	cmd := mmdebstrapCommand(deb, AMD64, "/var/cache/racksail/builder/roots/x")
	golden(t, "mmdebstrap-jessie.txt", []byte(cmd.Path+"\n"+strings.Join(cmd.Args, "\n")+"\n"))
}

// A root that couldn't be made says why: mmdebstrap's last words, after
// everything it reported doing.
func TestRootFailureEndsWithTheReason(t *testing.T) {
	err := &system.ExitError{Program: programMmdebstrap, ExitCode: 25,
		Stderr: strings.Repeat("I: installing essential packages...\n", 50) + "E: installing the essential packages failed\n"}
	got := rootFailure(fmt.Errorf("running it: %w", err))
	if !strings.HasPrefix(got, "mmdebstrap exited with status 25: ...") || !strings.HasSuffix(got, "E: installing the essential packages failed") {
		t.Errorf("reason = %q", got)
	}
}

func TestShellQuoting(t *testing.T) {
	for in, want := range map[string]string{
		"--with-gd": "--with-gd", "a b": "'a b'", "it's": `'it'\''s'`, "": "''", "$HOME": "'$HOME'",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// Every popular PHP build loads its Zend extensions by their full path,
// which PHP before 5.5 needs, found through the bundle's own directory
// rather than where it was built, makes the links its install wrote
// relative and puts the commands that find the bundle in place before the
// bundle is checked, as PHP 5.4's bin/phar is absolute, and checks for
// each extension by the name php -m lists it by, as the libsodium 1.x of
// PHP 5 lists itself.
func TestScriptsLoadAndCheckWhatTheyBuild(t *testing.T) {
	for _, c := range PopularRecipes() {
		if c.Runtime != PHP {
			continue
		}
		p, err := planBuild(c, AMD64)
		if err != nil {
			t.Fatalf("%s: %v", c.Title(), err)
		}
		script := RenderScript(p)
		if !strings.Contains(script, "step 'Making the links in the bundle relative'") ||
			strings.Index(script, "Making the links in the bundle relative") > strings.Index(script, "Checking the build") {
			t.Errorf("%s doesn't make its links relative before the check", c.Title())
		}
		check := strings.Index(script, "Checking the build")
		for _, step := range []string{"Making PHP run from wherever the bundle is", "Making the scripts run from wherever the bundle is"} {
			if i := strings.Index(script, step); i < 0 || i > check {
				t.Errorf("%s isn't %s before the check", c.Title(), strings.ToLower(step[:1])+step[1:])
			}
		}
		if !strings.Contains(script, `EXTDIR="\${RACKSAIL_PHP_ROOT}/`) {
			t.Errorf("%s doesn't find its extensions through the bundle's directory", c.Title())
		}
		for _, e := range p.Extensions {
			if e.Zend && e.Module != "" && !strings.Contains(script, `echo "zend_extension = \"$EXTDIR/`+e.Module+`.so\""`) {
				t.Errorf("%s loads %s without its full path", c.Title(), e.Name)
			}
			check := script[strings.Index(script, "Checking the build"):]
			if !strings.Contains(check, " "+shellQuote(e.Listed)) {
				t.Errorf("%s doesn't check for %s as %s", c.Title(), e.Name, e.Listed)
			}
		}
		for _, e := range p.Extensions {
			if e.Name == "sodium" && compareVersions(c.Version, "7.0") < 0 && e.Listed != "libsodium" {
				t.Errorf("%s checks for sodium as %s", c.Title(), e.Listed)
			}
			if e.Name == "opcache" && e.Listed != "Zend OPcache" {
				t.Errorf("%s checks for opcache as %s", c.Title(), e.Listed)
			}
		}
	}
}

// Sites' PHP-FPM units wait for FPM to say it is ready, so every PHP
// version is built to tell systemd, the oldest included.
func TestEveryPHPTellsSystemdItIsReady(t *testing.T) {
	for _, v := range []string{"5.4.45", "5.5.38", "5.6.40", "7.0.33", "8.5.11"} {
		s := RecipeSpec{Runtime: PHP, Version: v}
		normalizeRecipe(&s)
		p, err := planBuild(s.Content(), AMD64)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		script := RenderScript(p)
		if !strings.Contains(script, "--with-fpm-systemd") {
			t.Errorf("PHP %s is built without --with-fpm-systemd", v)
		}
		// 5.4's configure looks for the library systemd 209 merged into
		// libsystemd, so its build points configure at libsystemd.
		if fix := strings.Contains(script, "s/-lsystemd-daemon/-lsystemd/g"); fix != (v == "5.4.45") {
			t.Errorf("PHP %s: configure pointed at libsystemd: %v", v, fix)
		}
	}
}
