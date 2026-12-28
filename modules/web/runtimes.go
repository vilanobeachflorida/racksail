package web

import (
	_ "embed"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The runtimes sites run on, and the tools deploys use. Each is installed
// the first time a site needs it, into an immutable versioned directory
// under /opt/racksail/runtimes, or from a pinned apt repository, and is
// verified against its vendor's signature or a checksum pinned here. New
// releases of the pinned lines go in here by themselves (catalog/updates) and
// reach servers with Racksail's releases; Node's patch releases also come
// straight from nodejs.org, checked against its release keys.

// Runtime names.
const (
	RuntimePHP    = "php"
	RuntimeNode   = "node"
	RuntimePython = "python"
	RuntimeRuby   = "ruby"
	RuntimeBun    = "bun"
	RuntimeDeno   = "deno"
	// Tools deploys and stacks use.
	RuntimeApache   = "apache"
	RuntimeUV       = "uv"
	RuntimeWPCLI    = "wp-cli"
	RuntimeComposer = "composer"
	RuntimeGit      = "git"
	RuntimeHugo     = "hugo"
	RuntimePodman   = "podman"
)

// Line is a release line of a runtime: the version people pick, which
// takes its patch releases automatically.
type Line struct {
	Version string `json:"version" doc:"The release line" example:"8.4"`
	// Patch is the newest patch release this binary knows, for runtimes
	// installed from archives.
	Patch string `json:"patch,omitempty" doc:"The newest patch release Racksail installs"`
	// EOL is when the line stops getting security fixes, as a date.
	EOL     string `json:"eol,omitempty" doc:"When the line stops getting security fixes"`
	Default bool   `json:"default,omitempty" doc:"Whether new sites get this line"`
}

// Legacy reports whether the line's end of life has passed.
func (l Line) Legacy(now time.Time) bool {
	if l.EOL == "" {
		return false
	}
	eol, err := time.Parse(time.DateOnly, l.EOL)
	return err == nil && now.After(eol.Add(24*time.Hour))
}

// RuntimeInfo describes a runtime.
type RuntimeInfo struct {
	Name  string `json:"name" doc:"The runtime" example:"php"`
	Title string `json:"title" doc:"Its name for people" example:"PHP"`
	// Lines are the release lines sites can use, oldest first.
	Lines []Line `json:"lines" doc:"The release lines sites can use"`
	// JIT runtimes need memory that is both writable and executable.
	JIT bool `json:"jit,omitempty" doc:"Whether it compiles code as it runs"`
	// Source says how it is installed: apt, archive, uv or file.
	Source string `json:"source" doc:"How it is installed: from an apt repository, a vendor archive, through uv, or as a single file"`
	// Tool runtimes serve deploys and stacks rather than sites directly.
	Tool bool `json:"tool,omitempty" doc:"Whether it is a tool deploys use rather than something sites run on"`
	// Build says builder bundles may stand in for it.
	Build bool `json:"build,omitempty" doc:"Whether custom builds from the builder can stand in for it"`
}

// The pinned releases of archive runtimes.
var (
	nodeLines = []Line{
		{Version: "18", Patch: "18.20.8", EOL: "2025-04-30"},
		{Version: "20", Patch: "20.20.2", EOL: "2026-04-30"},
		{Version: "22", Patch: "22.24.0", EOL: "2027-04-30"},
		{Version: "24", Patch: "24.24.0", EOL: "2028-04-30", Default: true},
		{Version: "26", Patch: "26.15.1", EOL: "2029-04-30"},
	}
	phpLines = []Line{
		{Version: "5.6", EOL: "2018-12-31"}, {Version: "7.0", EOL: "2019-01-10"}, {Version: "7.1", EOL: "2019-12-01"},
		{Version: "7.2", EOL: "2020-11-30"}, {Version: "7.3", EOL: "2021-12-06"}, {Version: "7.4", EOL: "2022-11-28"},
		{Version: "8.0", EOL: "2023-11-26"}, {Version: "8.1", EOL: "2025-12-31"}, {Version: "8.2", EOL: "2026-12-31"},
		{Version: "8.3", EOL: "2027-12-31"}, {Version: "8.4", EOL: "2028-12-31", Default: true}, {Version: "8.5", EOL: "2029-12-31"},
	}
	pythonLines = []Line{
		{Version: "3.9", EOL: "2025-10-31"}, {Version: "3.10", EOL: "2026-10-31"}, {Version: "3.11", EOL: "2027-10-31"},
		{Version: "3.12", EOL: "2028-10-31"}, {Version: "3.13", EOL: "2029-10-31", Default: true}, {Version: "3.14", EOL: "2030-10-31"},
	}
	// Ruby comes from Debian; other versions are custom builds.
	rubyLines = []Line{{Version: "3.3", EOL: "2027-03-31", Default: true}}
	bunLines  = []Line{{Version: "1", Patch: "1.5.0", Default: true}}
	denoLines = []Line{{Version: "2", Patch: "2.9.10", Default: true}}
	uvLines   = []Line{{Version: "0.13", Patch: "0.13.17", Default: true}}
	// Composer 2.2 is the long-term line for PHP older than 7.2.5.
	composerLines = []Line{{Version: "2.2", Patch: "2.2.34", EOL: "2026-12-31"}, {Version: "2", Patch: "2.11.4", Default: true}}
	wpcliLines    = []Line{{Version: "2", Patch: "2.12.0", Default: true}}
	debianLines   = []Line{{Version: "debian", Default: true}}
)

// Runtimes lists every runtime and tool.
var Runtimes = []RuntimeInfo{
	{Name: RuntimePHP, Title: "PHP", Lines: phpLines, Source: "apt", Build: true},
	{Name: RuntimeNode, Title: "Node.js", Lines: nodeLines, JIT: true, Source: "archive", Build: true},
	{Name: RuntimePython, Title: "Python", Lines: pythonLines, Source: "uv", Build: true},
	{Name: RuntimeRuby, Title: "Ruby", Lines: rubyLines, Source: "apt", Build: true},
	{Name: RuntimeBun, Title: "Bun", Lines: bunLines, JIT: true, Source: "archive"},
	{Name: RuntimeDeno, Title: "Deno", Lines: denoLines, JIT: true, Source: "archive"},
	{Name: RuntimeApache, Title: "Apache HTTP Server", Lines: debianLines, Source: "apt", Tool: true},
	{Name: RuntimeUV, Title: "uv", Lines: uvLines, Source: "archive", Tool: true},
	{Name: RuntimeComposer, Title: "Composer", Lines: composerLines, Source: "file", Tool: true},
	{Name: RuntimeWPCLI, Title: "WP-CLI", Lines: wpcliLines, Source: "file", Tool: true},
	{Name: RuntimeGit, Title: "Git", Lines: debianLines, Source: "apt", Tool: true},
	{Name: RuntimeHugo, Title: "Hugo", Lines: debianLines, Source: "apt", Tool: true},
	{Name: RuntimePodman, Title: "Podman", Lines: debianLines, Source: "apt", Tool: true},
}

// compiles reports whether the runtime, as it comes or as a build of the
// builder's, compiles code as it runs and so needs memory that is both
// writable and executable. Builds of Ruby may have YJIT, which Rails turns on
// where it finds it and which ends Ruby when it is refused that memory;
// Debian's Ruby comes without it.
func (r RuntimeInfo) compiles(build bool) bool {
	return r.JIT || build && r.Name == RuntimeRuby
}

// runtimeInfo returns a runtime's description.
func runtimeInfo(name string) (RuntimeInfo, bool) {
	i := slices.IndexFunc(Runtimes, func(r RuntimeInfo) bool { return r.Name == name })
	if i < 0 {
		return RuntimeInfo{}, false
	}
	return Runtimes[i], true
}

// line returns a runtime's release line.
func (r RuntimeInfo) line(version string) (Line, bool) {
	i := slices.IndexFunc(r.Lines, func(l Line) bool { return l.Version == version })
	if i < 0 {
		return Line{}, false
	}
	return r.Lines[i], true
}

// defaultLine returns the line new sites get.
func (r RuntimeInfo) defaultLine() Line {
	for _, l := range r.Lines {
		if l.Default {
			return l
		}
	}
	return r.Lines[len(r.Lines)-1]
}

// stackRuntime is the runtime each stack runs on.
var stackRuntime = map[Stack]string{
	StackPHP: RuntimePHP, StackApache: RuntimePHP, StackNode: RuntimeNode, StackPython: RuntimePython,
	StackRuby: RuntimeRuby, StackBun: RuntimeBun, StackDeno: RuntimeDeno,
}

// Vendor keys and repositories the agent may use, registered when the
// binary starts so the panel can only name them.
var (
	//go:embed keys/nodejs.asc
	nodejsKeys []byte
	//go:embed keys/sury.asc
	suryKey []byte
)

// signingKeyNode names the Node.js release keys.
const signingKeyNode = "nodejs"

// NodeKeys are the Node.js release keys, armored, for pinning new releases.
func NodeKeys() []byte { return slices.Clone(nodejsKeys) }

// surySource is the PHP repository of Ondřej Surý, limited to PHP's own
// packages and the libraries they need from it: libpcre3 for PHP before 7.3
// and libc-client2007e, with its mlock, for the IMAP extension, which Debian
// has no longer, and newer ones than Debian's. One that isn't let in here
// makes every package that needs it impossible to install, which
// packaging/debcheck looks for.
func surySource() system.AptSource {
	return system.AptSource{
		Name: "sury-php", URIs: []string{"https://packages.sury.org/php/"}, Suites: []string{"trixie"}, Components: []string{"main"},
		Key:      suryKey,
		Packages: []string{"php*", "libapache2-mod-php*", "libpcre2-*", "libpcre3", "libc-client2007e", "mlock", "libzip*", "libgd*", "libsodium*", "libargon2*", "libicu*"},
	}
}

func init() {
	agent.RegisterSigningKey(signingKeyNode, nodejsKeys)
	agent.RegisterAptSource(surySource())
}

// Paths of installed runtimes.
const runtimesDir = system.RuntimesDir

// runtimeDir is where a runtime's patch release is unpacked.
func runtimeDir(name, version string) string { return path.Join(runtimesDir, name, version) }

// archiveArch is how vendors name the server's architecture.
func archiveArch(name, arch string) string {
	switch name {
	case RuntimeNode:
		if arch == "arm64" {
			return "arm64"
		}
		return "x64"
	case RuntimeBun:
		if arch == "arm64" {
			return "aarch64"
		}
		return "x64"
	default:
		if arch == "arm64" {
			return "aarch64"
		}
		return "x86_64"
	}
}

// pinnedArchive is a vendor archive whose checksum Racksail pins.
type pinnedArchive struct {
	url    string
	size   int64
	sha256 string
	strip  int
	format string
}

// pinnedArchives are the archives of the runtimes without signed checksum
// lists, by runtime, patch release and architecture.
var pinnedArchives = map[string]map[string]map[string]pinnedArchive{
	RuntimeBun: {"1.5.0": {
		"amd64": {url: "https://github.com/oven-sh/bun/releases/download/bun-v1.5.0/bun-linux-x64.zip", size: 79855488, sha256: "a88270d43012c3dd0bf41f1977af753851c383b179c889ae1dba822c43533b8e", strip: 1, format: "zip"},
		"arm64": {url: "https://github.com/oven-sh/bun/releases/download/bun-v1.5.0/bun-linux-aarch64.zip", size: 76281633, sha256: "24f0230bcb70747cf48920197a22ba4e057d67636381a3a764b6a77f7062f159", strip: 1, format: "zip"},
	}},
	RuntimeDeno: {"2.9.10": {
		"amd64": {url: "https://github.com/denoland/deno/releases/download/v2.9.10/deno-x86_64-unknown-linux-gnu.zip", size: 43006120, sha256: "8ce63c0f2940d01c56d01c24669876398f2308ace98791f0648e882e09cb2b63", format: "zip"},
		"arm64": {url: "https://github.com/denoland/deno/releases/download/v2.9.10/deno-aarch64-unknown-linux-gnu.zip", size: 40843093, sha256: "1bd35139f9c0834e9b79d251584109cbe645954262f6378de313dae527d98e2c", format: "zip"},
	}},
	RuntimeUV: {"0.13.17": {
		"amd64": {url: "https://github.com/astral-sh/uv/releases/download/0.13.17/uv-x86_64-unknown-linux-gnu.tar.gz", size: 17621584, sha256: "aed32e5d7f83da8d91dc5cd266791282eb2c4d0393ae825d26786d1cf72ac55c", strip: 1, format: "tar.gz"},
		"arm64": {url: "https://github.com/astral-sh/uv/releases/download/0.13.17/uv-aarch64-unknown-linux-gnu.tar.gz", size: 16788505, sha256: "2eefc2d3869caf3d37b709ac7c06b5edf41fedae286a0c0d98f62ee20f8980b4", strip: 1, format: "tar.gz"},
	}},
}

// pinnedFile is a single file, such as a PHP archive, with its pinned
// checksum.
type pinnedFile struct {
	url    string
	size   int64
	sha256 string
	name   string
}

// pinnedFiles are the tools that ship as one file, by runtime and patch
// release.
var pinnedFiles = map[string]map[string]pinnedFile{
	RuntimeComposer: {
		"2.11.4": {url: "https://getcomposer.org/download/2.11.4/composer.phar", size: 3846884, sha256: "564e8ef1c09f08d3e3244b652e61379ee5153a8ea014debce0490ac9f81ec8de", name: "composer.phar"},
		"2.2.34": {url: "https://getcomposer.org/download/2.2.34/composer.phar", size: 2440934, sha256: "8ccdb1cb7916d8e383802388065308e2f3360f0d94f96490d1eb7a4b603fd3ef", name: "composer.phar"},
	},
	RuntimeWPCLI: {
		"2.12.0": {url: "https://github.com/wp-cli/wp-cli/releases/download/v2.12.0/wp-cli-2.12.0.phar", size: 7142777, sha256: "ce34ddd838f7351d6759068d09793f26755463b4a4610a5a5c0a97b68220d85c", name: "wp-cli.phar"},
	},
}

// nodeArchive is a Node.js release, checked against the release keys'
// signature of its checksum list.
func nodeArchive(patch, arch string) system.Archive {
	base := "https://nodejs.org/dist/v" + patch + "/"
	return system.Archive{
		URL: base + "node-v" + patch + "-linux-" + archiveArch(RuntimeNode, arch) + ".tar.xz",
		Signature: &system.ArchiveSignature{
			Key: signingKeyNode, URL: base + "SHASUMS256.txt.sig", Checksums: base + "SHASUMS256.txt",
		},
		// The size is a cap: patch releases newer than the pins come
		// straight from nodejs.org.
		Size: 96 << 20, Format: "tar.xz", Dest: runtimeDir(RuntimeNode, patch), StripComponents: 1,
	}
}

// archiveFor returns the archive of a runtime's patch release.
func archiveFor(name, patch, arch string) (system.Archive, error) {
	if name == RuntimeNode {
		return nodeArchive(patch, arch), nil
	}
	p, ok := pinnedArchives[name][patch][arch]
	if !ok {
		return system.Archive{}, fmt.Errorf("%s %s isn't available for %s", name, patch, arch)
	}
	return system.Archive{URL: p.url, SHA256: p.sha256, Size: p.size, Format: p.format, Dest: runtimeDir(name, patch), StripComponents: p.strip}, nil
}

// Downloads are the pinned releases of the runtimes and tools, with the
// signed lists Node.js's are checked against.
func Downloads() []modules.Download {
	var out []modules.Download
	for _, l := range nodeLines {
		for _, arch := range []string{"amd64", "arm64"} {
			a := nodeArchive(l.Patch, arch)
			a.Size = 0
			out = append(out, modules.ArchiveDownloads(a)...)
		}
	}
	for _, releases := range pinnedArchives {
		for _, archs := range releases {
			for _, a := range archs {
				out = append(out, modules.Download{URL: a.url, SHA256: a.sha256, Size: a.size})
			}
		}
	}
	for _, releases := range pinnedFiles {
		for _, f := range releases {
			out = append(out, modules.Download{URL: f.url, SHA256: f.sha256, Size: f.size})
		}
	}
	return out
}

// phpPackages are the packages every PHP site gets.
func phpPackages(version string) []string {
	base := []string{"fpm", "cli", "common", "mysql", "pgsql", "sqlite3", "curl", "gd", "mbstring", "xml", "zip", "intl", "bcmath", "readline"}
	if version != "8.5" {
		base = append(base, "opcache")
	}
	if strings.HasPrefix(version, "5.") || strings.HasPrefix(version, "7.") {
		base = append(base, "json")
	}
	out := make([]string, 0, len(base))
	for _, p := range base {
		out = append(out, "php"+version+"-"+p)
	}
	return out
}

// phpExtensions are the extensions sites may ask for beyond the usual,
// by name, each its own package.
var phpExtensions = []string{
	"apcu", "imagick", "redis", "memcached", "igbinary", "msgpack", "mongodb", "xdebug", "soap", "ldap", "gmp", "tidy",
	"xsl", "snmp", "odbc", "pspell", "enchant", "imap", "uuid", "yaml", "zstd", "ssh2", "amqp", "grpc", "protobuf",
	"pcov", "swoole", "maxminddb", "mailparse", "oauth", "raphf", "http", "excimer", "lz4", "smbclient", "vips",
}

// phpExtensionPackage is the package of an extension.
func phpExtensionPackage(version, ext string) string { return "php" + version + "-" + ext }

// debianPackages are the packages of the runtimes and tools Debian ships.
var debianPackages = map[string][]string{
	RuntimeRuby:   {"ruby3.3", "ruby3.3-dev", "ruby-bundler", "build-essential", "pkg-config", "libyaml-dev", "zlib1g-dev", "libssl-dev"},
	RuntimeApache: {"apache2"},
	RuntimeGit:    {"git"},
	RuntimeHugo:   {"hugo"},
	RuntimePodman: {"podman", "uidmap", "passt", "catatonit"},
}

// AptSources are the repositories beside Debian's that runtimes come from,
// without their keys. packaging/debcheck checks that what servers take from
// them can be installed.
func AptSources() []system.AptSource {
	s := surySource()
	s.Key = nil
	return []system.AptSource{s}
}

// AptPackages are the packages of the runtimes and tools apt installs, those
// of every PHP version with each extension among them, by the host of the
// repository they come from. packaging/debcheck checks that the repositories
// have them.
func AptPackages() map[string][]string {
	out := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(debianPackages)) {
		out["deb.debian.org"] = append(out["deb.debian.org"], debianPackages[name]...)
	}
	for _, l := range phpLines {
		out["packages.sury.org"] = append(out["packages.sury.org"], phpPackages(l.Version)...)
		for _, ext := range phpExtensions {
			out["packages.sury.org"] = append(out["packages.sury.org"], phpExtensionPackage(l.Version, ext))
		}
	}
	return out
}

// systemUnits are the services packages start on their own, which
// Racksail keeps stopped since every site runs its own.
func systemUnits(name, version string) []string {
	switch name {
	case RuntimePHP:
		return []string{"php" + version + "-fpm.service"}
	case RuntimeApache:
		return []string{"apache2.service", "apache-htcacheclean.service"}
	}
	return nil
}

func init() {
	agent.AllowUnit("php*-fpm.service")
	agent.AllowUnit("apache2.service")
	agent.AllowUnit("apache-htcacheclean.service")
}

// pythonOf is the python3 of a Python runtime: the one uv installs behind
// its current link, or the one a build from the builder has in bin.
func pythonOf(rt *resolvedRuntime) string {
	if rt.Build != "" {
		return path.Join(rt.Dir, "bin", "python3")
	}
	return path.Join(rt.Dir, "current", "bin", "python3")
}

// binDirs are the directories of a runtime's programs, which go first on
// the PATH of a site's processes, builds and jobs.
func binDirs(name, dir string) []string {
	switch name {
	case RuntimeNode:
		return []string{path.Join(dir, "bin")}
	case RuntimePython:
		return []string{path.Join(dir, "current", "bin")}
	case RuntimeBun, RuntimeDeno, RuntimeUV, RuntimeComposer, RuntimeWPCLI:
		return []string{dir}
	}
	return nil
}
