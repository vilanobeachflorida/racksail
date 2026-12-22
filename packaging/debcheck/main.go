// Command debcheck checks that Debian 13 has every package Racksail
// installs, on each architecture Racksail runs on.
//
//	go run ./packaging/debcheck check
//	go run ./packaging/debcheck update
//
// check reads the package lists of Debian's archive, and of the
// repositories beside it that modules install from, and fails when one
// lacks a package that a module's manifest, the installer, Racksail's Debian
// package or the code installs from there, or when one from a repository
// beside Debian's needs another that a server can't get. It also fails when
// internal/system/debian no longer records what Debian's lists say, which
// is what the tests and the simulated server go by without the network.
// update writes that record from the lists, then checks the same.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system/debian"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// checker reads package lists and holds what Racksail installs to them.
type checker struct {
	client *http.Client
	// mirror serves Debian's archive, and vendors the lists of the other
	// repositories by host.
	mirror  string
	vendors map[string]string
	// record is the directory of internal/system/debian, and nfpm the
	// Debian package's configuration.
	record, nfpm string
	stdout       io.Writer
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "check" && args[0] != "update" {
		return errors.New("usage: debcheck check | update")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	c := checker{client: &http.Client{Timeout: 10 * time.Minute}, vendors: vendors, stdout: stdout}
	flags.StringVar(&c.mirror, "mirror", "https://deb.debian.org/debian", "the mirror of Debian's archive to read the lists from")
	flags.StringVar(&c.record, "record", "internal/system/debian", "the directory the record is in")
	flags.StringVar(&c.nfpm, "nfpm", "packaging/nfpm.yaml", "the configuration of Racksail's Debian package")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	return c.run(ctx, args[0] == "update")
}

func (c checker) run(ctx context.Context, update bool) error {
	lists, mains, err := c.debianLists(ctx)
	if err != nil {
		return err
	}
	if update {
		for _, arch := range debian.Arches {
			for component, have := range lists[arch] {
				data, err := c.render(component, arch, have)
				if err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(c.record, filepath.FromSlash(debian.Record(component, arch))), data, 0o644); err != nil {
					return err
				}
			}
		}
	}
	var problems []string
	for _, arch := range debian.Arches {
		found, err := c.checkDebian(arch, lists[arch])
		if err != nil {
			return err
		}
		problems = append(problems, found...)
	}
	problems = append(problems, checkSimulated(lists)...)
	problems = append(problems, checkKnownMissing(lists)...)
	found, err := c.checkVendors(ctx, mains)
	if err != nil {
		return err
	}
	problems = append(problems, found...)
	for _, p := range problems {
		fmt.Fprintln(c.stdout, p)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%d problems with the packages Racksail installs on Debian %s", len(problems), debian.Release)
	}
	return nil
}

// debianLists reads the names in Debian's package lists, by architecture
// and component, and all that the main component's says, by architecture.
func (c checker) debianLists(ctx context.Context) (map[string]map[string]map[string]bool, map[string]index, error) {
	lists, mains := map[string]map[string]map[string]bool{}, map[string]index{}
	for _, arch := range debian.Arches {
		lists[arch] = map[string]map[string]bool{}
		for _, component := range debian.Components {
			x, err := c.list(ctx, c.mirror+"/dists/"+debian.Release+"/"+component, arch)
			if err != nil {
				return nil, nil, err
			}
			lists[arch][component] = x.have
			if component == debian.Main {
				mains[arch] = x
			}
		}
	}
	return lists, mains, nil
}

// list reads the package list of one component of a repository.
func (c checker) list(ctx context.Context, component, arch string) (index, error) {
	url := component + "/binary-" + arch + "/Packages.gz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return index{}, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return index{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return index{}, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return index{}, fmt.Errorf("%s: %w", url, err)
	}
	data, err := io.ReadAll(gz)
	if err != nil {
		return index{}, fmt.Errorf("%s: %w", url, err)
	}
	x, err := readIndex(data)
	if err != nil {
		return index{}, fmt.Errorf("%s: %w", url, err)
	}
	if len(x.have) == 0 {
		return index{}, fmt.Errorf("%s lists no packages", url)
	}
	fmt.Fprintf(c.stdout, "read %s: %d names\n", url, len(x.have))
	return x, nil
}

// render writes the record of a component for an architecture: the
// packages Racksail installs, or the simulated server has, that it has.
func (c checker) render(component, arch string, have map[string]bool) ([]byte, error) {
	want, err := wanted(arch, c.nfpm)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	wants := want[component]
	if component == debian.Main {
		wants = slices.Concat(wants, simulated(debianHost))
	}
	for _, w := range wants {
		for _, name := range w.matches(have) {
			names[name] = true
		}
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "# The packages Racksail installs that %s of Debian %s has for %s.\n", component, debian.Release, arch)
	b.WriteString("# Written by go run ./packaging/debcheck update, from Debian's package lists.\n")
	for _, name := range slices.Sorted(maps.Keys(names)) {
		b.WriteString(name + "\n")
	}
	return b.Bytes(), nil
}

// checkDebian lists the packages Racksail installs from Debian on an
// architecture that Debian's lists don't have, and says when the record
// isn't what they say.
func (c checker) checkDebian(arch string, lists map[string]map[string]bool) ([]string, error) {
	var problems []string
	want, err := wanted(arch, c.nfpm)
	if err != nil {
		return nil, err
	}
	for _, component := range slices.Sorted(maps.Keys(want)) {
		for _, w := range want[component] {
			if len(w.matches(lists[component])) > 0 {
				continue
			}
			if why, ok := debian.KnownMissing[w.Name]; ok {
				fmt.Fprintf(c.stdout, "known to be missing on %s: %s (%s)\n", arch, w.Name, why)
				continue
			}
			problems = append(problems, missing(component+" of Debian "+debian.Release, arch, w))
		}
		file := filepath.Join(c.record, filepath.FromSlash(debian.Record(component, arch)))
		recorded, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		rendered, err := c.render(component, arch, lists[component])
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(recorded, rendered) {
			problems = append(problems, file+" isn't what Debian's lists say: write it again with go run ./packaging/debcheck update, and look at what changed")
		}
	}
	return problems, nil
}

func missing(where, arch string, w want) string {
	return fmt.Sprintf("%s has no package %s for %s, which is installed by %s", where, w.Name, arch, strings.Join(w.By, " and "))
}

// checkSimulated lists the packages the simulated server has from Debian
// that Debian has for no architecture, in no component.
func checkSimulated(lists map[string]map[string]map[string]bool) []string {
	var problems []string
	for _, w := range simulated(debianHost) {
		_, known := debian.KnownMissing[w.Name]
		if !known && !slices.ContainsFunc(debian.Arches, func(arch string) bool { return inAny(lists[arch], w.Name) }) {
			problems = append(problems, fmt.Sprintf("the simulated server has %s from Debian, and Debian %s has no such package", w.Name, debian.Release))
		}
	}
	return problems
}

// checkKnownMissing lists the packages known to be missing that Debian has
// after all, in any component.
func checkKnownMissing(lists map[string]map[string]map[string]bool) []string {
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(debian.KnownMissing)) {
		for _, arch := range debian.Arches {
			if inAny(lists[arch], name) {
				problems = append(problems, fmt.Sprintf("Debian %s has %s for %s: take it out of KnownMissing in internal/system/debian", debian.Release, name, arch))
			}
		}
	}
	return problems
}

// inAny reports whether any component's list has a name.
func inAny(lists map[string]map[string]bool, name string) bool {
	return slices.ContainsFunc(debian.Components, func(component string) bool { return lists[component][name] })
}

// checkVendors lists the packages modules install from the repositories
// beside Debian's that those don't have, the ones known to be missing that
// they have after all, and what the others need that a server can't get, by
// what Debian's main component says for each architecture.
func (c checker) checkVendors(ctx context.Context, mains map[string]index) ([]string, error) {
	var problems []string
	for _, host := range slices.Sorted(maps.Keys(c.vendors)) {
		filter := filterOf(host)
		for _, arch := range debian.Arches {
			x, err := c.list(ctx, c.vendors[host], arch)
			if err != nil {
				return nil, err
			}
			var known []string
			seen := map[string]bool{}
			for _, w := range vendored(host) {
				names := w.matches(x.have)
				there := len(names) > 0
				switch lacked := slices.Contains(vendorsLack[host], w.Name); {
				case lacked && there:
					problems = append(problems, fmt.Sprintf("%s has %s for %s: take it out of vendorsLack in packaging/debcheck", host, w.Name, arch))
				case lacked:
					known = append(known, w.Name)
				case !there:
					problems = append(problems, missing(host, arch, w))
				}
				for _, name := range names {
					if !letsIn(filter, name) {
						problems = append(problems, fmt.Sprintf("%s is installed from %s for %s, and the filter servers have for it doesn't let it in", name, host, arch))
					}
					for _, lack := range x.lacks(name, mains[arch], filter, seen) {
						problems = append(problems, fmt.Sprintf("%s from %s can't be installed for %s: %s, which Debian %s doesn't have and the filter servers have for %s doesn't let in",
							name, host, arch, lack, debian.Release, host))
					}
				}
			}
			if len(known) > 0 {
				fmt.Fprintf(c.stdout, "known to be missing from %s for %s: %s\n", host, arch, strings.Join(known, ", "))
			}
		}
	}
	return problems, nil
}
