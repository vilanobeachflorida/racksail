package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system/debian"
)

// Paths from this directory.
const (
	recordDir  = "../../internal/system/debian"
	nfpmConfig = "../nfpm.yaml"
)

// recorded is what the record says, as the lists it was written from.
func recorded() map[string]map[string]map[string]bool {
	lists := map[string]map[string]map[string]bool{}
	for _, arch := range debian.Arches {
		lists[arch] = map[string]map[string]bool{}
		for _, component := range debian.Components {
			have := map[string]bool{}
			for _, name := range debian.Packages(component, arch) {
				have[name] = true
			}
			lists[arch][component] = have
		}
	}
	return lists
}

// Debian 13 has every package the modules, the installer, the Debian
// package and the code install, as internal/system/debian records, and
// nothing is recorded that none of them installs.
func TestEveryPackageIsRecorded(t *testing.T) {
	c := checker{record: recordDir, nfpm: nfpmConfig, stdout: io.Discard}
	lists := recorded()
	var problems []string
	for _, arch := range debian.Arches {
		found, err := c.checkDebian(arch, lists[arch])
		if err != nil {
			t.Fatal(err)
		}
		problems = append(problems, found...)
	}
	problems = append(problems, checkSimulated(lists)...)
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) > 0 {
		t.Log("this goes by internal/system/debian, which go run ./packaging/debcheck update writes from Debian's lists, " +
			"over the network: when a package is new to Racksail, run it, and when Debian has none by that name, install another")
	}
}

// Everything known to be missing is something Racksail names, and nothing
// Debian has.
func TestKnownMissing(t *testing.T) {
	lists := recorded()
	for _, p := range checkKnownMissing(lists) {
		t.Error(p)
	}
	named := map[string]bool{}
	for _, arch := range debian.Arches {
		want, err := wanted(arch, nfpmConfig)
		if err != nil {
			t.Fatal(err)
		}
		for _, wants := range want {
			for _, w := range wants {
				named[w.Name] = true
			}
		}
	}
	for name, why := range debian.KnownMissing {
		if !named[name] || why == "" {
			t.Errorf("%s is known to be missing, named %v, reason %q", name, named[name], why)
		}
	}
	for host, lacked := range vendorsLack {
		for _, name := range lacked {
			if !slices.ContainsFunc(vendored(host), func(w want) bool { return w.Name == name }) {
				t.Errorf("%s is known to be missing from %s, and nothing installs it from there", name, host)
			}
		}
	}
}

// The lists of every repository beside Debian's that a module installs from
// are read, for packages known to come from there.
func TestEveryRepositoryIsRead(t *testing.T) {
	read := map[string]bool{}
	for _, m := range modules.Default().All() {
		man := m.Manifest()
		for _, u := range man.Upstream {
			if u.Source.Type != "apt-repository" {
				continue
			}
			repo, err := url.Parse(u.Source.Repository)
			if err != nil {
				t.Fatal(err)
			}
			host := repo.Hostname()
			read[host] = true
			if vendors[host] == "" || len(vendored(host)) == 0 {
				t.Errorf("the %s module installs %s from %s: debcheck has to read its lists too, as vendors says, for the packages vendored names", man.ID, u.Name, host)
			}
		}
	}
	for host := range vendors {
		if !read[host] {
			t.Errorf("debcheck reads the lists of %s, and no module's manifest installs from there", host)
		}
	}
}

// archive serves package lists, as Debian's archive does below dists, by
// release, component and architecture. Each package is there with what its
// entry says besides its name and version.
type archive map[string]map[string]string

func (a archive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	have, ok := a[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/dists/"), "/Packages.gz")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	gz := gzip.NewWriter(w)
	defer gz.Close()
	for _, name := range slices.Sorted(maps.Keys(have)) {
		_, _ = io.WriteString(gz, "Package: "+name+"\nVersion: 1.0-1\n"+have[name]+"\n")
	}
}

// newArchive has what the record says, a package Racksail doesn't install,
// and the lists of PHP's repository with what is installed from there.
func newArchive() archive {
	a := archive{}
	for arch, lists := range recorded() {
		for component, have := range lists {
			entries := map[string]string{"something-else": ""}
			for name := range have {
				entries[name] = ""
			}
			a[debian.Release+"/"+component+"/binary-"+arch] = entries
		}
		php := map[string]string{}
		for _, w := range vendored("packages.sury.org") {
			if !slices.Contains(vendorsLack["packages.sury.org"], w.Name) {
				php[w.Name] = ""
			}
		}
		a["php/binary-"+arch] = php
	}
	return a
}

// debcheck runs the tool against an archive, keeping the record in dir, and
// returns what it printed.
func debcheck(t *testing.T, a archive, dir string, update bool) (string, error) {
	t.Helper()
	srv := httptest.NewServer(a)
	defer srv.Close()
	var out bytes.Buffer
	c := checker{
		client: srv.Client(), mirror: srv.URL, vendors: map[string]string{"packages.sury.org": srv.URL + "/dists/php"},
		record: dir, nfpm: nfpmConfig, stdout: &out,
	}
	err := c.run(context.Background(), update)
	return out.String(), err
}

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(recordDir)); err != nil {
		t.Fatal(err)
	}
	out, err := debcheck(t, newArchive(), dir, false)
	if err != nil || strings.Contains(out, "known to be missing on") ||
		!strings.Contains(out, "known to be missing from packages.sury.org for arm64: php5.6-excimer, ") {
		t.Fatalf("with everything there: %v\n%s", err, out)
	}
	for name, tc := range map[string]struct {
		change func(a archive)
		// missing is a package Racksail names that is said to be known to
		// be missing.
		missing string
		want    []string
	}{
		"a module's package": {
			change: func(a archive) { delete(a["trixie/main/binary-arm64"], "samba") },
			want: []string{
				"main of Debian trixie has no package samba for arm64, which is installed by the shares module, for Samba",
				filepath.Join(dir, "trixie", "main-arm64.txt") + " isn't what Debian's lists say",
			},
		},
		"the installer's firmware": {
			change: func(a archive) { delete(a["trixie/non-free-firmware/binary-amd64"], "intel-microcode") },
			want:   []string{"non-free-firmware of Debian trixie has no package intel-microcode for amd64, which is installed by the installer"},
		},
		"a package the code names": {
			change: func(a archive) { delete(a["trixie/main/binary-amd64"], "gdisk") },
			want:   []string{"has no package gdisk for amd64, which is installed by the agent, to partition disks"},
		},
		"a manifest's pattern": {
			change: func(a archive) {
				maps.DeleteFunc(a["trixie/main/binary-amd64"], func(name, _ string) bool { return strings.HasPrefix(name, "libnuma1") })
			},
			want: []string{"has no package libnuma1* for amd64, which is installed by the databases module"},
		},
		"a package only the simulated server has": {
			change: func(a archive) {
				delete(a["trixie/main/binary-amd64"], "cron")
				delete(a["trixie/main/binary-arm64"], "cron")
			},
			want: []string{"the simulated server has cron from Debian, and Debian trixie has no such package"},
		},
		"one from contrib": {
			change: func(a archive) { delete(a["trixie/contrib/binary-arm64"], "zfsutils-linux") },
			want: []string{
				"contrib of Debian trixie has no package zfsutils-linux for arm64, which is installed by the storage module, for OpenZFS",
				filepath.Join(dir, "trixie", "contrib-arm64.txt") + " isn't what Debian's lists say",
			},
		},
		"one that was missing": {
			change:  func(a archive) {},
			missing: "zfs-dkms",
			want:    []string{"Debian trixie has zfs-dkms for amd64: take it out of KnownMissing"},
		},
		"one missing all the same": {
			change: func(a archive) {
				delete(a["trixie/contrib/binary-amd64"], "zfs-dkms")
				delete(a["trixie/contrib/binary-arm64"], "zfs-dkms")
			},
			missing: "zfs-dkms",
			want:    []string{"known to be missing on amd64: zfs-dkms (for a test)", "contrib-amd64.txt isn't what Debian's lists say"},
		},
		"a vendor's": {
			change: func(a archive) { delete(a["php/binary-arm64"], "php5.6-json") },
			want:   []string{"packages.sury.org has no package php5.6-json for arm64, which is installed by the web module, for its runtimes"},
		},
		"an extension of PHP": {
			change: func(a archive) { delete(a["php/binary-amd64"], "php8.1-swoole") },
			want:   []string{"packages.sury.org has no package php8.1-swoole for amd64, which is installed by the web module, for its runtimes"},
		},
		"one a vendor was missing": {
			change: func(a archive) { a["php/binary-amd64"]["php8.0-swoole"] = "" },
			want:   []string{"packages.sury.org has php8.0-swoole for amd64: take it out of vendorsLack"},
		},
		"what a vendor's needs": {
			change: func(a archive) {
				a["php/binary-arm64"]["php5.6-imap"] = "Depends: php-common:any (>= 2:69~), libold1 (>= 8) | libold0\n"
				a["php/binary-arm64"]["libold1"] = ""
			},
			want: []string{"php5.6-imap from packages.sury.org can't be installed for arm64: php5.6-imap needs libold1 or libold0, which Debian trixie doesn't have"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.missing != "" {
				debian.KnownMissing[tc.missing] = "for a test"
				t.Cleanup(func() { delete(debian.KnownMissing, tc.missing) })
			}
			a := newArchive()
			tc.change(a)
			out, err := debcheck(t, a, dir, false)
			if err == nil {
				t.Errorf("the check passed:\n%s", out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("it doesn't say %q:\n%s", want, out)
				}
			}
		})
	}
}

// What a vendor's package needs is looked for where apt looks on a server.
func TestLacks(t *testing.T) {
	read := func(list string) index {
		t.Helper()
		x, err := readIndex([]byte(list))
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	main := read("Package: libc6\nVersion: 2.41-12\n\nPackage: exim4\nVersion: 4.98\nProvides: mail-transport-agent\n\n" +
		"Package: postfix\nVersion: 3.10\nProvides: mail-transport-agent\n\nPackage: libgd3\nVersion: 2.3.3\n\n")
	vendor := read("Package: php9-cli\nVersion: 9.0.1\nPre-Depends: php-common\nDepends: libc6 (>= 2.38), libgd3 (>= 2.1.0~alpha~) | libgd2, mail-transport-agent, phpapi-1\n\n" +
		"Package: php-common\nVersion: 2:99\nDepends: php9-cli\n\n" +
		"Package: php9-common\nVersion: 9.0.1\nProvides: phpapi-1, php9-json (= 9.0.1)\n\n" +
		"Package: libgd3\nVersion: 2.3.4\nDepends: libavif99\n\nPackage: libavif99\nVersion: 1.0\n\n")
	for name, tc := range map[string]struct {
		filter, want []string
	}{
		// Debian's libgd3 will do when the vendor's isn't let in.
		"by its name alone":        {filter: []string{"php*"}},
		"the vendor's own library": {filter: []string{"php*", "libgd*"}, want: []string{"libgd3 needs libavif99"}},
		"all of it":                {filter: []string{"php*", "libgd*", "libavif*"}},
		"not what provides a name": {filter: []string{"php9-cli", "php-common"}, want: []string{"php9-cli needs phpapi-1"}},
		"not what comes first":     {filter: []string{"php9-*"}, want: []string{"php9-cli needs php-common"}},
	} {
		if got := vendor.lacks("php9-cli", main, tc.filter, map[string]bool{}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// What servers take from each repository is what its module's source says,
// and lets in all that is installed from there.
func TestFilters(t *testing.T) {
	for host := range vendors {
		filter := filterOf(host)
		if len(filter) == 0 {
			t.Errorf("nothing says what servers take from %s", host)
		}
		for _, w := range vendored(host) {
			if !letsIn(filter, w.Name) {
				t.Errorf("%s is installed from %s, and %q doesn't let it in", w.Name, host, filter)
			}
		}
	}
}

// A list that can't be read says nothing about the packages in it.
func TestCheckWithoutAList(t *testing.T) {
	a := newArchive()
	delete(a, "trixie/main/binary-arm64")
	out, err := debcheck(t, a, recordDir, false)
	if err == nil || !strings.Contains(err.Error(), "main/binary-arm64/Packages.gz answered 404") || strings.Contains(out, "has no package") {
		t.Errorf("%v\n%s", err, out)
	}
}

// update writes the record the lists call for, which is the one that is
// committed when they say the same.
func TestUpdate(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, debian.Release), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := debcheck(t, newArchive(), dir, true); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, arch := range debian.Arches {
		for _, component := range debian.Components {
			want, err := os.ReadFile(filepath.Join(recordDir, debian.Record(component, arch)))
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dir, debian.Record(component, arch)))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s came out as\n%s\nwant\n%s", debian.Record(component, arch), got, want)
			}
		}
	}

	// What is missing is said all the same, and left out of the record.
	a := newArchive()
	delete(a["trixie/main/binary-amd64"], "samba")
	out, err := debcheck(t, a, dir, true)
	if err == nil || !strings.Contains(out, "has no package samba for amd64") || strings.Contains(out, "isn't what Debian's lists say") {
		t.Errorf("%v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(dir, debian.Record(debian.Main, "amd64")))
	if err != nil || strings.Contains(string(data), "\nsamba\n") {
		t.Errorf("samba is in the record: %v", err)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"list"}} {
		if err := run(context.Background(), args, io.Discard); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: %v", args, err)
		}
	}
}
