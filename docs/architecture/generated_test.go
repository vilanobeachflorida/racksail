package architecture

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const repoRoot = "../.."

var (
	codeSpan    = regexp.MustCompile("`([^`]+)`")
	placeholder = regexp.MustCompile(`<[a-z]+>`)
)

// generatedFiles lists, for each path the first column of the table of
// generated files in internals.md names, the files it stands for: every
// file under a path that ends in a slash, those a pattern matches, where
// <id> stands for any name, or the file itself. Spans with spaces, such as
// an API path, aren't paths.
func generatedFiles(t *testing.T) map[string][]string {
	t.Helper()
	data, err := os.ReadFile("internals.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(data), "\n## Generated files\n")
	if !ok {
		t.Fatal("internals.md has no Generated files section")
	}
	table, _, _ = strings.Cut(strings.TrimLeft(table, "\n"), "\n\n")
	rows := strings.Split(table, "\n")
	if len(rows) < 3 {
		t.Fatalf("the table of generated files has no rows: %q", table)
	}
	out := map[string][]string{}
	for _, row := range rows[2:] {
		cells := strings.Split(row, "|")
		if len(cells) < 2 {
			t.Fatalf("not a row of the table: %q", row)
		}
		for _, m := range codeSpan.FindAllStringSubmatch(cells[1], -1) {
			name := m[1]
			if strings.Contains(name, " ") {
				continue
			}
			out[name] = filesOf(t, name)
		}
	}
	return out
}

func filesOf(t *testing.T, name string) []string {
	t.Helper()
	if dir, ok := strings.CutSuffix(name, "/"); ok {
		var files []string
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// What the system or an editor leaves, such as .DS_Store, isn't
			// the generator's.
			if strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				rel, err := filepath.Rel(repoRoot, p)
				if err != nil {
					return err
				}
				files = append(files, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	matches, err := filepath.Glob(filepath.Join(repoRoot, filepath.FromSlash(placeholder.ReplaceAllString(name, "*"))))
	if err != nil {
		t.Fatal(err)
	}
	files := make([]string, 0, len(matches))
	for _, m := range matches {
		rel, err := filepath.Rel(repoRoot, m)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, filepath.ToSlash(rel))
	}
	return files
}

// attribute is a line of .gitattributes that sets or unsets
// linguist-generated for the files its pattern matches.
type attribute struct {
	pattern   string
	generated bool
}

func generatedAttributes(t *testing.T) []attribute {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, ".gitattributes"))
	if err != nil {
		t.Fatal(err)
	}
	var out []attribute
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		for _, attr := range fields[1:] {
			switch attr {
			case "linguist-generated", "linguist-generated=true":
				out = append(out, attribute{fields[0], true})
			case "-linguist-generated", "!linguist-generated", "linguist-generated=false":
				out = append(out, attribute{fields[0], false})
			}
		}
	}
	return out
}

// markedGenerated reports whether .gitattributes marks a file generated:
// the last line whose pattern matches it decides, as in git.
func markedGenerated(attrs []attribute, file string) bool {
	generated := false
	for _, a := range attrs {
		if attributeMatches(a.pattern, file) {
			generated = a.generated
		}
	}
	return generated
}

// attributeMatches matches a file as git matches a .gitattributes pattern:
// one without a slash by the file's name at any depth, others by the path
// from the root, where ** stands for any number of directories.
func attributeMatches(pattern, file string) bool {
	if !strings.Contains(pattern, "/") {
		ok, _ := path.Match(pattern, path.Base(file))
		return ok
	}
	return segmentsMatch(strings.Split(strings.TrimPrefix(pattern, "/"), "/"), strings.Split(file, "/"))
}

func segmentsMatch(pattern, name []string) bool {
	if len(pattern) == 0 {
		return len(name) == 0
	}
	if pattern[0] == "**" {
		for i := range len(name) + 1 {
			if segmentsMatch(pattern[1:], name[i:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	ok, _ := path.Match(pattern[0], name[0])
	return ok && segmentsMatch(pattern[1:], name[1:])
}

// makeGenerated is the Makefile's GENERATED list: paths, directories and
// patterns that make gen-check compares after regenerating.
func makeGenerated(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(data), "\nGENERATED :=")
	if !ok {
		t.Fatal("the Makefile has no GENERATED list")
	}
	var list strings.Builder
	for _, line := range strings.Split(rest, "\n") {
		more := strings.HasSuffix(line, "\\")
		list.WriteString(strings.TrimSuffix(line, "\\") + " ")
		if !more {
			break
		}
	}
	var out []string
	for _, f := range strings.Fields(list.String()) {
		out = append(out, strings.Trim(f, "'\""))
	}
	return out
}

// TestGeneratedFilesAreMarked holds .gitattributes and the Makefile to the
// table of generated files in internals.md. GitHub folds away in pull
// requests, and leaves out of the languages it counts, only what
// .gitattributes marks linguist-generated, so a generated file it misses
// shows as source to review; and make gen-check only notices a file that
// drifted if GENERATED covers it.
func TestGeneratedFilesAreMarked(t *testing.T) {
	attrs := generatedAttributes(t)
	listed := makeGenerated(t)
	for name, files := range generatedFiles(t) {
		if len(files) == 0 {
			t.Errorf("the table of generated files names %s, which matches no file", name)
		}
		for _, file := range files {
			if !markedGenerated(attrs, file) {
				t.Errorf("%s (%s in the table of generated files) isn't marked linguist-generated in .gitattributes", file, name)
			}
			covered := false
			for _, l := range listed {
				ok, _ := path.Match(l, file)
				covered = covered || ok || file == l || strings.HasPrefix(file, l+"/")
			}
			if !covered {
				t.Errorf("%s (%s in the table of generated files) isn't in the Makefile's GENERATED list", file, name)
			}
		}
	}
}

func TestAttributePatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern, file string
		want          bool
	}{
		{"*.png", "brand/logo/racksail-mark.png", true},
		{"*.png", "brand/logo/racksail-mark.svg", false},
		{"spec/kinds.json", "spec/kinds.json", true},
		{"spec/kinds.json", "other/spec/kinds.json", false},
		{"/spec/kinds.json", "spec/kinds.json", true},
		{"catalog/themes/*/theme.yaml", "catalog/themes/compact/theme.yaml", true},
		{"catalog/themes/*/theme.yaml", "catalog/themes/compact/recipe.yaml", false},
		{"brand/logo/**", "brand/logo/racksail-mark.svg", true},
		{"brand/logo/**", "brand/logo/old/racksail-mark.svg", true},
		{"brand/logo/**", "brand/icons/favicon.svg", false},
		{"**/favicon.svg", "docs/site/public/favicon.svg", true},
		{"ui/public/app-icon-*.png", "ui/public/app-icon-192.png", true},
		{"ui/public/app-icon-*.png", "ui/public/manifest.webmanifest", false},
	} {
		if got := attributeMatches(tc.pattern, tc.file); got != tc.want {
			t.Errorf("%s matching %s: %v, want %v", tc.pattern, tc.file, got, tc.want)
		}
	}
	attrs := []attribute{{"brand/**", true}, {"brand/README.md", false}}
	if !markedGenerated(attrs, "brand/logo/racksail-mark.svg") || markedGenerated(attrs, "brand/README.md") {
		t.Error("a later line doesn't decide")
	}
}
