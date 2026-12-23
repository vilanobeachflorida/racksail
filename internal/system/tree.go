package system

import (
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
)

// Tree is a directory that operations can't leave. Names are slash-separated
// and relative to the tree's directory; "." is the directory itself.
// Symbolic links in the tree are never followed, even when its contents
// change while it is in use, so the agent can work inside directories that
// accounts can write to: a name that passes through a link is refused, and
// links are read, packed and created as links. Ownership and modes are set
// on open files, never by name.
type Tree interface {
	// Lstat describes a name without following a final symbolic link.
	Lstat(name string) (FileInfo, error)
	ReadDir(name string) ([]FileInfo, error)
	// Open streams a regular file.
	Open(name string) (io.ReadCloser, error)
	// OpenRandom opens a regular file for reading at any offset.
	OpenRandom(name string) (RandomReader, error)
	// Mkdir creates one directory; its parent must exist. An existing
	// directory fails with ErrExists.
	Mkdir(name string, perm fs.FileMode, owner Owner) error
	// Create writes a new regular file from r, replacing an existing file
	// but never a directory, and returns the bytes written.
	Create(name string, r io.Reader, perm fs.FileMode, owner Owner) (int64, error)
	// Symlink creates a relative symbolic link that stays inside the tree.
	Symlink(target, name string, owner Owner) error
	Remove(name string) error
	Close() error
}

// TreeTimes is a Tree that sets when a name in it was last modified,
// never following a link, as copies that keep files' times need: a site's
// files keep their Last-Modified and ETag, and a copy again can tell what
// changed by size and time. "." is the tree's own directory.
type TreeTimes interface {
	SetModTime(name string, mtime time.Time) error
}

// TreeOwners is a Tree that gives a name in it numeric owners, never
// following a link: a link is given them itself, and "." is the tree's own
// directory. A copy from another server keeps with it the owners its files
// had there, which no account here may have. A file with more than one
// name is refused with ErrInvalid, as its other names may be outside the
// tree, and a file given new owners loses its set-ID bits.
type TreeOwners interface {
	SetOwnerIDs(name string, uid, gid int) error
}

// TreeModes is a Tree that sets the mode of a file or directory in it,
// never following a link, as copies that keep the source's modes need for
// what an earlier copy made: what SettableMode has of it, so never a set-ID
// bit on a file. A link, which has no mode of its own, is refused with
// ErrInvalid, as is a file with more than one name, as its other names may
// be outside the tree.
type TreeModes interface {
	SetMode(name string, perm fs.FileMode) error
}

// TreeMoves is a Tree that takes files from another by renaming them, as a
// restore puts in place what it brought back beside it. That takes neither
// time nor room, and keeps what a copy loses: extended attributes, access
// lists and a file's other names.
type TreeMoves interface {
	// MoveFrom moves the regular file at name in from to to, with the mode,
	// as Create sets it, and the owner given. It takes the place of a file
	// or a link there, never of a directory. It fails with
	// ErrOtherFilesystem, and the file stays where it was, when a rename
	// doesn't lead there, or when copy-on-write is off there, which only a
	// file that is made there gets.
	//
	// Only root reaches from. The other names a file has are in it, too, or
	// were moved from it, so unlike SetMode this takes such a file.
	MoveFrom(from Tree, name, to string, perm fs.FileMode, owner Owner) error
	// Flush has the disks keep what was written in the tree, all at once.
	// Files moved from a tree after that aren't written out one by one.
	Flush() error
}

// TreeAttrs is a Tree that gives a file or directory in it the extended
// attributes and access lists another tree has for one, never following a
// link, as a copy needs that keeps what Samba, a Mac or a person put there.
// Those only root sets, such as a program's capabilities, aren't copied. A
// file with more than one name is refused with ErrInvalid, as its other
// names may be outside the tree.
type TreeAttrs interface {
	CopyAttrs(from Tree, name, to string) error
}

// RandomReader reads a file at any offset, as zip archives need.
type RandomReader interface {
	io.ReaderAt
	io.Closer
	Size() int64
}

// CleanTreeName checks a name inside a tree that someone gives and returns
// it cleaned. Absolute names and names that climb out with ".." are refused
// rather than cleaned up, since nothing legitimate needs them, and so is a
// backslash, which elsewhere separates directories.
func CleanTreeName(name string) (string, error) {
	if strings.ContainsRune(name, '\\') {
		return "", fmt.Errorf("name %q: %w", name, ErrInvalid)
	}
	return TreeName(name)
}

// TreeName is CleanTreeName for the name of what is in a tree already, as
// its directories list it. That may hold a backslash, a character like any
// other in a file's name here: one such file, as archives made on Windows
// leave, must not keep the directory it is in from being copied.
func TreeName(name string) (string, error) {
	if name == "" || name == "." {
		return ".", nil
	}
	if strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("name %q: %w", name, ErrInvalid)
	}
	if path.IsAbs(name) || slices.Contains(strings.Split(name, "/"), "..") {
		return "", fmt.Errorf("name %q leaves its directory: %w", name, ErrInvalid)
	}
	return path.Clean(name), nil
}

// LinkStaysInside reports whether a symbolic link at name pointing to target
// resolves inside the tree, judging by the names alone.
func LinkStaysInside(name, target string) bool {
	if target == "" || path.IsAbs(target) || strings.ContainsRune(target, 0) {
		return false
	}
	resolved := path.Join(path.Dir(name), target)
	return resolved != ".." && !strings.HasPrefix(resolved, "../")
}
