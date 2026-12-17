package vendors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// copyTables copies the modules' tables to a directory of the test's own.
func copyTables(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{databasesTable, databasesAbout, webTable, builderPHPTable, builderMoreTable} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		writeTable(t, dir, name, string(data))
	}
	return dir
}

func writeTable(t *testing.T, dir, name, text string) {
	t.Helper()
	file := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readText(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// made is a release for a line that nobody released, with the addresses its
// vendor would have it at.
func made(l Line) Release {
	version := l.Pinned + ".99"
	r := Release{Line: l.ID, Version: version}
	files := 1
	switch l.product.id {
	case "mysql", "bun", "deno", "uv":
		files = 2
	case "node":
		files = 3
	}
	for i := range files {
		f := File{URL: "https://example.com/" + l.ID + "/" + version, SHA256: strings.Repeat(string("abc"[i]), 64), Size: 1_000_000 + int64(i)}
		if l.product.id == "mysql" {
			f.URL = "https://cdn.mysql.com/mysql-" + version + "-linux-glibc2.28-" + []string{"x86_64", "aarch64-minimal"}[i] + ".tar.xz"
		}
		r.Files = append(r.Files, f)
	}
	return r
}

// TestWriteTakesEveryLine puts a release of every line into the tables the
// modules have now, one after the other.
func TestWriteTakesEveryLine(t *testing.T) {
	dir := copyTables(t)
	lines, err := Lines(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range lines {
		if err := Write(dir, made(l)); err != nil {
			t.Errorf("%s: %v", l.ID, err)
			continue
		}
		after, err := Lines(dir)
		if err != nil {
			t.Fatalf("after %s: %v", l.ID, err)
		}
		for j := range lines {
			want := lines[j].Pinned
			if j <= i {
				want += ".99"
			}
			if after[j].ID != lines[j].ID || after[j].Pinned != want || after[j].Ended != lines[j].Ended {
				t.Errorf("after %s the tables have %s at %s, ended %t", l.ID, after[j].ID, after[j].Pinned, after[j].Ended)
			}
		}
	}
	// Nothing the builder had goes away.
	for _, name := range []string{builderPHPTable, builderMoreTable} {
		now := readText(t, dir, name)
		for line := range strings.Lines(readText(t, root, name)) {
			if !strings.Contains(now, line) {
				t.Errorf("%s lost %s", name, line)
			}
		}
	}
	if err := Write(dir, Release{Line: "php-9.9", Version: "9.9.9"}); err == nil {
		t.Error("a line the tables don't have is taken")
	}
}

const (
	databasesFixture = `package databases

var releases = []release{
	// The newest line.
	mysqlRelease("8.4", "8.4.13", mysqlBuild{"x86_64-minimal", 79753532}, mysqlBuild{"aarch64", 823781920}),
	mysqlRelease("8.0", "8.0.46", mysqlBuild{"x86_64", 892567132}, mysqlBuild{"aarch64", 880055484}),
	mariadbRelease("11.4", "11.4.14", 359741460, "6fa1"),
	perconaRelease("8.4", "8.4.13-13", 168294873, "ba74"),
}
`
	databasesManifest = `id: databases
upstream:
  - id: mariadb-archive
    downloadMB: 350
    diskMB: 1400
  - id: mysql
    name: MySQL
    source:
      type: vendor-archive
    downloadMB: 860
    diskMB: 1700
  - id: percona-server
    downloadMB: 165
`
	webFixture = `package web

var (
	nodeLines = []Line{
		{Version: "22", Patch: "22.23.3", EOL: "2027-04-30"},
		{Version: "24", Patch: "24.22.0", EOL: "2028-04-30", Default: true},
	}
	bunLines      = []Line{{Version: "1", Patch: "1.4.3", Default: true}}
	composerLines = []Line{{Version: "2.2", Patch: "2.2.30"}, {Version: "2", Patch: "2.10.3", Default: true}}
)

var pinnedArchives = map[string]map[string]map[string]pinnedArchive{
	RuntimeBun: {"1.4.3": {
		"amd64": {url: "https://example.com/bun-v1.4.3/x64.zip", size: 10, sha256: "aa", strip: 1, format: "zip"},
		"arm64": {url: "https://example.com/bun-v1.4.3/aarch64.zip", size: 20, sha256: "bb", strip: 1, format: "zip"},
	}},
}

var pinnedFiles = map[string]map[string]pinnedFile{
	RuntimeComposer: {
		"2.10.3": {url: "https://example.com/2.10.3/composer.phar", size: 30, sha256: "cc", name: "composer.phar"},
		"2.2.30": {url: "https://example.com/2.2.30/composer.phar", size: 40, sha256: "dd", name: "composer.phar"},
	},
}
`
	builderPHPFixture = `package builder

var phpReleases = []Release{
	phpRelease("8.3.35", "tar.xz", "aa", 10, "bookworm", false),
	phpRelease("8.4.25", "tar.xz", "bb", 20, "bookworm", false),
	phpRelease("8.4.26", "tar.xz", "cc", 30, "bookworm", false),
	phpRelease("8.5.11", "tar.xz", "dd", 40, "trixie", false),
}
`
	builderMoreFixture = `package builder

var nodeReleases = []Release{
	nodeRelease("22.23.3", false,
		"aa", 10,
		"bb", 20,
		"cc", 30),
	nodeRelease("24.22.0", false,
		"dd", 40,
		"ee", 50,
		"ff", 60),
}
`
)

// TestWrite shows what becomes of each kind of table.
func TestWrite(t *testing.T) {
	two := []File{{URL: "https://example.com/new/a", SHA256: "1a", Size: 100}, {URL: "https://example.com/new/b", SHA256: "1b", Size: 200}, {URL: "https://example.com/new/c", SHA256: "1c", Size: 300}}
	fixture := map[string]string{
		databasesTable: databasesFixture, databasesAbout: databasesManifest, webTable: webFixture, builderPHPTable: builderPHPFixture, builderMoreTable: builderMoreFixture,
	}
	tests := []struct {
		product string
		line    Line
		release Release
		// was and is are what changes in each file, in the order it has it.
		was, is map[string][]string
	}{
		{
			"mysql", Line{Series: "8.4"}, Release{Version: "8.4.13.1", Files: []File{
				{URL: "https://cdn.mysql.com/Downloads/MySQL-8.4/mysql-8.4.13.1-linux-glibc2.28-x86_64.tar.xz", SHA256: "1a", Size: 950 << 20},
				{URL: "https://cdn.mysql.com/Downloads/MySQL-8.4/mysql-8.4.13.1-linux-glibc2.28-aarch64-minimal.tar.xz", SHA256: "1b", Size: 200},
			}},
			map[string][]string{databasesTable: {`"8.4.13", mysqlBuild{"x86_64-minimal", 79753532}, mysqlBuild{"aarch64", 823781920}`}, databasesAbout: {"downloadMB: 860"}},
			map[string][]string{databasesTable: {`"8.4.13.1", mysqlBuild{"x86_64", 996147200}, mysqlBuild{"aarch64-minimal", 200}`}, databasesAbout: {"downloadMB: 990"}},
		},
		{
			// The manifest goes on saying what is nearly right.
			"mariadb", Line{Series: "11.4"}, Release{Version: "11.4.15", Files: []File{{URL: "https://example.com/m", SHA256: "2a", Size: 365 << 20}}},
			map[string][]string{databasesTable: {`"11.4.14", 359741460, "6fa1"`}, databasesAbout: {"downloadMB: 350"}},
			map[string][]string{databasesTable: {`"11.4.15", 382730240, "2a"`}, databasesAbout: {"downloadMB: 380"}},
		},
		{
			"percona-server", Line{Series: "8.4"}, Release{Version: "8.4.14-14", Files: []File{{URL: "https://example.com/p", SHA256: "3a", Size: 160 << 20}}},
			map[string][]string{databasesTable: {`"8.4.13-13", 168294873, "ba74"`}},
			map[string][]string{databasesTable: {`"8.4.14-14", 167772160, "3a"`}},
		},
		{
			"php", Line{Series: "8.4"}, Release{Version: "8.4.28", Files: two[:1]},
			map[string][]string{builderPHPTable: {"\tphpRelease(\"8.4.26\", \"tar.xz\", \"cc\", 30, \"bookworm\", false),\n"}},
			map[string][]string{builderPHPTable: {"\tphpRelease(\"8.4.26\", \"tar.xz\", \"cc\", 30, \"bookworm\", false),\n\tphpRelease(\"8.4.28\", \"tar.xz\", \"1a\", 100, \"bookworm\", false),\n"}},
		},
		{
			"node", Line{Series: "22"}, Release{Version: "22.24.0", Files: two},
			map[string][]string{webTable: {`"22.23.3"`}, builderMoreTable: {"\tnodeRelease(\"24.22.0\""}},
			map[string][]string{webTable: {`"22.24.0"`}, builderMoreTable: {
				"\tnodeRelease(\"22.24.0\", false,\n\t\t\"1a\", 100,\n\t\t\"1b\", 200,\n\t\t\"1c\", 300),\n\tnodeRelease(\"24.22.0\"",
			}},
		},
		{
			"bun", Line{Series: "1"}, Release{Version: "1.4.5", Files: two[:2]},
			map[string][]string{webTable: {
				`Patch: "1.4.3"`, `"1.4.3": {`,
				`url: "https://example.com/bun-v1.4.3/x64.zip", size: 10, sha256: "aa"`, `url: "https://example.com/bun-v1.4.3/aarch64.zip", size: 20, sha256: "bb"`,
			}},
			map[string][]string{webTable: {
				`Patch: "1.4.5"`, `"1.4.5": {`,
				`url: "https://example.com/new/a", size: 100, sha256: "1a"`, `url: "https://example.com/new/b", size: 200, sha256: "1b"`,
			}},
		},
		{
			"composer", Line{Series: "2.2"}, Release{Version: "2.2.34", Files: two[:1]},
			map[string][]string{webTable: {`Patch: "2.2.30"`, `"2.2.30": {url: "https://example.com/2.2.30/composer.phar", size: 40, sha256: "dd"`}},
			map[string][]string{webTable: {`Patch: "2.2.34"`, `"2.2.34": {url: "https://example.com/new/a", size: 100, sha256: "1a"`}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.product, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range fixture {
				writeTable(t, dir, name, text)
			}
			for i := range products {
				if products[i].id != tt.product {
					continue
				}
				for _, p := range products[i].pins {
					if err := p.write(dir, tt.line, tt.release); err != nil {
						t.Fatal(err)
					}
				}
			}
			for name, text := range fixture {
				want := text
				for i, was := range tt.was[name] {
					if strings.Count(text, was) != 1 {
						t.Fatalf("the test expects one %s in %s", was, name)
					}
					want = strings.Replace(want, was, tt.is[name][i], 1)
				}
				if got := readText(t, dir, name); got != want {
					t.Errorf("%s becomes\n%s\nnot\n%s", name, got, want)
				}
			}
		})
	}
}

// TestWriteRefuses has tables and releases that don't go together.
func TestWriteRefuses(t *testing.T) {
	php := builds{file: builderPHPTable, variable: "phpReleases", function: "phpRelease", ended: 5, files: []int{2}}
	mysql := database{function: "mysqlRelease", upstream: "mysql"}
	bun := runtime{lists: "bunLines", files: "pinnedArchives", name: "RuntimeBun", archs: bothArchitectures}
	file := []File{{URL: "https://example.com/a", SHA256: "1a", Size: 1}}
	for name, tt := range map[string]struct {
		pins    pins
		table   string
		text    string
		release Release
		series  string
	}{
		"a release older than the newest":   {php, builderPHPTable, builderPHPFixture, Release{Version: "8.4.24", Files: file}, "8.4"},
		"a line that isn't there":           {php, builderPHPTable, builderPHPFixture, Release{Version: "8.6.1", Files: file}, "8.6"},
		"a table without its list":          {php, builderPHPTable, "package builder\n", Release{Version: "8.4.28", Files: file}, "8.4"},
		"a function with fewer arguments":   {php, builderPHPTable, "package builder\n\nvar phpReleases = []Release{phpRelease(\"8.4.26\")}\n", Release{Version: "8.4.28", Files: file}, "8.4"},
		"a MySQL archive of another name":   {mysql, databasesTable, databasesFixture, Release{Version: "8.4.14", Files: append(file, file...)}, "8.4"},
		"a MySQL line that isn't there":     {mysql, databasesTable, databasesFixture, Release{Version: "9.7.1", Files: append(file, file...)}, "9.7"},
		"a release with a file too few":     {bun, webTable, webFixture, Release{Version: "1.4.5", Files: file}, "1"},
		"a release with a file too many":    {php, builderPHPTable, builderPHPFixture, Release{Version: "8.4.28", Files: append(file, file...)}, "8.4"},
		"a MySQL release for amd64 alone":   {mysql, databasesTable, databasesFixture, Release{Version: "8.4.14", Files: file}, "8.4"},
		"files of a release that has none":  {bun, webTable, strings.Replace(webFixture, `"1.4.3": {`, `"1.4.2": {`, 1), Release{Version: "1.4.5", Files: append(file, file...)}, "1"},
		"an archive that says nothing much": {bun, webTable, strings.Replace(webFixture, "size: 20, ", "", 1), Release{Version: "1.4.5", Files: append(file, file...)}, "1"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTable(t, dir, tt.table, tt.text)
			writeTable(t, dir, databasesAbout, databasesManifest)
			if err := tt.pins.write(dir, Line{Name: "the line", Series: tt.series}, tt.release); err == nil {
				t.Errorf("the table becomes\n%s", readText(t, dir, tt.table))
			} else if got := readText(t, dir, tt.table); got != tt.text {
				t.Errorf("it fails with %v and still changes the table to\n%s", err, got)
			}
		})
	}
}
