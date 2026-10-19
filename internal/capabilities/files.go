package capabilities

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Files is files.access: an account's files, read and written as the
// account's own user and never outside its directory. The files module
// provides it; its file manager, security scanning and migration use it.
var Files = Define[AccountFiles](Info{
	Name: "files.access", Title: "Account files",
	Description: "Reads and writes an account's files as the account's own user, never outside its directory.",
})

// AccountFiles reaches the files of accounts. Paths are relative to the
// account's directory, separated by slashes, such as "sites/example.com";
// "" and "." are the directory itself. A path that would leave it, by ".."
// or a symbolic link, is refused with fs.ErrPermission, as
// CleanRelativePath refuses it, and one that isn't there answers
// fs.ErrNotExist.
type AccountFiles interface {
	// Root returns the account's directory on the server, such as
	// /srv/racksail/accounts/<slug>.
	Root(ctx context.Context, rd store.Reader, account store.ID) (string, error)
	// Stat describes a file or directory.
	Stat(ctx context.Context, account store.ID, name string) (AccountFile, error)
	// List lists a directory, sorted by name.
	List(ctx context.Context, account store.ID, dir string) ([]AccountFile, error)
	// Walk visits every file and directory under dir, depth first, without
	// following symbolic links; fn returning fs.SkipDir skips a directory
	// and any other error stops the walk with it.
	Walk(ctx context.Context, account store.ID, dir string, fn func(AccountFile) error) error
	// Open reads a file.
	Open(ctx context.Context, account store.ID, name string) (io.ReadCloser, error)
	// Create writes a file whole, replacing it once Close succeeds, with
	// the account's user as its owner.
	Create(ctx context.Context, account store.ID, name string, mode fs.FileMode) (io.WriteCloser, error)
	// MakeDir creates a directory and the missing ones above it.
	MakeDir(ctx context.Context, account store.ID, dir string, mode fs.FileMode) error
	// Move moves or renames a file or directory; it refuses to replace
	// what is at to.
	Move(ctx context.Context, account store.ID, from, to string) error
	// Remove removes a file, or a directory with everything in it.
	Remove(ctx context.Context, account store.ID, name string) error
	// Chmod changes a file's or directory's permission bits.
	Chmod(ctx context.Context, account store.ID, name string, mode fs.FileMode) error
}

// AccountFile describes a file or directory of an account.
type AccountFile struct {
	// Path is relative to the account's directory.
	Path     string      `json:"path" doc:"The file's path within the account's directory" example:"sites/example.com/index.php"`
	Dir      bool        `json:"dir,omitempty" doc:"Whether it is a directory"`
	Size     int64       `json:"size" doc:"Its size in bytes"`
	Mode     fs.FileMode `json:"mode" doc:"Its permission bits and type, as Go's fs.FileMode has them"`
	Modified time.Time   `json:"modified" doc:"When it last changed"`
	// Link is a symbolic link's target, which is never followed.
	Link  string `json:"link,omitempty" doc:"The target of a symbolic link, which is never followed"`
	Owner string `json:"owner,omitempty" doc:"The user that owns it"`
	Group string `json:"group,omitempty" doc:"The group that owns it"`
}

// Name is the last element of the file's path.
func (f AccountFile) Name() string { return path.Base(f.Path) }

// ErrLeavesDirectory is what CleanRelativePath answers for a path that
// would leave the directory it is relative to. It is an fs.ErrPermission.
var ErrLeavesDirectory = fmt.Errorf("the path leaves its directory: %w", fs.ErrPermission)

// CleanRelativePath cleans a path relative to a directory it has to stay
// in, such as an account's directory or an archive, so implementations and
// consumers agree on what it names: "" for the directory itself, and
// ErrLeavesDirectory for a path that is absolute or climbs out with "..".
func CleanRelativePath(name string) (string, error) {
	if strings.ContainsRune(name, 0) || strings.HasPrefix(name, "/") {
		return "", &fs.PathError{Op: "clean", Path: name, Err: ErrLeavesDirectory}
	}
	clean := path.Clean(name)
	if clean == "." {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", &fs.PathError{Op: "clean", Path: name, Err: ErrLeavesDirectory}
	}
	return clean, nil
}
