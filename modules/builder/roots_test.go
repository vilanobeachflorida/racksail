package builder

import (
	"compress/gzip"
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system/debian"
)

var updateRoots = flag.Bool("update-roots", false, "read the package lists of the build roots' snapshots and rewrite testdata/roots; needs the network")

// rootCandidates are the packages any build root may install: what every
// root has, and every name the releases' package maps give.
func rootCandidates() []string {
	var out []string
	for i := range debianReleases {
		d := &debianReleases[i]
		out = append(out, rootPackagesFor(d)...)
		for _, p := range d.Packages {
			if p != "" {
				out = append(out, p)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func rootsFixture(codename, arch string) string {
	return filepath.Join("testdata", "roots", codename+"-"+arch+".txt")
}

// writeRootFixtures reads the main Packages index of every release's
// snapshot for each architecture, and writes which of the candidates it
// has. Security updates only replace packages the point release has, so
// main says what exists.
func writeRootFixtures(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	candidates := rootCandidates()
	client := &http.Client{Timeout: 10 * time.Minute}
	for _, d := range debianReleases {
		for _, arch := range []string{AMD64, ARM64} {
			url := fmt.Sprintf("%sdists/%s/main/binary-%s/Packages.gz", snapshotURL("debian", d.Snapshot), d.Codename, arch)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusOK {
				resp.Body.Close()
				t.Fatalf("%s answered %s", url, resp.Status)
			}
			gz, err := gzip.NewReader(resp.Body)
			if err != nil {
				resp.Body.Close()
				t.Fatal(err)
			}
			have, err := debian.ReadIndex(gz)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			fmt.Fprintf(&b, "# The candidates for build roots that %s %s has, from %s\n", d.Codename, arch, url)
			for _, c := range candidates {
				if have[c] {
					b.WriteString(c + "\n")
				}
			}
			path := rootsFixture(d.Codename, arch)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func readRootFixture(t *testing.T, codename, arch string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(rootsFixture(codename, arch))
	if err != nil {
		t.Fatalf("%v (run go test -run TestRootPackagesExist -update-roots to write it)", err)
	}
	have := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			have[line] = true
		}
	}
	return have
}

// Every package a build root installs is one its release's snapshot has,
// as testdata/roots records from the snapshots' package lists, and every
// package an extension or option needs, where the release has it, is in
// the root of its release.
func TestRootPackagesExist(t *testing.T) {
	if *updateRoots {
		writeRootFixtures(t)
	}
	for i := range debianReleases {
		d := &debianReleases[i]
		for _, arch := range []string{AMD64, ARM64} {
			have := readRootFixture(t, d.Codename, arch)
			for _, p := range rootPackagesFor(d) {
				if !have[p] {
					t.Errorf("Debian %s (%s) has no package %s, which its build root installs; map it to the release's name for it, or to \"\" when it has none (if the tables changed, run go test -run TestRootPackagesExist -update-roots)", d.Version, arch, p)
				}
			}
		}
		installed := rootPackagesFor(d)
		needs := map[string]string{}
		for _, ext := range Extensions() {
			for _, b := range ext.Builds {
				for _, p := range b.Packages {
					needs[p] = ext.Name
				}
			}
		}
		for _, f := range buildFlags {
			for _, p := range f.Packages {
				needs[p] = f.Name
			}
		}
		for p, what := range needs {
			actual, ok := d.Package(p)
			if ok && !slices.Contains(installed, actual) {
				t.Errorf("%s needs %s, which the Debian %s build root doesn't install", what, actual, d.Version)
			}
		}
	}
}
