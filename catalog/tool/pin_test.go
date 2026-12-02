package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const pinRecipe = `format: 1
kind: app
id: hello-site
name: Hello site
version: "1.1.0" # bumped by a dependency update
summary: A static page that says hello.
license: MIT
licenseClass: open-source
icon: icon.svg
maintainers: [{name: Example maintainers, github: example}]
inputs:
  - {name: domain, type: domain, label: Domain, required: true}
resources:
  - name: site
    kind: web.site
    spec: {domains: ["${inputs.domain}"]}
downloads:
  - url: URL/hello-site-1.1.0.tar.gz
    sha256: f92b7faf2625dbd94e941242e8720b1948fa0e2193da3c99d0afcdbd20dc6e61 # the old release
    size: 2048
  - {url: "URL/extras.tar.gz", sha256: "SUM", size: SIZE}
`

func TestPin(t *testing.T) {
	release := bytes.Repeat([]byte("hello "), 1000)
	extras := []byte("extras")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hello-site-1.1.0.tar.gz":
			w.Write(release)
		case "/extras.tar.gz":
			w.Write(extras)
		case "/moved.tar.gz":
			http.Redirect(w, r, "http://downloads.example.com/plain.tar.gz", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	doc := strings.NewReplacer("URL", srv.URL, "SUM", sum(extras), "SIZE", strconv.Itoa(len(extras))).Replace(pinRecipe)
	file := filepath.Join(t.TempDir(), "recipe.yaml")
	if err := os.WriteFile(file, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}

	results, err := Pin(t.Context(), srv.Client(), file, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || !results[0].Changed || results[1].Changed {
		t.Fatalf("results = %+v", results)
	}
	if got, _ := os.ReadFile(file); string(got) != doc {
		t.Error("pinning without -write changed the recipe")
	}
	var out bytes.Buffer
	if err := pinFiles(t.Context(), srv.Client(), []string{file}, false, &out); err == nil {
		t.Errorf("a mismatch without -write must fail:\n%s", out.String())
	}

	if _, err := Pin(t.Context(), srv.Client(), file, true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(file)
	want := strings.Replace(strings.Replace(doc,
		"f92b7faf2625dbd94e941242e8720b1948fa0e2193da3c99d0afcdbd20dc6e61 # the old release", sum(release)+" # the old release", 1),
		"size: 2048", "size: "+strconv.Itoa(len(release)), 1)
	if string(got) != want {
		t.Errorf("pinning changed more than the checksum and size:\n%s", got)
	}
	results, err = Pin(t.Context(), srv.Client(), file, false)
	if err != nil || results[0].Changed || results[1].Changed {
		t.Errorf("after -write everything should match: %+v, %v", results, err)
	}

	for _, path := range []string{"/missing.tar.gz", "/moved.tar.gz"} {
		broken := strings.Replace(doc, "/hello-site-1.1.0.tar.gz", path, 1)
		os.WriteFile(file, []byte(broken), 0o644)
		if _, err := Pin(t.Context(), srv.Client(), file, true); err == nil {
			t.Errorf("%s: pinning should fail", path)
		}
	}
}

func TestScalarText(t *testing.T) {
	for in, want := range map[string]string{
		"f92b7faf2625dbd94e941242e8720b19": "f92b7faf2625dbd94e941242e8720b19",
		"1234567890":                       `"1234567890"`,
		"12e45":                            `"12e45"`,
	} {
		if got := scalarText(in); got != want {
			t.Errorf("scalarText(%s) = %s, want %s", in, got, want)
		}
	}
}

// repeatedRecipe pins its release in its downloads, again in the site's
// source.archive, and its plugin's checksum in a variable the hooks read,
// all at the versions before a dependency update moved the addresses.
const repeatedRecipe = `format: 1
kind: app
id: shop
name: Shop
version: "2.0.0"
summary: A shop.
license: MIT
licenseClass: open-source
maintainers: [{name: Example maintainers, github: example}]
downloads:
  - url: HOST/shop-2.0.0.tar.gz
    sha256: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    size: 10
  - url: HOST/plugin-2.0.0.zip
    sha256: bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
    size: 20
resources:
  - name: site
    kind: web.site
    spec:
      source:
        type: archive
        archive:
          url: HOST/shop-2.0.0.tar.gz
          sha256: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa # as pinned above
          size: 10
          strip: 1
      env:
        PLUGIN_URL: HOST/plugin-2.0.0.zip
        PLUGIN_SHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        OTHER: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
`

func TestPinRepeated(t *testing.T) {
	release, plugin := []byte("the shop"), []byte("the plugin")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/shop-2.0.0.tar.gz":
			w.Write(release)
		case "/plugin-2.0.0.zip":
			w.Write(plugin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	doc := strings.ReplaceAll(repeatedRecipe, "HOST", srv.URL)
	file := filepath.Join(t.TempDir(), "recipe.yaml")
	if err := os.WriteFile(file, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Pin(t.Context(), srv.Client(), file, true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(file)
	want := strings.NewReplacer(
		strings.Repeat("a", 64), sum(release), "size: 10", "size: "+strconv.Itoa(len(release)),
		strings.Repeat("b", 64), sum(plugin), "size: 20", "size: "+strconv.Itoa(len(plugin)),
	).Replace(doc)
	if string(got) != want {
		t.Errorf("pinning didn't correct every place the files are pinned, or changed more:\n%s", got)
	}

	// A copy that went stale on its own is found by a check too.
	stale := strings.Replace(want, "size: "+strconv.Itoa(len(release))+"\n          strip", "size: 11\n          strip", 1)
	os.WriteFile(file, []byte(stale), 0o644)
	results, err := Pin(t.Context(), srv.Client(), file, false)
	if err != nil || !results[0].Changed || results[1].Changed {
		t.Errorf("a stale source.archive should count as a change: %+v, %v", results, err)
	}
}

// starterRecipe starts from a commit of a starter project, as GitHub's
// archive of it, and carries the day of the commit as its version. An
// update has moved the archive to a newer commit, leaving its checksum,
// size and day as they were.
const starterRecipe = `format: 1
kind: app
id: starter
name: Starter
version: "2026.11.09"
summary: A new app from a starter project.
license: MIT
licenseClass: open-source
maintainers: [{name: Example maintainers, github: example}]
downloads:
  - &release
    # renovate: datasource=git-refs depName=example/starter branch=main
    url: https://codeload.github.com/example/starter/tar.gz/COMMIT
    sha256: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    size: 10
resources:
  - name: site
    kind: web.site
    spec:
      source:
        type: archive
        archive:
          <<: *release
          format: tar.gz
`

// serveFunc answers a client's requests itself, at any address.
type serveFunc func(w http.ResponseWriter, r *http.Request)

func (f serveFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	f(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

func TestPinStarterCommit(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	// The archive as git archive makes it: a header for the whole archive
	// holding the commit's hash, then the files, each with the commit's
	// time, which is the next day in UTC.
	committed := time.Date(2026, 12, 1, 23, 30, 0, 0, time.FixedZone("EST", -5*3600))
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	pkg := []byte(`{"name": "starter"}`)
	for _, h := range []*tar.Header{
		{Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": commit}},
		{Typeflag: tar.TypeDir, Name: "starter-" + commit + "/", Mode: 0o755, ModTime: committed},
		{Typeflag: tar.TypeReg, Name: "starter-" + commit + "/package.json", Mode: 0o644, Size: int64(len(pkg)), ModTime: committed},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	tw.Write(pkg)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	archive := buf.Bytes()
	client := &http.Client{Transport: serveFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Host != "codeload.github.com":
			http.NotFound(w, r)
		case r.URL.Path == "/example/starter/tar.gz/"+commit:
			w.Write(archive)
		case r.URL.Path == "/example/broken/tar.gz/"+commit:
			w.Write([]byte("not an archive"))
		default:
			http.NotFound(w, r)
		}
	})}
	sum := sha256.Sum256(archive)
	doc := strings.ReplaceAll(starterRecipe, "COMMIT", commit)
	file := filepath.Join(t.TempDir(), "recipe.yaml")
	if err := os.WriteFile(file, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}

	results, err := Pin(t.Context(), client, file, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !results[0].Changed || results[0].Version != "2026.12.02" {
		t.Fatalf("results = %+v", results)
	}
	if got, _ := os.ReadFile(file); string(got) != doc {
		t.Error("pinning without -write changed the recipe")
	}
	if _, err := Pin(t.Context(), client, file, true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(file)
	want := strings.NewReplacer(`version: "2026.11.09"`, `version: "2026.12.02"`,
		strings.Repeat("a", 64), hex.EncodeToString(sum[:]), "size: 10", "size: "+strconv.Itoa(len(archive))).Replace(doc)
	if string(got) != want {
		t.Errorf("pinning didn't move the version to the commit's day with the checksum and size, or changed more:\n%s", got)
	}
	if results, err := Pin(t.Context(), client, file, false); err != nil || results[0].Changed {
		t.Errorf("after -write everything should match: %+v, %v", results, err)
	}

	// A version that isn't a day follows a release, not the commit.
	released := strings.Replace(want, `version: "2026.12.02"`, `version: "1.0.0"`, 1)
	os.WriteFile(file, []byte(released), 0o644)
	if results, err := Pin(t.Context(), client, file, true); err != nil || results[0].Changed || results[0].Version != "" {
		t.Errorf("a release's version should be left alone: %+v, %v", results, err)
	}
	if got, _ := os.ReadFile(file); string(got) != released {
		t.Errorf("pinning changed a release's version:\n%s", got)
	}

	// An archive of a commit that can't be read has no day to give.
	broken := strings.Replace(want, "github.com/example/starter", "github.com/example/broken", 1)
	os.WriteFile(file, []byte(broken), 0o644)
	if _, err := Pin(t.Context(), client, file, true); err == nil || !strings.Contains(err.Error(), "can't be read") {
		t.Errorf("an archive that isn't one should fail pinning: %v", err)
	}
}

// Every archive of a commit the official catalog pins is one Renovate moves
// to the newest commit of the branch its renovate comment names, and the
// recipe's version is a day, which pinning then moves to the new commit's.
func TestCommitArchivesFollowABranch(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "renovate.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		CustomManagers []struct {
			ManagerFilePatterns []string `json:"managerFilePatterns"`
			MatchStrings        []string `json:"matchStrings"`
			PackageNameTemplate string   `json:"packageNameTemplate"`
		} `json:"customManagers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cat, err := Load("..")
	if err != nil {
		t.Fatal(err)
	}
	archive := regexp.MustCompile(`^https://codeload\.github\.com/([^/]+/[^/]+)/tar\.gz/([0-9a-f]{40})$`)
	pinned := 0
	for _, it := range cat.Items {
		text, err := os.ReadFile(filepath.Join("..", it.Dir, "recipe.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		// What Renovate finds as commits of a branch, by the commit.
		commits := map[string]map[string]string{}
		for _, m := range cfg.CustomManagers {
			if !slices.Contains(m.ManagerFilePatterns, `/^catalog/.+/recipe\.yaml$/`) {
				continue
			}
			for _, s := range m.MatchStrings {
				re := regexp.MustCompile(s)
				for _, found := range re.FindAllStringSubmatch(string(text), -1) {
					dep := map[string]string{"packageName": m.PackageNameTemplate}
					for i, name := range re.SubexpNames() {
						dep[name] = found[i]
					}
					if dep["datasource"] == "git-refs" {
						dep["packageName"] = strings.ReplaceAll(dep["packageName"], "{{{depName}}}", dep["depName"])
						commits[dep["currentDigest"]] = dep
					}
				}
			}
		}
		for _, d := range it.Recipe.Downloads {
			if !strings.HasPrefix(d.URL, "https://codeload.github.com/") {
				continue
			}
			pinned++
			m := archive.FindStringSubmatch(d.URL)
			if m == nil {
				t.Errorf("%s pins %s, which isn't an archive of a commit", it.Dir, d.URL)
				continue
			}
			dep := commits[m[2]]
			if dep == nil || dep["depName"] != m[1] || dep["packageName"] != "https://github.com/"+m[1] || dep["currentValue"] == "" {
				t.Errorf("%s: Renovate doesn't find %s as a commit of a branch of %s: %v", it.Dir, d.URL, m[1], dep)
			}
			if !dayVersion.MatchString(it.Recipe.Version) {
				t.Errorf("%s: the version %s isn't the day of the commit it starts from", it.Dir, it.Recipe.Version)
			}
		}
	}
	if pinned == 0 {
		t.Error("the catalog pins no archive of a commit, so nothing was checked")
	}
}
