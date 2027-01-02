package main

import (
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system/debian"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	_ "github.com/vilanobeachflorida/racksail/modules/all"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// inCode are the packages Racksail's code installs that nothing else here
// names, with what installs each. The simulated server refuses a package
// that isn't recorded, so a test of code that installs another one fails
// until it is added here and the record is written again.
var inCode = map[string]string{
	"gdisk":               "the agent, to partition disks",
	"libgomp1":            "the ai module, for llama.cpp's builds",
	"python3":             "the shares module, to run wsdd",
	"unattended-upgrades": "the agent, for automatic updates",
	"xfsprogs":            "the agent, to format disks",
}

// vendors are the repositories beside Debian's that modules install from,
// by host: where each keeps its package lists for the release.
var vendors = map[string]string{
	"apt.postgresql.org":  "https://apt.postgresql.org/pub/repos/apt/dists/" + debian.Release + "-pgdg/main",
	"downloads.claude.ai": "https://downloads.claude.ai/claude-code/apt/stable/dists/stable/main",
	"packages.sury.org":   "https://packages.sury.org/php/dists/" + debian.Release + "/main",
}

// vendorsLack are the packages modules name that their repository beside
// Debian's doesn't have, by its host. PHP's are extensions sites may ask for
// that it builds for newer versions alone: a site that asks for one on these
// versions, all past their end of life, can't have its PHP installed.
var vendorsLack = map[string][]string{
	"packages.sury.org": {
		"php5.6-excimer", "php5.6-http", "php5.6-maxminddb", "php5.6-pcov", "php5.6-swoole", "php5.6-uuid", "php5.6-vips", "php5.6-zstd",
		"php7.0-excimer", "php7.0-maxminddb", "php7.0-pcov", "php7.0-swoole",
		"php7.1-maxminddb", "php7.1-swoole",
		"php7.2-swoole", "php7.3-swoole", "php7.4-swoole", "php8.0-swoole",
	},
}

// debianHost is the host the simulated server has Debian's packages from.
const debianHost = "deb.debian.org"

// want is a package Racksail installs.
type want struct {
	// Name is its name, or a pattern where a manifest has one.
	Name string
	// By says what installs it.
	By []string
}

// packages gathers names with what installs each.
type packages map[string][]string

func (p packages) add(what string, names ...string) {
	for _, name := range names {
		if !slices.Contains(p[name], what) {
			p[name] = append(p[name], what)
		}
	}
}

func (p packages) list() []want {
	var out []want
	for _, name := range slices.Sorted(maps.Keys(p)) {
		out = append(out, want{Name: name, By: p[name]})
	}
	return out
}

// matches lists the names of an index the package is there under.
func (w want) matches(have map[string]bool) []string {
	if !strings.ContainsAny(w.Name, "*?[") {
		if have[w.Name] {
			return []string{w.Name}
		}
		return nil
	}
	var out []string
	for name := range have {
		if ok, _ := path.Match(w.Name, name); ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// wanted lists the packages Racksail installs from each component of
// Debian's archive on an architecture: the ones the modules' manifests
// name, from contrib those debian.FromContrib names, the installer's, those
// the Debian package depends on, as its configuration at nfpm says, and the
// code's own.
func wanted(arch, nfpm string) (map[string][]want, error) {
	main, contrib, firmware := packages{}, packages{}, packages{}
	for _, m := range modules.Default().All() {
		man := m.Manifest()
		if on := man.Hardware.Arch; len(on) > 0 && !slices.Contains(on, arch) {
			continue
		}
		for _, u := range man.Upstream {
			if t := u.Source.Type; t != "debian" && t != "present" || !u.For(arch) {
				continue
			}
			for _, name := range u.Source.Packages {
				if slices.Contains(debian.FromContrib, name) {
					contrib.add("the "+man.ID+" module, for "+u.Name, name)
				} else {
					main.add("the "+man.ID+" module, for "+u.Name, name)
				}
			}
		}
	}
	main.add("the web module, for its runtimes", web.AptPackages()[debianHost]...)
	installs := installer.DebianPackages(arch)
	main.add("the installer", installs[debian.Main]...)
	firmware.add("the installer", installs[debian.Firmware]...)
	depends, err := packageDepends(nfpm)
	if err != nil {
		return nil, err
	}
	main.add("Racksail's Debian package", depends...)
	for name, what := range inCode {
		main.add(what, name)
	}
	// The headers of the newest kernel there is, which a server has ZFS's
	// module compiled against.
	main.add("the agent, for ZFS's module", "linux-headers-"+arch)
	return map[string][]want{debian.Main: main.list(), debian.Contrib: contrib.list(), debian.Firmware: firmware.list()}, nil
}

// vendored lists the packages modules install from one of the vendors: the
// ones the simulated server has from there, and every PHP version's with the
// extensions sites may ask for.
func vendored(host string) []want {
	p := packages{}
	p.add("the web module, for its runtimes", web.AptPackages()[host]...)
	for _, w := range simulated(host) {
		p.add("the simulated server", w.Name)
	}
	return p.list()
}

// packageDepends reads what Racksail's Debian package depends on and
// recommends from nfpm's configuration.
func packageDepends(nfpm string) ([]string, error) {
	data, err := os.ReadFile(nfpm)
	if err != nil {
		return nil, err
	}
	var config struct {
		Depends    []string `yaml:"depends"`
		Recommends []string `yaml:"recommends"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("%s: %w", nfpm, err)
	}
	if len(config.Depends) == 0 {
		return nil, fmt.Errorf("%s names no packages the Debian package depends on", nfpm)
	}
	return slices.Concat(config.Depends, config.Recommends), nil
}

// simulated lists the packages the simulated server has from a repository.
// It is told of them whichever architecture they are for, such as the
// kernel of each.
func simulated(host string) []want {
	p := packages{}
	for name, from := range sim.Archive() {
		if from == host {
			p.add("the simulated server", name)
		}
	}
	return p.list()
}
