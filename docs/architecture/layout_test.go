package architecture

import (
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// trackedFiles lists the files git tracks in the repository, by their paths
// from its root, so that what a build, an editor or another checkout leaves
// in it doesn't count. A copy of the sources without git skips the test.
func trackedFiles(t *testing.T) []string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git isn't installed")
	}
	cmd := exec.Command(git, "ls-files", "-z")
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("git can't list the repository's files: %v", err)
	}
	return slices.DeleteFunc(strings.Split(string(out), "\x00"), func(s string) bool { return s == "" })
}

// goPackages lists the directories of the tracked Go packages, as the go
// command finds them: a directory with a Go file that isn't a test, outside
// testdata and directories whose names start with a dot or an underscore.
func goPackages(files []string) []string {
	var out []string
	for _, f := range files {
		if !strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go") {
			continue
		}
		dir := path.Dir(f)
		ignored := false
		for _, part := range strings.Split(dir, "/") {
			ignored = ignored || part == "testdata" || strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_")
		}
		if !ignored && !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	slices.Sort(out)
	return out
}

// matchesName reports whether a directory is the one a document names,
// where <id> stands for any one name.
func matchesName(named, dir string) bool {
	ok, _ := path.Match(placeholder.ReplaceAllString(strings.TrimSuffix(named, "/"), "*"), dir)
	return ok
}

// layoutEntry is a line of the repository layout in conventions.md: the
// directories it names and what it says they hold.
type layoutEntry struct {
	dirs []string
	what string
}

// repositoryLayout reads the tree of conventions.md's repository layout,
// each directory by its path from the root of the repository.
func repositoryLayout(t *testing.T) []layoutEntry {
	t.Helper()
	_, section, ok := strings.Cut(readDoc(t, "conventions.md"), "\n## Repository layout\n")
	if !ok {
		t.Fatal("conventions.md has no Repository layout section")
	}
	_, tree, ok := strings.Cut(section, "```\n")
	if ok {
		tree, _, ok = strings.Cut(tree, "\n```")
	}
	if !ok {
		t.Fatal("conventions.md's repository layout has no tree")
	}
	type parent struct {
		indent int
		dir    string
	}
	var parents []parent
	var out []layoutEntry
	for _, line := range strings.Split(tree, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		names, what, _ := strings.Cut(strings.TrimSpace(line), "  ")
		for len(parents) > 0 && parents[len(parents)-1].indent >= indent {
			parents = parents[:len(parents)-1]
		}
		var e layoutEntry
		for _, name := range strings.Split(names, ",") {
			dir := strings.TrimSuffix(strings.TrimSpace(name), "/")
			if len(parents) > 0 {
				dir = parents[len(parents)-1].dir + "/" + dir
			}
			e.dirs = append(e.dirs, dir)
		}
		e.what = strings.TrimSpace(what)
		out = append(out, e)
		parents = append(parents, parent{indent, e.dirs[0]})
	}
	return out
}

// TestRepositoryLayoutListsEveryDirectory holds the repository layout in
// conventions.md to the repository: every directory it names is there, and
// it names every directory at the top of the repository and every package
// of internal/, where the core is. It once left out six of the core's
// packages and integrations/.
func TestRepositoryLayoutListsEveryDirectory(t *testing.T) {
	files := trackedFiles(t)
	layout := repositoryLayout(t)
	var listed []string
	for _, e := range layout {
		if e.what == "" {
			t.Errorf("conventions.md's repository layout doesn't say what %s holds", strings.Join(e.dirs, ", "))
		}
		listed = append(listed, e.dirs...)
	}
	exists := func(named string) bool {
		for _, f := range files {
			for dir := path.Dir(f); dir != "."; dir = path.Dir(dir) {
				if matchesName(named, dir) {
					return true
				}
			}
		}
		return false
	}
	for _, named := range listed {
		if !exists(named) {
			t.Errorf("conventions.md's repository layout names %s/, which the repository doesn't have", named)
		}
	}
	var want []string
	for _, f := range files {
		top, _, nested := strings.Cut(f, "/")
		if nested && !strings.HasPrefix(top, ".") && !slices.Contains(want, top) {
			want = append(want, top)
		}
	}
	for _, dir := range goPackages(files) {
		if rest, ok := strings.CutPrefix(dir, "internal/"); ok {
			if pkg := "internal/" + strings.Split(rest, "/")[0]; !slices.Contains(want, pkg) {
				want = append(want, pkg)
			}
		}
	}
	for _, dir := range want {
		found := false
		for _, named := range listed {
			found = found || matchesName(named, dir) || strings.HasPrefix(named, dir+"/")
		}
		if !found {
			t.Errorf("conventions.md's repository layout doesn't say what %s/ holds", dir)
		}
	}
}

func TestRepositoryLayoutTree(t *testing.T) {
	layout := repositoryLayout(t)
	want := map[string]string{
		"cmd/racksail":          "the single binary and its roles",
		"internal/system/linux": "real implementations (build tag linux)",
		"ui/src/modules/<id>":   "each module's screens, messages and registry entry",
		"sdk/python":            "add-on SDKs",
		"docs/site":             "the documentation website",
		"test":                  "end-to-end harness and fixtures",
	}
	for _, e := range layout {
		for _, dir := range e.dirs {
			if what, ok := want[dir]; ok {
				if e.what != what {
					t.Errorf("%s holds %q, want %q", dir, e.what, what)
				}
				delete(want, dir)
			}
		}
	}
	for dir := range want {
		t.Errorf("the layout has no %s", dir)
	}
}

// packageTable reads the names the first column of internals.md's table of
// packages gives.
func packageTable(t *testing.T) []string {
	t.Helper()
	_, section, ok := strings.Cut(readDoc(t, "internals.md"), "\n## Packages\n")
	if !ok {
		t.Fatal("internals.md has no Packages section")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	var out []string
	for _, row := range strings.Split(section, "\n") {
		cells := strings.Split(row, "|")
		if !strings.HasPrefix(row, "|") || len(cells) < 3 {
			continue
		}
		for _, m := range codeSpan.FindAllStringSubmatch(cells[1], -1) {
			out = append(out, m[1])
		}
	}
	if len(out) == 0 {
		t.Fatal("internals.md's table of packages has no rows")
	}
	return out
}

// TestPackageTableListsEveryPackage holds the table of packages in
// internals.md to the code: it has a row for every package of internal/,
// and every package it names is there. It once left out internal/hugepages
// and internal/lazyregexp, which keep idle servers to their memory
// targets, and two of the tests' helpers.
func TestPackageTableListsEveryPackage(t *testing.T) {
	packages := goPackages(trackedFiles(t))
	named := packageTable(t)
	for _, n := range named {
		found := false
		for _, dir := range packages {
			found = found || matchesName(n, dir)
		}
		if !found {
			t.Errorf("internals.md's table of packages names %s, which isn't a package", n)
		}
	}
	for _, dir := range packages {
		if strings.HasPrefix(dir, "internal/") && !slices.Contains(named, dir) {
			t.Errorf("internals.md's table of packages has no row for %s", dir)
		}
	}
}

var subvolumeName = regexp.MustCompile("`(@[a-z]*)`")

// TestStorageLayoutNamesEverySubvolume holds overview.md's storage layout to
// the subvolumes every server's system disk has: each by its name and where
// it's mounted, the root's as "root", and no other. It once left out where
// @db and @snapshots are mounted.
func TestStorageLayoutNamesEverySubvolume(t *testing.T) {
	const intro = "- Btrfs subvolumes on the system disk:"
	var line string
	for _, l := range strings.Split(readDoc(t, "overview.md"), "\n") {
		if strings.HasPrefix(l, intro) {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("overview.md has no line starting %q", intro)
	}
	var names []string
	for _, sv := range system.SystemSubvolumes {
		names = append(names, sv.Name)
		mount := "`" + sv.Mount + "`"
		if sv.Mount == "/" {
			mount = "root"
		}
		if !strings.Contains(line, "`"+sv.Name+"` ("+mount) {
			t.Errorf("overview.md doesn't say the %s subvolume is mounted at %s", sv.Name, sv.Mount)
		}
	}
	for _, m := range subvolumeName.FindAllStringSubmatch(line, -1) {
		if !slices.Contains(names, m[1]) {
			t.Errorf("overview.md names a %s subvolume, which the system disk doesn't have", m[1])
		}
	}
}

// servedProtocols are the protocols the repository layout may say a package
// serves, each with what the code of a package that serves it has: the
// media type of Server-Sent Events, or the WebSocket library.
var servedProtocols = map[string]*regexp.Regexp{
	"SSE":       regexp.MustCompile(`"text/event-stream`),
	"WebSocket": regexp.MustCompile(`"github\.com/gorilla/websocket"`),
}

// TestRepositoryLayoutNamesProtocolsTheCodeServes holds what the repository
// layout says a directory serves to its code: a directory it says serves
// Server-Sent Events or WebSockets has a Go file, other than a test, that
// does. It once said internal/api served WebSockets, which only modules'
// terminals and consoles do.
func TestRepositoryLayoutNamesProtocolsTheCodeServes(t *testing.T) {
	files := trackedFiles(t)
	named := 0
	for _, e := range repositoryLayout(t) {
		for protocol, mark := range servedProtocols {
			if !slices.Contains(strings.FieldsFunc(e.what, func(r rune) bool { return r == ' ' || r == ',' }), protocol) {
				continue
			}
			for _, dir := range e.dirs {
				named++
				served := false
				for _, f := range files {
					if path.Dir(f) == dir && strings.HasSuffix(f, ".go") && !strings.HasSuffix(f, "_test.go") {
						served = served || mark.MatchString(readDoc(t, path.Join(repoRoot, f)))
					}
				}
				if !served {
					t.Errorf("conventions.md's repository layout says %s/ serves %s, and none of its code does", dir, protocol)
				}
			}
		}
	}
	if named == 0 {
		t.Error("conventions.md's repository layout says no directory serves Server-Sent Events or WebSockets")
	}
}
