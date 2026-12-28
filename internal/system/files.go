package system

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"time"
)

// Files manages files and directories. Paths are absolute. Operations don't
// follow symbolic links at the final path element.
type Files interface {
	// Stat describes a path without following a final symbolic link.
	Stat(ctx context.Context, path string) (FileInfo, error)
	// ReadFile returns a file's contents. When max is positive, files larger
	// than max fail with ErrTooLarge.
	ReadFile(ctx context.Context, path string, max int64) ([]byte, error)
	// WriteFile replaces a file atomically: readers see the old or the new
	// contents, never a mix. The parent directory must exist.
	WriteFile(ctx context.Context, path string, data []byte, perm fs.FileMode, owner Owner) error
	// WriteFrom is WriteFile for contents streamed from r.
	WriteFrom(ctx context.Context, path string, r io.Reader, perm fs.FileMode, owner Owner) error
	// Open streams a file's contents.
	Open(ctx context.Context, path string) (io.ReadCloser, error)
	// OpenRandom opens a regular file for reading at any offset.
	OpenRandom(ctx context.Context, path string) (RandomReader, error)
	// OpenTree opens a directory as a Tree, for work inside directories
	// other users can change. The way to dir is resolved as usual, links on
	// it and dir itself included, so a directory that others can change,
	// or that is below one, is opened through Beneath.
	OpenTree(ctx context.Context, dir string) (Tree, error)
	// Beneath returns a view of the files at and below root. Every path it
	// is given must lie there, and no symbolic link below root is followed
	// on the way to it, not even one swapped in while an operation runs;
	// root itself is resolved as usual. Final links are never followed
	// either: reads refuse them and writes replace them. The agent reaches
	// whatever accounts can change only through such views.
	Beneath(root string) Files
	// Mkdir creates one directory, with what SettableMode has of perm. The
	// parent must exist; an existing path fails with ErrExists.
	Mkdir(ctx context.Context, path string, perm fs.FileMode, owner Owner) error
	ReadDir(ctx context.Context, path string) ([]FileInfo, error)
	// Remove deletes a file, a symbolic link or an empty directory.
	Remove(ctx context.Context, path string) error
	// RemoveAll deletes a path and everything below it.
	RemoveAll(ctx context.Context, path string) error
	Rename(ctx context.Context, from, to string) error
	Symlink(ctx context.Context, target, path string) error
	Chown(ctx context.Context, path string, owner Owner) error
	// Chmod gives a file or directory what SettableMode has of perm.
	Chmod(ctx context.Context, path string, perm fs.FileMode) error
}

// FileInfo describes a file.
type FileInfo struct {
	Path string `json:"path"`
	// Mode holds the type and permission bits, as in io/fs.
	Mode    fs.FileMode `json:"mode"`
	Owner   string      `json:"owner"`
	Group   string      `json:"group"`
	UID     int         `json:"uid"`
	GID     int         `json:"gid"`
	Size    int64       `json:"size"`
	ModTime time.Time   `json:"modTime"`
	// ChangeTime is when the file last changed in any way, its contents or
	// its attributes, renaming it included: what stat calls its ctime, which
	// nobody can set back as they can its modification time. It is zero
	// where the backend can't tell.
	ChangeTime time.Time `json:"changeTime,omitzero"`
	// Target is the destination of a symbolic link.
	Target string `json:"target,omitempty"`
	// Taken is the room the file takes on its disk, which each of its names
	// has an equal part of. Only a Tree says.
	Taken int64 `json:"-"`
	// Dev is a number of the filesystem the file is on, or on Btrfs of the
	// subvolume, that no other has while it is mounted. Only Stat says.
	Dev uint64 `json:"-"`
}

// Access the permission bits grant, as Allows takes them.
const (
	AccessRead    fs.FileMode = 4
	AccessWrite   fs.FileMode = 2
	AccessExecute fs.FileMode = 1
)

// Allows reports whether the file's permission bits let a user who isn't
// root, with uid and gid and no other group, do all that want asks, as
// the kernel decides: the owner's bits for its owner, the group's for its
// group, and everyone else's for anyone else.
func (f FileInfo) Allows(uid, gid int, want fs.FileMode) bool {
	perm := f.Mode.Perm()
	var bits fs.FileMode
	switch {
	case f.UID == uid:
		bits = (perm >> 6) & 7
	case f.GID == gid:
		bits = (perm >> 3) & 7
	default:
		bits = perm & 7
	}
	return bits&want == want
}

// ReadsAs is implemented by the views Beneath returns, which the agent
// reads through for a user who isn't root.
type ReadsAs interface {
	// ReadingAs returns the same view reading for the user with uid and
	// gid, as ReadingAs describes.
	ReadingAs(uid, gid int) Files
}

// ReadingAs returns a view Beneath returned reading for a user who isn't
// root, with uid and gid and no other group, as the kernel lets them: it
// resolves a path only through directories at or below the view's root
// that the user may search, lists only directories the user may read and
// search, and opens for reading only files the user may read, refusing
// anything else with ErrDenied; trees it opens do the same. It
// decides on the directories and files as it opened them, never on their
// names, so nothing an account swaps in after a check is read for its
// user: the agent reads as root, and only this keeps what it reads for an
// account to what the account's user could read itself. Writes through
// the view are left to the caller to check.
func ReadingAs(files Files, uid, gid int) (Files, error) {
	v, ok := files.(ReadsAs)
	if !ok {
		return nil, fmt.Errorf("these files can't be read for a user who isn't root: %w", ErrInvalid)
	}
	return v.ReadingAs(uid, gid), nil
}

// IsDir reports whether the file is a directory.
func (f FileInfo) IsDir() bool { return f.Mode.IsDir() }

// IsSymlink reports whether the file is a symbolic link.
func (f FileInfo) IsSymlink() bool { return f.Mode&fs.ModeSymlink != 0 }

// Perm returns the permission bits.
func (f FileInfo) Perm() fs.FileMode { return f.Mode.Perm() }

// SettableMode is what a file or, with dir, a directory is given of a mode:
// the permission bits and the sticky bit and, for a directory, the
// set-group-ID bit, with which what is made in it gets its group. A file
// never gets a set-ID bit, which would have it run with someone else's
// rights.
func SettableMode(mode fs.FileMode, dir bool) fs.FileMode {
	bits := fs.ModePerm | fs.ModeSticky
	if dir {
		bits |= fs.ModeSetgid
	}
	return mode & bits
}
