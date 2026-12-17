package vendors

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The files with the modules' tables of releases.
const (
	databasesTable   = "modules/databases/releases.go"
	databasesAbout   = "modules/databases/manifest.yaml"
	webTable         = "modules/web/runtimes.go"
	builderPHPTable  = "modules/builder/data_php.go"
	builderMoreTable = "modules/builder/data_runtimes.go"
)

// table is one of those files, as a checkout has it. What is in a table is
// plain enough to be read without running the code: lists of calls and of
// literals, whose arguments are literals.
type table struct {
	path, name string
	text       []byte
	files      *token.FileSet
	file       *ast.File
}

func readTable(dir, name string) (*table, error) {
	t := &table{path: filepath.Join(dir, filepath.FromSlash(name)), name: name, files: token.NewFileSet()}
	var err error
	if t.text, err = os.ReadFile(t.path); err != nil {
		return nil, err
	}
	t.file, err = parser.ParseFile(t.files, name, t.text, parser.SkipObjectResolution)
	return t, err
}

// list returns what is in the list or map a variable of the table holds.
func (t *table) list(variable string) ([]ast.Expr, error) {
	for _, d := range t.file.Decls {
		group, ok := d.(*ast.GenDecl)
		if !ok || group.Tok != token.VAR {
			continue
		}
		for _, s := range group.Specs {
			v := s.(*ast.ValueSpec)
			for i, name := range v.Names {
				if name.Name != variable || i >= len(v.Values) {
					continue
				}
				if list, ok := v.Values[i].(*ast.CompositeLit); ok {
					return list.Elts, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("%s has no list called %s", t.name, variable)
}

// calls returns the calls of a function in a list, each with at least n
// arguments.
func (t *table) calls(variable, function string, n int) ([]*ast.CallExpr, error) {
	list, err := t.list(variable)
	if err != nil {
		return nil, err
	}
	var out []*ast.CallExpr
	for _, e := range list {
		call, ok := e.(*ast.CallExpr)
		if !ok || value(call.Fun) != function {
			continue
		}
		if len(call.Args) < n {
			return nil, fmt.Errorf("%s calls %s with %d arguments, not %d", t.name, function, len(call.Args), n)
		}
		out = append(out, call)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s has no %s in %s", t.name, function, variable)
	}
	return out, nil
}

// value is a literal's value, or a name, as text.
func value(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, _ := strconv.Unquote(e.Value)
			return s
		}
		return e.Value
	case *ast.Ident:
		return e.Name
	}
	return ""
}

// field returns what a map has at a key, or a struct in a field.
func field(elements []ast.Expr, key string) (*ast.KeyValueExpr, bool) {
	for _, e := range elements {
		if kv, ok := e.(*ast.KeyValueExpr); ok && value(kv.Key) == key {
			return kv, true
		}
	}
	return nil, false
}

// inside returns what is in the literal at a key of a map or in a field.
func inside(elements []ast.Expr, key string) ([]ast.Expr, bool) {
	kv, ok := field(elements, key)
	if !ok {
		return nil, false
	}
	list, ok := kv.Value.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	return list.Elts, true
}

// change is new text for a part of a table.
type change struct {
	from, to token.Pos
	text     string
}

func text(at ast.Expr, s string) change { return change{at.Pos(), at.End(), strconv.Quote(s)} }
func number(at ast.Expr, n int64) change {
	return change{at.Pos(), at.End(), strconv.FormatInt(n, 10)}
}

// with returns the text of a part of the table with changes made to it.
func (t *table) with(from, to token.Pos, changes ...change) string {
	at := func(p token.Pos) int { return t.files.Position(p).Offset }
	slices.SortFunc(changes, func(a, b change) int { return cmp.Compare(a.from, b.from) })
	var b strings.Builder
	last := at(from)
	for _, c := range changes {
		b.Write(t.text[last:at(c.from)])
		b.WriteString(c.text)
		last = at(c.to)
	}
	b.Write(t.text[last:at(to)])
	return b.String()
}

// write makes changes to the table.
func (t *table) write(changes ...change) error {
	out, err := format.Source([]byte(t.with(t.file.FileStart, t.file.FileEnd, changes...)))
	if err != nil {
		return fmt.Errorf("%s: %w", t.name, err)
	}
	return os.WriteFile(t.path, out, 0o644)
}

// enough makes sure a release has the files a table lists.
func (r Release) enough(n int) error {
	if len(r.Files) != n {
		return fmt.Errorf("release %s has %d files, and the table lists %d", r.Version, len(r.Files), n)
	}
	return nil
}

// database is where the databases module pins a vendor's releases: the
// function that makes the entry of a line's one release, and the vendor's
// entry in the module's manifest.
type database struct {
	function, upstream string
	// size is the argument that has the archive's size, with its checksum
	// after it. Without it the arguments after the version are the builds
	// for each architecture, each a name and a size.
	size int
}

func (d database) lines(dir string) ([]Line, error) {
	t, err := readTable(dir, databasesTable)
	if err != nil {
		return nil, err
	}
	calls, err := t.calls("releases", d.function, 4)
	if err != nil {
		return nil, err
	}
	var out []Line
	for _, c := range calls {
		out = append(out, Line{Series: value(c.Args[0]), Pinned: value(c.Args[1])})
	}
	return out, nil
}

// buildName is a build's name in the address of a MySQL archive.
var buildName = regexp.MustCompile(`-glibc[0-9.]+-([a-z0-9_-]+)\.tar\.xz$`)

func (d database) write(dir string, l Line, r Release) error {
	t, err := readTable(dir, databasesTable)
	if err != nil {
		return err
	}
	calls, err := t.calls("releases", d.function, 4)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(calls, func(c *ast.CallExpr) bool { return value(c.Args[0]) == l.Series })
	if i < 0 {
		return fmt.Errorf("%s has no %s", databasesTable, l.Name)
	}
	args := calls[i].Args
	archives := 1
	if d.size == 0 {
		archives = len(args) - 2
	}
	if err := r.enough(archives); err != nil {
		return err
	}
	changes := []change{text(args[1], r.Version)}
	if d.size > 0 {
		changes = append(changes, number(args[d.size], r.Files[0].Size), text(args[d.size+1], r.Files[0].SHA256))
	} else {
		for i, f := range r.Files {
			name := buildName.FindStringSubmatch(f.URL)
			build, ok := args[2+i].(*ast.CompositeLit)
			if !ok || len(build.Elts) != 2 || name == nil {
				return fmt.Errorf("%s doesn't say which build of %s there is, as %s", databasesTable, l.Name, f.URL)
			}
			changes = append(changes, text(build.Elts[0], name[1]), number(build.Elts[1], f.Size))
		}
	}
	if err := t.write(changes...); err != nil {
		return err
	}
	return d.describe(dir)
}

// downloadSize is where the manifest says how large a download is.
var downloadSize = regexp.MustCompile(`(?m)^    downloadMB: ([0-9]+)$`)

// describe keeps what the manifest says of the download's size true: it is
// the largest archive's, and at most a tenth more.
func (d database) describe(dir string) error {
	t, err := readTable(dir, databasesTable)
	if err != nil {
		return err
	}
	calls, err := t.calls("releases", d.function, 4)
	if err != nil {
		return err
	}
	var largest int64
	add := func(e ast.Expr) {
		n, _ := strconv.ParseInt(value(e), 10, 64)
		largest = max(largest, n)
	}
	for _, c := range calls {
		if d.size > 0 {
			add(c.Args[d.size])
			continue
		}
		for _, a := range c.Args[2:] {
			if build, ok := a.(*ast.CompositeLit); ok && len(build.Elts) == 2 {
				add(build.Elts[1])
			}
		}
	}
	file := filepath.Join(dir, filepath.FromSlash(databasesAbout))
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	_, rest, _ := strings.Cut(string(data), "\n  - id: "+d.upstream+"\n")
	entry, _, _ := strings.Cut(rest, "\n  - id: ")
	at := downloadSize.FindStringSubmatchIndex(entry)
	if at == nil || largest == 0 {
		return fmt.Errorf("%s doesn't say how large the download of %s is", databasesAbout, d.upstream)
	}
	said, _ := strconv.ParseInt(entry[at[2]:at[3]], 10, 64)
	if said<<20 >= largest && said<<20 <= largest+largest/10 {
		return nil
	}
	// A little more than it is now, so that not every release changes it.
	says := strconv.FormatInt((largest>>20)*104/100/5*5+5, 10)
	start := len(data) - len(rest)
	return os.WriteFile(file, slices.Concat(data[:start+at[2]], []byte(says), data[start+at[3]:]), 0o644)
}

// builds is where the builder pins a runtime's releases: a list of calls of
// one function, to which releases are only ever added. The version is the
// first argument.
type builds struct {
	file, variable, function string
	// ended is the argument that says the release's line has reached its
	// end of life, and files those with each file's checksum, its size
	// after it.
	ended int
	files []int
	// major is a runtime whose lines are its major versions.
	major bool
}

func (b builds) series(version string) string {
	parts := strings.SplitN(version, ".", 3)
	if b.major || len(parts) < 2 {
		return parts[0]
	}
	return parts[0] + "." + parts[1]
}

// newest returns the newest release of each line, in the list's order.
func (b builds) newest(dir string) (*table, []*ast.CallExpr, error) {
	t, err := readTable(dir, b.file)
	if err != nil {
		return nil, nil, err
	}
	calls, err := t.calls(b.variable, b.function, max(b.ended, slices.Max(b.files)+1)+1)
	if err != nil {
		return nil, nil, err
	}
	var out []*ast.CallExpr
	for _, c := range calls {
		version := value(c.Args[0])
		i := slices.IndexFunc(out, func(o *ast.CallExpr) bool { return b.series(value(o.Args[0])) == b.series(version) })
		switch {
		case i < 0:
			out = append(out, c)
		case Compare(version, value(out[i].Args[0])) > 0:
			out[i] = c
		}
	}
	return t, out, nil
}

func (b builds) lines(dir string) ([]Line, error) {
	_, calls, err := b.newest(dir)
	if err != nil {
		return nil, err
	}
	var out []Line
	for _, c := range calls {
		version := value(c.Args[0])
		out = append(out, Line{Series: b.series(version), Pinned: version, Ended: value(c.Args[b.ended]) == "true"})
	}
	return out, nil
}

// write adds a release after the newest one of its line, which it takes
// after in everything but its version and files.
func (b builds) write(dir string, l Line, r Release) error {
	t, calls, err := b.newest(dir)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(calls, func(c *ast.CallExpr) bool { return b.series(value(c.Args[0])) == l.Series })
	if i < 0 {
		return fmt.Errorf("%s has no %s", b.file, l.Name)
	}
	if err := r.enough(len(b.files)); err != nil {
		return err
	}
	call := calls[i]
	if Compare(r.Version, value(call.Args[0])) <= 0 {
		return fmt.Errorf("%s has %s %s already", b.file, l.Name, value(call.Args[0]))
	}
	changes := []change{text(call.Args[0], r.Version)}
	for i, arg := range b.files {
		changes = append(changes, text(call.Args[arg], r.Files[i].SHA256), number(call.Args[arg+1], r.Files[i].Size))
	}
	return t.write(change{call.End(), call.End(), ",\n" + t.with(call.Pos(), call.End(), changes...)})
}

// runtime is where the web module pins a runtime's or a tool's releases:
// the list with its lines, of which each has one, and the map with their
// files, by the runtime's name and the version.
type runtime struct {
	lists, files, name string
	// archs are the architectures there is a file for, in the order the
	// vendor's files come, or none when one file is for all.
	archs []string
}

func (w runtime) lines(dir string) ([]Line, error) {
	t, err := readTable(dir, webTable)
	if err != nil {
		return nil, err
	}
	list, err := t.list(w.lists)
	if err != nil {
		return nil, err
	}
	var out []Line
	for _, e := range list {
		line, ok := e.(*ast.CompositeLit)
		if !ok {
			return nil, fmt.Errorf("%s has something else than lines in %s", webTable, w.lists)
		}
		version, ok1 := field(line.Elts, "Version")
		patch, ok2 := field(line.Elts, "Patch")
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("%s has a line without a release in %s", webTable, w.lists)
		}
		out = append(out, Line{Series: value(version.Value), Pinned: value(patch.Value)})
	}
	return out, nil
}

func (w runtime) write(dir string, l Line, r Release) error {
	t, err := readTable(dir, webTable)
	if err != nil {
		return err
	}
	list, err := t.list(w.lists)
	if err != nil {
		return err
	}
	var changes []change
	old := ""
	for _, e := range list {
		line, ok := e.(*ast.CompositeLit)
		if !ok {
			continue
		}
		version, _ := field(line.Elts, "Version")
		if patch, ok := field(line.Elts, "Patch"); ok && version != nil && value(version.Value) == l.Series {
			old = value(patch.Value)
			changes = append(changes, text(patch.Value, r.Version))
		}
	}
	if old == "" {
		return fmt.Errorf("%s has no %s", webTable, l.Name)
	}
	if w.files == "" {
		return t.write(changes...)
	}
	all, err := t.list(w.files)
	if err != nil {
		return err
	}
	releases, _ := inside(all, w.name)
	release, ok := field(releases, old)
	if !ok {
		return fmt.Errorf("%s has no files of %s %s", webTable, l.Name, old)
	}
	changes = append(changes, text(release.Key, r.Version))
	files := make([][]ast.Expr, 1)
	files[0], _ = inside(releases, old)
	if len(w.archs) > 0 {
		archs := files[0]
		files = nil
		for _, arch := range w.archs {
			file, _ := inside(archs, arch)
			files = append(files, file)
		}
	}
	if err := r.enough(len(files)); err != nil {
		return err
	}
	for i, file := range files {
		url, ok1 := field(file, "url")
		sum, ok2 := field(file, "sha256")
		size, ok3 := field(file, "size")
		if !ok1 || !ok2 || !ok3 {
			return fmt.Errorf("%s doesn't say what the files of %s %s are", webTable, l.Name, old)
		}
		changes = append(changes, text(url.Value, r.Files[i].URL), text(sum.Value, r.Files[i].SHA256), number(size.Value, r.Files[i].Size))
	}
	return t.write(changes...)
}
