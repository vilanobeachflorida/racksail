package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system/debian"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// A release has the images for USB sticks in two forms: a file to write to a
// new stick, and the parts servers update their sticks from, which fetch
// only what they lack. When Debian fixes something that is in the images
// between two releases, they are made again with the same Racksail, as a
// release of their own whose tag has the day after a plus.

// SourcesFile lists the source packages the images of a release are made
// of, with their versions. It tells later whether Debian has fixed any.
const SourcesFile = "racksail-usb-" + usbArch + "-sources.txt"

// usbArch is the only architecture there are images for.
const usbArch = "amd64"

// USBFiles puts the files a release has of the images in dir, where
// iso/usb/build.sh left them, into out. Images that were made again say so
// in the names of the files for new sticks.
func USBFiles(dir, out string, again bool) (version string, err error) {
	images, err := filepath.Glob(filepath.Join(dir, "racksail-*", usb.ManifestFile))
	if err != nil {
		return "", err
	}
	if len(images) == 0 {
		return "", fmt.Errorf("%s has no images for USB sticks", dir)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", err
	}
	for _, manifest := range images {
		desc, err := os.ReadFile(manifest)
		if err != nil {
			return "", err
		}
		image, err := usb.ParseImage(desc)
		if err != nil {
			return "", fmt.Errorf("%s: %w", manifest, err)
		}
		if version != "" && version != image.Version {
			return "", fmt.Errorf("%s has the images %s and %s; a release has one", dir, version, image.Version)
		}
		version = image.Version
		folder := filepath.Dir(manifest)
		for _, f := range image.Files() {
			from := filepath.Join(folder, f.Name)
			sum, size, err := hashFile(from)
			if err != nil {
				return "", err
			}
			if sum != f.SHA256 || size != f.Size {
				return "", fmt.Errorf("%s isn't the file %s describes", from, manifest)
			}
			if err := placeFile(from, filepath.Join(out, usb.ReleaseFile(usbArch, f))); err != nil {
				return "", err
			}
		}
		_, firmware := image.Layer(usb.LayerFirmware)
		if err := os.WriteFile(filepath.Join(out, usb.ReleaseImage(usbArch, firmware)), desc, 0o644); err != nil {
			return "", err
		}
		day := ""
		if again {
			day = usb.DebianDate(image.Version)
		}
		if err := placeFile(folder+".img.xz", filepath.Join(out, stickFile(usb.RacksailVersion(image.Version), day, firmware))); err != nil {
			return "", err
		}
	}
	sources, err := filepath.Glob(filepath.Join(dir, "racksail-*.sources"))
	if err != nil {
		return "", err
	}
	if len(sources) != 1 {
		return "", fmt.Errorf("%s has %d lists of what its images are made of, not one", dir, len(sources))
	}
	return version, placeFile(sources[0], filepath.Join(out, SourcesFile))
}

// stickFile names the file to write to a new stick. GitHub has no plus in
// the names of a release's files.
func stickFile(version, day string, firmware bool) string {
	name := "racksail-" + version
	if day != "" {
		name += "-" + day
	}
	name += "-" + usbArch + "-usb"
	if firmware {
		name += "-firmware"
	}
	return name + ".img.xz"
}

// placeFile has a file in another place too, without a second copy where
// that works. Two images share most of their files.
func placeFile(from, to string) error {
	if err := os.Remove(to); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Link(from, to); err == nil {
		return nil
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	f, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, in)
	return errors.Join(err, f.Close())
}

// USBRelease is a release whose images Debian may have fixed something in.
type USBRelease struct {
	// Tag is the release's, and Image that of the release with its newest
	// images, which is the same one until they are made again.
	Tag     string          `json:"tag"`
	Version string          `json:"version"`
	Channel updates.Channel `json:"channel"`
	Image   string          `json:"image"`
}

// USBReleases finds the releases whose images are kept up to date, among
// the tags of all: the newest stable one, and then the newest beta while it
// is newer. Nightly builds come every day anyway.
func USBReleases(tags []string) []USBRelease {
	type found struct {
		tag     string
		version updates.Version
	}
	newest := map[updates.Channel]*found{}
	// The day of the newest images made again, by the release's tag.
	days := map[string]string{}
	for _, tag := range tags {
		name, day, again := strings.Cut(tag, "+")
		ch, err := Channel(name)
		if err != nil || ch == updates.Nightly || !strings.HasPrefix(tag, "v") {
			continue
		}
		if again {
			if dateFormat.MatchString(day) && day > days[name] {
				days[name] = day
			}
			continue
		}
		v, _ := updates.ParseVersion(name)
		if have := newest[ch]; have == nil || v.Compare(have.version) > 0 {
			newest[ch] = &found{tag: tag, version: v}
		}
	}
	var out []USBRelease
	stable, beta := newest[updates.Stable], newest[updates.Beta]
	if stable != nil && beta != nil && stable.version.Compare(beta.version) > 0 {
		beta = nil
	}
	for _, r := range []*found{stable, beta} {
		if r == nil {
			continue
		}
		image := r.tag
		if day := days[r.tag]; day != "" {
			image += "+" + day
		}
		ch, _ := Channel(r.tag)
		out = append(out, USBRelease{Tag: r.tag, Version: strings.TrimPrefix(r.tag, "v"), Channel: ch, Image: image})
	}
	return out
}

// USBBefore leaves of the tags of all releases those before a version, whose
// servers update to it. Images made again go with their release.
func USBBefore(tags []string, version string) ([]string, error) {
	target, err := updates.ParseVersion(version)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(tags), func(tag string) bool {
		name, _, _ := strings.Cut(tag, "+")
		v, err := updates.ParseVersion(name)
		return err != nil || v.Compare(target) >= 0
	}), nil
}

// USBOld lists, among the tags of all releases, those with nothing but
// images that no server needs any more. The two newest stay of each release
// whose images are kept up to date: the newest, and the one before for
// servers that found it just before that came out.
func USBOld(tags []string) []string {
	kept := map[string]bool{}
	for _, r := range USBReleases(tags) {
		kept[r.Tag] = true
	}
	again := map[string][]string{}
	for _, tag := range tags {
		if name, day, ok := strings.Cut(tag, "+"); ok && strings.HasPrefix(tag, "v") && dateFormat.MatchString(day) {
			again[name] = append(again[name], tag)
		}
	}
	var out []string
	for name, list := range again {
		slices.Sort(list)
		if kept[name] {
			list = list[:max(len(list)-2, 0)]
		}
		out = append(out, list...)
	}
	slices.Sort(out)
	return out
}

// Fix is a package Debian has fixed.
type Fix struct {
	Source, From, To string
}

// Fixed lists what Debian has fixed among the source packages of images,
// as SourcesFile lists them, going by the versions among Debian's security
// updates.
func Fixed(sources []byte, security map[string]string) ([]Fix, error) {
	have, err := parseSources(sources)
	if err != nil {
		return nil, err
	}
	return newer(have, security), nil
}

// newer lists what has a newer version than the images do.
func newer(have, now map[string]string) []Fix {
	var out []Fix
	for _, source := range slices.Sorted(maps.Keys(have)) {
		if to := now[source]; to != "" && compareDebian(to, have[source]) > 0 {
			out = append(out, Fix{Source: source, From: have[source], To: to})
		}
	}
	return out
}

func parseSources(list []byte) (map[string]string, error) {
	out := map[string]string{}
	for line := range strings.Lines(string(list)) {
		f := strings.Fields(line)
		if len(f) != 2 {
			return nil, fmt.Errorf("%q isn't a source package and its version", strings.TrimSpace(line))
		}
		// Packages of one source can have versions of their own.
		if have := out[f[0]]; have == "" || compareDebian(f[1], have) < 0 {
			out[f[0]] = f[1]
		}
	}
	if len(out) == 0 {
		return nil, errors.New("the list of source packages is empty")
	}
	return out, nil
}

// SecurityUpdates reads the versions of the source packages among Debian's
// security updates, from a mirror of them.
func SecurityUpdates(ctx context.Context, client *http.Client, mirror string) (map[string]string, error) {
	out := map[string]string{}
	for _, component := range []string{debian.Main, "contrib", debian.Firmware} {
		url := strings.TrimSuffix(mirror, "/") + "/dists/" + debian.Release + "-security/" + component + "/source/Sources.xz"
		if err := readSources(ctx, client, url, out); err != nil {
			return nil, fmt.Errorf("%s: %w", url, err)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s lists no security updates", mirror)
	}
	return out, nil
}

func readSources(ctx context.Context, client *http.Client, url string, into map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the mirror answered %s", resp.Status)
	}
	// Debian packs these lists with xz only, which Go's library can't read.
	xz := exec.CommandContext(ctx, "xz", "--decompress", "--stdout")
	xz.Stdin = resp.Body
	list, err := xz.Output()
	if err != nil {
		return fmt.Errorf("unpacking the list: %w", err)
	}
	var name, version string
	add := func() {
		if name != "" && version != "" && (into[name] == "" || compareDebian(version, into[name]) > 0) {
			into[name] = version
		}
		name, version = "", ""
	}
	sc := bufio.NewScanner(strings.NewReader(string(list)))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			add()
		} else if v, ok := strings.CutPrefix(line, "Package: "); ok {
			name = v
		} else if v, ok := strings.CutPrefix(line, "Version: "); ok {
			version = v
		}
	}
	add()
	return sc.Err()
}

// compareDebian orders two versions of a Debian package as dpkg does: by
// epoch, upstream version and revision, in which a tilde comes before
// everything, even the end.
func compareDebian(a, b string) int {
	split := func(v string) (epoch int, upstream, revision string) {
		if e, rest, ok := strings.Cut(v, ":"); ok {
			epoch, _ = strconv.Atoi(e)
			v = rest
		}
		if i := strings.LastIndexByte(v, '-'); i >= 0 {
			return epoch, v[:i], v[i+1:]
		}
		return epoch, v, ""
	}
	epochA, upstreamA, revisionA := split(a)
	epochB, upstreamB, revisionB := split(b)
	return cmp.Or(cmp.Compare(epochA, epochB), comparePart(upstreamA, upstreamB), comparePart(revisionA, revisionB))
}

func comparePart(a, b string) int {
	digit := func(s string) bool { return s != "" && '0' <= s[0] && s[0] <= '9' }
	// Letters sort before other characters, and the end before both.
	order := func(s string) int {
		switch {
		case s == "" || digit(s):
			return 0
		case s[0] == '~':
			return -1
		case 'a' <= s[0]|0x20 && s[0]|0x20 <= 'z':
			return int(s[0])
		}
		return int(s[0]) + 256
	}
	number := func(s string) (string, string) {
		i := 0
		for digit(s[i:]) {
			i++
		}
		return strings.TrimLeft(s[:i], "0"), s[i:]
	}
	for a != "" || b != "" {
		for a != "" && !digit(a) || b != "" && !digit(b) {
			if c := cmp.Compare(order(a), order(b)); c != 0 {
				return c
			}
			a, b = a[1:], b[1:]
		}
		var na, nb string
		na, a = number(a)
		nb, b = number(b)
		if c := cmp.Or(cmp.Compare(len(na), len(nb)), strings.Compare(na, nb)); c != 0 {
			return c
		}
	}
	return 0
}
