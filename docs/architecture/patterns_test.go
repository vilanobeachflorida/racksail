package architecture

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// eagerCompile lists the functions of the regexp package that compile a
// pattern as they're called.
var eagerCompile = []string{"Compile", "CompilePOSIX", "MustCompile", "MustCompilePOSIX"}

// compilesIn reports the calls in n that compile a regular expression when
// n runs: those of regexp, by the names files imports it as, and those of
// the package's own functions in helpers, which do. A function literal
// runs later, if ever, so what it calls isn't counted.
func compilesIn(n ast.Node, regexpAs map[string]bool, helpers map[string]bool) []*ast.CallExpr {
	var out []*ast.CallExpr
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			switch fun := n.Fun.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := fun.X.(*ast.Ident); ok && regexpAs[pkg.Name] && slices.Contains(eagerCompile, fun.Sel.Name) {
					out = append(out, n)
				}
			case *ast.Ident:
				if helpers[fun.Name] {
					out = append(out, n)
				}
			}
		}
		return true
	})
	return out
}

// compiledAtStart lists where the files of a package compile a regular
// expression as the package is set up, as file:line and what is called:
// in the value of a package-level variable or in an init function,
// directly or through a function of the package that does.
func compiledAtStart(fset *token.FileSet, files []*ast.File) []string {
	imports := map[*ast.File]map[string]bool{}
	for _, f := range files {
		as := map[string]bool{}
		for _, imp := range f.Imports {
			if path, _ := strconv.Unquote(imp.Path.Value); path == "regexp" {
				name := "regexp"
				if imp.Name != nil {
					name = imp.Name.Name
				}
				as[name] = true
			}
		}
		imports[f] = as
	}
	helpers := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil && len(compilesIn(fn.Body, imports[f], nil)) > 0 {
				helpers[fn.Name.Name] = true
			}
		}
	}
	var out []string
	report := func(calls []*ast.CallExpr) {
		for _, c := range calls {
			pos := fset.Position(c.Pos())
			var called strings.Builder
			if err := printer.Fprint(&called, fset, c.Fun); err != nil {
				called.WriteString("a call")
			}
			out = append(out, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(pos.Filename), pos.Line, called.String()))
		}
	}
	for _, f := range files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, s := range d.Specs {
					for _, v := range s.(*ast.ValueSpec).Values {
						report(compilesIn(v, imports[f], helpers))
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.Name == "init" && d.Body != nil {
					report(compilesIn(d.Body, imports[f], helpers))
				}
			}
		}
	}
	return out
}

func TestCompiledAtStart(t *testing.T) {
	const src = `package p

import (
	"regexp"
	re "regexp"
	"sync"
)

var eager = regexp.MustCompile("^a$")

var (
	renamed = re.Compile
	inMap   = map[string]*regexp.Regexp{"b": re.MustCompilePOSIX("^b$")}
	helped  = pattern("^c$")
	quoted  = regexp.QuoteMeta("d.e")
	later   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile("^f$") })
)

func pattern(expr string) *regexp.Regexp { return regexp.MustCompile(expr) }

func init() {
	_ = regexp.MustCompile("^g$")
	go func() { _ = regexp.MustCompile("^h$") }()
}

func used() bool { return regexp.MustCompile("^i$").MatchString("i") }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	got := compiledAtStart(fset, []*ast.File{f})
	want := []string{"p.go:9: regexp.MustCompile", "p.go:13: re.MustCompilePOSIX", "p.go:14: pattern", "p.go:22: regexp.MustCompile"}
	if !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
}

// linkedPackages lists the directories and Go files of the packages of this
// module the racksail binary links, on every platform it's built for, as
// the go command chooses them.
func linkedPackages(t *testing.T) map[string][]string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go isn't on the PATH")
	}
	out := map[string][]string{}
	for _, platform := range [][2]string{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"}} {
		cmd := exec.Command(gobin, "list", "-deps", "-f", `{{if .Module}}{{if .Module.Main}}{{.Dir}}{{range .GoFiles}}{{"\t"}}{{.}}{{end}}{{"\n"}}{{end}}{{end}}`, "./cmd/racksail")
		cmd.Dir = repoRoot
		cmd.Env = append(os.Environ(), "GOOS="+platform[0], "GOARCH="+platform[1], "CGO_ENABLED=0")
		list, err := cmd.Output()
		if err != nil {
			var stderr []byte
			if exit, ok := err.(*exec.ExitError); ok {
				stderr = exit.Stderr
			}
			t.Fatalf("go list for %s/%s: %v\n%s", platform[0], platform[1], err, stderr)
		}
		for line := range strings.SplitSeq(strings.TrimSpace(string(list)), "\n") {
			dir, files, _ := strings.Cut(line, "\t")
			for _, f := range strings.Split(files, "\t") {
				if f != "" && !slices.Contains(out[dir], f) {
					out[dir] = append(out[dir], f)
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("go list found no package of the module in the racksail binary")
	}
	return out
}

// TestPatternsAreCompiledWhenFirstUsed holds the packages of the racksail
// binary to internals.md: none compiles a regular expression as it's set
// up. Every process the binary starts sets up every package it links, so
// such a pattern would be compiled, and kept, by the agent, the panel and
// the console alike, though most are for one module or one command;
// declared with lazyregexp.New, a pattern is compiled the first time it's
// used. The security module's refusals reached the binary with two
// compiled at start after every other package had moved to lazyregexp.
func TestPatternsAreCompiledWhenFirstUsed(t *testing.T) {
	if doc := readDoc(t, "internals.md"); !strings.Contains(doc, "TestPatternsAreCompiledWhenFirstUsed") || !strings.Contains(doc, "lazyregexp.New") {
		t.Error("internals.md doesn't say packages declare their patterns with lazyregexp.New, which this test holds them to")
	}
	packages := linkedPackages(t)
	dirs := make([]string, 0, len(packages))
	for dir := range packages {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		fset := token.NewFileSet()
		var files []*ast.File
		for _, name := range packages[dir] {
			path := filepath.Join(dir, name)
			if rel, err := filepath.Rel(root, path); err == nil {
				path = rel
			}
			src, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		for _, at := range compiledAtStart(fset, files) {
			t.Errorf("%s compiles a regular expression in every process the racksail binary starts; declare it with lazyregexp.New, which compiles it the first time it's used", at)
		}
	}
}
