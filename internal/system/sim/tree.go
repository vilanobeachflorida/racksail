package sim

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

type bytesRandom struct {
	*bytes.Reader
}

func (bytesRandom) Close() error { return nil }

func (f simFiles) OpenRandom(ctx context.Context, p string) (system.RandomReader, error) {
	data, err := f.ReadFile(ctx, p, 0)
	if err != nil {
		return nil, err
	}
	return bytesRandom{bytes.NewReader(data)}, nil
}

// OpenTree opens a directory as a Tree. The way to the directory follows
// links, the directory itself included, as opening it does on a server, so
// a directory others can change is opened through Beneath. Inside the tree,
// like the tree on a server, no link is followed: a name that passes
// through one is refused.
func (f simFiles) OpenTree(ctx context.Context, dir string) (system.Tree, error) {
	return f.openTree(ctx, dir)
}

func (f simFiles) openTree(ctx context.Context, dir string) (*simTree, error) {
	dir, err := cleanAbs(dir)
	if err != nil {
		return nil, err
	}
	m := f.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	dir, err = m.follow(dir)
	if err != nil {
		return nil, err
	}
	n, ok := m.files[dir]
	if !ok {
		return nil, notFound(dir)
	}
	if !n.mode.IsDir() {
		return nil, invalid("%s is not a directory", dir)
	}
	return &simTree{m: m, dir: dir}, nil
}

// maxFollowed is how many links resolving one path follows, as Linux
// stops at 40.
const maxFollowed = 40

// follow resolves the links on the way to a clean absolute path and at its
// end, as the kernel does for a path opened without O_NOFOLLOW, and
// returns the path they lead to. The caller holds m.mu.
func (m *Machine) follow(p string) (string, error) {
	at, rest, followed := "/", strings.Split(strings.TrimPrefix(p, "/"), "/"), 0
	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			at = path.Dir(at)
			continue
		}
		next := path.Join(at, part)
		n, ok := m.files[next]
		if !ok || n.mode&fs.ModeSymlink == 0 {
			at = next
			continue
		}
		if followed++; followed > maxFollowed {
			return "", invalid("%s: too many levels of symbolic links", p)
		}
		if path.IsAbs(n.target) {
			at = "/"
		}
		rest = append(strings.Split(n.target, "/"), rest...)
	}
	return at, nil
}

var _ system.TreeTimes = (*simTree)(nil)

type simTree struct {
	m   *Machine
	dir string
	// as is the user the tree reads for, nil for root.
	as *reader
}

func (t *simTree) full(name string) (string, error) {
	name, err := system.TreeName(name)
	if err != nil {
		return "", err
	}
	return path.Join(t.dir, name), nil
}

func (t *simTree) rel(full string) string {
	if full == t.dir {
		return "."
	}
	if t.dir == "/" {
		return full[1:]
	}
	return full[len(t.dir)+1:]
}

// through refuses a name inside the tree that passes through a link and,
// for a tree reading for a user, one in a directory the user may not
// search. The caller holds m.mu.
func (t *simTree) through(full string) error {
	for dir := path.Dir(full); dir != t.dir && isUnder(dir, t.dir) && dir != "/"; dir = path.Dir(dir) {
		if n, ok := t.m.files[dir]; ok && n.mode&fs.ModeSymlink != 0 {
			return invalid("%s is a symbolic link, which isn't followed here", dir)
		}
	}
	return t.as.reaches(t.m, t.dir, full)
}

// resolve finds the node a name refers to, refusing links on the way and
// a link at the end. The caller holds m.mu.
func (t *simTree) resolve(full string) (string, *node, error) {
	if err := t.through(full); err != nil {
		return "", nil, err
	}
	n, ok := t.m.files[full]
	if !ok {
		return "", nil, notFound(full)
	}
	if n.mode&fs.ModeSymlink != 0 {
		return "", nil, invalid("%s is a symbolic link, which isn't followed here", full)
	}
	return full, n, nil
}

func (t *simTree) info(full string, n *node) system.FileInfo {
	info := t.m.info(t.rel(full), n)
	info.Taken = info.Size
	return info
}

func (t *simTree) Lstat(name string) (system.FileInfo, error) {
	full, err := t.full(name)
	if err != nil {
		return system.FileInfo{}, err
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.through(full); err != nil {
		return system.FileInfo{}, err
	}
	n, ok := m.files[full]
	if !ok {
		return system.FileInfo{}, notFound(full)
	}
	return t.info(full, n), nil
}

func (t *simTree) ReadDir(name string) ([]system.FileInfo, error) {
	full, err := t.full(name)
	if err != nil {
		return nil, err
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	dir, n, err := t.resolve(full)
	if err != nil {
		return nil, err
	}
	if !n.mode.IsDir() {
		return nil, invalid("%s is not a directory", full)
	}
	if err := t.as.allows(m, dir, system.AccessRead|system.AccessExecute); err != nil {
		return nil, err
	}
	var out []system.FileInfo
	for p, cn := range m.files {
		if p != dir && path.Dir(p) == dir {
			info := t.info(p, cn)
			info.Path = path.Join(t.rel(full), path.Base(p))
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (t *simTree) regular(name string) ([]byte, error) {
	full, err := t.full(name)
	if err != nil {
		return nil, err
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	_, n, err := t.resolve(full)
	if err != nil {
		return nil, err
	}
	if !n.mode.IsRegular() {
		return nil, invalid("%s isn't a regular file", full)
	}
	if err := t.as.allows(m, full, system.AccessRead); err != nil {
		return nil, err
	}
	return bytes.Clone(n.data), nil
}

func (t *simTree) Open(name string) (io.ReadCloser, error) {
	data, err := t.regular(name)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (t *simTree) OpenRandom(name string) (system.RandomReader, error) {
	data, err := t.regular(name)
	if err != nil {
		return nil, err
	}
	return bytesRandom{bytes.NewReader(data)}, nil
}

func (t *simTree) Mkdir(name string, perm fs.FileMode, owner system.Owner) error {
	full, err := t.full(name)
	if err != nil {
		return err
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.through(full); err != nil {
		return err
	}
	if err := m.record("files", "mkdir", full); err != nil {
		return err
	}
	return m.mkdir(full, perm, owner)
}

func (t *simTree) Create(name string, r io.Reader, perm fs.FileMode, owner system.Owner) (int64, error) {
	full, err := t.full(name)
	if err != nil {
		return 0, err
	}
	if full == t.dir {
		return 0, invalid("%s is the tree itself", full)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return int64(len(data)), err
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.through(full); err != nil {
		return 0, err
	}
	if err := m.record("files", "write", full); err != nil {
		return 0, err
	}
	if err := m.writeFile(full, data, perm, owner); err != nil {
		return 0, err
	}
	return int64(len(data)), nil
}

func (t *simTree) Symlink(target, name string, owner system.Owner) error {
	full, err := t.full(name)
	if err != nil {
		return err
	}
	if !system.LinkStaysInside(t.rel(full), target) {
		return fmt.Errorf("link %s to %q leaves the tree: %w", full, target, system.ErrInvalid)
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.through(full); err != nil {
		return err
	}
	if err := m.record("files", "symlink", full); err != nil {
		return err
	}
	if _, ok := m.files[full]; ok {
		return fmt.Errorf("%s: %w", full, system.ErrExists)
	}
	if err := m.parentDir(full); err != nil {
		return err
	}
	uid, gid, err := m.pathOwner(owner)
	if err != nil {
		return err
	}
	m.files[full] = &node{mode: fs.ModeSymlink | 0o777, uid: uid, gid: gid, target: target, modTime: m.now()}
	return nil
}

// SetModTime implements system.TreeTimes.
func (t *simTree) SetModTime(name string, mtime time.Time) error {
	full, err := t.full(name)
	if err != nil {
		return err
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.through(full); err != nil {
		return err
	}
	n, ok := m.files[full]
	if !ok {
		return notFound(full)
	}
	n.modTime = mtime.UTC()
	n.touched = m.now()
	m.changed()
	return nil
}

var _ system.TreeOwners = (*simTree)(nil)

// SetOwnerIDs implements system.TreeOwners: a name that passes through a
// link is refused, and a link is given the owners itself.
func (t *simTree) SetOwnerIDs(name string, uid, gid int) error {
	if uid < 0 || gid < 0 {
		return invalid("owner %d:%d", uid, gid)
	}
	full, err := t.full(name)
	if err != nil {
		return err
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.through(full); err != nil {
		return err
	}
	n, ok := m.files[full]
	if !ok {
		return notFound(full)
	}
	if n.mode.Type()&^(fs.ModeDir|fs.ModeSymlink) != 0 {
		return invalid("%s isn't a file, a directory or a link", full)
	}
	if err := m.record("files", "chown", full); err != nil {
		return err
	}
	if n.uid != uid || n.gid != gid {
		n.uid, n.gid = uid, gid
		if n.mode.IsRegular() {
			// As chown on Linux, a file's set-ID bits don't pass to new owners.
			n.mode &^= fs.ModeSetuid | fs.ModeSetgid
		}
	}
	n.touched = m.now()
	return nil
}

var _ system.TreeModes = (*simTree)(nil)

// SetMode implements system.TreeModes: a name that passes through a link is
// refused, as is what isn't a file or a directory.
func (t *simTree) SetMode(name string, perm fs.FileMode) error {
	full, err := t.full(name)
	if err != nil {
		return err
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.through(full); err != nil {
		return err
	}
	n, ok := m.files[full]
	if !ok {
		return notFound(full)
	}
	if n.mode.Type()&^fs.ModeDir != 0 {
		return invalid("%s isn't a file or a directory", full)
	}
	if err := m.record("files", "chmod", full); err != nil {
		return err
	}
	n.mode = n.mode.Type() | system.SettableMode(perm, n.mode.IsDir())
	n.touched = m.now()
	return nil
}

var _ system.TreeMoves = (*simTree)(nil)

// MoveFrom implements system.TreeMoves. As on Linux, a rename doesn't lead to
// another mount or subvolume.
func (t *simTree) MoveFrom(from system.Tree, name, to string, perm fs.FileMode, owner system.Owner) error {
	src, ok := from.(*simTree)
	if !ok || src.m != t.m {
		return invalid("%s comes from a tree of another kind", name)
	}
	was, err := src.full(name)
	if err != nil {
		return err
	}
	full, err := t.full(to)
	if err != nil {
		return err
	}
	if full == t.dir {
		return invalid("%s is the tree itself", full)
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	_, n, err := src.resolve(was)
	if err != nil {
		return err
	}
	if !n.mode.IsRegular() {
		return invalid("%s isn't a regular file", was)
	}
	if err := t.through(full); err != nil {
		return err
	}
	if err := m.record("files", "rename", was+" "+full); err != nil {
		return err
	}
	if err := m.parentDir(full); err != nil {
		return err
	}
	if err := m.writable(full); err != nil {
		return err
	}
	if there, ok := m.files[full]; ok && there.mode.IsDir() {
		return fmt.Errorf("%s is a directory: %w", full, system.ErrExists)
	}
	if !m.renames(was, full) || m.files[path.Dir(full)].noCOW && !n.noCOW {
		return fmt.Errorf("move %s: %w", full, system.ErrOtherFilesystem)
	}
	uid, gid, err := m.pathOwner(owner)
	if err != nil {
		return err
	}
	n.mode, n.uid, n.gid, n.touched = perm.Perm(), uid, gid, m.now()
	delete(m.files, was)
	m.files[full] = n
	return nil
}

// Flush implements system.TreeMoves.
func (t *simTree) Flush() error { return nil }

func (t *simTree) Remove(name string) error {
	full, err := t.full(name)
	if err != nil {
		return err
	}
	if full == t.dir {
		return invalid("refusing to remove the tree itself")
	}
	t.m.mu.Lock()
	err = t.through(full)
	t.m.mu.Unlock()
	if err != nil {
		return err
	}
	return simFiles{t.m}.Remove(context.Background(), full)
}

func (t *simTree) Close() error { return nil }
