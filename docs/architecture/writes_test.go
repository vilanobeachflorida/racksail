package architecture

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// writesOfItsOwn are the methods that write to the panel's database in a
// transaction of their own: those of the timeline, the change pipeline and
// the job queue.
var writesOfItsOwn = []string{"Publish", "Submit", "Enqueue"}

// isTx reports whether a parameter is a write transaction: a store.Tx, as
// the store package itself calls it too, or an *sql.Tx.
func isTx(t ast.Expr) bool {
	if star, ok := t.(*ast.StarExpr); ok {
		sel, ok := star.X.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Tx"
	}
	if sel, ok := t.(*ast.SelectorExpr); ok {
		return sel.Sel.Name == "Tx"
	}
	id, ok := t.(*ast.Ident)
	return ok && id.Name == "Tx"
}

func takes(fn *ast.FuncType, is func(ast.Expr) bool) bool {
	return slices.ContainsFunc(fn.Params.List, func(p *ast.Field) bool { return is(p.Type) })
}

func isContext(t ast.Expr) bool {
	sel, ok := t.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Context"
}

// declared is a function by its name and how many parameters it takes, which
// tells the methods of one name in a package apart well enough.
type declared struct {
	name   string
	params int
}

func declaredAs(fn *ast.FuncDecl) declared {
	return declared{fn.Name.Name, fn.Type.Params.NumFields()}
}

func calledAs(c *ast.CallExpr) declared { return declared{calledName(c), len(c.Args)} }

func calledName(c *ast.CallExpr) string {
	switch fun := c.Fun.(type) {
	case *ast.SelectorExpr:
		return fun.Sel.Name
	case *ast.Ident:
		return fun.Name
	}
	return ""
}

// writeCalls walks what runs as n does, and calls found for every call in
// it. Goroutines and what waits for the commit run later, so neither is
// walked.
func writeCalls(n ast.Node, found func(*ast.CallExpr)) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GoStmt:
			return false
		case *ast.CallExpr:
			if calledName(n) == "AfterCommit" {
				return false
			}
			found(n)
		}
		return true
	})
}

// writesInWrites lists where the files of a package write to the panel's
// database from inside a write, as file:line and what is called. The
// database has one connection for writing, so such a call waits for the
// write it is part of, for ever, and every later write waits with it.
//
// A write is a function literal that takes a transaction, or one handed to a
// function of the package that runs it in a write, such as a module's
// updateStatus. One that takes a context as well is told which to write
// with, and may.
func writesInWrites(fset *token.FileSet, files []*ast.File) []string {
	var funcs []*ast.FuncDecl
	imported := map[string]bool{}
	for _, f := range files {
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			name := filepath.Base(path)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			imported[name] = true
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				funcs = append(funcs, fn)
			}
		}
	}
	// writers are the package's functions that write, and helpers those
	// that run a function they are given in a write.
	writers, helpers := map[declared]bool{}, map[declared]bool{}
	writes := func(c *ast.CallExpr) bool {
		if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
			if slices.Contains(writesOfItsOwn, sel.Sel.Name) {
				return true
			}
			// What the transaction or another package has by the name of a
			// method here, such as math.Round, isn't this package's.
			if of, ok := sel.X.(*ast.Ident); ok && (of.Name == "tx" || imported[of.Name] && of.Obj == nil) {
				return false
			}
		}
		for _, a := range c.Args {
			if lit, ok := a.(*ast.FuncLit); ok && takes(lit.Type, isTx) {
				return true
			}
		}
		// A function the calling one made for itself hides the package's.
		if id, ok := c.Fun.(*ast.Ident); ok && id.Obj != nil && id.Obj.Kind != ast.Fun {
			return false
		}
		return writers[calledAs(c)]
	}
	// inWrite calls in for every function literal fn runs in a write.
	inWrite := func(n ast.Node, in func(lit *ast.FuncLit)) {
		ast.Inspect(n, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			for _, a := range c.Args {
				if lit, ok := a.(*ast.FuncLit); ok && (takes(lit.Type, isTx) || helpers[calledAs(c)]) {
					in(lit)
				}
			}
			return true
		})
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range funcs {
			given := map[string]bool{}
			for _, p := range fn.Type.Params.List {
				if ft, ok := p.Type.(*ast.FuncType); ok && !takes(ft, isContext) {
					for _, name := range p.Names {
						given[name.Name] = true
					}
				}
			}
			runs := func(e ast.Expr) bool {
				id, ok := e.(*ast.Ident)
				return ok && given[id.Name]
			}
			helper := false
			inWrite(fn.Body, func(lit *ast.FuncLit) {
				writeCalls(lit.Body, func(c *ast.CallExpr) { helper = helper || runs(c.Fun) })
			})
			writer := false
			writeCalls(fn.Body, func(c *ast.CallExpr) {
				writer = writer || writes(c)
				helper = helper || helpers[calledAs(c)] && slices.ContainsFunc(c.Args, runs)
			})
			as := declaredAs(fn)
			if helper && !helpers[as] {
				helpers[as], changed = true, true
			}
			if writer && !writers[as] {
				writers[as], changed = true, true
			}
		}
	}
	var out []string
	for _, fn := range funcs {
		inWrite(fn.Body, func(lit *ast.FuncLit) {
			if takes(lit.Type, isContext) {
				return
			}
			writeCalls(lit.Body, func(c *ast.CallExpr) {
				if writes(c) {
					pos := fset.Position(c.Pos())
					out = append(out, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(pos.Filename), pos.Line, calledName(c)))
				}
			})
		})
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestWritesInWrites(t *testing.T) {
	const src = `package p

import "math"

func (m *Module) setStatus(ctx context.Context, change func(*Status)) error {
	return m.store.Write(ctx, meta, func(tx store.Tx) error {
		var st Status
		change(&st)
		return tx.UpdateStatus(ctx, m.id, st)
	})
}

func (m *Module) setPhase(ctx context.Context, change func(*Status)) error { return m.setStatus(ctx, change) }

func publish(m *Module, e events.Event) { m.events.Publish(ctx, e) }

func (m *Module) Round(ctx context.Context) { m.setStatus(ctx, func(st *Status) { st.Used = math.Round(1.5) }) }

func (m *Module) atOnce(ctx context.Context) {
	m.setStatus(ctx, func(st *Status) { m.events.Publish(ctx, events.Event{}) })
	m.setPhase(ctx, func(st *Status) {
		publish(m, events.Event{})
	})
	m.db.Write(ctx, func(tx *sql.Tx) error {
		return m.setStatus(ctx, func(st *Status) {})
	})
}

func (m *Module) inTurn(ctx context.Context) {
	publish := func(m *Module, e events.Event) {}
	m.setStatus(ctx, func(st *Status) {
		publish(m, events.Event{})
		go m.events.Publish(ctx, events.Event{})
		m.db.AfterCommit(ctx, func() { m.events.Publish(ctx, events.Event{}) })
	})
	m.events.Publish(ctx, events.Event{})
	m.db.Atomic(ctx, func(ctx context.Context) error { return m.setStatus(ctx, func(st *Status) {}) })
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := writesInWrites(fset, []*ast.File{f})
	want := []string{"p.go:20: Publish", "p.go:22: publish", "p.go:25: setStatus"}
	if !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
}

// TestNothingWritesInsideAWrite holds the packages of the racksail binary to
// internals.md: what runs in a write neither publishes an event nor starts
// another write. The look for updates once published what it found while it
// wrote it down, which stopped every panel that found an update until it was
// started again, where it found the same update once more. Tests with the
// stores kept in memory, which each have a lock of their own, saw nothing.
func TestNothingWritesInsideAWrite(t *testing.T) {
	if doc := readDoc(t, "internals.md"); !strings.Contains(doc, "TestNothingWritesInsideAWrite") {
		t.Error("internals.md doesn't name this test beside what it holds the code to")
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
			f, err := parser.ParseFile(fset, path, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		for _, at := range writesInWrites(fset, files) {
			t.Errorf("%s writes to the database inside a write, which waits for itself for ever; do it once the write is done", at)
		}
	}
}
