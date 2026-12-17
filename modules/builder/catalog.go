package builder

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// Runtimes the builder builds.
const (
	PHP    = "php"
	Node   = "node"
	Python = "python"
	Ruby   = "ruby"
)

// runtimeNames are the runtimes in the order screens list them.
var runtimeNames = []string{PHP, Node, Python, Ruby}

// runtimeTitles name the runtimes in messages.
var runtimeTitles = map[string]string{PHP: "PHP", Node: "Node.js", Python: "Python", Ruby: "Ruby"}

// Architectures builds are made for.
const (
	AMD64 = "amd64"
	ARM64 = "arm64"
)

// Download is a file a build fetches, pinned by its checksum and size.
type Download struct {
	URL    string `json:"url" doc:"Where the file is downloaded from"`
	SHA256 string `json:"sha256" doc:"The file's SHA-256 checksum, in hex"`
	Size   int64  `json:"size" doc:"The file's size in bytes"`
}

// Release is a version of a runtime the builder can build.
type Release struct {
	Runtime string
	Version string
	// Source is the upstream source archive.
	Source Download
	// Binaries are upstream's own relocatable builds by architecture,
	// which builds unpack rather than compile, as for Node.js.
	Binaries map[string]Download
	// Debian is the codename of the release whose build root builds it:
	// one from the same years, whose compilers and libraries it builds
	// with.
	Debian string
	// EndOfLife marks lines upstream no longer fixes.
	EndOfLife bool
}

// Line is what upstream keeps fixing with one release after another: the
// major and minor version, such as 8.4, and for Node.js the major version,
// such as 24.
func (r Release) Line() string {
	if r.Runtime == Node {
		major, _, _ := strings.Cut(r.Version, ".")
		return major
	}
	return versionLine(r.Version)
}

// DebianRelease is a release of Debian that build roots are made from.
type DebianRelease struct {
	Codename string
	Version  string
	// Snapshot is the moment of snapshot.debian.org the root is made
	// from, and Security the suite of security updates taken with it.
	Snapshot string
	Security string
	// OldKeys says the keys that signed the release's snapshot are among
	// Debian's removed ones, which apt is given too. Those keys have
	// expired since; Debian 13's apt checks a signature with Sequoia as of
	// when it was made, when they were valid.
	OldKeys bool
	// EssentialInSteps says the release's essential packages can't be
	// installed in one go, as Debian 8's init pre-depends on systemd-sysv,
	// so mmdebstrap installs them in steps, with the hooks it has for
	// Debian 8 and older.
	EssentialInSteps bool
	// Packages maps the names extensions use for build packages to the
	// release's own; an empty name means the release doesn't have one.
	Packages map[string]string
	// Libraries are the versions of libraries and compilers whose
	// minimums extensions check.
	Libraries map[string]string
}

// Extension is a PHP extension the builder can build into a recipe.
type Extension struct {
	Name    string
	Summary string
	// Zend extensions load with zend_extension, as opcache and xdebug do.
	Zend bool
	// Listed is the name php -m lists the extension by, when it isn't
	// its own, as Zend OPcache.
	Listed string
	// Requires names extensions that must be built along, such as pdo
	// for pdo_mysql.
	Requires []string
	Builds   []ExtensionBuild
}

// ExtensionBuild says how an extension is built for a range of PHP lines.
type ExtensionBuild struct {
	// From and To are the first and last PHP lines it covers; To is empty
	// for every line from From on.
	From, To string
	// Configure are the options of PHP's own configure script that build a
	// bundled extension.
	Configure []string
	// PECL are the releases of an extension from PECL, newest first; the
	// first is the default.
	PECL []PECLRelease
	// Packages are the build root's packages it needs, by the names
	// debianReleases maps or as Debian names every release shares.
	Packages []string
	// Needs are minimum versions of libraries or compilers the build root
	// must have.
	Needs []LibraryNeed
	// Shared says a bundled extension is built as a module of its own,
	// which the ini files load, as opcache always is; Builtin that it is
	// part of PHP without an option, as opcache is from PHP 8.5.
	Shared  bool
	Builtin bool
}

// PECLRelease is one release of a PECL package.
type PECLRelease struct {
	Package string
	// Module is the name of the module the package builds, which the ini
	// files load; the package's name in lowercase when empty.
	Module string
	// Listed is the name php -m lists the module by, when the release
	// registers it under another than the extension's, as libsodium 1.x
	// does.
	Listed  string
	Version string
	SHA256  string
	Size    int64
	// Configure are options of the extension's own configure script.
	Configure []string
}

// ModuleName is the name of the module the release builds.
func (p PECLRelease) ModuleName() string {
	if p.Module != "" {
		return p.Module
	}
	return strings.ToLower(p.Package)
}

// Download is where the release's tarball comes from.
func (p PECLRelease) Download() Download {
	return Download{URL: "https://pecl.php.net/get/" + strings.ToLower(p.Package) + "-" + p.Version + ".tgz", SHA256: p.SHA256, Size: p.Size}
}

// Downloads are the sources and binaries of every release the builder
// builds, and the PECL packages it adds to PHP.
func Downloads() []modules.Download {
	var out []modules.Download
	add := func(d Download) { out = append(out, modules.Download{URL: d.URL, SHA256: d.SHA256, Size: d.Size}) }
	for _, releases := range [][]Release{phpReleases, nodeReleases, pythonReleases, rubyReleases} {
		for _, r := range releases {
			add(r.Source)
			for _, b := range r.Binaries {
				add(b)
			}
		}
	}
	for _, e := range phpExtensions {
		for _, b := range e.Builds {
			for _, p := range b.PECL {
				add(p.Download())
			}
		}
	}
	return out
}

// LibraryNeed is a minimum version of a library or compiler.
type LibraryNeed struct {
	Name string
	Min  string
}

// Flag is a build option of a runtime, such as building PHP thread-safe.
type Flag struct {
	Name    string
	Summary string
	// Runtime is what it applies to, and From the first line that has it.
	Runtime string
	From    string
	// Packages are build packages it needs, as for ExtensionBuild.
	Packages []string
}

var linePattern = lazyregexp.New(`^[0-9]+\.[0-9]+`)

// versionLine returns the major and minor version of a version.
func versionLine(v string) string { return linePattern.FindString(v) }

// compareVersions orders dotted versions numerically, part by part;
// suffixes such as RC1 order before the release they lead to.
func compareVersions(a, b string) int {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	sa, sb := versionSuffix(a), versionSuffix(b)
	switch {
	case sa == sb:
		return 0
	case sa == "":
		return 1
	case sb == "":
		return -1
	}
	return strings.Compare(sa, sb)
}

var numberPattern = lazyregexp.New(`^[0-9]+`)

func versionParts(v string) []int {
	var out []int
	for _, part := range strings.Split(v, ".") {
		n := numberPattern.FindString(part)
		if n == "" {
			break
		}
		x, _ := strconv.Atoi(n)
		out = append(out, x)
	}
	return out
}

func versionSuffix(v string) string {
	last := v[strings.LastIndexByte(v, '.')+1:]
	return strings.TrimLeft(last, "0123456789")
}

// inLines reports whether a PHP line falls in a build's range.
func (b ExtensionBuild) inLines(line string) bool {
	if compareVersions(line, b.From) < 0 {
		return false
	}
	return b.To == "" || compareVersions(line, b.To) <= 0
}

// catalog indexes the data tables.
type catalog struct {
	releases   map[string][]Release
	extensions map[string]*Extension
	debian     map[string]*DebianRelease
	flags      map[string][]Flag
}

var (
	catalogOnce sync.Once
	theCatalog  *catalog
)

// data returns the builder's tables, indexed.
func data() *catalog {
	catalogOnce.Do(func() {
		c := &catalog{releases: map[string][]Release{}, extensions: map[string]*Extension{}, debian: map[string]*DebianRelease{}, flags: map[string][]Flag{}}
		for _, list := range [][]Release{phpReleases, nodeReleases, pythonReleases, rubyReleases} {
			for _, r := range list {
				c.releases[r.Runtime] = append(c.releases[r.Runtime], r)
			}
		}
		for rt := range c.releases {
			slices.SortFunc(c.releases[rt], func(a, b Release) int { return compareVersions(a.Version, b.Version) })
		}
		for i := range phpExtensions {
			c.extensions[phpExtensions[i].Name] = &phpExtensions[i]
		}
		for i := range debianReleases {
			c.debian[debianReleases[i].Codename] = &debianReleases[i]
		}
		for _, f := range buildFlags {
			c.flags[f.Runtime] = append(c.flags[f.Runtime], f)
		}
		theCatalog = c
	})
	return theCatalog
}

// Releases lists the versions of a runtime the builder can build, oldest
// first. Releases stay in the tables once they are there, so recipes that
// name one keep building after newer ones arrive.
func Releases(runtime string) []Release { return slices.Clone(data().releases[runtime]) }

// LatestReleases lists the newest release of each of a runtime's lines,
// oldest line first: what is offered for new recipes and prebuilt.
func LatestReleases(runtime string) []Release {
	var out []Release
	for _, r := range data().releases[runtime] {
		if latest, ok := LatestRelease(runtime, r.Line()); ok && latest.Version == r.Version {
			out = append(out, r)
		}
	}
	return out
}

// LookupRelease returns a runtime's release.
func LookupRelease(runtime, version string) (Release, bool) {
	for _, r := range data().releases[runtime] {
		if r.Version == version {
			return r, true
		}
	}
	return Release{}, false
}

// ResolveRelease returns the release a recipe's version stands for: the
// release itself for an exact version, and the newest of the line for a
// line such as 8.4.
func ResolveRelease(runtime, version string) (Release, bool) {
	if IsLine(runtime, version) {
		return LatestRelease(runtime, version)
	}
	return LookupRelease(runtime, version)
}

var (
	lineOnly  = lazyregexp.New(`^[0-9]+\.[0-9]+$`)
	majorOnly = lazyregexp.New(`^[0-9]+$`)
)

// IsLine reports whether a version of a runtime names a line, such as 8.4,
// rather than a release. For Node.js that is a major version, such as 24;
// recipes may also name one with its minor version, such as 24.22, and stay
// on that.
func IsLine(runtime, version string) bool {
	return lineOnly.MatchString(version) || runtime == Node && majorOnly.MatchString(version)
}

// LatestRelease returns the newest release of a runtime line, such as 8.4.
func LatestRelease(runtime, line string) (Release, bool) {
	var best Release
	found := false
	for _, r := range data().releases[runtime] {
		if (r.Line() == line || versionLine(r.Version) == line) && (!found || compareVersions(r.Version, best.Version) > 0) {
			best, found = r, true
		}
	}
	return best, found
}

// LookupExtension returns a PHP extension by name.
func LookupExtension(name string) (*Extension, bool) {
	e, ok := data().extensions[name]
	return e, ok
}

// Extensions lists the PHP extensions the builder knows, by name.
func Extensions() []*Extension {
	out := make([]*Extension, 0, len(phpExtensions))
	for i := range phpExtensions {
		out = append(out, &phpExtensions[i])
	}
	slices.SortFunc(out, func(a, b *Extension) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Flags lists a runtime's build options.
func Flags(runtime string) []Flag { return slices.Clone(data().flags[runtime]) }

// lookupFlag returns one of a runtime's build options.
func lookupFlag(runtime, name string) (Flag, bool) {
	for _, f := range data().flags[runtime] {
		if f.Name == name {
			return f, true
		}
	}
	return Flag{}, false
}

// Debian returns a Debian release by codename.
func Debian(codename string) (*DebianRelease, bool) {
	d, ok := data().debian[codename]
	return d, ok
}

// Package returns a release's name for a build package, and whether it
// has one: names the release maps are looked up, and any other name is
// taken as a Debian name every release shares.
func (d *DebianRelease) Package(name string) (string, bool) {
	if actual, mapped := d.Packages[name]; mapped {
		return actual, actual != ""
	}
	return name, true
}

// Library returns the release's version of a library or compiler.
func (d *DebianRelease) Library(name string) (string, bool) {
	v, ok := d.Libraries[name]
	return v, ok && v != ""
}

// Availability says whether something can be built for a runtime version,
// and why not when it can't.
type Availability struct {
	Available bool `json:"available" doc:"Whether it can be built"`
	// Reason is a code the screens translate, as builder.<reason>, with
	// Params; Message is the English text.
	Reason  string            `json:"reason,omitempty" doc:"Why it can't be built, as a code: not_in_line, needs_package or needs_library"`
	Params  map[string]string `json:"params,omitempty" doc:"What fills in the reason's message"`
	Message string            `json:"message,omitempty" doc:"Why it can't be built, in English"`
}

func unavailable(reason, message string, params map[string]string) Availability {
	return Availability{Reason: reason, Message: message, Params: params}
}

// ExtensionBuildFor returns how an extension is built for a PHP release,
// and whether it can be: an extension the release's line doesn't have, or
// that needs a package or library version its build root lacks, can't.
func ExtensionBuildFor(ext *Extension, rel Release) (ExtensionBuild, Availability) {
	line := rel.Line()
	i := slices.IndexFunc(ext.Builds, func(b ExtensionBuild) bool { return b.inLines(line) })
	if i < 0 {
		return ExtensionBuild{}, notInLine(ext.Name, rel)
	}
	b := ext.Builds[i]
	deb, ok := Debian(rel.Debian)
	if !ok {
		return b, notInLine(ext.Name, rel)
	}
	if a := deb.check(ext.Name, rel, b.Packages, b.Needs); !a.Available {
		return b, a
	}
	return b, Availability{Available: true}
}

// notInLine says something isn't available for a release's line.
func notInLine(what string, rel Release) Availability {
	rt := runtimeTitles[rel.Runtime]
	return unavailable("not_in_line", fmt.Sprintf("%s isn't available for %s %s.", what, rt, rel.Line()),
		map[string]string{"extension": what, "runtime": rt, "line": rel.Line()})
}

// check says whether a build root of the release has every package and
// library version a build for rel needs.
func (d *DebianRelease) check(what string, rel Release, packages []string, needs []LibraryNeed) Availability {
	rt := runtimeTitles[rel.Runtime]
	for _, p := range packages {
		if _, ok := d.Package(p); !ok {
			return unavailable("needs_package", fmt.Sprintf("%s needs %s, which Debian %s doesn't have.", what, p, d.Version),
				map[string]string{"extension": what, "runtime": rt, "line": rel.Line(), "package": p, "debian": d.Version})
		}
	}
	for _, n := range needs {
		have, ok := d.Library(n.Name)
		if !ok || compareVersions(have, n.Min) < 0 {
			if !ok {
				have = "none"
			}
			return unavailable("needs_library", fmt.Sprintf("%s needs %s %s or later, and Debian %s has %s.", what, n.Name, n.Min, d.Version, have),
				map[string]string{"extension": what, "runtime": rt, "line": rel.Line(), "library": n.Name, "min": n.Min, "debian": d.Version, "have": have})
		}
	}
	return Availability{Available: true}
}

// FlagFor says whether a build option can be used for a release.
func FlagFor(f Flag, rel Release) Availability {
	if f.From != "" && compareVersions(rel.Line(), f.From) < 0 {
		return notInLine(f.Name, rel)
	}
	deb, ok := Debian(rel.Debian)
	if !ok {
		return notInLine(f.Name, rel)
	}
	return deb.check(f.Name, rel, f.Packages, nil)
}

// PECLRelease returns the release of a PECL extension for a version, or
// the default one when version is empty.
func (b ExtensionBuild) PECLRelease(version string) (PECLRelease, bool) {
	if len(b.PECL) == 0 {
		return PECLRelease{}, false
	}
	if version == "" {
		return b.PECL[0], true
	}
	for _, p := range b.PECL {
		if p.Version == version {
			return p, true
		}
	}
	return PECLRelease{}, false
}

// rootPackagesFor lists the Debian packages of a release's build root: the
// common ones, and those of every runtime that the release has. One root
// per release and architecture serves every runtime built there.
func rootPackagesFor(d *DebianRelease) []string {
	out := slices.Clone(rootPackages)
	for _, rt := range runtimeNames {
		for _, p := range runtimeRootPackages[rt] {
			if actual, ok := d.Package(p); ok {
				out = append(out, actual)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
