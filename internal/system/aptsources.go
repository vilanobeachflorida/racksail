package system

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"runtime"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Debian keeps ZFS in contrib, the component of its archive for free
// software that needs what main doesn't have, or that can't be combined
// with it: ZFS's license and the kernel's don't go together. A server has
// main alone. The storage module turns contrib on for ZFS alone, from the
// mirrors the server's own sources name, pinned so that apt installs
// nothing else from it.

// The files that turn contrib on for ZFS. A server whose own sources have
// contrib gets neither.
const (
	ZFSSourcesFile = AptSourceDir + "/racksail-zfs.sources"
	ZFSPrefsFile   = AptPrefsDir + "/racksail-zfs.pref"
)

// AptSourcesList is the file that lists sources in apt's one-line format.
// Sources are also in AptSourceDir, in that format in files ending in .list
// and in deb822's in files ending in .sources.
const AptSourcesList = "/etc/apt/sources.list"

// ZFSSourcePackage is Debian's source package of ZFS. What Debian builds
// from it is all that Racksail installs from contrib.
const ZFSSourcePackage = "zfs-linux"

// AptEntry is one source of packages apt is configured with: a line of a
// sources.list file or a stanza of a .sources file.
type AptEntry struct {
	// File is the file it is in.
	File       string
	Types      []string
	URIs       []string
	Suites     []string
	Components []string
	// Architectures are those the entry is for, all of the server's when
	// there are none.
	Architectures []string
	// SignedBy is the keyring apt checks the source's package lists
	// against, or the key itself; empty where apt goes by the keys it
	// trusts for every source.
	SignedBy string
	// Disabled is a stanza that says Enabled: no, in any of apt's words.
	Disabled bool
}

// ParseAptSources reads the sources a file of apt's lists: in deb822's
// format when its name ends in .sources, in the one-line format otherwise.
// What it can't read it leaves out, as apt would refuse it.
func ParseAptSources(file string, data []byte) []AptEntry {
	if strings.HasSuffix(file, ".sources") {
		return parseDeb822Sources(file, data)
	}
	return parseOneLineSources(file, data)
}

// parseOneLineSources reads lines such as
// deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] http://deb.debian.org/debian trixie main.
func parseOneLineSources(file string, data []byte) []AptEntry {
	var out []AptEntry
	for line := range strings.Lines(string(data)) {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "deb" && fields[0] != "deb-src" {
			continue
		}
		e := AptEntry{File: file, Types: fields[:1]}
		rest := fields[1:]
		if strings.HasPrefix(rest[0], "[") {
			for len(rest) > 0 {
				option := rest[0]
				rest = rest[1:]
				switch key, value, _ := strings.Cut(strings.Trim(option, "[]"), "="); strings.ToLower(key) {
				case "signed-by":
					e.SignedBy = value
				case "arch":
					e.Architectures = strings.Split(value, ",")
				}
				if strings.HasSuffix(option, "]") {
					break
				}
			}
		}
		if len(rest) < 2 {
			continue
		}
		e.URIs, e.Suites, e.Components = rest[:1], rest[1:2], rest[2:]
		out = append(out, e)
	}
	return out
}

// parseDeb822Sources reads the stanzas of a .sources file.
func parseDeb822Sources(file string, data []byte) []AptEntry {
	var out []AptEntry
	var e AptEntry
	key := ""
	lists := map[string]*[]string{"types": &e.Types, "uris": &e.URIs, "suites": &e.Suites, "components": &e.Components, "architectures": &e.Architectures}
	flush := func() {
		if len(e.Types) > 0 && len(e.URIs) > 0 && len(e.Suites) > 0 {
			out = append(out, e)
		}
		e, key = AptEntry{File: file}, ""
	}
	flush()
	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "#"):
			continue
		case strings.TrimSpace(line) == "":
			flush()
			continue
		case line[0] == ' ' || line[0] == '\t':
			// A field that goes on, as a key written out in Signed-By does.
			if key == "signed-by" {
				e.SignedBy += "\n" + strings.TrimSpace(line)
			} else if list, ok := lists[key]; ok {
				*list = append(*list, strings.Fields(line)...)
			}
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
		switch key {
		case "signed-by":
			e.SignedBy = value
		case "enabled":
			e.Disabled = slices.Contains(aptNo, strings.ToLower(value))
		default:
			if list, ok := lists[key]; ok {
				*list = strings.Fields(value)
			}
		}
	}
	flush()
	return out
}

// aptNo are the words with which apt takes a setting for turned off.
var aptNo = []string{"no", "false", "without", "off", "disable", "0"}

// AptFileReader is what reading apt's sources takes of a server's files.
type AptFileReader interface {
	ReadDir(ctx context.Context, path string) ([]FileInfo, error)
	ReadFile(ctx context.Context, path string, limit int64) ([]byte, error)
}

// ReadAptSources reads every source apt has: those of AptSourcesList and of
// the files in AptSourceDir, in the order apt reads them, without the files
// a name leaves out, such as Racksail's own.
func ReadAptSources(ctx context.Context, files AptFileReader, without ...string) ([]AptEntry, error) {
	names := []string{AptSourcesList}
	list, err := files.ReadDir(ctx, AptSourceDir)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	var more []string
	for _, f := range list {
		if f.Mode.IsRegular() && (strings.HasSuffix(f.Path, ".list") || strings.HasSuffix(f.Path, ".sources")) {
			more = append(more, path.Join(AptSourceDir, path.Base(f.Path)))
		}
	}
	slices.Sort(more)
	var out []AptEntry
	for _, name := range append(names, more...) {
		if slices.Contains(without, name) {
			continue
		}
		data, err := files.ReadFile(ctx, name, 1<<20)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, ParseAptSources(name, data)...)
	}
	return out, nil
}

// AmongOwn finds a vendor's repository among the server's own sources, as
// someone may have added it by the vendor's instructions for a program they
// run themselves: an entry with one of the source's addresses and one of
// its suites, nil when there is none. One that brings none of the source's
// packages, as one for source code alone, counts when it names a key: apt
// reads none of its sources at all once two of them name one repository
// with different keys.
func (s AptSource) AmongOwn(ctx context.Context, files AptFileReader) (*AptEntry, error) {
	entries, err := ReadAptSources(ctx, files, s.sourcesPath())
	if err != nil {
		return nil, err
	}
	for i, e := range entries {
		if e.Disabled || !slices.ContainsFunc(s.URIs, func(u string) bool { return SameRepository(e, u, s.Suites...) }) {
			continue
		}
		if e.brings(s) || e.SignedBy != "" && e.SignedBy != s.KeyPath() {
			return &entries[i], nil
		}
	}
	return nil, nil
}

// brings reports whether an entry that has a source's repository brings its
// packages for this server.
func (e AptEntry) brings(s AptSource) bool {
	return slices.Contains(e.Types, "deb") && (len(e.Architectures) == 0 || slices.Contains(e.Architectures, runtime.GOARCH)) &&
		!slices.ContainsFunc(s.Components, func(c string) bool { return !slices.Contains(e.Components, c) })
}

// SameRepository reports whether an entry has the repository at an address
// in one of the suites. apt takes an address with and without a slash at
// its end for the same one.
func SameRepository(e AptEntry, uri string, suites ...string) bool {
	uri = strings.TrimRight(uri, "/")
	return slices.ContainsFunc(e.URIs, func(u string) bool { return strings.EqualFold(strings.TrimRight(u, "/"), uri) }) &&
		slices.ContainsFunc(e.Suites, func(suite string) bool { return slices.Contains(suites, suite) })
}

// releaseSuites are a Debian release's own suites: the release, its
// updates and its security fixes. Backports aren't among them.
func releaseSuites(codename string) []string {
	return []string{codename, codename + "-updates", codename + "-security"}
}

// debianEntry reports whether an entry has Debian's archive itself, from a
// mirror or a cache in front of one, rather than another vendor's packages
// for the same release. It goes by the keyring Debian's archive is signed
// with, and where no keyring is named, by the address: Debian's own hosts,
// or a path that ends in debian or debian-security, as mirrors' and caches'
// do, and as the lists of mirrors that Debian's cloud images use.
func debianEntry(e AptEntry) bool {
	if e.Disabled || !slices.Contains(e.Types, "deb") {
		return false
	}
	for _, raw := range e.URIs {
		u, err := url.Parse(raw)
		if err != nil {
			return false
		}
		switch u.Scheme {
		case "http", "https", "mirror", "mirror+http", "mirror+https", "mirror+file", "tor+http", "tor+https":
		default:
			// A disc or a folder on the server has no contrib to add.
			return false
		}
		if e.SignedBy != "" {
			continue
		}
		base := strings.TrimSuffix(path.Base(strings.TrimSuffix(u.Path, "/")), ".list")
		if !strings.Contains(strings.ToLower(u.Hostname()), "debian") && base != "debian" && base != "debian-security" {
			return false
		}
	}
	return e.SignedBy == "" || strings.Contains(e.SignedBy, "debian-archive-keyring")
}

// DebianEntries returns the entries of the server's sources that have a
// Debian release's own suites with main, each with those suites alone.
func DebianEntries(entries []AptEntry, codename string) []AptEntry {
	suites := releaseSuites(codename)
	var out []AptEntry
	for _, e := range entries {
		if !debianEntry(e) || !slices.Contains(e.Components, "main") {
			continue
		}
		var keep []string
		for _, s := range e.Suites {
			if slices.Contains(suites, s) && !slices.Contains(keep, s) {
				keep = append(keep, s)
			}
		}
		if len(keep) > 0 {
			e.Suites = keep
			out = append(out, e)
		}
	}
	return out
}

// ContribOn reports whether the server's own sources have Debian's contrib
// for a release already, as someone may have turned it on.
func ContribOn(entries []AptEntry, codename string) bool {
	return slices.ContainsFunc(entries, func(e AptEntry) bool {
		return debianEntry(e) && slices.Contains(e.Suites, codename) && slices.Contains(e.Components, "contrib")
	})
}

// aptValue is a word a sources file may hold as it is.
var aptValue = lazyregexp.New(`^[^\s#\x00-\x1f\x7f]{1,512}$`)

// ZFSSources returns the files that turn contrib on for ZFS: a .sources file
// with contrib from the Debian entries the server has, as DebianEntries
// returns them, and the pin that lets apt install from contrib what Debian
// builds from ZFS's source package, and nothing else.
func ZFSSources(debian []AptEntry) (sources, prefs []byte, err error) {
	if len(debian) == 0 {
		return nil, nil, fmt.Errorf("the server's apt sources have no Debian mirror to add contrib from: %w", ErrNotFound)
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\n# Debian's contrib, for ZFS alone, from the mirrors of the server's own sources;\n# %s keeps apt from installing anything else from it.\n", GeneratedHeader, path.Base(ZFSPrefsFile))
	var seen []string
	for _, e := range debian {
		for _, w := range slices.Concat(e.URIs, e.Suites) {
			if !aptValue.MatchString(w) {
				return nil, nil, fmt.Errorf("the apt source %q in %s: %w", w, e.File, ErrInvalid)
			}
		}
		var s strings.Builder
		fmt.Fprintf(&s, "\nTypes: deb\nURIs: %s\nSuites: %s\nComponents: contrib\n", strings.Join(e.URIs, " "), strings.Join(e.Suites, " "))
		if e.SignedBy != "" {
			// A key written out goes on over lines of its own, each one
			// indented, and an empty one as a dot.
			lines := strings.Split(e.SignedBy, "\n")
			s.WriteString("Signed-By:")
			if lines[0] != "" {
				s.WriteString(" " + lines[0])
			}
			for _, l := range lines[1:] {
				if l == "" {
					l = "."
				}
				s.WriteString("\n " + l)
			}
			s.WriteString("\n")
		}
		if !slices.Contains(seen, s.String()) {
			seen = append(seen, s.String())
			b.WriteString(s.String())
		}
	}
	return b.Bytes(), []byte(zfsPin), nil
}

// zfsPin lets apt install from Debian's contrib what is built from ZFS's
// source package, and nothing else. apt takes the first entry that names a
// package, whatever entries for every package say, those of the pin that
// keeps a server on its release included; so the second entry names every
// package with a pattern, which apt takes for naming each, rather than
// with the star of such entries.
const zfsPin = GeneratedHeader + `
# Debian keeps ZFS in contrib, which racksail-zfs.sources turns on for ZFS
# alone: apt installs from contrib what is built from ZFS's source package
# and nothing else. Add contrib to the server's own sources to have all of
# it, and Racksail removes both files.
Package: src:` + ZFSSourcePackage + `
Pin: release o=Debian,c=contrib
Pin-Priority: 990

Package: /./
Pin: release o=Debian,c=contrib
Pin-Priority: -1
`
