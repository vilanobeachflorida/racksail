package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// writeImage leaves an image in dir as iso/usb/build.sh does.
func writeImage(t *testing.T, dir, name, version string, firmware bool) usb.Image {
	t.Helper()
	folder := filepath.Join(dir, name)
	write := func(file, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum := func(content string) (string, int64) {
		s := sha256.Sum256([]byte(content))
		return hex.EncodeToString(s[:]), int64(len(content))
	}
	image := usb.Image{Version: version, Kernel: "6.12.57+deb13-amd64", Built: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)}
	for _, file := range []string{usb.KernelFile, usb.InitrdFile, usb.HeadersFile} {
		content := file
		if firmware && file == usb.InitrdFile {
			content += " with microcode"
		}
		f := usb.File{Name: file}
		f.SHA256, f.Size = sum(content)
		image.Boot = append(image.Boot, f)
		write(filepath.Join(folder, file), content)
	}
	kinds := []string{usb.LayerDebian, usb.LayerRacksail}
	if firmware {
		kinds = []string{usb.LayerDebian, usb.LayerFirmware, usb.LayerRacksail}
	}
	for _, kind := range kinds {
		l := usb.Layer{Kind: kind}
		l.SHA256, l.Size = sum(kind)
		image.Layers = append(image.Layers, l)
		write(filepath.Join(folder, l.Name()), kind)
	}
	desc, err := image.Encode()
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(folder, usb.ManifestFile), string(desc))
	write(folder+".img.xz", "a stick with "+name)
	return image
}

func TestUSBFiles(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	writeImage(t, dir, "racksail-1.2.3-amd64-usb", "1.2.3+20261222", false)
	image := writeImage(t, dir, "racksail-1.2.3-amd64-usb-firmware", "1.2.3+20261222", true)
	if err := os.WriteFile(filepath.Join(dir, "racksail-1.2.3-amd64-usb.sources"), []byte("openssl 3.5.1-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var printed bytes.Buffer
	if err := run(t.Context(), []string{"usb-files", "-dir", dir, "-out", out}, nil, &printed); err != nil || printed.String() != "1.2.3+20261222\n" {
		t.Fatalf("printed %q, %v", printed.String(), err)
	}
	names, err := artifacts(out)
	if err != nil {
		t.Fatal(err)
	}
	// The two images share all but the firmware and the files the kernel
	// starts with, and each has what servers look for.
	want := []string{
		"racksail-1.2.3-amd64-usb.img.xz", "racksail-1.2.3-amd64-usb-firmware.img.xz",
		usb.ReleaseImage("amd64", false), usb.ReleaseImage("amd64", true), SourcesFile,
	}
	signed := append(slices.Clone(want), ChecksumsFile)
	for _, f := range image.Files() {
		want = append(want, usb.ReleaseFile("amd64", f))
	}
	if len(names) != len(want)+1 {
		t.Errorf("the release has %v", names)
	}

	// Servers check those files against the description, which is signed.
	if err := run(t.Context(), []string{"to-sign", "-dir", out}, nil, &printed); err == nil {
		t.Error("the files to sign are known without the checksums")
	}
	if err := run(t.Context(), []string{"checksums", "-dir", out}, nil, &printed); err != nil {
		t.Fatal(err)
	}
	printed.Reset()
	if err := run(t.Context(), []string{"to-sign", "-dir", out}, nil, &printed); err != nil {
		t.Fatal(err)
	}
	slices.Sort(signed)
	if got := slices.Sorted(strings.Lines(printed.String())); strings.Join(got, "") != strings.Join(signed, "\n")+"\n" {
		t.Errorf("the release signs %q, not %q", got, signed)
	}
	for _, name := range want {
		if !slices.Contains(names, name) {
			t.Errorf("the release lacks %s, and has %v", name, names)
		}
		if strings.ContainsRune(name, '+') {
			t.Errorf("GitHub would change the name %s", name)
		}
	}

	// Images that were made again have the day in their names.
	again := t.TempDir()
	if _, err := USBFiles(dir, again, true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"racksail-1.2.3-20261222-amd64-usb.img.xz", "racksail-1.2.3-20261222-amd64-usb-firmware.img.xz"} {
		if _, err := os.Stat(filepath.Join(again, name)); err != nil {
			t.Error(err)
		}
	}

	// A file that isn't the one described doesn't go out.
	if err := os.WriteFile(filepath.Join(dir, "racksail-1.2.3-amd64-usb", usb.KernelFile), []byte("another kernel"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := USBFiles(dir, t.TempDir(), false); err == nil || !strings.Contains(err.Error(), "isn't the file") {
		t.Errorf("a changed kernel: %v", err)
	}
	if _, err := USBFiles(t.TempDir(), t.TempDir(), false); err == nil {
		t.Error("a folder without images must fail")
	}
}

func TestUSBReleases(t *testing.T) {
	for name, c := range map[string]struct {
		tags string
		want []USBRelease
	}{
		"nothing released": {"catalog v1.3.0-alpha.nightly.20261215.7", nil},
		"a release":        {"v1.2.2 v1.2.3 v1.2.3-rc.1", []USBRelease{{"v1.2.3", "1.2.3", updates.Stable, "v1.2.3"}}},
		"made again": {"v1.2.3 v1.2.3+20261222 v1.2.3+20261218 v1.2.2+20261230", []USBRelease{
			{"v1.2.3", "1.2.3", updates.Stable, "v1.2.3+20261222"},
		}},
		"a beta of the next": {"v1.2.3 v1.2.3+20261222 v1.3.0-beta.1 v1.3.0-beta.2", []USBRelease{
			{"v1.2.3", "1.2.3", updates.Stable, "v1.2.3+20261222"}, {"v1.3.0-beta.2", "1.3.0-beta.2", updates.Beta, "v1.3.0-beta.2"},
		}},
		"the newest comes last": {"v0.10.0-beta.1 v0.9.0", []USBRelease{
			{"v0.9.0", "0.9.0", updates.Stable, "v0.9.0"}, {"v0.10.0-beta.1", "0.10.0-beta.1", updates.Beta, "v0.10.0-beta.1"},
		}},
	} {
		if got := USBReleases(strings.Fields(c.tags)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"usb-releases"}, strings.NewReader("v1.2.3\n"), &out); err != nil {
		t.Fatal(err)
	}
	var list []map[string]string
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list) != 1 || list[0]["image"] != "v1.2.3" || list[0]["version"] != "1.2.3" {
		t.Errorf("the command printed %s (%v)", out.String(), err)
	}
	out.Reset()
	if err := run(t.Context(), []string{"usb-releases"}, strings.NewReader(""), &out); err != nil || out.String() != "[]\n" {
		t.Errorf("without releases the command printed %q, %v", out.String(), err)
	}
}

// A new release is tried on servers from the newest images before it, and a
// patch to an older release line on that line's.
func TestUSBReleasesBefore(t *testing.T) {
	const tags = "catalog v1.2.3 v1.2.4 v1.2.4+20261222 v1.3.0-beta.1 v1.3.0-beta.1+20261230 v1.3.0-beta.2 v1.3.0-beta.2.nightly.20270103.7"
	for version, want := range map[string]string{
		"1.2.3":                         "",
		"1.2.5":                         "v1.2.4+20261222",
		"1.3.0-beta.2":                  "v1.2.4+20261222 v1.3.0-beta.1+20261230",
		"1.3.0-beta.2.nightly.20270104": "v1.2.4+20261222 v1.3.0-beta.2",
		"1.3.0":                         "v1.2.4+20261222 v1.3.0-beta.2",
	} {
		var out bytes.Buffer
		if err := run(t.Context(), []string{"usb-releases", "-before", version}, strings.NewReader(tags), &out); err != nil {
			t.Fatal(err)
		}
		var list []USBRelease
		if err := json.Unmarshal(out.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		var images []string
		for _, r := range list {
			images = append(images, r.Image)
		}
		if got := strings.Join(images, " "); got != want {
			t.Errorf("before %s there are %q, not %q", version, got, want)
		}
	}
	if err := run(t.Context(), []string{"usb-releases", "-before", "soon"}, strings.NewReader(tags), io.Discard); err == nil {
		t.Error("soon is a version")
	}
}

// Superseded images go, and nothing else does.
func TestUSBOld(t *testing.T) {
	for name, c := range map[string]struct{ tags, want string }{
		"nothing released":   {"catalog v1.3.0-alpha.nightly.20261215.7", ""},
		"nothing made again": {"v1.2.2 v1.2.3 v1.2.3-rc.1", ""},
		"two of one":         {"v1.2.3 v1.2.3+20261218 v1.2.3+20261222", ""},
		"more of one":        {"v1.2.3+20261222 v1.2.3 v1.2.3+20261218 v1.2.3+20270104 v1.2.3+20261230", "v1.2.3+20261218 v1.2.3+20261222"},
		"another release":    {"v1.2.4 v1.2.3 v1.2.3+20261218 v1.2.3+20261222", "v1.2.3+20261218 v1.2.3+20261222"},
		"a beta of the next": {"v1.2.3 v1.2.3+20261218 v1.3.0-beta.1 v1.3.0-beta.1+20261218 v1.3.0-beta.2 v1.3.0-beta.2+20261222", "v1.3.0-beta.1+20261218"},
		"the beta came out":  {"v1.3.0 v1.3.0-beta.2 v1.3.0-beta.2+20261222", "v1.3.0-beta.2+20261222"},
		"not a day":          {"v1.2.3 v1.2.2+build.7 1.2.2+20261222", ""},
	} {
		if got := strings.Join(USBOld(strings.Fields(c.tags)), " "); got != c.want {
			t.Errorf("%s: %q, not %q", name, got, c.want)
		}
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"usb-old"}, strings.NewReader("v1.2.4\nv1.2.3\nv1.2.3+20261222\n"), &out); err != nil || out.String() != "v1.2.3+20261222\n" {
		t.Errorf("the command printed %q, %v", out.String(), err)
	}
}

// What dpkg says of the same versions.
func TestCompareDebian(t *testing.T) {
	sorted := []string{
		"0.9~", "0.9", "1.0~rc1-1", "1.0-1", "1.0-1+deb13u1", "1.0-1+deb13u2", "1.0-1+deb13u10", "1.0-2", "1.0a-1", "1.0+dfsg-1", "1.0.1-1",
		"1.09-1", "1.10-1", "6.12.107+1", "6.12.121+1", "1:0.5-1", "2:0.1-1",
	}
	for i, a := range sorted {
		for j, b := range sorted {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := compareDebian(a, b); got != want {
				t.Errorf("%s and %s compare as %d, not %d", a, b, got, want)
			}
		}
	}
	for _, same := range [][2]string{{"1.0", "1.0"}, {"0:1.0-1", "1.0-1"}, {"1.00-1", "1.0-1"}, {"1.0-0", "1.0"}} {
		if compareDebian(same[0], same[1]) != 0 {
			t.Errorf("%s and %s are the same version", same[0], same[1])
		}
	}
	// Where dpkg is at hand, it has the last word.
	dpkg, err := exec.LookPath("dpkg")
	if err != nil {
		return
	}
	for i, v := range sorted[1:] {
		if err := exec.Command(dpkg, "--compare-versions", sorted[i], "lt", v).Run(); err != nil {
			t.Errorf("dpkg doesn't sort %s before %s", sorted[i], v)
		}
	}
}

func TestFixedByDebian(t *testing.T) {
	xz, err := exec.LookPath("xz")
	if err != nil {
		t.Skip("xz isn't installed")
	}
	lists := map[string]string{
		"main": "Package: openssl\nBinary: openssl, libssl3t64\nVersion: 3.5.1-1+deb13u2\n\nPackage: openssl\nVersion: 3.5.1-1+deb13u1\n\n" +
			"Package: linux-signed-amd64\nVersion: 6.12.121+1\n\nPackage: samba\nVersion: 2:4.22.4+dfsg-1~deb13u1\n",
		"contrib":           "",
		"non-free-firmware": "Package: intel-microcode\nVersion: 3.20260811.1~deb13u1\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		component, ok := strings.CutPrefix(r.URL.Path, "/dists/trixie-security/")
		list, known := lists[strings.TrimSuffix(component, "/source/Sources.xz")]
		if !ok || !known {
			http.NotFound(w, r)
			return
		}
		cmd := exec.Command(xz, "--stdout")
		cmd.Stdin = strings.NewReader(list)
		packed, err := cmd.Output()
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(packed)
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), SourcesFile)
	fixed := func(sources string) string {
		t.Helper()
		if err := os.WriteFile(file, []byte(sources), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := run(t.Context(), []string{"usb-fixed", "-sources", file, "-mirror", srv.URL}, nil, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	// The image has a newer Samba than the security updates do.
	if got := fixed("linux-signed-amd64 6.12.121+1\nopenssl 3.5.1-1+deb13u2\nsamba 2:4.22.6+dfsg-0+deb13u1\n"); got != "" {
		t.Errorf("an image with everything has these to fix: %s", got)
	}
	want := "linux-signed-amd64 6.12.117+1 6.12.121+1\nopenssl 3.5.1-1+deb13u1 3.5.1-1+deb13u2\n"
	if got := fixed("openssl 3.5.1-1+deb13u1\nlinux-signed-amd64 6.12.117+1\nbash 5.2.37-2\n"); got != want {
		t.Errorf("Debian fixed %q, not %q", got, want)
	}
	if _, err := Fixed(nil, nil); err == nil {
		t.Error("an empty list must fail, as it says nothing of the images")
	}
	delete(lists, "contrib")
	if _, err := SecurityUpdates(t.Context(), srv.Client(), srv.URL); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a mirror without a list: %v", err)
	}
}

func TestUSBNotes(t *testing.T) {
	notes, err := Notes("v1.2.3", []string{"racksail-1.2.3-amd64-usb-firmware.img.xz", "racksail-1.2.3-amd64-usb.img.xz", usb.ReleaseImage("amd64", false)})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"**A server that runs from a USB stick**, without a system disk: `racksail-1.2.3-amd64-usb.img.xz`, or `racksail-1.2.3-amd64-usb-firmware.img.xz` with Debian's",
		"the `racksail-usb-` files what servers update their USB sticks from",
	} {
		if !strings.Contains(notes, want) && !strings.Contains(notes, strings.ToUpper(want[:1])+want[1:]) {
			t.Errorf("the notes don't say %q:\n%s", want, notes)
		}
	}

	dir := t.TempDir()
	before := filepath.Join(t.TempDir(), "before")
	for file, content := range map[string]string{
		before:                          "bash 5.2.37-2\nopenssl 3.5.1-1+deb13u1\n",
		filepath.Join(dir, SourcesFile): "bash 5.2.37-2\nopenssl 3.5.1-1+deb13u2\nzlib 1:1.3.1-1\n",
		filepath.Join(dir, "racksail-1.2.3-20261222-amd64-usb.img.xz"):          "",
		filepath.Join(dir, "racksail-1.2.3-20261222-amd64-usb-firmware.img.xz"): "",
	} {
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"usb-notes", "-dir", dir, "-tag", "v1.2.3+20261222", "-before", before}, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Racksail 1.2.3 for USB sticks, with Debian's updates until 22 December 2026.",
		"`racksail-1.2.3-20261222-amd64-usb.img.xz`, or `racksail-1.2.3-20261222-amd64-usb-firmware.img.xz`",
		"| openssl | 3.5.1-1+deb13u1 | 3.5.1-1+deb13u2 |\n",
		"release.yml@refs/heads/main",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the notes don't say %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "bash") || strings.Contains(out.String(), "zlib") {
		t.Errorf("the notes name what Debian didn't update:\n%s", out.String())
	}
	for _, tag := range []string{"v1.2.3", "v1.2.3+today", "1.2.3+20261222", "v1.2+20261222"} {
		if _, err := USBNotes(tag, []string{"racksail-1.2.3-amd64-usb.img.xz"}, nil, []byte("bash 5\n")); err == nil {
			t.Errorf("notes for %s must fail", tag)
		}
	}
}

// The release workflow publishes the images with these commands, under the
// names servers look for, and makes them again.
func TestReleaseWorkflowHasTheImages(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"go run ./packaging/release usb-files -dir usb-out -out dist\n",
		"go run ./packaging/release usb-files -dir usb-out -out dist -again)",
		"./release usb-releases <tags", "./release usb-fixed -sources " + SourcesFile,
		`go run ./packaging/release usb-releases -before "$version")`,
		`go run ./packaging/release usb-notes -dir dist -tag "$NEW" -before "$RUNNER_TEMP/` + SourcesFile,
		usb.ReleaseImage(usbArch, false) + " " + usb.ReleaseImage(usbArch, true) + " " + ChecksumsFile,
		"--pattern '*" + strings.TrimPrefix(stickFile("1.2.3", "", false), "racksail-1.2.3") + "'",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("release.yml doesn't have %q", want)
		}
	}
	// The harness starts servers of earlier releases from the same files.
	script, err := os.ReadFile(filepath.Join("..", "..", "test", "qemu", "release-image.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "--pattern '*" + strings.TrimPrefix(stickFile("1.2.3", "20261222", false), "racksail-1.2.3-20261222") + "'"; !strings.Contains(string(script), want) {
		t.Errorf("release-image.sh doesn't have %q", want)
	}
}
