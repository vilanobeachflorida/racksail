package capabilitiestest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Files is a fake of files.access keeping every account's files in
// memory. An account's directory exists once something is written to it.
type Files struct {
	// Err, when set, is what every call answers.
	Err error
	// Now is when files change; time.Now when nil.
	Now func() time.Time

	mu       sync.Mutex
	accounts map[store.ID]map[string]*memFile
}

type memFile struct {
	data     []byte
	mode     fs.FileMode
	modified time.Time
	link     string
}

var _ capabilities.AccountFiles = (*Files)(nil)

// NewFiles returns a fake where no account has files yet.
func NewFiles() *Files { return &Files{accounts: map[store.ID]map[string]*memFile{}} }

func (f *Files) now() time.Time {
	if f.Now != nil {
		return f.Now().UTC()
	}
	return time.Now().UTC()
}

// tree returns an account's files, by path, with its directory as "".
func (f *Files) tree(account store.ID) map[string]*memFile {
	t := f.accounts[account]
	if t == nil {
		t = map[string]*memFile{"": {mode: fs.ModeDir | 0o750, modified: f.now()}}
		f.accounts[account] = t
	}
	return t
}

// Symlink adds a symbolic link, which every call refuses to follow.
func (f *Files) Symlink(account store.ID, name, target string) error {
	name, err := capabilities.CleanRelativePath(name)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tree(account)
	if err := f.parentDir(t, name); err != nil {
		return err
	}
	t[name] = &memFile{mode: fs.ModeSymlink | 0o777, link: target, modified: f.now()}
	return nil
}

// resolve cleans a path and refuses one that goes through a symbolic link.
func resolve(t map[string]*memFile, name string, op string) (string, error) {
	clean, err := capabilities.CleanRelativePath(name)
	if err != nil {
		return "", err
	}
	for dir := path.Dir(clean); clean != "" && dir != "."; dir = path.Dir(dir) {
		if file, ok := t[dir]; ok && file.mode&fs.ModeSymlink != 0 {
			return "", &fs.PathError{Op: op, Path: name, Err: capabilities.ErrLeavesDirectory}
		}
	}
	return clean, nil
}

func (f *Files) parentDir(t map[string]*memFile, name string) error {
	dir := path.Dir(name)
	if dir == "." {
		dir = ""
	}
	parent, ok := t[dir]
	switch {
	case !ok:
		return &fs.PathError{Op: "write", Path: name, Err: fs.ErrNotExist}
	case !parent.mode.IsDir():
		return &fs.PathError{Op: "write", Path: name, Err: errors.New("not a directory")}
	}
	return nil
}

func describe(name string, file *memFile) capabilities.AccountFile {
	return capabilities.AccountFile{
		Path: name, Dir: file.mode.IsDir(), Size: int64(len(file.data)), Mode: file.mode, Modified: file.modified,
		Link: file.link, Owner: "account", Group: "account",
	}
}

// Root implements capabilities.AccountFiles.
func (f *Files) Root(ctx context.Context, rd store.Reader, account store.ID) (string, error) {
	if f.Err != nil {
		return "", f.Err
	}
	return "/srv/racksail/accounts/" + string(account), nil
}

// Stat implements capabilities.AccountFiles.
func (f *Files) Stat(ctx context.Context, account store.ID, name string) (capabilities.AccountFile, error) {
	if f.Err != nil {
		return capabilities.AccountFile{}, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tree(account)
	clean, err := resolve(t, name, "stat")
	if err != nil {
		return capabilities.AccountFile{}, err
	}
	file, ok := t[clean]
	if !ok {
		return capabilities.AccountFile{}, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}
	return describe(clean, file), nil
}

// List implements capabilities.AccountFiles.
func (f *Files) List(ctx context.Context, account store.ID, dir string) ([]capabilities.AccountFile, error) {
	if f.Err != nil {
		return nil, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tree(account)
	clean, err := resolve(t, dir, "list")
	if err != nil {
		return nil, err
	}
	d, ok := t[clean]
	switch {
	case !ok:
		return nil, &fs.PathError{Op: "list", Path: dir, Err: fs.ErrNotExist}
	case d.mode&fs.ModeSymlink != 0:
		return nil, &fs.PathError{Op: "list", Path: dir, Err: capabilities.ErrLeavesDirectory}
	case !d.mode.IsDir():
		return nil, &fs.PathError{Op: "list", Path: dir, Err: errors.New("not a directory")}
	}
	var out []capabilities.AccountFile
	for name, file := range t {
		if name != "" && path.Dir(name) == orDot(clean) {
			out = append(out, describe(name, file))
		}
	}
	slices.SortFunc(out, func(a, b capabilities.AccountFile) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

func orDot(dir string) string {
	if dir == "" {
		return "."
	}
	return dir
}

// Walk implements capabilities.AccountFiles.
func (f *Files) Walk(ctx context.Context, account store.ID, dir string, fn func(capabilities.AccountFile) error) error {
	entries, err := f.List(ctx, account, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn(e)
		switch {
		case errors.Is(err, fs.SkipDir):
			continue
		case err != nil:
			return err
		case e.Dir:
			if err := f.Walk(ctx, account, e.Path, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// Open implements capabilities.AccountFiles.
func (f *Files) Open(ctx context.Context, account store.ID, name string) (io.ReadCloser, error) {
	if f.Err != nil {
		return nil, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tree(account)
	clean, err := resolve(t, name, "open")
	if err != nil {
		return nil, err
	}
	file, ok := t[clean]
	switch {
	case !ok:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	case file.mode&fs.ModeSymlink != 0:
		return nil, &fs.PathError{Op: "open", Path: name, Err: capabilities.ErrLeavesDirectory}
	case file.mode.IsDir():
		return nil, &fs.PathError{Op: "open", Path: name, Err: errors.New("is a directory")}
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(file.data))), nil
}

type memWriter struct {
	f       *Files
	account store.ID
	name    string
	mode    fs.FileMode
	buf     bytes.Buffer
	closed  bool
}

func (w *memWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fs.ErrClosed
	}
	return w.buf.Write(p)
}

// Close puts the file in place whole, as the real thing replaces it.
func (w *memWriter) Close() error {
	if w.closed {
		return fs.ErrClosed
	}
	w.closed = true
	w.f.mu.Lock()
	defer w.f.mu.Unlock()
	t := w.f.tree(w.account)
	if err := w.f.parentDir(t, w.name); err != nil {
		return err
	}
	if have, ok := t[w.name]; ok && (have.mode.IsDir() || have.mode&fs.ModeSymlink != 0) {
		return &fs.PathError{Op: "create", Path: w.name, Err: fs.ErrExist}
	}
	t[w.name] = &memFile{data: bytes.Clone(w.buf.Bytes()), mode: w.mode.Perm(), modified: w.f.now()}
	return nil
}

// Create implements capabilities.AccountFiles.
func (f *Files) Create(ctx context.Context, account store.ID, name string, mode fs.FileMode) (io.WriteCloser, error) {
	if f.Err != nil {
		return nil, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tree(account)
	clean, err := resolve(t, name, "create")
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, &fs.PathError{Op: "create", Path: name, Err: fs.ErrExist}
	}
	if err := f.parentDir(t, clean); err != nil {
		return nil, err
	}
	return &memWriter{f: f, account: account, name: clean, mode: mode}, nil
}

// MakeDir implements capabilities.AccountFiles.
func (f *Files) MakeDir(ctx context.Context, account store.ID, dir string, mode fs.FileMode) error {
	if f.Err != nil {
		return f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tree(account)
	clean, err := resolve(t, dir, "mkdir")
	if err != nil {
		return err
	}
	var built string
	for part := range strings.SplitSeq(clean, "/") {
		if part == "" {
			continue
		}
		built = path.Join(built, part)
		have, ok := t[built]
		switch {
		case !ok:
			t[built] = &memFile{mode: fs.ModeDir | mode.Perm(), modified: f.now()}
		case !have.mode.IsDir():
			return &fs.PathError{Op: "mkdir", Path: dir, Err: fs.ErrExist}
		}
	}
	return nil
}

// Move implements capabilities.AccountFiles.
func (f *Files) Move(ctx context.Context, account store.ID, from, to string) error {
	if f.Err != nil {
		return f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tree(account)
	src, err := resolve(t, from, "move")
	if err != nil {
		return err
	}
	dst, err := resolve(t, to, "move")
	if err != nil {
		return err
	}
	switch _, ok := t[src]; {
	case src == "" || dst == "":
		return &fs.PathError{Op: "move", Path: from, Err: fs.ErrPermission}
	case !ok:
		return &fs.PathError{Op: "move", Path: from, Err: fs.ErrNotExist}
	case dst == src || strings.HasPrefix(dst, src+"/"):
		return &fs.PathError{Op: "move", Path: to, Err: errors.New("can't move a directory into itself")}
	}
	if _, ok := t[dst]; ok {
		return &fs.PathError{Op: "move", Path: to, Err: fs.ErrExist}
	}
	if err := f.parentDir(t, dst); err != nil {
		return err
	}
	moved := map[string]*memFile{}
	for name, file := range t {
		if name == src || strings.HasPrefix(name, src+"/") {
			moved[dst+strings.TrimPrefix(name, src)] = file
			delete(t, name)
		}
	}
	for name, file := range moved {
		t[name] = file
	}
	return nil
}

// Remove implements capabilities.AccountFiles.
func (f *Files) Remove(ctx context.Context, account store.ID, name string) error {
	if f.Err != nil {
		return f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tree(account)
	clean, err := resolve(t, name, "remove")
	if err != nil {
		return err
	}
	if clean == "" {
		return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrPermission}
	}
	if _, ok := t[clean]; !ok {
		return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrNotExist}
	}
	for have := range t {
		if have == clean || strings.HasPrefix(have, clean+"/") {
			delete(t, have)
		}
	}
	return nil
}

// Chmod implements capabilities.AccountFiles.
func (f *Files) Chmod(ctx context.Context, account store.ID, name string, mode fs.FileMode) error {
	if f.Err != nil {
		return f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tree(account)
	clean, err := resolve(t, name, "chmod")
	if err != nil {
		return err
	}
	file, ok := t[clean]
	switch {
	case !ok:
		return &fs.PathError{Op: "chmod", Path: name, Err: fs.ErrNotExist}
	case file.mode&fs.ModeSymlink != 0:
		return &fs.PathError{Op: "chmod", Path: name, Err: capabilities.ErrLeavesDirectory}
	}
	file.mode = file.mode.Type() | mode.Perm()
	return nil
}
