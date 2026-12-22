// Package debian records which of the packages Racksail installs Debian 13
// has, for each architecture Racksail runs on. What a server installs it
// looks up in Debian's package lists, which the tests can't read: they run
// without the network. So the record stands in for the lists. The tests
// hold every package the modules' manifests, the installer and Racksail's
// own code name to it, and the simulated server refuses a package it
// doesn't have, as apt does. packaging/debcheck writes it from Debian's
// lists and checks it against them.
package debian

import (
	"bufio"
	"embed"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Release is the release Racksail runs on, as Debian's archive names it.
const Release = "trixie"

// The components of Debian's archive Racksail installs from: Main, the one
// every server has; Firmware, which the installer adds for a machine whose
// hardware needs it; and Contrib, which the storage module turns on for ZFS
// alone, whose license can't be combined with the kernel's.
const (
	Main     = "main"
	Contrib  = "contrib"
	Firmware = "non-free-firmware"
)

// Components are the components of Debian's archive Racksail installs
// from, each of which has its own record.
var Components = []string{Main, Contrib, Firmware}

// FromContrib are the packages Racksail installs from contrib, all of them
// built from ZFS's source package, system.ZFSSourcePackage.
var FromContrib = []string{"zfs-dkms", "zfsutils-linux"}

// Arches are the architectures Racksail runs on, as Debian names them.
var Arches = []string{"amd64", "arm64"}

// KnownMissing are packages Racksail names though a server's lists don't
// have them, with why. One that Debian's archive gains, or that nothing
// names any more, is taken out: the checks say so.
var KnownMissing = map[string]string{}

// Record is where a component's packages for an architecture are recorded,
// below this package's directory.
func Record(component, arch string) string {
	return Release + "/" + component + "-" + arch + ".txt"
}

//go:embed trixie
var records embed.FS

// read keeps each record once it is read: the simulated server asks for
// every package it installs.
var read sync.Map

// Packages are the packages recorded for a component and an architecture,
// sorted; none for an architecture Racksail doesn't run on.
func Packages(component, arch string) []string {
	name := Record(component, arch)
	if have, ok := read.Load(name); ok {
		return have.([]string)
	}
	data, err := records.ReadFile(name)
	if err != nil {
		return nil
	}
	var have []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			have = append(have, line)
		}
	}
	read.Store(name, have)
	return have
}

// Has reports whether Debian 13's main component has a package for an
// architecture, as far as it is recorded.
func Has(arch, name string) bool { return HasIn(Main, arch, name) }

// HasIn reports whether a component of Debian 13's archive has a package
// for an architecture, as far as it is recorded.
func HasIn(component, arch, name string) bool {
	_, ok := slices.BinarySearch(Packages(component, arch), name)
	return ok
}

// KernelFlavor returns the flavor of one of Debian's kernels by its
// release, as uname -r says it: amd64 for 6.12.48+deb13-amd64, cloud-amd64
// for 6.12.48+deb13-cloud-amd64, and amd64 for Debian 12's 6.1.0-37-amd64,
// whose release has the number of its ABI first. The packages linux-image-
// and linux-headers- with the flavor bring the newest kernel of it and its
// headers. A release that isn't made like one of Debian's has none.
func KernelFlavor(release string) string {
	version, rest, ok := strings.Cut(release, "-")
	if !ok || version == "" || version[0] < '0' || version[0] > '9' {
		return ""
	}
	if abi, after, ok := strings.Cut(rest, "-"); ok && strings.Trim(abi, "0123456789") == "" {
		rest = after
	}
	if !flavorPattern.MatchString(rest) {
		return ""
	}
	return rest
}

// flavorPattern matches a kernel's flavor, such as amd64 or cloud-arm64.
var flavorPattern = lazyregexp.New(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ReadIndex reads the names one of Debian's Packages indexes lists, and the
// virtual names exactly one of its packages provides, which apt installs
// that package for.
func ReadIndex(r io.Reader) (map[string]bool, error) {
	have := map[string]bool{}
	providers := map[string]map[string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	current := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "Package: "):
			current = strings.TrimSpace(strings.TrimPrefix(line, "Package: "))
			have[current] = true
		case strings.HasPrefix(line, "Provides: "):
			for _, p := range strings.Split(strings.TrimPrefix(line, "Provides: "), ",") {
				name, _, _ := strings.Cut(strings.TrimSpace(p), " ")
				if providers[name] == nil {
					providers[name] = map[string]bool{}
				}
				providers[name][current] = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for name, by := range providers {
		if !have[name] && len(by) == 1 {
			have[name] = true
		}
	}
	return have, nil
}
