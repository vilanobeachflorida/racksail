package linux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// randomFile adapts an open file to system.RandomReader.
type randomFile struct {
	*os.File
	size int64
}

func (r randomFile) Size() int64 { return r.size }

func (f *files) OpenRandom(ctx context.Context, p string) (system.RandomReader, error) {
	if err := checkPath(p); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(f.h.path(p), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, mapErr("open", p, err)
	}
	return regularRandom(file, p)
}

func regularRandom(file *os.File, name string) (system.RandomReader, error) {
	fi, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, mapErr("open", name, err)
	}
	if !fi.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("%s isn't a regular file: %w", name, system.ErrInvalid)
	}
	return randomFile{File: file, size: fi.Size()}, nil
}

// OpenTree opens dir as a tree. dir itself is resolved as usual; names in
// the tree are resolved one directory at a time without following any
// symbolic link, so neither a name nor a link, even one swapped in while
// the tree is in use, leads out of it or anywhere else.
func (f *files) OpenTree(ctx context.Context, dir string) (system.Tree, error) {
	if err := checkPath(dir); err != nil {
		return nil, err
	}
	fd, err := unix.Open(f.h.path(dir), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, mapErr("open", dir, err)
	}
	return newTree(f.h, &fdDir{h: f.h, fd: fd, path: dir}), nil
}

func newTree(h *host, d *fdDir) *tree {
	return &tree{h: h, d: d, owners: map[system.Owner][2]int{}}
}

var _ system.TreeTimes = (*tree)(nil)

type tree struct {
	h *host
	d *fdDir

	mu     sync.Mutex
	owners map[system.Owner][2]int
	db     *accountDB
	// flushed says that Flush wrote out what is in the tree.
	flushed bool
}

// ids resolves an owner once per tree; extracting an archive would
// otherwise read the account files for every entry.
func (t *tree) ids(o system.Owner) (int, int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ids, ok := t.owners[o]; ok {
		return ids[0], ids[1], nil
	}
	uid, gid, err := t.h.lookupIDs(o)
	if err != nil {
		return 0, 0, err
	}
	t.owners[o] = [2]int{uid, gid}
	return uid, gid, nil
}

func (t *tree) accounts() *accountDB {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.db == nil {
		db, err := t.h.accounts()
		if err != nil {
			db = &accountDB{}
		}
		t.db = db
	}
	return t.db
}

// at opens the directory holding name and returns it with name's last
// part.
func (t *tree) at(name string) (*fdDir, string, error) {
	parts, err := nameParts(name)
	if err != nil {
		return nil, "", err
	}
	if len(parts) == 0 {
		return nil, "", fmt.Errorf("%s is the tree itself: %w", t.d.path, system.ErrInvalid)
	}
	return t.d.parent(parts)
}

func (t *tree) Lstat(name string) (system.FileInfo, error) {
	parts, err := nameParts(name)
	if err != nil {
		return system.FileInfo{}, err
	}
	if len(parts) == 0 {
		return t.d.self(".", t.accounts())
	}
	dir, last, err := t.d.parent(parts)
	if err != nil {
		return system.FileInfo{}, err
	}
	defer dir.close()
	return dir.lstat(last, strings.Join(parts, "/"), t.accounts())
}

func (t *tree) ReadDir(name string) ([]system.FileInfo, error) {
	parts, err := nameParts(name)
	if err != nil {
		return nil, err
	}
	dir, err := t.d.dir(parts)
	if err != nil {
		return nil, err
	}
	defer dir.close()
	return dir.list(strings.Join(parts, "/"), t.accounts())
}

func (t *tree) openRegular(name string) (*os.File, error) {
	dir, last, err := t.at(name)
	if err != nil {
		return nil, err
	}
	defer dir.close()
	return dir.openRegular(last)
}

func (t *tree) Open(name string) (io.ReadCloser, error) { return t.openRegular(name) }

func (t *tree) OpenRandom(name string) (system.RandomReader, error) {
	file, err := t.openRegular(name)
	if err != nil {
		return nil, err
	}
	return regularRandom(file, t.d.full(name))
}

func (t *tree) Mkdir(name string, perm fs.FileMode, owner system.Owner) error {
	uid, gid, err := t.ids(owner)
	if err != nil {
		return err
	}
	dir, last, err := t.at(name)
	if err != nil {
		return err
	}
	defer dir.close()
	return dir.mkdir(last, perm, uid, gid)
}

func (t *tree) Create(name string, r io.Reader, perm fs.FileMode, owner system.Owner) (int64, error) {
	uid, gid, err := t.ids(owner)
	if err != nil {
		return 0, err
	}
	dir, last, err := t.at(name)
	if err != nil {
		return 0, err
	}
	defer dir.close()
	return dir.create(last, func(w io.Writer) (int64, error) { return io.Copy(w, r) }, perm.Perm(), uid, gid)
}

// Symlink creates a link that stays inside the tree by its name alone, for
// the programs that will follow it; the tree itself never does.
func (t *tree) Symlink(target, name string, owner system.Owner) error {
	clean, err := system.TreeName(name)
	if err != nil {
		return err
	}
	if !system.LinkStaysInside(clean, target) {
		return fmt.Errorf("link %s to %q leaves the tree: %w", t.d.full(clean), target, system.ErrInvalid)
	}
	uid, gid, err := t.ids(owner)
	if err != nil {
		return err
	}
	dir, last, err := t.at(clean)
	if err != nil {
		return err
	}
	defer dir.close()
	return dir.symlink(target, last, uid, gid)
}

// SetModTime implements system.TreeTimes, on the name itself rather than
// what a link points at.
func (t *tree) SetModTime(name string, mtime time.Time) error {
	parts, err := nameParts(name)
	if err != nil {
		return err
	}
	ts := []unix.Timespec{unix.NsecToTimespec(time.Now().UnixNano()), unix.NsecToTimespec(mtime.UnixNano())}
	if len(parts) == 0 {
		return mapErr("set the time of", t.d.path, unix.UtimesNanoAt(t.d.fd, ".", ts, 0))
	}
	dir, last, err := t.d.parent(parts)
	if err != nil {
		return err
	}
	defer dir.close()
	return mapErr("set the time of", dir.full(last), unix.UtimesNanoAt(dir.fd, last, ts, unix.AT_SYMLINK_NOFOLLOW))
}

var _ system.TreeOwners = (*tree)(nil)

// SetOwnerIDs implements system.TreeOwners. The directories on the way are
// opened one at a time without following a link; a file or directory is
// then opened itself, and what the open file is checked and owned, so
// nothing swapped in meanwhile is; a link is owned with fchownat and
// AT_SYMLINK_NOFOLLOW on the directory held open.
func (t *tree) SetOwnerIDs(name string, uid, gid int) error {
	if uid < 0 || gid < 0 {
		return fmt.Errorf("owner %d:%d: %w", uid, gid, system.ErrInvalid)
	}
	parts, err := nameParts(name)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return ownOpen(t.d.fd, t.d.path, uid, gid)
	}
	dir, last, err := t.d.parent(parts)
	if err != nil {
		return err
	}
	defer dir.close()
	full := dir.full(last)
	var st unix.Stat_t
	if err := unix.Fstatat(dir.fd, last, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return mapErr("chown", full, err)
	}
	flags := readFlags
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFLNK:
		if st.Nlink > 1 {
			return fmt.Errorf("%s has other names, which may be outside the tree: %w", full, system.ErrInvalid)
		}
		if int(st.Uid) == uid && int(st.Gid) == gid {
			return nil
		}
		return mapErr("chown", full, unix.Fchownat(dir.fd, last, uid, gid, unix.AT_SYMLINK_NOFOLLOW))
	case unix.S_IFDIR:
		flags |= unix.O_DIRECTORY
	case unix.S_IFREG:
	default:
		return fmt.Errorf("%s isn't a file, a directory or a link: %w", full, system.ErrInvalid)
	}
	fd, err := unix.Openat(dir.fd, last, flags, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EMLINK) || errors.Is(err, unix.ENOTDIR) {
			return fmt.Errorf("%s changed while it was given its owners: %w", full, system.ErrInvalid)
		}
		return mapErr("chown", full, err)
	}
	defer unix.Close(fd)
	return ownOpen(fd, full, uid, gid)
}

// ownOpen gives an open file or directory numeric owners, refusing a file
// with more than one name and anything else.
func ownOpen(fd int, full string, uid, gid int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return mapErr("chown", full, err)
	}
	file := false
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFDIR:
	case unix.S_IFREG:
		if st.Nlink > 1 {
			return fmt.Errorf("%s has other names, which may be outside the tree: %w", full, system.ErrInvalid)
		}
		file = true
	default:
		return fmt.Errorf("%s isn't a file or a directory: %w", full, system.ErrInvalid)
	}
	if int(st.Uid) == uid && int(st.Gid) == gid {
		return nil
	}
	if err := unix.Fchown(fd, uid, gid); err != nil {
		return mapErr("chown", full, err)
	}
	// Linux drops a file's set-ID bits on chown; whatever the file system
	// does, they never pass to the new owners.
	if setID := uint32(unix.S_ISUID | unix.S_ISGID); file && uint32(st.Mode)&setID != 0 {
		return mapErr("chmod", full, unix.Fchmod(fd, uint32(st.Mode)&0o7777&^setID))
	}
	return nil
}

var _ system.TreeModes = (*tree)(nil)

// SetMode implements system.TreeModes the way SetOwnerIDs gives owners: the
// directories on the way are opened one at a time without following a
// link, and a file or directory is then opened itself, and what the open
// file is checked and changed, so nothing swapped in meanwhile is.
func (t *tree) SetMode(name string, perm fs.FileMode) error {
	parts, err := nameParts(name)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return modeOpen(t.d.fd, t.d.path, perm)
	}
	dir, last, err := t.d.parent(parts)
	if err != nil {
		return err
	}
	defer dir.close()
	full := dir.full(last)
	var st unix.Stat_t
	if err := unix.Fstatat(dir.fd, last, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return mapErr("chmod", full, err)
	}
	flags := readFlags
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFDIR:
		flags |= unix.O_DIRECTORY
	case unix.S_IFREG:
	default:
		return fmt.Errorf("%s isn't a file or a directory: %w", full, system.ErrInvalid)
	}
	fd, err := unix.Openat(dir.fd, last, flags, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EMLINK) || errors.Is(err, unix.ENOTDIR) {
			return fmt.Errorf("%s changed while it was given its mode: %w", full, system.ErrInvalid)
		}
		return mapErr("chmod", full, err)
	}
	defer unix.Close(fd)
	return modeOpen(fd, full, perm)
}

// modeOpen gives an open file or directory the mode perm, refusing a file
// with more than one name and anything else.
func modeOpen(fd int, full string, perm fs.FileMode) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return mapErr("chmod", full, err)
	}
	dir := false
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFDIR:
		dir = true
	case unix.S_IFREG:
		if st.Nlink > 1 {
			return fmt.Errorf("%s has other names, which may be outside the tree: %w", full, system.ErrInvalid)
		}
	default:
		return fmt.Errorf("%s isn't a file or a directory: %w", full, system.ErrInvalid)
	}
	mode := unixMode(perm, dir)
	if uint32(st.Mode)&0o7777 == mode {
		return nil
	}
	return mapErr("chmod", full, unix.Fchmod(fd, mode))
}

var _ system.TreeMoves = (*tree)(nil)

// MoveFrom implements system.TreeMoves. The file gets its mode and owner
// before it moves, so whoever may change the directory it goes to never
// finds it there with another's or with rights a program had.
func (t *tree) MoveFrom(from system.Tree, name, to string, perm fs.FileMode, owner system.Owner) error {
	src, ok := from.(*tree)
	if !ok {
		return fmt.Errorf("%s comes from a tree of another kind: %w", name, system.ErrInvalid)
	}
	uid, gid, err := t.ids(owner)
	if err != nil {
		return err
	}
	srcDir, srcLast, err := src.at(name)
	if err != nil {
		return err
	}
	defer srcDir.close()
	f, err := srcDir.openRegular(srcLast)
	if err != nil {
		return err
	}
	defer f.Close()
	dir, last, err := t.at(to)
	if err != nil {
		return err
	}
	defer dir.close()
	return dir.take(srcDir, srcLast, f, last, unixMode(perm, false), uid, gid, !src.flushed)
}

// Flush implements system.TreeMoves.
func (t *tree) Flush() error {
	err := flush(t.d.fd)
	t.flushed = err == nil
	return mapErr("sync", t.d.path, err)
}

var _ system.TreeAttrs = (*tree)(nil)

// CopyAttrs implements system.TreeAttrs. Both are opened themselves, so
// what a name leads to can't change in between.
func (t *tree) CopyAttrs(from system.Tree, name, to string) error {
	src, ok := from.(*tree)
	if !ok {
		return fmt.Errorf("%s comes from a tree of another kind: %w", name, system.ErrInvalid)
	}
	in, err := src.openAny(name)
	if err != nil {
		return err
	}
	defer unix.Close(in)
	attrs, err := attrsOf(in)
	if err != nil {
		return mapErr("read the attributes of", src.d.full(name), err)
	}
	if len(attrs) == 0 {
		return nil
	}
	out, err := t.openAny(to)
	if err != nil {
		return err
	}
	defer unix.Close(out)
	full := t.d.full(to)
	var st unix.Stat_t
	if err := unix.Fstat(out, &st); err != nil {
		return mapErr("stat", full, err)
	}
	if uint32(st.Mode)&unix.S_IFMT == unix.S_IFREG && st.Nlink > 1 {
		return fmt.Errorf("%s has other names, which may be outside the tree: %w", full, system.ErrInvalid)
	}
	for _, a := range attrs {
		// What the filesystem has no room or no use for stays behind.
		if err := unix.Fsetxattr(out, a.name, a.value, 0); err != nil && !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.ENOSPC) && !errors.Is(err, unix.E2BIG) {
			return mapErr("set the attributes of", full, err)
		}
	}
	return nil
}

// openAny opens a file or directory in the tree, neither following a link
// nor waiting for anyone at the other end of a pipe.
func (t *tree) openAny(name string) (int, error) {
	parts, err := nameParts(name)
	if err != nil {
		return -1, err
	}
	if len(parts) == 0 {
		fd, err := unix.Openat(t.d.fd, ".", dirFlags, 0)
		return fd, mapErr("open", t.d.path, err)
	}
	dir, last, err := t.d.parent(parts)
	if err != nil {
		return -1, err
	}
	defer dir.close()
	fd, err := unix.Openat(dir.fd, last, readFlags, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EMLINK) {
			return -1, fmt.Errorf("%s is a symbolic link, which isn't followed here: %w", dir.full(last), system.ErrInvalid)
		}
		return -1, mapErr("open", dir.full(last), err)
	}
	return fd, nil
}

func (t *tree) Remove(name string) error {
	dir, last, err := t.at(name)
	if err != nil {
		return err
	}
	defer dir.close()
	return dir.remove(last)
}

func (t *tree) Close() error {
	t.d.close()
	return nil
}
