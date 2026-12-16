package builder

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// SourceFile is a download a build uses: the agent checks it against its
// checksum, unpacks it into the build cache once, and the build sees it
// read-only as /build/src/<name>.
type SourceFile struct {
	Name string `json:"name" doc:"Where the build sees it, under /build/src"`
	Download
	Format system.ArchiveFormat `json:"format" doc:"How it is packed"`
	// Strip drops the archive's top directory, which upstream archives
	// put everything in.
	Strip int `json:"strip,omitempty" doc:"How many leading path elements are dropped when it is unpacked"`
}

// source describes a download for a build.
func source(name string, d Download, strip int) SourceFile {
	format := system.FormatOf(d.URL)
	if strings.HasSuffix(d.URL, ".tar.xz") {
		format = "tar.xz"
	}
	return SourceFile{Name: name, Download: d, Format: format, Strip: strip}
}

// PlannedExtension is how a build builds one extension.
type PlannedExtension struct {
	Name string `json:"name" doc:"The extension"`
	// Configure are options of PHP's configure script for an extension
	// PHP comes with.
	Configure []string `json:"configure,omitempty" doc:"Options of PHP's configure script that build it"`
	// Source is the PECL package to build against PHP, with its own
	// configure options.
	Source       string   `json:"source,omitempty" doc:"The PECL package's file in the source directory"`
	Version      string   `json:"version,omitempty" doc:"The PECL release"`
	PECLOptions  []string `json:"peclOptions,omitempty" doc:"Options of the PECL package's configure script"`
	Module       string   `json:"module,omitempty" doc:"The module the ini files load, for extensions that are modules of their own"`
	Zend         bool     `json:"zend,omitempty" doc:"Whether it loads as a Zend extension"`
	BuiltinNoOpt bool     `json:"builtin,omitempty" doc:"Whether PHP has it without an option"`
	// Listed is the name php -m lists it by, which the build checks for.
	Listed string `json:"listed" doc:"The name php -m lists it by"`
}

// BuildPlan is everything one build needs, worked out from a recipe and
// the data tables, so the build itself decides nothing.
type BuildPlan struct {
	Hash       string             `json:"hash" doc:"The recipe hash"`
	Recipe     RecipeContent      `json:"recipe" doc:"What is built"`
	Arch       string             `json:"arch" doc:"The architecture built for"`
	Prefix     string             `json:"prefix" doc:"Where the bundle is installed, and what it is built for"`
	Debian     string             `json:"debian" doc:"The codename of the build root's Debian release"`
	Root       string             `json:"root" doc:"The build root's directory name"`
	Sources    []SourceFile       `json:"sources" doc:"What is downloaded"`
	Extensions []PlannedExtension `json:"extensions,omitempty" doc:"How each extension is built"`
	// Binary says the build unpacks upstream's own build rather than
	// compiling, as for Node.js.
	Binary bool `json:"binary,omitempty" doc:"Whether upstream's own build is unpacked rather than compiled"`
}

// DownloadBytes is what the build downloads, in bytes.
func (p BuildPlan) DownloadBytes() int64 {
	var n int64
	for _, s := range p.Sources {
		n += s.Size
	}
	return n
}

// archNames maps architectures to what upstreams and Debian call them.
var archNames = map[string]bool{AMD64: true, ARM64: true}

// planBuild works out a recipe's build for an architecture.
func planBuild(c RecipeContent, arch string) (BuildPlan, error) {
	if _, err := planFor(c, arch, ""); err != nil {
		return BuildPlan{}, err
	}
	return planFor(c, arch, c.Hash())
}

// planFor works out a recipe's build for an architecture with its hash,
// which buildInputs leaves empty for the plan its digest is made from.
func planFor(c RecipeContent, arch, hash string) (BuildPlan, error) {
	if !archNames[arch] {
		return BuildPlan{}, fmt.Errorf("the builder doesn't build for %s", arch)
	}
	if !exactVersion.MatchString(c.Version) {
		return BuildPlan{}, fmt.Errorf("%s isn't an exact version of %s", c.Version, c.Runtime)
	}
	if fields := recipeProblems(c.Spec()); len(fields) > 0 {
		return BuildPlan{}, fmt.Errorf("%s", fields[0].Message)
	}
	rel, _ := LookupRelease(c.Runtime, c.Version)
	deb, ok := Debian(rel.Debian)
	if !ok {
		return BuildPlan{}, fmt.Errorf("there is no build root for %s %s", c.Runtime, c.Version)
	}
	p := BuildPlan{
		Hash: hash, Recipe: c, Arch: arch, Prefix: BundlePath(hash),
		Debian: deb.Codename, Root: rootName(deb, arch),
	}
	if bin, ok := rel.Binaries[arch]; ok {
		p.Binary = true
		p.Sources = append(p.Sources, source(c.Runtime, bin, 1))
		return p, nil
	}
	p.Sources = append(p.Sources, source(c.Runtime, rel.Source, 1))
	for _, e := range c.Extensions {
		ext, _ := LookupExtension(e.Name)
		b, _ := ExtensionBuildFor(ext, rel)
		pe := PlannedExtension{Name: e.Name, Zend: ext.Zend, Listed: e.Name}
		if ext.Listed != "" {
			pe.Listed = ext.Listed
		}
		switch {
		case b.Builtin:
			pe.BuiltinNoOpt = true
		case len(b.PECL) > 0:
			pr, _ := b.PECLRelease(e.Version)
			p.Sources = append(p.Sources, source("pecl-"+e.Name, pr.Download(), 0))
			pe.Source, pe.Version, pe.PECLOptions, pe.Module = "pecl-"+e.Name, pr.Version, pr.Configure, pr.ModuleName()
			if pr.Listed != "" {
				pe.Listed = pr.Listed
			}
		default:
			pe.Configure = b.Configure
			if b.Shared {
				pe.Module = e.Name
			}
		}
		p.Extensions = append(p.Extensions, pe)
	}
	return p, nil
}

// rootName names a build root's directory: the release, the architecture
// and a digest of how it is made, so a new list of packages or another
// snapshot makes a new root rather than changing one that builds depend
// on.
func rootName(d *DebianRelease, arch string) string {
	data, _ := json.Marshal(struct {
		Codename, Snapshot, Security string
		OldKeys                      bool
		Packages                     []string
	}{d.Codename, d.Snapshot, d.Security, d.OldKeys, rootPackagesFor(d)})
	sum := sha256.Sum256(data)
	return d.Codename + "-" + arch + "-" + hex.EncodeToString(sum[:4])
}

// buildInputs is a digest of everything that builds a recipe on either
// architecture: the plans, with the sources they download and the root
// they build in, and the scripts that build them. It leaves out the
// recipe's own hash, which it goes into.
func buildInputs(c RecipeContent) string {
	h := sha256.New()
	for _, arch := range []string{AMD64, ARM64} {
		p, err := planFor(c, arch, "")
		if err != nil {
			return ""
		}
		deb, _ := Debian(p.Debian)
		data, _ := json.Marshal(struct {
			Plan     BuildPlan
			Packages []string
			Script   string
		}{p, rootPackagesFor(deb), RenderScript(p)})
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// glibcLibraries stay the server's own: binaries built against an older
// glibc run on a newer one, and bundling it would break the rest.
var glibcLibraries = []string{
	"ld-linux-x86-64.so.*", "ld-linux-aarch64.so.*", "libc.so.*", "libm.so.*", "libpthread.so.*", "libdl.so.*",
	"librt.so.*", "libresolv.so.*", "libutil.so.*", "libcrypt.so.*", "libnsl.so.*", "libanl.so.*", "libmvec.so.*",
	"libBrokenLocale.so.*", "libnss_*.so.*", "linux-vdso.so.*",
}

// shellQuote quotes a word for sh.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,+@%", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RenderScript renders the shell script a build runs in its build root, as
// the build user, with the sources in /build/src, a scratch directory in
// /build/tmp and the prefix writable. It compiles, installs into the
// prefix, writes the ini files of a PHP build, copies the libraries the
// binaries need from the root into the prefix and points the binaries at
// them, makes the bundle find its own files wherever it is, and checks the
// result runs.
//
// The script is the one place the builder runs a shell. It is rendered
// from the data tables and validated recipes only: names, versions and
// options the tables list, and ini values the recipe check limits to plain
// characters, written into a quoted here-document. It runs as the build
// user without network or privileges, chrooted into the build root.
func RenderScript(p BuildPlan) string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	c := p.Recipe
	w("#!/bin/sh")
	w("# Builds %s %s for linux/%s; recipe %s.", runtimeTitles[c.Runtime], c.Version, p.Arch, p.Hash)
	if p.Binary {
		w("# Written by Racksail's builder; it unpacks the project's own build without network.")
	} else {
		w("# Written by Racksail's builder; it runs in a Debian %s build root without network.", p.Debian)
	}
	w("set -eu")
	w("PREFIX=%s", shellQuote(scriptPrefix(p)))
	w("SRC=/build/src")
	w("WORK=/build/tmp")
	// The script names only what it uses, so ShellCheck finds no variable
	// left unused: the jobs of what compiles, and the multiarch directory
	// PHP's configure and its links to Debian's headers are told of.
	if !p.Binary {
		w("JOBS=\"${RACKSAIL_JOBS:-2}\"")
	}
	w("export LC_ALL=C.UTF-8 HOME=\"$WORK\" TMPDIR=\"$WORK\"")
	if c.Runtime == PHP {
		w("MULTIARCH=\"$(gcc -print-multiarch)\"")
	}
	w("")
	w("step() { printf '==> %%s\\n' \"$*\"; }")
	w("")
	switch c.Runtime {
	case PHP:
		renderPHP(&b, p)
	case Node:
		renderNode(&b, p)
	case Python:
		renderPython(&b, p)
	case Ruby:
		renderRuby(&b, p)
	}
	renderRelativeLinks(&b)
	renderRelativeScripts(&b, c.Runtime)
	if !p.Binary {
		renderBundleLibraries(&b)
	}
	renderCheck(&b, p)
	return b.String()
}

// scriptPrefix is where a build installs, as its script sees it: the
// bundle's own path, or, for upstream's own build, which names no path, a
// directory in the build's empty /build.
func scriptPrefix(p BuildPlan) string {
	if p.Binary {
		return "/build/prefix"
	}
	return p.Prefix
}

// pythonScriptHead starts a Python script that sh runs with the python
// beside it, wherever the bundle is, and that Python reads as a string.
const pythonScriptHead = `printf '%s\n' '#!/bin/sh' "'''exec' \"\$(dirname -- \"\$(readlink -f -- \"\$0\")\")/$interp\" \"\$0\" \"\$@\"" "' '''"`

// renderRelativeScripts rewrites the scripts an install wrote with the
// prefix's interpreter in their first line, as Python's pip, so they run
// the bundle's own interpreter wherever the bundle is: a Python script
// gets a first line for sh that runs it with the python beside it, and a
// PHP one, as phar, asks the PATH for php. Ruby writes its commands that
// way itself, built with --enable-load-relative.
func renderRelativeScripts(b *strings.Builder, runtime string) {
	var pattern, head, interp string
	switch runtime {
	case Python:
		// The new first line runs the python the old one named.
		pattern, head, interp = "python", pythonScriptHead, "\t\tinterp=\"${first##*/}\"\n"
	case PHP:
		pattern, head = "php", `printf '%s\n' '#!/usr/bin/env php'`
	default:
		return
	}
	b.WriteString(`step 'Making the scripts run from wherever the bundle is'
for f in "$PREFIX"/bin/*; do
	if [ ! -f "$f" ] || [ -L "$f" ]; then continue; fi
	first="$(head -n 1 "$f" | tr -d '\000')"
	case "$first" in
	"#!$PREFIX/bin/` + pattern + `"*)
` + interp + `		{ ` + head + `; tail -n +2 "$f"; } > "$WORK/script"
		cat "$WORK/script" > "$f"
		;;
	esac
done
`)
}

// renderRelativeLinks makes the links an install wrote with the prefix in
// their target relative, as PHP 5.4 writes bin/phar, so the bundle holds
// no link that leads out of it wherever it is unpacked; the bundle check
// refuses one that does.
func renderRelativeLinks(b *strings.Builder) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format+"\n", args...) }
	w("step 'Making the links in the bundle relative'")
	w("find \"$PREFIX\" -type l > \"$WORK/links\"")
	w("while read -r l; do")
	w("\tt=\"$(readlink \"$l\")\"")
	w("\tcase \"$t\" in")
	w("\t\"$PREFIX\"/*) ln -sfn \"$(realpath -m --relative-to=\"$(dirname \"$l\")\" \"$t\")\" \"$l\" ;;")
	w("\tesac")
	w("done < \"$WORK/links\"")
}

// copySource copies a source the build sees read-only into a directory it
// can build in, as builds write into their source trees. The copy keeps
// the files' times, or make takes the files a release ships generated,
// such as Ruby's id.h, for older than what they're generated from, and
// tries to generate them again with tools the root doesn't have.
func copySource(b *strings.Builder, name, dir string) {
	fmt.Fprintf(b, "mkdir -p %s\n", dir)
	fmt.Fprintf(b, "cp -R --preserve=timestamps \"$SRC/%s/.\" %s/\n", name, dir)
}

// phpOptions are the options of PHP's configure script for a build.
func phpOptions(p BuildPlan) []string {
	c := p.Recipe
	line := versionLine(c.Version)
	opts := []string{
		`--prefix="$PREFIX"`, `--with-config-file-path="$PREFIX/etc"`, `--with-config-file-scan-dir="$PREFIX/etc/conf.d"`,
		`--with-libdir="lib/$MULTIARCH"`, "--enable-fpm", "--disable-cgi", "--with-openssl", "--with-zlib",
	}
	if compareVersions(line, "7.4") < 0 {
		// Older versions install PEAR by default, which downloads it.
		opts = append(opts, "--without-pear")
	}
	// PHP-FPM tells systemd when it is ready, which sites' units wait for
	// whatever the version. From 5.5 configure finds systemd's library
	// through pkg-config, since the fix of PHP bug #67635, and the oldest
	// root, Debian 8's, has libsystemd; renderPHP points 5.4's at it.
	opts = append(opts, "--with-fpm-systemd")
	for _, f := range c.Flags {
		switch f {
		case "zts":
			if compareVersions(line, "8.0") < 0 {
				opts = append(opts, "--enable-maintainer-zts")
			} else {
				opts = append(opts, "--enable-zts")
			}
		case "debug":
			opts = append(opts, "--enable-debug")
		case "argon2":
			opts = append(opts, "--with-password-argon2")
		}
	}
	for _, e := range p.Extensions {
		opts = append(opts, e.Configure...)
	}
	return opts
}

// compatDir holds links to headers Debian keeps in its multiarch
// directories, where configure scripts of old PHP versions don't look:
// compatHeaders in its include directory and compatLibraries in its lib.
const compatDir = "/build/tmp/compat"

var (
	compatHeaders   = []string{"gmp.h"}
	compatLibraries = []string{"libgmp.so"}
)

func renderPHP(b *strings.Builder, p BuildPlan) {
	c := p.Recipe
	w := func(format string, args ...any) { fmt.Fprintf(b, format+"\n", args...) }
	w("step %s", shellQuote("Unpacking PHP "+c.Version))
	copySource(b, p.Sources[0].Name, `"$WORK/php"`)
	w("mkdir -p %s/include \"%s/lib/$MULTIARCH\"", compatDir, compatDir)
	for _, h := range compatHeaders {
		w("if [ -e \"/usr/include/$MULTIARCH/%s\" ]; then ln -sf \"/usr/include/$MULTIARCH/%s\" %s/include/%s; fi", h, h, compatDir, h)
	}
	for _, l := range compatLibraries {
		w("if [ -e \"/usr/lib/$MULTIARCH/%s\" ]; then ln -sf \"/usr/lib/$MULTIARCH/%s\" \"%s/lib/$MULTIARCH/%s\"; fi", l, l, compatDir, l)
	}
	w("cd \"$WORK/php\"")
	w("step %s", shellQuote("Configuring PHP "+c.Version))
	if compareVersions(versionLine(c.Version), "5.5") < 0 {
		// PHP 5.4's configure looks for sd_notify in libsystemd-daemon
		// only, which systemd 209 merged into libsystemd.
		w("sed -i 's/-lsystemd-daemon/-lsystemd/g' configure")
		// Its config.guess and config.sub, from 2008, don't know arm64,
		// and automake's do. make install copies them to where phpize
		// takes them from, so the extensions get them too.
		w(`cp "$(automake --print-libdir)/config.guess" "$(automake --print-libdir)/config.sub" .`)
	}
	w("./configure \\")
	opts := phpOptions(p)
	for i, o := range opts {
		quoted := o
		if !strings.Contains(o, "$") {
			quoted = shellQuote(o)
		}
		if i < len(opts)-1 {
			w("\t%s \\", quoted)
		} else {
			w("\t%s", quoted)
		}
	}
	w("step %s", shellQuote("Compiling PHP "+c.Version))
	w("make -j\"$JOBS\"")
	w("step %s", shellQuote("Installing PHP "+c.Version))
	w("make install")
	w("mkdir -p \"$PREFIX/etc/conf.d\"")
	w("cp php.ini-production \"$PREFIX/etc/php.ini\"")
	for _, e := range p.Extensions {
		if e.Source == "" {
			continue
		}
		dir := "\"$WORK/pecl/" + e.Name + "\""
		w("step %s", shellQuote("Building "+e.Name+" "+e.Version))
		w("mkdir -p %s", dir)
		w("cp -R --preserve=timestamps \"$SRC/%s/.\" %s/", e.Source, dir)
		w("cd \"$(find %s -maxdepth 3 -name config.m4 | awk '{ print length($0), $0 }' | sort -n | head -n 1 | cut -d' ' -f2- | xargs dirname)\"", dir)
		w("\"$PREFIX/bin/phpize\"")
		args := []string{`--with-php-config="$PREFIX/bin/php-config"`}
		for _, o := range e.PECLOptions {
			args = append(args, shellQuote(o))
		}
		w("./configure %s", strings.Join(args, " "))
		w("make -j\"$JOBS\"")
		w("make install")
	}
	w("step 'Writing the ini files'")
	// PHP finds the extensions through the variable the bundle's commands
	// set to wherever the bundle is, which PHP reads in ini files. Zend
	// extensions load by their full path, as PHP before 5.5 takes no other.
	// The variable is written as it is, for PHP to expand.
	b.WriteString(`EXTDIR="$("$PREFIX/bin/php-config" --extension-dir)"
EXTDIR="\${` + phpRootVar + `}/${EXTDIR#"$PREFIX"/}"
{
	echo '; The extensions this build loads, from wherever the bundle is.'
	echo "extension_dir = \"$EXTDIR\""
`)
	for _, e := range p.Extensions {
		if e.Module != "" && e.Zend {
			w("\techo \"zend_extension = \\\"$EXTDIR/%s.so\\\"\"", e.Module)
		}
	}
	for _, e := range p.Extensions {
		if e.Module != "" && !e.Zend {
			w("\techo 'extension = %s.so'", e.Module)
		}
	}
	w("} > \"$PREFIX/etc/conf.d/10-extensions.ini\"")
	if len(c.Ini) > 0 {
		// The defaults go in the build's own php.ini, which a site's php.ini
		// takes the place of, so a site's settings win.
		w("cat >> \"$PREFIX/etc/php.ini\" <<'EOF'")
		w("")
		w("; Defaults the recipe sets.")
		w("[PHP]")
		for _, k := range sortedKeys(c.Ini) {
			w("%s = \"%s\"", k, c.Ini[k])
		}
		w("EOF")
	}
	renderPHPCommands(b, versionLine(c.Version))
}

// phpRootVar is set by the bundle's commands to the bundle's directory,
// where its ini files find the extensions.
const phpRootVar = "RACKSAIL_PHP_ROOT"

// renderPHPCommands moves PHP's programs to libexec and puts a small sh
// script in each one's place that finds the bundle from its own path and
// tells PHP where the bundle's php.ini, conf.d and extensions are, so the
// bundle runs from any directory it is unpacked or mounted at. A php.ini
// given with -c, as sites' own, still takes the place of the bundle's, and
// directories PHP_INI_SCAN_DIR names after an empty one, which stands for
// the one built in, are read after the bundle's. PHP before 5.6 reads one
// directory only, and sites have nothing to say to PHP before 7.0 there.
func renderPHPCommands(b *strings.Builder, line string) {
	scan := `PHP_INI_SCAN_DIR="\$root/etc/conf.d"`
	extra := ""
	if compareVersions(line, "7.0") >= 0 {
		scan = `PHP_INI_SCAN_DIR="\$scan"`
		extra = `scan="\$root/etc/conf.d"
case "\${PHP_INI_SCAN_DIR-}" in :* | "\$scan":*) scan="\$scan:\${PHP_INI_SCAN_DIR#*:}" ;; esac
`
	}
	b.WriteString(`step 'Making PHP run from wherever the bundle is'
mkdir -p "$PREFIX/libexec"
for f in "$PREFIX"/bin/* "$PREFIX"/sbin/*; do
	if [ ! -f "$f" ] || [ -L "$f" ]; then continue; fi
	file -b "$f" | grep -q '^ELF' || continue
	name="${f##*/}"
	mv "$f" "$PREFIX/libexec/$name"
	cat > "$f" <<EOF
#!/bin/sh
# Runs $name from this bundle, wherever it is.
root="\$(readlink -f -- "\$0")" && root="\${root%/*/*}"
` + extra + `PHPRC="\$root/etc" ` + scan + ` ` + phpRootVar + `="\$root"
export PHPRC PHP_INI_SCAN_DIR ` + phpRootVar + `
exec "\$root/libexec/$name" "\$@"
EOF
	chmod 755 "$f"
done
`)
}

func renderNode(b *strings.Builder, p BuildPlan) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format+"\n", args...) }
	w("step %s", shellQuote("Unpacking Node.js "+p.Recipe.Version))
	w("cp -R \"$SRC/%s/.\" \"$PREFIX/\"", p.Sources[0].Name)
}

func renderPython(b *strings.Builder, p BuildPlan) {
	c := p.Recipe
	w := func(format string, args ...any) { fmt.Fprintf(b, format+"\n", args...) }
	w("step %s", shellQuote("Unpacking Python "+c.Version))
	copySource(b, p.Sources[0].Name, `"$WORK/python"`)
	w("cd \"$WORK/python\"")
	opts := []string{`--prefix="$PREFIX"`, "--with-ensurepip=install"}
	for _, f := range c.Flags {
		switch f {
		case "optimizations":
			opts = append(opts, "--enable-optimizations")
		case "lto":
			opts = append(opts, "--with-lto")
		case "debug":
			opts = append(opts, "--with-pydebug")
		}
	}
	w("step %s", shellQuote("Configuring Python "+c.Version))
	w("./configure %s", strings.Join(opts, " "))
	w("step %s", shellQuote("Compiling Python "+c.Version))
	w("make -j\"$JOBS\"")
	w("step %s", shellQuote("Installing Python "+c.Version))
	w("make install")
}

func renderRuby(b *strings.Builder, p BuildPlan) {
	c := p.Recipe
	w := func(format string, args ...any) { fmt.Fprintf(b, format+"\n", args...) }
	w("step %s", shellQuote("Unpacking Ruby "+c.Version))
	copySource(b, p.Sources[0].Name, `"$WORK/ruby"`)
	w("cd \"$WORK/ruby\"")
	// Ruby finds its libraries relative to its binary and writes its
	// commands to run the ruby beside them, so the bundle runs from any
	// directory.
	opts := []string{`--prefix="$PREFIX"`, "--disable-install-doc", "--enable-load-relative"}
	for _, f := range c.Flags {
		switch f {
		case "yjit":
			opts = append(opts, "--enable-yjit")
		case "jemalloc":
			opts = append(opts, "--with-jemalloc")
		}
	}
	w("step %s", shellQuote("Configuring Ruby "+c.Version))
	w("./configure %s", strings.Join(opts, " "))
	w("step %s", shellQuote("Compiling Ruby "+c.Version))
	w("make -j\"$JOBS\"")
	w("step %s", shellQuote("Installing Ruby "+c.Version))
	w("make install")
}

// renderBundleLibraries copies every library the bundle's binaries load,
// apart from glibc, into the bundle, and points each binary and library at
// that copy with a run path relative to its own directory, so the bundle's
// libraries are found on any later Debian, from any directory. Only
// dynamically linked programs and libraries take a run path: patchelf
// refuses other ELF files, such as the python.o Python installs for
// programs that embed it.
func renderBundleLibraries(b *strings.Builder) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format+"\n", args...) }
	w("step 'Bundling the libraries'")
	w("LIBS=\"$PREFIX/lib/racksail\"")
	w("mkdir -p \"$LIBS\"")
	w("is_glibc() {")
	w("\tcase \"$1\" in")
	w("\t%s) return 0 ;;", strings.Join(glibcLibraries, "|"))
	w("\tesac")
	w("\treturn 1")
	w("}")
	w("find \"$PREFIX\" -type f ! -path \"$LIBS/*\" > \"$WORK/files\"")
	w("while read -r f; do")
	w("\tfile -b \"$f\" | grep -qE '^ELF [^,]*(executable|shared object), .*dynamically linked' || continue")
	w("\tldd \"$f\" 2>/dev/null | awk '$2 == \"=>\" && $3 ~ /^\\// { print $3 }' | while read -r lib; do")
	w("\t\tname=\"$(basename \"$lib\")\"")
	w("\t\tis_glibc \"$name\" && continue")
	w("\t\t[ -e \"$LIBS/$name\" ] || cp -L \"$lib\" \"$LIBS/$name\"")
	w("\tdone")
	w("\techo \"$f\" >> \"$WORK/elves\"")
	w("done < \"$WORK/files\"")
	w("touch \"$WORK/elves\"")
	w("chmod u+w \"$LIBS\"/* 2>/dev/null || true")
	w("for lib in \"$LIBS\"/*; do")
	w("\t[ -e \"$lib\" ] || continue")
	w("\tpatchelf --set-rpath \"\\$ORIGIN\" \"$lib\"")
	w("done")
	w("while read -r f; do")
	w("\trel=\"$(realpath --relative-to=\"$(dirname \"$f\")\" \"$LIBS\")\"")
	w("\tchmod u+w \"$f\"")
	w("\tpatchelf --set-rpath \"\\$ORIGIN/$rel\" \"$f\"")
	w("done < \"$WORK/elves\"")
}

// renderCheck runs the result once: a build whose binary doesn't start, or
// that lacks an extension the recipe asked for, fails.
func renderCheck(b *strings.Builder, p BuildPlan) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format+"\n", args...) }
	w("step 'Checking the build'")
	c := p.Recipe
	switch c.Runtime {
	case PHP:
		w("\"$PREFIX/bin/php\" -v")
		w("\"$PREFIX/bin/php\" -m > \"$WORK/modules\"")
		// One line for each extension, as a loop over one would be a
		// mistake to ShellCheck.
		if len(p.Extensions) > 0 {
			w("check_module() {")
			w("\tgrep -qix \"$1\" \"$WORK/modules\" || { echo \"The build doesn't load $1.\" >&2; exit 1; }")
			w("}")
			for _, e := range p.Extensions {
				w("check_module %s", shellQuote(e.Listed))
			}
		}
	case Node:
		w("\"$PREFIX/bin/node\" --version")
	case Python:
		w("\"$PREFIX/bin/python3\" -c 'import ssl, sqlite3, zlib, bz2, lzma, ctypes'")
	case Ruby:
		w("\"$PREFIX/bin/ruby\" -e 'require \"openssl\"; require \"zlib\"; puts RUBY_DESCRIPTION'")
	}
	w("step 'Done'")
}

// bundleBinary is the file a finished build of a runtime must have.
func bundleBinary(runtime string) string {
	switch runtime {
	case PHP:
		return "bin/php"
	case Node:
		return "bin/node"
	case Python:
		return "bin/python3"
	}
	return "bin/ruby"
}

// sourceNames lists the plan's source files, sorted, for messages.
func (p BuildPlan) sourceNames() []string {
	var out []string
	for _, s := range p.Sources {
		out = append(out, s.Name)
	}
	slices.Sort(out)
	return out
}
