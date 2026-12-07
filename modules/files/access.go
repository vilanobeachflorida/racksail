package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The file manager's operations work on an account's files as the
// account's own user would: everything they write belongs to the account's
// user, and they do only what the file's permission bits would let that
// user do. They reach the files through a view of the account's directory
// that follows no symbolic link below it, so no name an account makes can
// lead them anywhere else, and they read what they hand the account
// through that view reading as its user, which decides on what it opened:
// the checks by name tell why something is refused, but an account can
// rename what was checked before the agent, as root, opens it.

// File errors the operations answer with, by the path within the account.
var (
	ErrFileNotFound = i18n.Define("files.not_found", http.StatusNotFound, "{path} isn't there any more.")
	ErrFileExists   = i18n.Define("files.exists", http.StatusConflict, "{path} is there already. Choose another name, or replace it.")
	ErrFileChanged  = i18n.Define("files.changed", http.StatusConflict, "{path} changed since you opened it. Open it again to see what changed before you save.")
	ErrFileDenied   = i18n.Define("files.denied", http.StatusForbidden, "The account's user may not {action, select, read {read} write {change} delete {delete} move {move} other {{action}}} {path}, by its permissions.")
	ErrNotDir       = i18n.Define("files.not_folder", http.StatusUnprocessableEntity, "{path} isn't a folder.")
	ErrNotFile      = i18n.Define("files.not_file", http.StatusUnprocessableEntity, "{path} isn't a file.")
	ErrTooLarge     = i18n.Define("files.too_large", http.StatusRequestEntityTooLarge, "{path} is larger than {limit, number} bytes, which is as much as this takes.")
	ErrIntoItself   = i18n.Define("files.into_itself", http.StatusUnprocessableEntity, "{path} can't go into itself.")
	ErrBadPath      = i18n.Define("files.bad_path", http.StatusUnprocessableEntity, "{path} isn't a path within the account's files.")
	ErrLinkOut      = i18n.Define("files.link", http.StatusUnprocessableEntity, "{path} is a symbolic link, which isn't followed here.")
	ErrNotOwner     = i18n.Define("files.not_owner", http.StatusForbidden, "Only the account's user can change the permissions of what it owns, and {path} is someone else's.")
	ErrTrashItem    = i18n.Define("files.trash_item", http.StatusNotFound, "That item isn't in the trash any more.")
	ErrTrashKept    = i18n.Define("files.trash_kept", http.StatusForbidden, "That item holds what the account's user may not delete, so it stays in the trash.")
	ErrVersion      = i18n.Define("files.version", http.StatusNotFound, "That snapshot doesn't hold {path}.")
	ErrArchive      = i18n.Define("files.archive", http.StatusUnprocessableEntity, "{path} can't be unpacked: {reason}.")
	ErrUpload       = i18n.Define("files.upload", http.StatusUnprocessableEntity, "The upload can't be finished: {reason}.")
)

// Limits of the file manager's operations.
const (
	// maxRead is the most one read returns, and maxWrite the largest file
	// saved whole; larger files come and go in pieces.
	maxRead  = 4 << 20
	maxWrite = 16 << 20
	// maxListing is how many entries a listing returns.
	maxListing = 10000
	// trashDir holds what was deleted until it is restored or the trash is
	// emptied.
	trashDir = ".trash"
)

// account is an account's user on the machine, with a view of its files.
type accountFS struct {
	slug     string
	uid, gid int
	root     string
	files    system.Files
	// reads is files reading as the account's user, which whatever an
	// operation hands the account's user is read through.
	reads system.Files
}

// accountOn finds an account's user on the machine: an account's user,
// whose home is where accounts' are, never a system user.
func accountOn(ctx context.Context, env *agent.Env, slug string) (accountFS, error) {
	if !system.ValidAccountSlug(slug) {
		return accountFS{}, fmt.Errorf("account %q: %w", slug, system.ErrInvalid)
	}
	u, err := env.System.Users.LookupUser(ctx, slug)
	if err != nil {
		return accountFS{}, err
	}
	root := system.AccountDir(slug)
	if u.UID < system.AccountUIDMin || u.UID > system.AccountUIDMax || u.Home != root {
		return accountFS{}, fmt.Errorf("%s isn't an account's user: %w", slug, system.ErrInvalid)
	}
	files := env.System.Files.Beneath(root)
	reads, err := system.ReadingAs(files, u.UID, u.GID)
	if err != nil {
		return accountFS{}, err
	}
	return accountFS{slug: slug, uid: u.UID, gid: u.GID, root: root, files: files, reads: reads}, nil
}

// readingAs returns files, the account's or a snapshot's, reading as the
// account's user.
func (a accountFS) readingAs(files system.Files) (system.Files, error) {
	return system.ReadingAs(files, a.uid, a.gid)
}

// owner is who owns what the account writes.
func (a accountFS) owner() system.Owner { return system.Owner{User: a.slug, Group: a.slug} }

// abs returns where a path within the account is on the machine.
func (a accountFS) abs(rel string) string {
	if rel == "" {
		return a.root
	}
	return path.Join(a.root, rel)
}

// Access the permission bits grant.
const (
	accessRead    = system.AccessRead
	accessWrite   = system.AccessWrite
	accessExecute = system.AccessExecute
)

// may reports whether the account's user may do what want asks to a file
// info describes, as the kernel decides for a user who isn't root, and as
// the view reading as the user decides.
func (a accountFS) may(info system.FileInfo, want fs.FileMode) bool {
	return info.Allows(a.uid, a.gid, want)
}

// stat describes a path within the account, refusing links and paths
// that pass through a folder the account's user may not enter.
func (a accountFS) stat(ctx context.Context, rel string) (system.FileInfo, error) {
	info, err := a.files.Stat(ctx, a.abs(rel))
	if err != nil {
		return info, fileErr(rel, err)
	}
	return info, a.reach(ctx, a.files, a.root, rel)
}

// reach checks that the account's user may enter every folder on the way
// to a path, from the account's folder down to the path's own folder: the
// kernel lets a user who isn't root reach nothing in a folder without
// search permission on it, whatever the path's own permission bits say.
// files and dir are where the account's folder is, as it is or as a
// snapshot has it.
func (a accountFS) reach(ctx context.Context, files system.Files, dir, rel string) error {
	if rel == "" {
		return nil
	}
	for d := parentOf(rel); ; d = parentOf(d) {
		info, err := files.Stat(ctx, path.Join(dir, d))
		if err != nil {
			return fileErr(rel, err)
		}
		if !info.IsDir() || !a.may(info, accessExecute) {
			return ErrFileDenied.New("action", "read", "path", shown(rel))
		}
		if d == "" {
			return nil
		}
	}
}

// readable checks that the account's user may read a path.
func (a accountFS) readable(ctx context.Context, rel string) (system.FileInfo, error) {
	info, err := a.stat(ctx, rel)
	if err != nil {
		return info, err
	}
	want := accessRead
	if info.IsDir() {
		want |= accessExecute
	}
	if !a.may(info, want) {
		return info, ErrFileDenied.New("action", "read", "path", shown(rel))
	}
	return info, nil
}

// writableDir checks that the account's user may make, remove and rename
// entries in a folder.
func (a accountFS) writableDir(ctx context.Context, rel string) error {
	_, err := a.folder(ctx, rel)
	return err
}

// folder is writableDir that describes the folder too.
func (a accountFS) folder(ctx context.Context, rel string) (system.FileInfo, error) {
	info, err := a.stat(ctx, rel)
	if err != nil {
		return info, err
	}
	if !info.IsDir() {
		return info, ErrNotDir.New("path", shown(rel))
	}
	if !a.may(info, accessWrite|accessExecute) {
		return info, ErrFileDenied.New("action", "write", "path", shown(rel))
	}
	return info, nil
}

// mayUnlink reports whether the account's user may remove, rename or
// replace an entry of a folder it may write: in a folder with the sticky
// bit, as /tmp has, only an entry it owns, unless the folder is its own.
func (a accountFS) mayUnlink(dir, entry system.FileInfo) bool {
	return dir.Mode&fs.ModeSticky == 0 || entry.UID == a.uid || dir.UID == a.uid
}

// removable checks that the account's user could delete an entry of a
// folder it may write, and all the entry holds, itself, as rm -r would
// as that user: the agent deletes as root, whom the kernel lets delete
// anything. A folder is emptied only when the user may read, enter and
// write it, and the sticky bit keeps what others own in a folder that
// isn't the user's. It names the first entry or folder in the way.
func (a accountFS) removable(ctx context.Context, dir system.FileInfo, rel string, entry system.FileInfo) error {
	if !a.mayUnlink(dir, entry) {
		return ErrFileDenied.New("action", "delete", "path", shown(rel))
	}
	if !entry.IsDir() {
		return nil
	}
	children, err := a.files.ReadDir(ctx, a.abs(rel))
	if err != nil {
		return fileErr(rel, err)
	}
	if len(children) > 0 && !a.may(entry, accessRead|accessWrite|accessExecute) {
		return ErrFileDenied.New("action", "delete", "path", shown(rel))
	}
	for _, c := range children {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.removable(ctx, entry, path.Join(rel, path.Base(c.Path)), c); err != nil {
			return err
		}
	}
	return nil
}

// fileErr turns what the files adapter answers into the file manager's
// errors, naming the path within the account.
func fileErr(rel string, err error) error {
	var coded *i18n.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &coded):
		return err
	case errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		return ErrFileNotFound.Wrap(err, "path", shown(rel))
	case errors.Is(err, system.ErrExists) || errors.Is(err, fs.ErrExist):
		return ErrFileExists.Wrap(err, "path", shown(rel))
	case errors.Is(err, system.ErrTooLarge):
		return ErrTooLarge.Wrap(err, "path", shown(rel), "limit", maxWrite)
	case errors.Is(err, system.ErrInvalid) && strings.Contains(err.Error(), "symbolic link"):
		return ErrLinkOut.Wrap(err, "path", shown(rel))
	}
	return err
}

// readErr is fileErr for what was read through a view reading as the
// account's user, which refuses what the user may not read with
// ErrDenied: what an account swapped in after the checks by name.
func readErr(rel string, err error) error {
	if errors.Is(err, system.ErrDenied) {
		return ErrFileDenied.Wrap(err, "action", "read", "path", shown(rel))
	}
	return fileErr(rel, err)
}

// shown is how a path within the account is named in messages.
func shown(rel string) string {
	if rel == "" {
		return "The account's folder"
	}
	return rel
}

// accountInput is what every file operation names: the account and a path
// within its directory.
type accountInput struct {
	Account string `json:"account" doc:"The account's slug"`
}

func (in accountInput) check() error {
	if !system.ValidAccountSlug(in.Account) {
		return fmt.Errorf("account %q isn't an account's slug", in.Account)
	}
	return nil
}

// checkRel checks a path within the account, as every operation takes it.
func checkRel(what, rel string) error {
	clean, err := cleanDir(rel)
	if err != nil || clean != rel {
		return fmt.Errorf("%s %q isn't a clean path within the account's files", what, rel)
	}
	return nil
}

// inTrash reports whether a path is the trash or in it, which only the
// trash's own operations reach.
func inTrash(rel string) bool { return rel == trashDir || strings.HasPrefix(rel, trashDir+"/") }

// Entry is a file or folder as the file manager shows it.
type Entry struct {
	Name string `json:"name" doc:"The entry's name" example:"index.php"`
	// Path is relative to the account's directory.
	Path    string    `json:"path" doc:"Its path within the account's files" example:"sites/example.com/index.php"`
	Type    string    `json:"type" enum:"file,folder,link,other" doc:"file, folder, link for a symbolic link, or other for devices, sockets and pipes"`
	Size    int64     `json:"size" doc:"Its size in bytes"`
	Mode    uint32    `json:"mode" doc:"Its permission bits, such as 420 for 0644"`
	ModTime time.Time `json:"modTime" doc:"When it last changed"`
	Owner   string    `json:"owner,omitempty" doc:"The user who owns it"`
	Group   string    `json:"group,omitempty" doc:"The group that owns it"`
	// Link is a symbolic link's target, which is never followed.
	Link     string `json:"link,omitempty" doc:"Where a symbolic link points; it isn't followed"`
	Readable bool   `json:"readable" doc:"Whether the account's user may read it"`
	Writable bool   `json:"writable" doc:"Whether the account's user may change it"`
}

// entryOf describes a file for the file manager.
func (a accountFS) entryOf(rel string, info system.FileInfo) Entry {
	e := Entry{
		Name: path.Base(rel), Path: rel, Size: info.Size, Mode: uint32(info.Mode.Perm()), ModTime: info.ModTime.UTC(),
		Owner: info.Owner, Group: info.Group, Link: info.Target,
	}
	if rel == "" {
		e.Name = a.slug
	}
	switch {
	case info.IsDir():
		e.Type = "folder"
		e.Readable, e.Writable = a.may(info, accessRead|accessExecute), a.may(info, accessWrite|accessExecute)
	case info.IsSymlink():
		e.Type = "link"
	case info.Mode.IsRegular():
		e.Type = "file"
		e.Readable, e.Writable = a.may(info, accessRead), a.may(info, accessWrite)
	default:
		e.Type = "other"
	}
	return e
}

// versionPattern is what a snapshot's directory looks like: a label's
// directory in .snapshots/racksail, on the system disk or at a data
// disk's mount point, and a snapshot of one subvolume in it. Where it may
// be is checked against the account's snapshot roots.
var versionPattern = lazyregexp.New(`^(/[A-Za-z0-9_.-]+)*/\.snapshots/racksail/[a-z][a-z0-9_]{0,63}/[A-Za-z0-9_.-]{1,200}-[0-9a-f]{8}$`)

// snapshotRoots returns where snapshots that may hold the account's files
// are kept, as SnapshotPaths takes them: /.snapshots/racksail for the
// system disk, and .snapshots/racksail at the mount point of any other
// filesystem the account's directory is on.
func (a accountFS) snapshotRoots(ctx context.Context, env *agent.Env) []string {
	roots := []string{agent.SnapshotDir}
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return roots
	}
	for _, m := range mounts {
		if m.Target == "/" || path.Clean(m.Target) != m.Target || !(a.root == m.Target || strings.HasPrefix(a.root, m.Target+"/")) {
			continue
		}
		if root := path.Join(m.Target, ".snapshots", "racksail"); !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	return roots
}

// sourceOf returns the subvolume a snapshot of the account's files was
// taken of: the account's directory or one above it whose snapshot has the
// snapshot's name. ok is false for anything that isn't a snapshot of one of
// them in a label's directory of one of the roots: not one of another
// path, nor one anywhere else that only looks like it, such as a folder an
// account made in its own files.
func (a accountFS) sourceOf(roots []string, version string) (string, bool) {
	if !versionPattern.MatchString(version) || path.Clean(version) != version || !slices.Contains(roots, path.Dir(path.Dir(version))) {
		return "", false
	}
	name := path.Base(version)
	for src := a.root; ; src = path.Dir(src) {
		if agent.SnapshotOf(src) == name {
			return src, true
		}
		if src == "/" {
			return "", false
		}
	}
}

// inVersion returns a view of the account's directory as a snapshot has
// it, and where the directory is in it. The view resolves every directory
// from / on one at a time without following a symbolic link, the
// snapshot's own and those above it included, so no link anywhere on the
// way can take a read the agent does as root out of the snapshot.
func (a accountFS) inVersion(env *agent.Env, roots []string, version string) (system.Files, string, error) {
	src, ok := a.sourceOf(roots, version)
	if !ok {
		return nil, "", fmt.Errorf("%s isn't a snapshot of %s's files: %w", version, a.slug, system.ErrInvalid)
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(a.root, src), "/")
	dir := version
	if rel != "" {
		dir = path.Join(version, rel)
	}
	return env.System.Files.Beneath("/").Beneath(dir), dir, nil
}
