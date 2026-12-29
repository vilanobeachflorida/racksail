package main

import (
	"bufio"
	"bytes"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system/debian"
	"github.com/vilanobeachflorida/racksail/modules/ai"
	"github.com/vilanobeachflorida/racksail/modules/databases"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// A package a repository has can still be impossible to install: servers take
// only some of a vendor's packages, those its filter lets in, and one of them
// may need another that is left out and that Debian doesn't have.

// index is what a repository's package list says.
type index struct {
	// have are the names debian.ReadIndex reads from it.
	have map[string]bool
	// needs are what each package depends on, each entry the names any one
	// of which will do.
	needs map[string][][]string
	// from are the packages that have or provide a name.
	from map[string][]string
}

// readIndex reads a Packages file.
func readIndex(data []byte) (index, error) {
	have, err := debian.ReadIndex(bytes.NewReader(data))
	if err != nil {
		return index{}, err
	}
	x := index{have: have, needs: map[string][][]string{}, from: map[string][]string{}}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	current := ""
	for sc.Scan() {
		field, value, _ := strings.Cut(sc.Text(), ": ")
		switch field {
		case "Package":
			current = strings.TrimSpace(value)
			x.from[current] = append(x.from[current], current)
		case "Provides":
			for _, names := range relations(value) {
				x.from[names[0]] = append(x.from[names[0]], current)
			}
		case "Depends", "Pre-Depends":
			x.needs[current] = append(x.needs[current], relations(value)...)
		}
	}
	return x, sc.Err()
}

// relations reads a list such as Depends has: "a (>= 1), b:any | c". Versions
// are left out, and so is the architecture a name may have.
func relations(list string) [][]string {
	var out [][]string
	for _, entry := range strings.Split(list, ",") {
		var names []string
		for _, one := range strings.Split(entry, "|") {
			name, _, _ := strings.Cut(strings.TrimSpace(one), " ")
			name, _, _ = strings.Cut(name, ":")
			if name != "" {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			out = append(out, names)
		}
	}
	return out
}

// lacks lists what keeps a vendor's package from being installed: what it
// needs, or what that needs in turn, that neither Debian has nor the filter
// lets in from the vendor. apt takes a package from the vendor wherever the
// filter lets it in, even when Debian has one too. Versions aren't compared.
func (x index) lacks(name string, main index, filter []string, seen map[string]bool) []string {
	if seen[name] {
		return nil
	}
	seen[name] = true
	var out []string
	for _, names := range x.needs[name] {
		// next is what apt installs for this one.
		next, ok := "", false
		for _, n := range names {
			i := slices.IndexFunc(x.from[n], func(p string) bool { return letsIn(filter, p) })
			if i >= 0 {
				next, ok = x.from[n][i], true
				break
			}
			if ok = len(main.from[n]) > 0; ok {
				break
			}
		}
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s needs %s", name, strings.Join(names, " or ")))
		case next != "":
			out = append(out, x.lacks(next, main, filter, seen)...)
		}
	}
	return out
}

// letsIn reports whether a filter, which has patterns of names, lets a
// package in.
func letsIn(filter []string, name string) bool {
	return slices.ContainsFunc(filter, func(pattern string) bool {
		ok, _ := path.Match(pattern, name)
		return ok
	})
}

// filterOf is which of a vendor's packages servers take, by its host, as the
// modules that install from there say.
func filterOf(host string) []string {
	var out []string
	for _, s := range slices.Concat(web.AptSources(), databases.AptSources(), ai.AptSources()) {
		if slices.ContainsFunc(s.URIs, func(uri string) bool {
			u, err := url.Parse(uri)
			return err == nil && u.Hostname() == host
		}) {
			out = append(out, s.Packages...)
		}
	}
	return out
}
