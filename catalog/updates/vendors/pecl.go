package vendors

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// PHP's extensions come from PECL, where their authors publish them as
// packages of sources. PECL signs nothing and has no checksums, so a
// package is compared with the repository its extension is developed in.

// extensions is where the builder pins their releases: each extension has
// its builds, one for some lines of PHP after the other, and a build has
// one release or several, the first of which new recipes get. Releases are
// only ever added. The last build, which is for PHP's newer lines too, says
// what is pinned: an extension is a line of its own when that one comes
// from PECL, and a new release goes into every build that has the pinned
// one.
type extensions struct{}

// phpBuilds is where the builder pins PHP's own releases.
var phpBuilds = builds{file: builderPHPTable, variable: "phpReleases", function: "phpRelease", ended: 5, files: []int{2}}

// extension is one with a line of its own.
type extension struct {
	name, pkg, pinned string
	builds            []extensionBuild
}

// extensionBuild is how an extension is built from PECL for some lines of
// PHP: a call of peclBuild, which takes one release, or a literal.
type extensionBuild struct {
	at ast.Expr
	// from and to are the first and the last line of PHP, the last one
	// empty when it's for all later ones.
	from, to string
	releases []*ast.CallExpr
}

// has finds a release of the build.
func (b extensionBuild) has(version string) (*ast.CallExpr, bool) {
	i := slices.IndexFunc(b.releases, func(c *ast.CallExpr) bool { return value(c.Args[1]) == version })
	if i < 0 {
		return nil, false
	}
	return b.releases[i], true
}

// covers returns the lines of PHP the build is for, of all there are.
func (b extensionBuild) covers(php []string) []string {
	return slices.DeleteFunc(slices.Clone(php), func(line string) bool {
		return Compare(line, b.from) < 0 || b.to != "" && Compare(line, b.to) > 0
	})
}

// read returns the extensions with a line, and the lines of PHP, the oldest
// first.
func (extensions) read(dir string) (*table, []extension, []string, error) {
	lines, err := phpBuilds.lines(dir)
	if err != nil {
		return nil, nil, nil, err
	}
	var php []string
	for _, l := range lines {
		php = append(php, l.Series)
	}
	slices.SortFunc(php, Compare)
	t, err := readTable(dir, builderPHPTable)
	if err != nil {
		return nil, nil, nil, err
	}
	list, err := t.list("phpExtensions")
	if err != nil {
		return nil, nil, nil, err
	}
	var out []extension
	for _, e := range list {
		about, ok := e.(*ast.CompositeLit)
		if !ok {
			return nil, nil, nil, fmt.Errorf("%s has something else than extensions in phpExtensions", t.name)
		}
		name, ok := field(about.Elts, "Name")
		if !ok {
			return nil, nil, nil, fmt.Errorf("%s has an extension without a name", t.name)
		}
		x := extension{name: value(name.Value)}
		all, _ := inside(about.Elts, "Builds")
		for _, at := range all {
			b, ok := readBuild(at)
			if !ok {
				continue
			}
			x.builds = append(x.builds, b)
			if b.to == "" {
				x.pkg, x.pinned = value(b.releases[0].Args[0]), value(b.releases[0].Args[1])
			}
		}
		if x.pinned != "" {
			out = append(out, x)
		}
	}
	if len(out) == 0 {
		return nil, nil, nil, fmt.Errorf("%s has no extension from PECL", t.name)
	}
	return t, out, php, nil
}

// readBuild reads a build from PECL. Others, such as one from PHP's own
// sources, aren't.
func readBuild(at ast.Expr) (extensionBuild, bool) {
	b := extensionBuild{at: at}
	var releases []ast.Expr
	switch e := at.(type) {
	case *ast.CallExpr:
		if value(e.Fun) != "peclBuild" || len(e.Args) < 4 {
			return b, false
		}
		b.from, b.to, releases = value(e.Args[0]), value(e.Args[1]), e.Args[2:3]
	case *ast.CompositeLit:
		if from, ok := field(e.Elts, "From"); ok {
			b.from = value(from.Value)
		}
		if to, ok := field(e.Elts, "To"); ok {
			b.to = value(to.Value)
		}
		releases, _ = inside(e.Elts, "PECL")
	}
	for _, r := range releases {
		call, ok := r.(*ast.CallExpr)
		if !ok || value(call.Fun) != "pecl" || len(call.Args) < 4 {
			return b, false
		}
		b.releases = append(b.releases, call)
	}
	return b, len(b.releases) > 0
}

func (x extensions) lines(dir string) ([]Line, error) {
	_, all, php, err := x.read(dir)
	if err != nil {
		return nil, err
	}
	var out []Line
	for _, e := range all {
		l := Line{Name: "PHP's " + e.name + " extension", Series: e.pkg, Pinned: e.pinned, all: true}
		for _, b := range e.builds {
			if _, ok := b.has(e.pinned); ok {
				l.PHP = append(l.PHP, b.covers(php)...)
			}
		}
		slices.SortFunc(l.PHP, Compare)
		out = append(out, l)
	}
	return out, nil
}

// write puts a release before the pinned one, which it takes after in
// everything but its version and its file. Lines of PHP that the release is
// too new for keep what they have.
func (x extensions) write(dir string, l Line, r Release) error {
	t, all, php, err := x.read(dir)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(e extension) bool { return e.pkg == l.Series })
	if i < 0 {
		return fmt.Errorf("%s has no %s", t.name, l.Name)
	}
	if Compare(r.Version, all[i].pinned) <= 0 {
		return fmt.Errorf("%s has %s %s already", t.name, l.Name, all[i].pinned)
	}
	if err := r.enough(1); err != nil {
		return err
	}
	f := r.Files[0]
	var changes []change
	for _, b := range all[i].builds {
		pinned, ok := b.has(all[i].pinned)
		if !ok {
			continue
		}
		covers := b.covers(php)
		from := slices.IndexFunc(covers, f.suits)
		if from < 0 && b.to != "" {
			continue
		}
		if from < 0 || !f.suits(covers[len(covers)-1]) {
			return fmt.Errorf("%s %s isn't for the newest PHP of those it would go to, which %s has as %s", l.Name, r.Version, t.name, strings.Join(covers, ", "))
		}
		release := t.with(pinned.Pos(), pinned.End(), text(pinned.Args[1], r.Version), text(pinned.Args[2], f.SHA256), count(pinned.Args[3], f.Size))
		becomes := b.with(t, covers[from], release)
		if from > 0 {
			becomes = b.until(t, covers[from-1]) + ",\n" + becomes
		}
		changes = append(changes, change{b.at.Pos(), b.at.End(), becomes})
	}
	return t.write(changes...)
}

// suits reports whether the sources of an extension are for a line of PHP.
func (f File) suits(line string) bool {
	return Compare(f.PHP[0], line) <= 0 && (f.PHP[1] == "" || Compare(f.PHP[1], line) >= 0)
}

// until returns the build for the lines of PHP up to one.
func (b extensionBuild) until(t *table, to string) string {
	if call, ok := b.at.(*ast.CallExpr); ok {
		return t.with(call.Pos(), call.End(), text(call.Args[1], to))
	}
	list := b.at.(*ast.CompositeLit).Elts
	if at, ok := field(list, "To"); ok {
		return t.with(b.at.Pos(), b.at.End(), text(at.Value, to))
	}
	from, _ := field(list, "From")
	return t.with(b.at.Pos(), b.at.End(), change{from.End(), from.End(), fmt.Sprintf(", To: %q", to)})
}

// with returns the build for the lines of PHP from one on, with another
// release before those it has.
func (b extensionBuild) with(t *table, from, release string) string {
	if list, ok := b.at.(*ast.CompositeLit); ok {
		start, _ := field(list.Elts, "From")
		at := b.releases[0].Pos()
		return t.with(b.at.Pos(), b.at.End(), text(start.Value, from), change{at, at, release + ",\n"})
	}
	var out strings.Builder
	fmt.Fprintf(&out, "{From: %q, ", from)
	if b.to != "" {
		fmt.Fprintf(&out, "To: %q, ", b.to)
	}
	args := b.at.(*ast.CallExpr).Args
	if value(args[3]) != "nil" {
		fmt.Fprintf(&out, "Packages: %s, ", t.with(args[3].Pos(), args[3].End()))
	}
	if len(args) > 4 {
		out.WriteString("Needs: []LibraryNeed{")
		for i, need := range args[4:] {
			if i > 0 {
				out.WriteString(", ")
			}
			from := need.Pos()
			if literal, ok := need.(*ast.CompositeLit); ok {
				from = literal.Lbrace
			}
			out.WriteString(t.with(from, need.End()))
		}
		out.WriteString("}, ")
	}
	old := b.releases[0]
	fmt.Fprintf(&out, "PECL: []PECLRelease{\n%s,\n%s,\n}}", release, t.with(old.Pos(), old.End()))
	return out.String()
}

// peclSources are the projects on GitHub that the extensions are developed
// in, whose tags their releases are made from.
var peclSources = map[string]string{
	"amqp":          "php-amqp/php-amqp",
	"apcu":          "krakjoe/apcu",
	"ast":           "nikic/php-ast",
	"decimal":       "php-decimal/extension",
	"ds":            "php-ds/ext-ds",
	"event":         "rosmanov/pecl-event",
	"excimer":       "wikimedia/excimer",
	"gnupg":         "php-gnupg/php-gnupg",
	"grpc":          "grpc/grpc",
	"igbinary":      "igbinary/igbinary",
	"imagick":       "Imagick/imagick",
	"imap":          "php/pecl-mail-imap",
	"mailparse":     "php/pecl-mail-mailparse",
	"maxminddb":     "maxmind/MaxMind-DB-Reader-php",
	"mcrypt":        "php/pecl-encryption-mcrypt",
	"memcache":      "websupport-sk/pecl-memcache",
	"memcached":     "php-memcached-dev/php-memcached",
	"msgpack":       "msgpack/msgpack-php",
	"oauth":         "php/pecl-web_services-oauth",
	"opentelemetry": "open-telemetry/opentelemetry-php-instrumentation",
	"pcov":          "krakjoe/pcov",
	"protobuf":      "protocolbuffers/protobuf",
	"pspell":        "php/pecl-text-pspell",
	"rdkafka":       "arnaud-lb/php-rdkafka",
	"redis":         "phpredis/phpredis",
	"ssh2":          "php/pecl-networking-ssh2",
	"swoole":        "swoole/swoole-src",
	"timezonedb":    "php/pecl-datetime-timezonedb",
	"uuid":          "php/pecl-networking-uuid",
	"xdebug":        "xdebug/xdebug",
	"xhprof":        "longxinH/xhprof",
	"yaml":          "php/pecl-file_formats-yaml",
	"zstd":          "kjdev/php-ext-zstd",
}

// MongoDB signs the package of its extension, which is among the files of
// the release on GitHub with the signature beside it.
var mongodbSigner = signer{
	url:          "https://pgp.mongodb.com/php-driver.asc",
	fingerprints: []string{"601D541630731A78FB0F686B26E6D074F11FCDFB"},
}

const (
	mongodbSignatures = "https://github.com/mongodb/mongo-php-driver/releases/download/"
	peclSite          = "https://pecl.php.net/"
)

// peclTags are what the projects may call the tag of a release, whose
// habits differ and change.
func peclTags(pkg, version string) []string {
	if pkg == "protobuf" {
		// Its releases are those of the whole project, after a number of
		// PHP's own: 5.36.2 is the project's 36.2.
		_, version, _ = strings.Cut(version, ".")
	}
	return []string{version, "v" + version, pkg + "-" + version}
}

// peclAbout is what a package says of itself, in its package.xml.
type peclAbout struct {
	Min string `xml:"dependencies>required>php>min"`
	Max string `xml:"dependencies>required>php>max"`
}

// php returns the first and the last line of PHP it is for.
func (a peclAbout) php() [2]string { return [2]string{first(a.Min, 2), first(a.Max, 2)} }

// readXML reads XML whose text may be in any encoding: what matters of it
// is in plain letters.
func readXML(data []byte, into any) error {
	d := xml.NewDecoder(bytes.NewReader(bytes.ToValidUTF8(data, []byte("?"))))
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	return d.Decode(into)
}

// xml reads something PECL has in XML.
func (c *Client) xml(ctx context.Context, url string, into any) error {
	data, err := c.get(ctx, url, maxList)
	if err != nil {
		return err
	}
	if err := readXML(data, into); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	return nil
}

// peclReleases lists an extension's stable releases. Of the newer ones it
// leaves out those that aren't for PHP's newest line.
func peclReleases(ctx context.Context, c *Client, l Line) ([]Published, error) {
	base := peclSite + "rest/r/" + l.Series + "/"
	var list struct {
		Releases []struct {
			Version   string `xml:"v"`
			Stability string `xml:"s"`
		} `xml:"r"`
	}
	if err := c.xml(ctx, base+"allreleases.xml", &list); err != nil {
		return nil, err
	}
	var out []Published
	for _, r := range list.Releases {
		if r.Stability != "stable" {
			continue
		}
		p := Published{Version: r.Version}
		if released.MatchString(p.Version) && Compare(p.Version, l.Pinned) > 0 {
			var about peclAbout
			if err := c.xml(ctx, base+"package."+p.Version+".xml", &about); err != nil {
				return nil, err
			}
			if f := (File{PHP: about.php()}); len(l.PHP) > 0 && !f.suits(l.PHP[len(l.PHP)-1]) {
				continue
			}
			var release struct {
				Date string `xml:"da"`
			}
			if err := c.xml(ctx, base+p.Version+".xml", &release); err != nil {
				return nil, err
			}
			p.Date = date(time.DateTime, release.Date)
		}
		out = append(out, p)
	}
	return out, nil
}

// maxPackage is how large a package from PECL may be, and what is in it.
const maxPackage = 512 << 20

// peclFiles takes the package from PECL, as servers do, and makes sure that
// its extension is built from what is in the project's repository.
func peclFiles(ctx context.Context, c *Client, l Line, version string) ([]File, error) {
	name := l.Series + "-" + version
	var data bytes.Buffer
	f, err := c.fetch(ctx, peclSite+"get/"+name+".tgz", func(file io.Reader) error {
		data.Reset()
		if _, err := io.Copy(&data, io.LimitReader(file, maxPackage+1)); err != nil {
			return err
		}
		if data.Len() > maxPackage {
			return fmt.Errorf("it is larger than %d bytes", maxPackage)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	files, about, err := unpack(data.Bytes(), name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.URL, err)
	}
	f.PHP = about.php()

	if l.Series == "mongodb" {
		keys, err := c.keys(ctx, mongodbSigner)
		if err != nil {
			return nil, err
		}
		sig, err := c.get(ctx, mongodbSignatures+version+"/"+name+".tgz.sig", system.MaxSignatureBytes)
		if err != nil {
			return nil, err
		}
		if err := signed(keys, sig)(&data); err != nil {
			return nil, fmt.Errorf("%s: %w", f.URL, err)
		}
		return []File{f}, nil
	}
	project, ok := peclSources[l.Series]
	if !ok {
		return nil, fmt.Errorf("no repository is pinned for %s", l.Name)
	}
	if err := c.madeFrom(ctx, files, project, peclTags(l.Series, version), version); err != nil {
		return nil, fmt.Errorf("%s: %w", f.URL, err)
	}
	return []File{f}, nil
}

// unpack returns the files of a package that an extension is built from, by
// their paths, and what the package says of itself. Those in its tests
// directory, which some packages have more of than their repositories, are
// no part of a build.
func unpack(data []byte, dir string) (map[string][]byte, peclAbout, error) {
	var about peclAbout
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, about, err
	}
	files := map[string][]byte{}
	r := tar.NewReader(io.LimitReader(z, maxPackage))
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, about, err
		}
		name, inside := strings.CutPrefix(h.Name, dir+"/")
		switch {
		case h.Typeflag == tar.TypeDir, strings.HasPrefix(name, "tests/") && inside && path.Clean(name) == name:
			continue
		case h.Typeflag != tar.TypeReg || path.Clean(h.Name) != h.Name:
			return nil, about, fmt.Errorf("%s in it isn't a plain file", h.Name)
		}
		content, err := io.ReadAll(r)
		if err != nil {
			return nil, about, err
		}
		switch {
		case inside:
			files[name] = content
		case h.Name == "package.xml":
			if err := readXML(content, &about); err != nil {
				return nil, about, fmt.Errorf("package.xml: %w", err)
			}
		default:
			return nil, about, fmt.Errorf("it has %s outside of its directory", h.Name)
		}
	}
	// What comes after the files would be no part of them, but of the
	// package's checksum.
	if _, err := io.Copy(io.Discard, z); err != nil {
		return nil, about, err
	}
	if len(files) == 0 || about.Min == "" {
		return nil, about, errors.New("it has no files, or doesn't say which PHP they are for")
	}
	return files, about, nil
}

// blob is the name Git gives to a file's content.
func blob(data []byte) string {
	sum := sha1.New()
	fmt.Fprintf(sum, "blob %d\x00", len(data))
	sum.Write(data)
	return hex.EncodeToString(sum.Sum(nil))
}

// gitTree is what a repository has at a commit: the name Git gives to each
// file's content and, for a submodule, to the other repository's commit.
type gitTree struct{ files, modules map[string]string }

// tree lists what a project on GitHub has at a tag or a commit.
func (c *Client) tree(ctx context.Context, project, at string) (gitTree, error) {
	var list struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	out := gitTree{map[string]string{}, map[string]string{}}
	url := "https://api.github.com/repos/" + project + "/git/trees/" + at + "?recursive=1"
	if err := c.list(ctx, url, &list); err != nil {
		return out, err
	}
	if list.Truncated {
		return out, fmt.Errorf("%s: GitHub doesn't list all files", url)
	}
	for _, e := range list.Tree {
		switch e.Type {
		case "blob":
			out.files[e.Path] = e.SHA
		case "commit":
			out.modules[e.Path] = e.SHA
		}
	}
	return out, nil
}

// fewFiles is how many files may have the number of their release written
// in, and how many an error names.
const fewFiles = 20

// madeFrom makes sure that files are those of a project on GitHub at one of
// the tags, or of its submodules. They may be in another directory there,
// and the number of their release may have been written in when they were
// packed.
func (c *Client) madeFrom(ctx context.Context, files map[string][]byte, project string, tags []string, version string) error {
	var all gitTree
	tag, err := "", errGone
	for _, tag = range tags {
		if all, err = c.tree(ctx, project, tag); !errors.Is(err, errGone) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("finding what github.com/%s has as %s: %w", project, version, err)
	}
	// What is left of the files once those that are there are out.
	left := maps.Clone(files)
	match := func(t gitTree) {
		have := map[string]bool{}
		for name, sha := range t.files {
			have[path.Base(name)+" "+sha] = true
		}
		maps.DeleteFunc(left, func(name string, data []byte) bool { return have[path.Base(name)+" "+blob(data)] })
	}
	match(all)
	for dir, commit := range all.modules {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(left)), func(name string) bool { return strings.HasPrefix(name, dir+"/") }) {
			continue
		}
		from, err := c.submodule(ctx, project, tag, dir)
		if err != nil {
			return err
		}
		sub, err := c.tree(ctx, from, commit)
		if err != nil {
			return err
		}
		match(sub)
	}
	for name, data := range left {
		if _, ok := all.files[name]; !ok || len(left) > fewFiles {
			continue
		}
		there, err := c.get(ctx, "https://raw.githubusercontent.com/"+project+"/"+tag+"/"+name, maxList)
		if err != nil {
			return err
		}
		if numbered(data, there, version) {
			delete(left, name)
		}
	}
	if len(left) > 0 {
		names := slices.Sorted(maps.Keys(left))
		return fmt.Errorf("%d of its %d files aren't those of github.com/%s at %s: %s", len(left), len(files), project, tag, strings.Join(names[:min(len(names), fewFiles)], ", "))
	}
	return nil
}

// submodule finds the project on GitHub that another has in a directory.
func (c *Client) submodule(ctx context.Context, project, tag, dir string) (string, error) {
	file := "https://raw.githubusercontent.com/" + project + "/" + tag + "/.gitmodules"
	data, err := c.get(ctx, file, maxList)
	if err != nil {
		return "", err
	}
	for _, section := range strings.Split(string(data), "[submodule")[1:] {
		about := map[string]string{}
		for line := range strings.Lines(section) {
			if key, value, ok := strings.Cut(line, "="); ok {
				about[strings.TrimSpace(key)] = strings.TrimSpace(value)
			}
		}
		if about["path"] != dir {
			continue
		}
		if from, ok := strings.CutPrefix(about["url"], "https://github.com/"); ok {
			return strings.TrimSuffix(from, ".git"), nil
		}
		return "", fmt.Errorf("%s has %s from %s, which isn't on GitHub", file, dir, about["url"])
	}
	return "", fmt.Errorf("%s doesn't say where %s is from", file, dir)
}

// versionNumber is where a release's number goes in a project's sources, or
// where the one before still is.
var versionNumber = regexp.MustCompile(`@PACKAGE_VERSION@|[0-9]+(\.[0-9]+)+`)

// numbered reports whether a file is the one a project has, but for lines
// with the release's number, which is written in for a package or was
// forgotten in the repository.
func numbered(packed, there []byte, version string) bool {
	a, b := strings.Split(string(packed), "\n"), strings.Split(string(there), "\n")
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] && a[i] != versionNumber.ReplaceAllLiteralString(b[i], version) {
			return false
		}
	}
	return true
}
