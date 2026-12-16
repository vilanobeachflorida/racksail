package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// nightlyFiles are the artifacts of a nightly build, as the release
// workflow publishes them.
func nightlyFiles(version string) []string {
	return []string{
		"chat-notifier-1.0.0-linux-amd64.tar.gz", "install.sh",
		"racksail-" + version + "-amd64-firmware.iso", "racksail-" + version + "-amd64.iso",
		"racksail-" + version + "-arm64-firmware.iso", "racksail-" + version + "-arm64.iso",
		"racksail-" + version + "-amd64-usb-firmware.img.xz", "racksail-" + version + "-amd64-usb.img.xz",
		"racksail-linux-amd64", "racksail-linux-amd64.spdx.json", "racksail-linux-arm64", "racksail-linux-arm64.spdx.json",
		"racksail-usb-amd64-firmware.json", "racksail-usb-amd64-sources.txt", "racksail-usb-amd64.json",
		"racksail_" + version + "_amd64.deb", "racksail_" + version + "_arm64.deb", "third-party-licenses.txt",
	}
}

func TestNotes(t *testing.T) {
	const version = "0.1.0-alpha.nightly.20261214.55"
	notes, err := Notes("v"+version, nightlyFiles(version))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"A nightly build of Racksail",
		fmt.Sprintf("Only the %d newest nightly builds are kept, so links to this one stop working once %[1]d newer builds are out.\n", NightlyBuildsKept),
		"`racksail-" + version + "-amd64.iso`, or `racksail-" + version + "-arm64.iso` for Arm machines",
		"`racksail-" + version + "-amd64-firmware.iso` or `racksail-" + version + "-arm64-firmware.iso`",
		"curl -fsSLO https://github.com/vilanobeachflorida/racksail/releases/download/v" + version + "/install.sh\n  sudo sh install.sh --channel nightly\n",
		"`racksail_" + version + "_amd64.deb` or `racksail_" + version + "_arm64.deb`",
		"`racksail-linux-amd64` and `racksail-linux-arm64` are the binary alone",
		"The `.tar.gz` files are the official catalog's add-ons",
		// Nightly builds are signed from main.
		"--certificate-identity https://github.com/vilanobeachflorida/racksail/.github/workflows/release.yml@refs/heads/main \\\n",
		"sha256sum --check --ignore-missing SHA256SUMS\n",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes don't say %q:\n%s", want, notes)
		}
	}
	// GitHub appends its list of changes with a single line break, so the
	// notes end with an empty line to keep it a paragraph of its own.
	if !strings.HasSuffix(notes, ".\n\n") {
		t.Errorf("the notes end with %q", notes[len(notes)-10:])
	}

	// A stable release is installed from the stable channel, which the
	// script follows by default, and is signed from its tag. Files the
	// release doesn't have aren't named.
	notes, err = Notes("v1.2.3", []string{"install.sh", "racksail-linux-amd64", "racksail-linux-arm64", "racksail_1.2.3_amd64.deb"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"A stable release of Racksail",
		"/releases/download/v1.2.3/install.sh\n  sudo sh install.sh\n",
		"**A Debian 13 server, with apt**: `racksail_1.2.3_amd64.deb`;",
		"release.yml@refs/tags/v1.2.3 \\\n",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes of a stable release don't say %q:\n%s", want, notes)
		}
	}
	for _, absent := range []string{".iso", "arm64.deb", ".tar.gz", "bills of materials", "licenses"} {
		if strings.Contains(notes, absent) {
			t.Errorf("the notes of a release without them mention %q:\n%s", absent, notes)
		}
	}

	notes, err = Notes("v1.3.0-rc.1", []string{"install.sh"})
	if err != nil || !strings.HasPrefix(notes, "A release candidate of Racksail") || !strings.Contains(notes, "sudo sh install.sh --channel beta\n") {
		t.Errorf("the notes of a release candidate = %q, %v", notes, err)
	}
	if notes, err := Notes("v1.3.0-beta.2", nil); err != nil || !strings.HasPrefix(notes, "A beta of Racksail") {
		t.Errorf("the notes of a beta = %q, %v", notes, err)
	}
	for _, tag := range []string{"catalog", "v1.3.0-alpha.1", "1.2.3"} {
		if _, err := Notes(tag, nil); err == nil {
			t.Errorf("notes for %s must fail", tag)
		}
	}
}

// The notes link to pages of the documentation site that exist, and to
// headings those pages have.
func TestNotesLinkToPagesThatExist(t *testing.T) {
	const version = "1.3.0-alpha.nightly.20261015.42"
	notes, err := Notes("v"+version, nightlyFiles(version))
	if err != nil {
		t.Fatal(err)
	}
	links := regexp.MustCompile(regexp.QuoteMeta(Site)+`([a-z0-9/-]*)(?:#([a-z0-9-]+))?\)`).FindAllStringSubmatch(notes, -1)
	if len(links) < 4 {
		t.Fatalf("found %d links to the site in the notes:\n%s", len(links), notes)
	}
	heading := regexp.MustCompile(`(?m)^#{2,6} (.+)$`)
	drop := regexp.MustCompile(`[^a-z0-9 -]`)
	for _, l := range links {
		slug, anchor := strings.Trim(l[1], "/"), l[2]
		var page []byte
		for _, ext := range []string{".md", ".mdx"} {
			if page, err = os.ReadFile(filepath.Join("..", "..", "docs", "site", "src", "content", "docs", filepath.FromSlash(slug)+ext)); err == nil {
				break
			}
		}
		if page == nil {
			t.Errorf("the notes link to %s, which isn't a page of the site", l[0])
			continue
		}
		if anchor == "" {
			continue
		}
		found := false
		for _, h := range heading.FindAllStringSubmatch(string(page), -1) {
			if strings.ReplaceAll(drop.ReplaceAllString(strings.ToLower(h[1]), ""), " ", "-") == anchor {
				found = true
			}
		}
		if !found {
			t.Errorf("the notes link to %s, but %s has no such heading", l[0], slug)
		}
	}
}

// The notes and the install pages say how many nightly builds are kept,
// which the release workflow decides when it deletes the older ones.
func TestNightlyBuildsKeptIsTheWorkflows(t *testing.T) {
	workflow, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("grep nightly | tail -n +%d |", NightlyBuildsKept+1); !bytes.Contains(workflow, []byte(want)) {
		t.Errorf("release.yml doesn't keep the %d newest nightly builds with %q", NightlyBuildsKept, want)
	}
	if !bytes.Contains(workflow, []byte("go run ./packaging/release notes -dir dist -tag \"$TAG\"")) {
		t.Error("release.yml doesn't write the release notes with the notes command")
	}
	for _, page := range []string{"download.mdx", "cloud-images.md"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "docs", "site", "src", "content", "docs", "install", page))
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("Only the %d newest nightly builds are kept", NightlyBuildsKept); !bytes.Contains(data, []byte(want)) {
			t.Errorf("install/%s doesn't say %q", page, want)
		}
	}
}

func TestNotesCommand(t *testing.T) {
	dir := writeRelease(t, true)
	var out bytes.Buffer
	if err := run(context.Background(), []string{"notes", "-dir", dir, "-tag", "v1.2.3"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	// The notes come from the release's files: its package, but no image.
	if !strings.Contains(out.String(), "`racksail_1.2.3_amd64.deb`") || strings.Contains(out.String(), ".iso") {
		t.Errorf("notes =\n%s", out.String())
	}
	if err := run(context.Background(), []string{"notes", "-dir", dir}, nil, &out); err == nil {
		t.Error("notes without a tag must fail")
	}
}
