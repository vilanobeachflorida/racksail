package system

import (
	"context"
	"path"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Both of apt's formats are read, with the options, comments, keys written
// out and stanzas turned off that they may have.
func TestParseAptSources(t *testing.T) {
	deb822 := `# Debian's own.
Types: deb deb-src
URIs: https://deb.debian.org/debian
Suites: trixie trixie-updates trixie-backports
Components: main non-free-firmware
signed-by:
 -----BEGIN PGP PUBLIC KEY BLOCK-----
 .
 mQINBGKm
 -----END PGP PUBLIC KEY BLOCK-----

Enabled: no
Types: deb
URIs: http://old.example.org/debian
Suites: trixie
Components: main

Types: deb
URIs: http://incomplete.example.org/debian
`
	got := ParseAptSources(AptSourceDir+"/debian.sources", []byte(deb822))
	if len(got) != 2 {
		t.Fatalf("%d entries: %+v", len(got), got)
	}
	if e := got[0]; !slices.Equal(e.Types, []string{"deb", "deb-src"}) || !slices.Equal(e.Suites, []string{"trixie", "trixie-updates", "trixie-backports"}) ||
		e.SignedBy != "\n-----BEGIN PGP PUBLIC KEY BLOCK-----\n.\nmQINBGKm\n-----END PGP PUBLIC KEY BLOCK-----" || e.Disabled {
		t.Errorf("the first stanza: %+v", e)
	}
	if !got[1].Disabled {
		t.Errorf("the stanza turned off: %+v", got[1])
	}

	list := "deb [ arch=amd64 signed-by=/usr/share/keyrings/debian-archive-keyring.gpg ] http://deb.debian.org/debian trixie main contrib # both\n" +
		"deb [signed-by=/k.gpg] http://deb.debian.org/debian trixie-updates main\n" +
		"deb http://deb.debian.org/debian\n" +
		"#deb http://deb.debian.org/debian trixie-backports main\n"
	got = ParseAptSources(AptSourcesList, []byte(list))
	if len(got) != 2 || !slices.Equal(got[0].Components, []string{"main", "contrib"}) || got[0].SignedBy != "/usr/share/keyrings/debian-archive-keyring.gpg" ||
		!slices.Equal(got[0].URIs, []string{"http://deb.debian.org/debian"}) || got[1].SignedBy != "/k.gpg" {
		t.Errorf("the one-line format: %+v", got)
	}
}

// A vendor's repository is found among the server's own sources however its
// admin wrote it, and Racksail's own file for it isn't one of those.
func TestAmongOwn(t *testing.T) {
	src := AptSource{
		Name: "vendor", URIs: []string{"https://downloads.example.com/apt/stable"}, Suites: []string{"stable"}, Components: []string{"main"},
		Key: []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nx\n-----END PGP PUBLIC KEY BLOCK-----\n"), Packages: []string{"vendor"},
	}
	ours, err := src.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, file, text string
		want             bool
	}{
		{"as the vendor says", "vendor.list", "deb [signed-by=/etc/apt/keyrings/vendor.asc] https://downloads.example.com/apt/stable stable main\n", true},
		{"with a slash at the end", "vendor.list", "deb https://downloads.example.com/apt/stable/ stable main\n", true},
		{"in the other format", "vendor.sources", "Types: deb\nURIs: https://downloads.example.com/apt/stable\nSuites: testing stable\nComponents: main\n", true},
		{"with its address on a line of its own", "vendor.sources", "Types: deb\nURIs:\n https://downloads.example.com/apt/stable\nSuites: stable\nComponents: main\n", true},
		{"for this server's architecture", "vendor.list", "deb [arch=i386," + runtime.GOARCH + " signed-by=/k.asc] https://downloads.example.com/apt/stable stable main\n", true},
		{"turned off", "vendor.sources", "Enabled: no\nTypes: deb\nURIs: https://downloads.example.com/apt/stable\nSuites: stable\nComponents: main\n", false},
		{"turned off in another word", "vendor.sources", "Types: deb\nURIs: https://downloads.example.com/apt/stable\nSuites: stable\nComponents: main\nEnabled: False\n", false},
		{"for another architecture", "vendor.list", "deb [arch=i386] https://downloads.example.com/apt/stable stable main\n", false},
		{"with other packages", "vendor.sources", "Types: deb\nURIs: https://downloads.example.com/apt/stable\nSuites: stable\nComponents: beta\n", false},
		{"for its source code alone", "vendor.list", "deb-src https://downloads.example.com/apt/stable stable main\n", false},
		{"for its source code, with a key of its own", "vendor.list", "deb-src [signed-by=/k.asc] https://downloads.example.com/apt/stable stable main\n", true},
		{"another suite", "vendor.list", "deb https://downloads.example.com/apt/stable testing main\n", false},
		{"another address", "vendor.list", "deb https://downloads.example.com/apt/latest stable main\n", false},
		{"Racksail's own", "racksail-vendor.sources", string(ours.Sources), false},
	} {
		files := aptDir{AptSourceDir + "/" + tc.file: tc.text}
		if got, err := src.AmongOwn(t.Context(), files); err != nil || (got != nil) != tc.want || got != nil && got.File != AptSourceDir+"/"+tc.file {
			t.Errorf("%s: %+v, %v", tc.name, got, err)
		}
	}
}

// aptDir is a server with only the files apt reads its sources from.
type aptDir map[string]string

func (d aptDir) ReadDir(_ context.Context, dir string) ([]FileInfo, error) {
	var out []FileInfo
	for name := range d {
		if path.Dir(name) == dir {
			out = append(out, FileInfo{Path: name, Mode: 0o644})
		}
	}
	return out, nil
}

func (d aptDir) ReadFile(_ context.Context, name string, _ int64) ([]byte, error) {
	if text, ok := d[name]; ok {
		return []byte(text), nil
	}
	return nil, ErrNotFound
}

// Contrib is added from Debian's mirrors alone, with the suites of the
// release, and only where the server's own sources lack it.
func TestDebianEntries(t *testing.T) {
	entries := []AptEntry{
		{Types: []string{"deb"}, URIs: []string{"mirror+file:///etc/apt/mirrors/debian.list"}, Suites: []string{"trixie", "trixie-updates", "trixie-backports"}, Components: []string{"main"}},
		{Types: []string{"deb"}, URIs: []string{"https://download.docker.com/linux/debian"}, Suites: []string{"trixie"}, Components: []string{"stable"}, SignedBy: "/etc/apt/keyrings/docker.asc"},
		{Types: []string{"deb"}, URIs: []string{"https://repo.example.com/debian"}, Suites: []string{"trixie"}, Components: []string{"main"}, SignedBy: "/etc/apt/keyrings/example.gpg"},
		{Types: []string{"deb"}, URIs: []string{"file:/srv/debian"}, Suites: []string{"trixie"}, Components: []string{"main"}},
		{Types: []string{"deb-src"}, URIs: []string{"http://deb.debian.org/debian"}, Suites: []string{"trixie"}, Components: []string{"main"}},
		{Types: []string{"deb"}, URIs: []string{"http://apt.example.net/ubuntu"}, Suites: []string{"trixie"}, Components: []string{"main"}},
		{Types: []string{"deb"}, URIs: []string{"http://deb.debian.org/debian"}, Suites: []string{"bookworm"}, Components: []string{"main"}},
		{Types: []string{"deb"}, URIs: []string{"http://deb.debian.org/debian"}, Suites: []string{"trixie"}, Components: []string{"main"}, Disabled: true},
	}
	got := DebianEntries(entries, "trixie")
	if len(got) != 1 || !slices.Equal(got[0].Suites, []string{"trixie", "trixie-updates"}) {
		t.Errorf("%+v", got)
	}
	if ContribOn(entries, "trixie") {
		t.Error("contrib is on")
	}
	on := append(slices.Clone(entries), AptEntry{Types: []string{"deb"}, URIs: []string{"http://ftp.de.debian.org/debian/"}, Suites: []string{"trixie"}, Components: []string{"main", "contrib"}})
	if !ContribOn(on, "trixie") || ContribOn(on, "forky") {
		t.Error("contrib isn't on")
	}
	vendor := append(slices.Clone(entries), AptEntry{Types: []string{"deb"}, URIs: []string{"https://repo.example.com/debian"}, Suites: []string{"trixie"}, Components: []string{"contrib"}, SignedBy: "/etc/apt/keyrings/example.gpg"})
	if ContribOn(vendor, "trixie") {
		t.Error("another vendor's contrib is Debian's")
	}
}

// The sources carry each Debian entry's mirrors, suites and keyring, a key
// written out included, once; the pin names ZFS's source package, and every
// other package with a pattern.
func TestZFSSources(t *testing.T) {
	entry := AptEntry{Types: []string{"deb"}, URIs: []string{"http://deb.debian.org/debian"}, Suites: []string{"trixie", "trixie-updates"}, Components: []string{"main"},
		SignedBy: "\n-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nmQINBGKm\n-----END PGP PUBLIC KEY BLOCK-----"}
	sources, prefs, err := ZFSSources([]AptEntry{entry, entry})
	if err != nil {
		t.Fatal(err)
	}
	want := "\nTypes: deb\nURIs: http://deb.debian.org/debian\nSuites: trixie trixie-updates\nComponents: contrib\n" +
		"Signed-By:\n -----BEGIN PGP PUBLIC KEY BLOCK-----\n .\n mQINBGKm\n -----END PGP PUBLIC KEY BLOCK-----\n"
	if !strings.HasPrefix(string(sources), GeneratedHeader) || !strings.HasSuffix(string(sources), want) || strings.Count(string(sources), "Types:") != 1 {
		t.Errorf("the sources:\n%s", sources)
	}
	if parsed := ParseAptSources(ZFSSourcesFile, sources); len(parsed) != 1 || parsed[0].SignedBy != "\n-----BEGIN PGP PUBLIC KEY BLOCK-----\n.\nmQINBGKm\n-----END PGP PUBLIC KEY BLOCK-----" {
		t.Errorf("read back: %+v", parsed)
	}
	if !strings.Contains(string(prefs), "Package: src:zfs-linux\nPin: release o=Debian,c=contrib\nPin-Priority: 990\n") ||
		!strings.Contains(string(prefs), "Package: /./\nPin: release o=Debian,c=contrib\nPin-Priority: -1\n") {
		t.Errorf("the pin:\n%s", prefs)
	}
	if _, _, err := ZFSSources(nil); err == nil {
		t.Error("sources without a mirror")
	}
	bad := entry
	bad.URIs = []string{"http://deb.debian.org/debian\nComponents: main"}
	if _, _, err := ZFSSources([]AptEntry{bad}); err == nil {
		t.Error("a mirror that would write another field")
	}
}

func TestCompareKernels(t *testing.T) {
	sorted := []string{"6.1.0-37-amd64", "6.12.9+deb13-amd64", "6.12.48+deb13-amd64", "6.12.57+deb13-amd64", "6.12.57+deb13-cloud-amd64", "6.13.1+deb13-amd64"}
	if got := slices.SortedFunc(slices.Values(slices.Clone(sorted)), CompareKernels); !slices.Equal(got, sorted) {
		t.Errorf("%q", got)
	}
	if ValidKernel("../6.12") || ValidKernel("") || !ValidKernel("6.12.48+deb13-amd64") {
		t.Error("ValidKernel")
	}
}
