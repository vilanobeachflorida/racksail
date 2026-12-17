package builder

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

type capabilityOption = capabilities.RuntimeOption

var pinnedSum = regexp.MustCompile(`^[0-9a-f]{64}$`)

// The tables are what builds trust: every download is pinned, every
// release builds in a root the tables describe, and every extension's
// ranges are in order and leave no PHP line covered twice.
func TestTablesAreComplete(t *testing.T) {
	lines := map[string]bool{}
	for _, rt := range runtimeNames {
		rels := Releases(rt)
		if len(rels) == 0 {
			t.Errorf("%s has no releases", rt)
		}
		for _, r := range rels {
			if !exactVersion.MatchString(r.Version) {
				t.Errorf("%s %s isn't an exact version", rt, r.Version)
			}
			if _, ok := Debian(r.Debian); !ok {
				t.Errorf("%s %s builds in %q, which isn't a Debian release the tables describe", rt, r.Version, r.Debian)
			}
			for _, d := range append([]Download{r.Source}, mapValues(r.Binaries)...) {
				if !pinnedSum.MatchString(d.SHA256) || d.Size <= 0 || !strings.HasPrefix(d.URL, "https://") {
					t.Errorf("%s %s downloads %+v, which isn't pinned", rt, r.Version, d)
				}
			}
			if rt == PHP {
				lines[r.Line()] = true
			}
		}
	}
	for _, want := range []string{"5.4", "5.5", "5.6", "7.0", "7.1", "7.2", "7.3", "7.4", "8.0", "8.1", "8.2", "8.3", "8.4", "8.5"} {
		if !lines[want] {
			t.Errorf("PHP %s has no release", want)
		}
	}
	for _, ext := range Extensions() {
		if ext.Summary == "" || len(ext.Builds) == 0 {
			t.Errorf("%s has no summary or builds", ext.Name)
		}
		for i, b := range ext.Builds {
			if b.To != "" && compareVersions(b.From, b.To) > 0 {
				t.Errorf("%s: range %s-%s is backwards", ext.Name, b.From, b.To)
			}
			if i > 0 {
				prev := ext.Builds[i-1]
				if prev.To == "" || compareVersions(prev.To, b.From) >= 0 {
					t.Errorf("%s: ranges %s-%s and %s-%s overlap", ext.Name, prev.From, prev.To, b.From, b.To)
				}
			}
			for _, p := range b.PECL {
				if !pinnedSum.MatchString(p.SHA256) || p.Size <= 0 || p.Version == "" {
					t.Errorf("%s %s isn't pinned", p.Package, p.Version)
				}
			}
			if len(b.PECL) == 0 && len(b.Configure) == 0 && !b.Builtin {
				t.Errorf("%s %s-%s has no way to build", ext.Name, b.From, b.To)
			}
		}
		for _, req := range ext.Requires {
			if _, ok := LookupExtension(req); !ok {
				t.Errorf("%s requires %s, which the tables don't have", ext.Name, req)
			}
		}
	}
	for _, d := range debianReleases {
		if len(d.Snapshot) != 16 || !strings.HasSuffix(d.Snapshot, "Z") || d.Security == "" {
			t.Errorf("Debian %s has snapshot %q and security %q", d.Codename, d.Snapshot, d.Security)
		}
		for _, rt := range runtimeNames {
			for _, p := range runtimeRootPackages[rt] {
				if strings.Contains(p, " ") {
					t.Errorf("package %q", p)
				}
			}
		}
	}
}

func mapValues(m map[string]Download) []Download {
	var out []Download
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// What can't be built says why, from what the build root of the version's
// years has.
func TestAvailability(t *testing.T) {
	cases := []struct {
		ext, version string
		available    bool
		reason       string
	}{
		{"imap", "8.3.35", true, ""},
		{"imap", "8.4.26", true, ""},
		{"imap", "8.5.11", false, "needs_package"},
		{"decimal", "8.1.34", true, ""},
		{"decimal", "8.2.34", false, "needs_package"},
		{"decimal", "8.5.11", true, ""},
		{"rdkafka", "7.1.33", false, "needs_library"},
		{"rdkafka", "7.4.33", true, ""},
		{"grpc", "7.0.33", false, "needs_library"},
		{"grpc", "7.4.33", true, ""},
		{"mysql", "5.6.40", true, ""},
		{"mysql", "7.0.33", false, "not_in_line"},
		{"ffi", "7.3.33", false, "not_in_line"},
		{"maxminddb", "7.2.34", true, ""},
		{"sodium", "5.6.40", false, "needs_library"},
		{"sodium", "7.0.33", false, "needs_library"},
		{"sodium", "7.1.33", true, ""},
		{"amqp", "5.6.40", false, "needs_library"},
		{"opcache", "5.4.45", true, ""},
		{"opcache", "8.5.11", true, ""},
	}
	for _, c := range cases {
		rel, ok := LookupRelease(PHP, c.version)
		if !ok {
			t.Fatalf("no PHP %s", c.version)
		}
		ext, _ := LookupExtension(c.ext)
		_, a := ExtensionBuildFor(ext, rel)
		if a.Available != c.available || a.Reason != c.reason {
			t.Errorf("%s on PHP %s: %+v, want available=%v reason=%q", c.ext, c.version, a, c.available, c.reason)
		}
		if !a.Available && (a.Message == "" || a.Params["extension"] != c.ext) {
			t.Errorf("%s on PHP %s says %q, %v", c.ext, c.version, a.Message, a.Params)
		}
	}
	php85, _ := LookupRelease(PHP, "8.5.11")
	opcache, _ := LookupExtension("opcache")
	if b, _ := ExtensionBuildFor(opcache, php85); !b.Builtin {
		t.Error("opcache isn't part of PHP 8.5")
	}
	argon2, _ := lookupFlag(PHP, "argon2")
	php71, _ := LookupRelease(PHP, "7.1.33")
	if a := FlagFor(argon2, php71); a.Available || a.Reason != "not_in_line" {
		t.Errorf("argon2 on PHP 7.1: %+v", a)
	}
	yjit, _ := lookupFlag(Ruby, "yjit")
	ruby31, _ := LookupRelease(Ruby, "3.1.7")
	if a := FlagFor(yjit, ruby31); a.Available {
		t.Errorf("yjit on Ruby 3.1: %+v", a)
	}
}

func TestVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"8.4", "8.4", 0}, {"8.10", "8.9", 1}, {"7.4.33", "8.0", -1}, {"3.2.17RC1", "3.2.17", -1}, {"3.2.17RC1", "3.2.16", 1}, {"4.0.5.2", "4.0.5", 1},
	} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compare(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	newest, ok := LatestRelease(PHP, "8.4")
	if !ok || newest.Line() != "8.4" {
		t.Errorf("the newest 8.4 is %s", newest.Version)
	}
	for _, r := range Releases(PHP) {
		if r.Line() == "8.4" && compareVersions(r.Version, newest.Version) > 0 {
			t.Errorf("the newest 8.4 is %s, and there is %s", newest.Version, r.Version)
		}
	}
}

// Every runtime version offers its extensions, with the reason for each it
// can't build, and the defaults of PECL extensions come first.
func TestOffers(t *testing.T) {
	offers := Offers()
	if len(offers) != len(runtimeNames) {
		t.Fatalf("%d runtimes offered", len(offers))
	}
	php := offers[0]
	if php.Runtime != PHP || len(php.Versions) != len(Releases(PHP)) {
		t.Fatalf("PHP offers %d versions", len(php.Versions))
	}
	last := php.Versions[len(php.Versions)-1]
	i := slices.IndexFunc(last.Extensions, func(o capabilityOption) bool { return o.Name == "imap" })
	if i < 0 || last.Extensions[i].Available || last.Extensions[i].Reason != "needs_package" {
		t.Errorf("imap on PHP %s: %+v", last.Version, last.Extensions)
	}
	j := slices.IndexFunc(last.Extensions, func(o capabilityOption) bool { return o.Name == "redis" })
	redis, _ := LookupExtension("redis")
	release, _ := LookupRelease(PHP, last.Version)
	build, _ := ExtensionBuildFor(redis, release)
	if j < 0 || len(last.Extensions[j].Versions) == 0 || last.Extensions[j].Versions[0] != build.PECL[0].Version {
		t.Errorf("redis on PHP %s: %+v", last.Version, last.Extensions[j])
	}
	if slices.ContainsFunc(last.Extensions, func(o capabilityOption) bool { return o.Name == "mysql" }) {
		t.Error("PHP 8.5 offers the mysql extension, which it never had")
	}
	if !slices.Contains(last.Included, "pdo_sqlite") {
		t.Errorf("included: %v", last.Included)
	}
}

// prereleasePattern matches PECL versions that are release candidates or
// earlier, whatever state PECL lists them in.
var prereleasePattern = regexp.MustCompile(`(?i)(rc|alpha|beta|a|b)[0-9]*$`)

// Recipes build an extension's stable release by default: a release
// candidate only where no stable release supports the line, as the table
// says beside it.
func TestDefaultPECLReleasesAreStable(t *testing.T) {
	allowed := map[string]string{"igbinary": "8.5"}
	for _, ext := range Extensions() {
		for _, b := range ext.Builds {
			p, ok := b.PECLRelease("")
			if !ok || !prereleasePattern.MatchString(p.Version) {
				continue
			}
			if allowed[ext.Name] != b.From {
				t.Errorf("%s defaults to %s from PHP %s, which isn't a stable release", ext.Name, p.Version, b.From)
			}
		}
	}
}
