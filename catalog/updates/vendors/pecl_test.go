package vendors

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// peclRelease is a release of an extension, as PECL has it and as the
// project does.
type peclRelease struct {
	pkg, version string
	// about is its package.xml, and files are in its directory.
	about string
	files map[string]string
	// tag is the project's, and there what it has at it, with the submodule
	// in lib.
	tag, lib   string
	there, sub map[string]string
}

// release makes a release that is as it should be: one file only has the
// release's number written in, and one test isn't in the repository.
func release(pkg, version string) *peclRelease {
	return &peclRelease{
		pkg: pkg, version: version, tag: version,
		about: `<?xml version="1.0"?><package xmlns="http://pear.php.net/dtd/package-2.0"><dependencies><required><php><min>7.4.0</min><max>8.99.99</max></php></required></dependencies></package>`,
		files: map[string]string{
			"config.m4": "PHP_ARG_ENABLE\n", "src/main.c": "int main;\n", "php_ext.h": "#define VERSION \"" + version + "\"\n#define API 3\n", "tests/001.phpt": "--TEST--\n",
		},
		there: map[string]string{
			"ext/config.m4": "PHP_ARG_ENABLE\n", "ext/src/main.c": "int main;\n", "php_ext.h": "#define VERSION \"@PACKAGE_VERSION@\"\n#define API 3\n", "README.md": "Hello\n",
		},
	}
}

// packed makes a gzipped tar of files.
func packed(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name])), Typeflag: tar.TypeReg}
		if to, ok := strings.CutPrefix(files[name], "-> "); ok {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, to, 0
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := w.Write([]byte(files[name])); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// put has a release on the internet.
func (r *peclRelease) put(t *testing.T, n *internet) {
	t.Helper()
	dir := r.pkg + "-" + r.version
	all := map[string]string{"package.xml": r.about}
	for name, text := range r.files {
		if strings.HasPrefix(name, "../") {
			all[name[3:]] = text
			continue
		}
		all[dir+"/"+name] = text
	}
	n.files["https://pecl.php.net/get/"+dir+".tgz"] = packed(t, all)

	project := peclSources[r.pkg]
	list := func(files map[string]string) []object {
		out := []object{{"path": "ext", "type": "tree", "sha": "0303"}}
		for name, text := range files {
			out = append(out, object{"path": name, "type": "blob", "sha": blob([]byte(text))})
		}
		return out
	}
	tree := list(r.there)
	if r.lib != "" {
		tree = append(tree, object{"path": "lib", "type": "commit", "sha": "0404"}, object{"path": "docs/theme", "type": "commit", "sha": "0505"})
		n.files["https://raw.githubusercontent.com/"+project+"/"+r.tag+"/.gitmodules"] = []byte("[submodule \"theme\"]\n\tpath = docs/theme\n\turl = https://example.com/theme.git\n[submodule \"lib\"]\n\tpath = lib\n\turl = " + r.lib + "\n")
		n.files["https://api.github.com/repos/someone/lib/git/trees/0404?recursive=1"] = toJSON(object{"tree": list(r.sub)})
	}
	n.files["https://api.github.com/repos/"+project+"/git/trees/"+r.tag+"?recursive=1"] = toJSON(object{"tree": tree})
	for name, text := range r.there {
		n.files["https://raw.githubusercontent.com/"+project+"/"+r.tag+"/"+name] = []byte(text)
	}
}

func (v *vendor) publishPECL(t *testing.T, n *internet, l Line, version string) {
	t.Helper()
	release(l.Series, version).put(t, n)
	if l.Series == "mongodb" {
		name := "mongodb-" + version + ".tgz"
		n.files["https://github.com/mongodb/mongo-php-driver/releases/download/"+version+"/"+name+".sig"] = v.sign(t, n.files["https://pecl.php.net/get/"+name])
	}
}

// extensionLine is the line of an extension, as the tables have it.
func extensionLine(t *testing.T, pkg string) Line {
	t.Helper()
	lines, err := Lines(root)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(lines, func(l Line) bool { return l.ID == "pecl-"+pkg })
	if i < 0 {
		t.Fatalf("the tables have no line of %s", pkg)
	}
	return lines[i]
}

// TestCheckPECL compares packages with the projects' repositories.
func TestCheckPECL(t *testing.T) {
	redis := extensionLine(t, "redis")
	for name, tt := range map[string]struct {
		line   Line
		change func(*peclRelease)
		// err is what is wrong with it, if anything.
		err string
	}{
		"as it should be":             {redis, func(*peclRelease) {}, ""},
		"a tag with a v":              {redis, func(r *peclRelease) { r.tag = "v6.4.0" }, ""},
		"a tag with the name":         {redis, func(r *peclRelease) { r.tag = "redis-6.4.0" }, ""},
		"another tag":                 {redis, func(r *peclRelease) { r.tag = "release-6.4.0" }, "finding what github.com/phpredis/phpredis has as 6.4.0"},
		"a number not brought up":     {redis, func(r *peclRelease) { r.there["php_ext.h"] = "#define VERSION \"6.3.0\"\n#define API 3\n" }, ""},
		"a changed file":              {redis, func(r *peclRelease) { r.files["src/main.c"] = "int other;\n" }, "1 of its 3 files aren't those of github.com/phpredis/phpredis at 6.4.0: src/main.c"},
		"more than the number":        {redis, func(r *peclRelease) { r.files["php_ext.h"] = "#define VERSION \"6.4.0\"\n#define API 4\n" }, "php_ext.h"},
		"another line":                {redis, func(r *peclRelease) { r.files["php_ext.h"] += "#define MORE\n" }, "php_ext.h"},
		"a file nobody knows":         {redis, func(r *peclRelease) { r.files["php.h"] = "#define PHP\n" }, "php.h"},
		"a file under another's name": {redis, func(r *peclRelease) { r.files["config.m4"] = "Hello\n" }, "config.m4"},
		"a link":                      {redis, func(r *peclRelease) { r.files["src/main.c"] = "-> /etc/passwd" }, "redis-6.4.0/src/main.c in it isn't a plain file"},
		"a link among the tests":      {redis, func(r *peclRelease) { r.files["tests/a.inc"] = "-> 001.phpt" }, ""},
		"a way out of the tests":      {redis, func(r *peclRelease) { r.files["tests/../a.c"] = "int a;\n" }, "isn't a plain file"},
		"a file beside its directory": {redis, func(r *peclRelease) { r.files["../Makefile"] = "all:\n" }, "it has Makefile outside of its directory"},
		"no word on PHP":              {redis, func(r *peclRelease) { r.about = "<package></package>" }, "doesn't say which PHP"},
		"a submodule": {redis, func(r *peclRelease) {
			r.lib, r.sub, r.files["lib/lzf.c"] = "https://github.com/someone/lib.git", map[string]string{"lzf.c": "int lzf;\n"}, "int lzf;\n"
		}, ""},
		"a change in a submodule": {redis, func(r *peclRelease) {
			r.lib, r.sub, r.files["lib/lzf.c"] = "https://github.com/someone/lib.git", map[string]string{"lzf.c": "int lzf;\n"}, "int other;\n"
		}, "lib/lzf.c"},
		"a submodule from elsewhere": {redis, func(r *peclRelease) {
			r.lib, r.sub, r.files["lib/lzf.c"] = "https://example.com/lib.git", map[string]string{"lzf.c": "int lzf;\n"}, "int lzf;\n"
		}, "which isn't on GitHub"},
		"protobuf, with a number of its own": {extensionLine(t, "protobuf"), func(r *peclRelease) { r.tag = "v4.0" }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := release(tt.line.Series, "6.4.0")
			tt.change(r)
			n := &internet{files: map[string][]byte{}}
			r.put(t, n)
			got, err := n.client().Check(context.Background(), tt.line, "6.4.0")
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("it's taken as %+v, %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data := n.files[got.Files[0].URL]
			if want := (File{URL: "https://pecl.php.net/get/" + tt.line.Series + "-6.4.0.tgz", SHA256: sum(data), Size: int64(len(data)), PHP: [2]string{"7.4", "8.99"}}); got.Files[0] != want {
				t.Errorf("the file is %+v, not %+v", got.Files[0], want)
			}
		})
	}

	// GitHub leaves files out of a list that is too long for it.
	n := &internet{files: map[string][]byte{}}
	release("redis", "6.4.0").put(t, n)
	n.files["https://api.github.com/repos/phpredis/phpredis/git/trees/6.4.0?recursive=1"] = toJSON(object{"truncated": true})
	if got, err := n.client().Check(context.Background(), redis, "6.4.0"); err == nil || !strings.Contains(err.Error(), "doesn't list all files") {
		t.Errorf("with half a list it's %+v, %v", got, err)
	}
}

// TestCheckMongoDB checks the one package that is signed.
func TestCheckMongoDB(t *testing.T) {
	v, other := newVendor(t), newVendor(t)
	l := extensionLine(t, "mongodb")
	n := &internet{files: map[string][]byte{mongodbSigner.url: v.public(t)}}
	c := n.client()
	trust(t, c, v)
	v.publishPECL(t, n, l, "2.6.0")
	// The signature says enough.
	maps.DeleteFunc(n.files, func(url string, _ []byte) bool { return strings.HasPrefix(url, "https://api.github.com/") })
	r, err := c.Check(context.Background(), l, "2.6.0")
	if err != nil || len(r.Files) != 1 || r.Files[0].PHP != [2]string{"7.4", "8.99"} {
		t.Errorf("a signed package is %+v, %v", r, err)
	}
	other.publishPECL(t, n, l, "2.6.0")
	if r, err := n.client().Check(context.Background(), l, "2.6.0"); err == nil {
		t.Errorf("a package someone else signed is %+v", r)
	}
}

const extensionsFixture = `package builder

var phpReleases = []Release{
	phpRelease("7.4.33", "tar.xz", "a1", 1, "buster", true),
	phpRelease("8.0.30", "tar.xz", "a2", 2, "bullseye", true),
	phpRelease("8.1.34", "tar.xz", "a3", 3, "bullseye", true),
	phpRelease("8.2.34", "tar.xz", "a4", 4, "bookworm", false),
	phpRelease("8.2.36", "tar.xz", "a5", 5, "bookworm", false),
}

var phpExtensions = []Extension{
	{Name: "bcmath", Summary: "Arithmetic", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-bcmath"})}},
	{Name: "event", Builds: []ExtensionBuild{
		peclBuild("7.4", "", pecl("event", "3.1.6", "b1", 10,
			"--with-event-core", "--with-event-extra"), []string{"libevent-dev"}),
	}},
	{Name: "igbinary", Summary: "Compact serializer", Builds: []ExtensionBuild{
		// The stable release comes first.
		{From: "7.4", To: "8.1", PECL: []PECLRelease{
			pecl("igbinary", "3.2.16", "c1", 20),
			pecl("igbinary", "3.2.17RC1", "c2", 21),
		}},
		peclBuild("8.2", "", pecl("igbinary", "3.2.17RC1", "c2", 21), nil),
	}},
	{Name: "memcached", Builds: []ExtensionBuild{
		peclBuild("7.4", "7.4", pecl("memcached", "2.2.0", "d1", 30), []string{"zlib1g-dev"}),
		peclBuild("8.0", "", pecl("memcached", "3.4.0", "d2", 31), []string{"libmemcached-dev", "zlib1g-dev"}, LibraryNeed{"libmemcached", "1.0.18"}, LibraryNeed{"gcc", "8"}),
	}},
	{Name: "redis", Builds: []ExtensionBuild{
		peclBuild("7.4", "", pecl("redis", "6.3.0", "e1", 40), nil),
	}},
	{Name: "zip", Builds: []ExtensionBuild{bundled("7.4", "", []string{"--with-zip"}, "zip")}},
}
`

func TestLinesOfExtensions(t *testing.T) {
	dir := t.TempDir()
	writeTable(t, dir, builderPHPTable, extensionsFixture)
	lines, err := extensions{}.lines(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range lines {
		got = append(got, fmt.Sprintf("%s %s %s %v", l.Name, l.Series, l.Pinned, l.PHP))
	}
	if want := []string{
		"PHP's event extension event 3.1.6 [7.4 8.0 8.1 8.2]", "PHP's igbinary extension igbinary 3.2.17RC1 [7.4 8.0 8.1 8.2]",
		"PHP's memcached extension memcached 3.4.0 [8.0 8.1 8.2]", "PHP's redis extension redis 6.3.0 [7.4 8.0 8.1 8.2]",
	}; !slices.Equal(got, want) {
		t.Errorf("the lines are %q", got)
	}
}

// TestWriteExtensions shows what becomes of each kind of build.
func TestWriteExtensions(t *testing.T) {
	for name, tt := range map[string]struct {
		pkg      string
		versions []string
		php      [2]string
		was, is  string
	}{
		"a second release": {
			"redis", []string{"6.4.0"}, [2]string{"7.4", ""},
			`		peclBuild("7.4", "", pecl("redis", "6.3.0", "e1", 40), nil),
`, `		{From: "7.4", PECL: []PECLRelease{
			pecl("redis", "6.4.0", "ff", 99),
			pecl("redis", "6.3.0", "e1", 40),
		}},
`},
		"a third one": {
			"redis", []string{"6.4.0", "6.4.1"}, [2]string{"7.4", "8.2"},
			`		peclBuild("7.4", "", pecl("redis", "6.3.0", "e1", 40), nil),
`, `		{From: "7.4", PECL: []PECLRelease{
			pecl("redis", "6.4.1", "ff", 99),
			pecl("redis", "6.4.0", "ff", 99),
			pecl("redis", "6.3.0", "e1", 40),
		}},
`},
		"packages and what they need": {
			"memcached", []string{"3.5.0"}, [2]string{"7.0", ""},
			`		peclBuild("8.0", "", pecl("memcached", "3.4.0", "d2", 31), []string{"libmemcached-dev", "zlib1g-dev"}, LibraryNeed{"libmemcached", "1.0.18"}, LibraryNeed{"gcc", "8"}),
`, `		{From: "8.0", Packages: []string{"libmemcached-dev", "zlib1g-dev"}, Needs: []LibraryNeed{{"libmemcached", "1.0.18"}, {"gcc", "8"}}, PECL: []PECLRelease{
			pecl("memcached", "3.5.0", "ff", 99),
			pecl("memcached", "3.4.0", "d2", 31),
		}},
`},
		"not for the oldest lines any more": {
			"event", []string{"4.0.2"}, [2]string{"8.1", ""},
			`		peclBuild("7.4", "", pecl("event", "3.1.6", "b1", 10,
			"--with-event-core", "--with-event-extra"), []string{"libevent-dev"}),
`, `		peclBuild("7.4", "8.0", pecl("event", "3.1.6", "b1", 10,
			"--with-event-core", "--with-event-extra"), []string{"libevent-dev"}),
		{From: "8.1", Packages: []string{"libevent-dev"}, PECL: []PECLRelease{
			pecl("event", "4.0.2", "ff", 99,
				"--with-event-core", "--with-event-extra"),
			pecl("event", "3.1.6", "b1", 10,
				"--with-event-core", "--with-event-extra"),
		}},
`},
		"a third one, not for the oldest lines": {
			"redis", []string{"6.4.0", "7.0.0"}, [2]string{"8.1", ""},
			`		peclBuild("7.4", "", pecl("redis", "6.3.0", "e1", 40), nil),
`, `		{From: "7.4", To: "8.0", PECL: []PECLRelease{
			pecl("redis", "6.4.0", "ff", 99),
			pecl("redis", "6.3.0", "e1", 40),
		}},
		{From: "8.1", PECL: []PECLRelease{
			pecl("redis", "7.0.0", "ff", 99),
			pecl("redis", "6.4.0", "ff", 99),
			pecl("redis", "6.3.0", "e1", 40),
		}},
`},
		"every build with the pinned one": {
			"igbinary", []string{"3.2.17"}, [2]string{"7.0", ""},
			`			pecl("igbinary", "3.2.16", "c1", 20),
			pecl("igbinary", "3.2.17RC1", "c2", 21),
		}},
		peclBuild("8.2", "", pecl("igbinary", "3.2.17RC1", "c2", 21), nil),
`, `			pecl("igbinary", "3.2.17", "ff", 99),
			pecl("igbinary", "3.2.16", "c1", 20),
			pecl("igbinary", "3.2.17RC1", "c2", 21),
		}},
		{From: "8.2", PECL: []PECLRelease{
			pecl("igbinary", "3.2.17", "ff", 99),
			pecl("igbinary", "3.2.17RC1", "c2", 21),
		}},
`},
		"a part of a list": {
			"igbinary", []string{"3.2.17"}, [2]string{"8.1", ""},
			`		{From: "7.4", To: "8.1", PECL: []PECLRelease{
			pecl("igbinary", "3.2.16", "c1", 20),
			pecl("igbinary", "3.2.17RC1", "c2", 21),
		}},
		peclBuild("8.2", "", pecl("igbinary", "3.2.17RC1", "c2", 21), nil),
`, `		{From: "7.4", To: "8.0", PECL: []PECLRelease{
			pecl("igbinary", "3.2.16", "c1", 20),
			pecl("igbinary", "3.2.17RC1", "c2", 21),
		}},
		{From: "8.1", To: "8.1", PECL: []PECLRelease{
			pecl("igbinary", "3.2.17", "ff", 99),
			pecl("igbinary", "3.2.16", "c1", 20),
			pecl("igbinary", "3.2.17RC1", "c2", 21),
		}},
		{From: "8.2", PECL: []PECLRelease{
			pecl("igbinary", "3.2.17", "ff", 99),
			pecl("igbinary", "3.2.17RC1", "c2", 21),
		}},
`},
		"too new for a whole build": {
			"igbinary", []string{"4.0.0"}, [2]string{"8.2", ""},
			`		peclBuild("8.2", "", pecl("igbinary", "3.2.17RC1", "c2", 21), nil),
`, `		{From: "8.2", PECL: []PECLRelease{
			pecl("igbinary", "4.0.0", "ff", 99),
			pecl("igbinary", "3.2.17RC1", "c2", 21),
		}},
`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTable(t, dir, builderPHPTable, extensionsFixture)
			for i, version := range tt.versions {
				// Only the last one asks for what the case is about.
				php := [2]string{"7.4", ""}
				if i == len(tt.versions)-1 {
					php = tt.php
				}
				r := Release{Version: version, Files: []File{{SHA256: "ff", Size: 99, PHP: php}}}
				if err := (extensions{}).write(dir, Line{Name: "it", Series: tt.pkg}, r); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Count(extensionsFixture, tt.was) != 1 {
				t.Fatalf("the test expects one\n%s", tt.was)
			}
			if got, want := readText(t, dir, builderPHPTable), strings.Replace(extensionsFixture, tt.was, tt.is, 1); got != want {
				t.Errorf("the table becomes\n%s\nnot\n%s", got, want)
			}
		})
	}

	for name, tt := range map[string]struct {
		text, pkg, version string
		files              []File
	}{
		"an older release":               {extensionsFixture, "redis", "6.2.0", []File{{PHP: [2]string{"7.4", ""}}}},
		"a package it doesn't have":      {extensionsFixture, "swoole", "7.0.0", []File{{PHP: [2]string{"7.4", ""}}}},
		"not for the newest PHP":         {extensionsFixture, "redis", "6.4.0", []File{{PHP: [2]string{"7.4", "8.1"}}}},
		"for a later PHP alone":          {extensionsFixture, "redis", "6.4.0", []File{{PHP: [2]string{"8.3", ""}}}},
		"two files":                      {extensionsFixture, "redis", "6.4.0", []File{{PHP: [2]string{"7.4", ""}}, {PHP: [2]string{"7.4", ""}}}},
		"a table without extensions":     {builderPHPFixture, "redis", "6.4.0", []File{{PHP: [2]string{"7.4", ""}}}},
		"a table without any from PECL":  {strings.ReplaceAll(extensionsFixture, "peclBuild(", "otherBuild("), "redis", "6.4.0", []File{{PHP: [2]string{"7.4", ""}}}},
		"an extension without its name":  {strings.Replace(extensionsFixture, `Name: "bcmath", `, "", 1), "redis", "6.4.0", []File{{PHP: [2]string{"7.4", ""}}}},
		"something else than extensions": {strings.Replace(extensionsFixture, `{Name: "zip", Builds: []ExtensionBuild{bundled("7.4", "", []string{"--with-zip"}, "zip")}}`, "zip()", 1), "redis", "6.4.0", []File{{PHP: [2]string{"7.4", ""}}}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTable(t, dir, builderPHPTable, tt.text)
			if err := (extensions{}).write(dir, Line{Name: "it", Series: tt.pkg}, Release{Version: tt.version, Files: tt.files}); err == nil {
				t.Errorf("the table becomes\n%s", readText(t, dir, builderPHPTable))
			} else if got := readText(t, dir, builderPHPTable); got != tt.text {
				t.Errorf("it fails with %v and still changes the table to\n%s", err, got)
			}
		})
	}
}
