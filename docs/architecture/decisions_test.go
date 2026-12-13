package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// decision returns the row of decisions.md for a decision, such as R4.
func decision(t *testing.T, id string) string {
	t.Helper()
	data, err := os.ReadFile("decisions.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "| "+id+" |") {
			return line
		}
	}
	t.Fatalf("decisions.md has no decision %s", id)
	return ""
}

// TestLicenseExceptionsAreDecisions keeps the license check from letting
// through anything decision R4 doesn't name: every dependency
// packaging/licenses/exceptions.yaml allows outside the allowlist is listed
// in R4 with its reason, as R4 says they all are.
func TestLicenseExceptionsAreDecisions(t *testing.T) {
	data, err := os.ReadFile("../../packaging/licenses/exceptions.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type entry struct {
		Module  string `yaml:"module"`
		Package string `yaml:"package"`
		License string `yaml:"license"`
		Allow   bool   `yaml:"allow"`
	}
	var ex struct {
		Go  []entry `yaml:"go"`
		Npm []entry `yaml:"npm"`
	}
	if err := yaml.Unmarshal(data, &ex); err != nil {
		t.Fatal(err)
	}
	r4 := decision(t, "R4")
	allowed := 0
	for _, e := range append(ex.Go, ex.Npm...) {
		if !e.Allow {
			continue
		}
		allowed++
		name := e.Module + e.Package
		if !strings.Contains(r4, "`"+name+"`") {
			t.Errorf("the license check allows %s under %s, which decision R4 doesn't list among its exceptions", name, e.License)
		}
		if !strings.Contains(r4, e.License) {
			t.Errorf("decision R4 doesn't say %s is %s", name, e.License)
		}
	}
	if allowed == 0 && strings.Contains(r4, "CC0") {
		t.Error("decision R4 lists exceptions the license check no longer needs")
	}
}

// pathConstants returns the string constants a package declares whose names
// end in Dir, by name: the directories it keeps things in. A value made of
// other constants of the package and literals joined with + is worked out.
func pathConstants(t *testing.T, dir string) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(repoRoot, dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	exprs := map[string]ast.Expr{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if gen, ok := d.(*ast.GenDecl); ok && gen.Tok == token.CONST {
				for _, s := range gen.Specs {
					spec := s.(*ast.ValueSpec)
					for i, name := range spec.Names {
						if i < len(spec.Values) {
							exprs[name.Name] = spec.Values[i]
						}
					}
				}
			}
		}
	}
	var value func(e ast.Expr) (string, bool)
	value = func(e ast.Expr) (string, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			if e.Kind == token.STRING {
				s, err := strconv.Unquote(e.Value)
				return s, err == nil
			}
		case *ast.Ident:
			if v, ok := exprs[e.Name]; ok {
				return value(v)
			}
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				x, okX := value(e.X)
				y, okY := value(e.Y)
				return x + y, okX && okY
			}
		case *ast.ParenExpr:
			return value(e.X)
		}
		return "", false
	}
	out := map[string]string{}
	for name, e := range exprs {
		if v, ok := value(e); ok && strings.HasSuffix(name, "Dir") {
			out[name] = v
		}
	}
	return out
}

// listedOrNear reports whether a path is one of those listed, or below or
// above one of them: a listed directory covers what is in it, and a file
// or directory listed in a directory says where that directory is. A name
// in angle brackets, such as <account>, stands for any.
func listedOrNear(p string, listed []string) bool {
	for _, l := range listed {
		if i := strings.Index(l, "/<"); i >= 0 {
			l = l[:i]
		}
		l = strings.TrimSuffix(l, "/")
		if p == l || strings.HasPrefix(p, l+"/") || strings.HasPrefix(l, p+"/") {
			return true
		}
	}
	return false
}

func TestListedOrNear(t *testing.T) {
	listed := []string{"/etc/racksail/racksail.toml", "/var/lib/racksail/", "/srv/racksail/accounts/<account>/"}
	for p, want := range map[string]bool{
		"/etc/racksail":               true,
		"/var/lib/racksail/state.db":  true,
		"/srv/racksail/accounts":      true,
		"/srv/racksail":               true,
		"/var/lib/racksail-db":        false,
		"/etc/racksail/certs":         false,
		"/srv/racksail/vms":           false,
		"/var/lib/racksail-agent/key": false,
	} {
		if got := listedOrNear(p, listed); got != want {
			t.Errorf("listedOrNear(%q) = %v, want %v", p, got, want)
		}
	}
}

// TestDecisionD1ListsRacksailsDirectories holds decision D1 to where the
// core puts things: every directory the installer makes on every server,
// every subvolume of Racksail's own on the system disk and every directory
// of Racksail's own the core keeps a constant for, the system layer's and
// the agent's, is in D1, or in a directory it lists. D1 once had no
// /var/lib/racksail-db, though the installer gives it a subvolume of its
// own, nor the certificates' and logs' directories every server is made
// with.
func TestDecisionD1ListsRacksailsDirectories(t *testing.T) {
	d1 := decision(t, "D1")
	var listed []string
	for _, m := range codeSpan.FindAllStringSubmatch(d1, -1) {
		if strings.HasPrefix(m[1], "/") {
			listed = append(listed, m[1])
		}
	}
	want := map[string]string{}
	steps, err := installer.ConvertSteps(&installer.Answers{Format: 1, Mode: installer.ModeConvert}, installer.InstalledBinary)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		for _, op := range s.Ops {
			if in, ok := op.Input.(agent.EnsureDirInput); ok {
				want[in.Path] = "the installer makes it on every server"
			}
		}
	}
	if len(want) == 0 {
		t.Fatal("the installer makes no directories")
	}
	for _, sv := range system.SystemSubvolumes {
		if strings.Contains(sv.Mount, "racksail") {
			want[sv.Mount] = "it's where the " + sv.Name + " subvolume is mounted"
		}
	}
	for _, pkg := range []string{"internal/system", "internal/agent"} {
		for name, dir := range pathConstants(t, pkg) {
			if strings.HasPrefix(dir, "/") && strings.Contains(dir, "racksail") {
				want[dir] = "it's " + path.Base(pkg) + "." + name
			}
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(want)) {
		if !listedOrNear(dir, listed) {
			t.Errorf("decision D1 doesn't list %s, and %s", dir, want[dir])
		}
	}
}
