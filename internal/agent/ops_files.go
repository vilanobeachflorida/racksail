package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

const maxFileContent = 64 << 20

// WriteFileInput writes one file.
type WriteFileInput struct {
	Path    string       `json:"path" doc:"Absolute path of the file"`
	Content []byte       `json:"content,omitempty" doc:"The file's contents; empty when absent"`
	Mode    Mode         `json:"mode" doc:"Permission bits in octal, such as 0644"`
	Owner   system.Owner `json:"owner,omitzero" doc:"Owner; root when empty"`
}

// Validate implements Input.
func (in WriteFileInput) Validate() error {
	if err := checkWrite(in.Path); err != nil {
		return err
	}
	if len(in.Content) > maxFileContent {
		return fmt.Errorf("content is larger than %d bytes", maxFileContent)
	}
	if err := checkFileMode(in.Mode, false); err != nil {
		return err
	}
	return checkOwner(in.Owner)
}

// WriteFile replaces a file atomically when its contents, mode or owner
// differ from what is asked.
var WriteFile = Register(Def[WriteFileInput, Result]{
	Name:        "WriteFile",
	Summary:     "Write a file",
	Description: "Writes a file atomically inside a location Racksail manages. Nothing happens when the file already has the same contents, mode and owner.",
	Effects: func(in WriteFileInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Path, DiskBytes: int64(len(in.Content))}}
	},
	Run: func(ctx context.Context, env *Env, in WriteFileInput) (Result, error) {
		f, err := beneath(env, in.Path, false)
		if err != nil {
			return Result{}, err
		}
		return writeFileVia(ctx, env, f, in)
	},
})

// writeFileVia writes in through f, the view below its managed root.
func writeFileVia(ctx context.Context, env *Env, f system.Files, in WriteFileInput) (Result, error) {
	effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.Path, DiskBytes: int64(len(in.Content))}
	info, err := f.Stat(ctx, in.Path)
	switch {
	case err == nil && info.IsDir():
		return Result{}, fmt.Errorf("%s is a directory: %w", in.Path, system.ErrExists)
	case err == nil && !info.IsSymlink() && info.Perm() == in.Mode.FileMode().Perm() && ownedBy(info, in.Owner):
		current, err := f.ReadFile(ctx, in.Path, maxFileContent)
		if err == nil && bytes.Equal(current, in.Content) {
			env.remember(ctx, ledgerFile, in.Path, in.Content)
			return Unchanged(), nil
		}
	case err != nil && !errors.Is(err, system.ErrNotFound):
		return Result{}, err
	}
	if env.Check {
		return Changed(effect), nil
	}
	if err := f.WriteFile(ctx, in.Path, in.Content, in.Mode.FileMode(), in.Owner); err != nil {
		return Result{}, err
	}
	env.remember(ctx, ledgerFile, in.Path, in.Content)
	return Changed(effect), nil
}

// checkGuardedFile validates a file a module's operation writes inside a
// directory it guards, with WriteGuarded: below the write roots, inside a
// guarded directory and root's alone, so nobody but root can change it
// once it is written. What the file says is the operation's to check.
func checkGuardedFile(in WriteFileInput) error {
	if err := checkManaged(in.Path); err != nil {
		return err
	}
	if guardOf(in.Path) != inGuarded {
		return fmt.Errorf("%s isn't inside a guarded directory", in.Path)
	}
	if len(in.Content) > maxFileContent {
		return fmt.Errorf("content is larger than %d bytes", maxFileContent)
	}
	if err := checkFileMode(in.Mode, false); err != nil {
		return err
	}
	if err := checkOwner(in.Owner); err != nil {
		return err
	}
	if !rootsOnly(in.Mode, in.Owner) {
		return fmt.Errorf("%s is in a guarded directory, so it is root's and only root may change it", in.Path)
	}
	return nil
}

// WriteGuarded writes a file inside a guarded directory for the operation
// of the module that guards it, once that operation has checked what the
// file says, as WriteFile writes others: nothing happens when the file is
// as asked, and the drift ledger keeps what was written.
func WriteGuarded(ctx context.Context, env *Env, in WriteFileInput) (Result, error) {
	if err := checkGuardedFile(in); err != nil {
		return Result{}, fmt.Errorf("%w: %w", err, system.ErrInvalid)
	}
	f, err := beneathRoot(env.System.Files, in.Path, false)
	if err != nil {
		return Result{}, err
	}
	return writeFileVia(ctx, env, f, in)
}

func ownedBy(info system.FileInfo, o system.Owner) bool {
	user, group := o.User, o.Group
	if user == "" {
		user = "root"
	}
	if group == "" {
		if o.User != "" {
			// The user's primary group; the adapter resolves it on write.
			return info.Owner == user
		}
		group = "root"
	}
	return info.Owner == user && info.Group == group
}

// EnsureDirInput creates a directory.
type EnsureDirInput struct {
	Path  string       `json:"path" doc:"Absolute path of the directory"`
	Mode  Mode         `json:"mode" doc:"Permission bits in octal, such as 0755"`
	Owner system.Owner `json:"owner,omitzero" doc:"Owner; root when empty"`
	// Parents creates missing parent directories, owned by root with mode
	// 0755.
	Parents bool `json:"parents,omitempty" doc:"Create missing parent directories"`
}

// Validate implements Input.
func (in EnsureDirInput) Validate() error {
	if err := checkManaged(in.Path); err != nil {
		return err
	}
	if err := checkFileMode(in.Mode, true); err != nil {
		return err
	}
	if err := checkOwner(in.Owner); err != nil {
		return err
	}
	// Directories at, in and above a guarded one are root's, so nobody
	// else can put anything in them or move them aside, and so are those
	// above a private one, which nobody may move aside to put their own
	// in its place.
	if guardOf(in.Path) != unguarded && !rootsOnly(in.Mode, in.Owner) {
		return fmt.Errorf("%s is guarded or holds a guarded directory, so it is root's and only root may change it", in.Path)
	}
	if holdsPrivate(in.Path) && !rootsOnly(in.Mode, in.Owner) {
		return fmt.Errorf("%s holds a private directory, so it is root's and only root may change it", in.Path)
	}
	return nil
}

// EnsureDir makes sure a directory exists with the given mode and owner.
var EnsureDir = Register(Def[EnsureDirInput, Result]{
	Name:        "EnsureDir",
	Summary:     "Create a directory",
	Description: "Creates a directory, or fixes the mode and owner of an existing one. The core's own directories, such as /run/racksail, stay as the installer made them.",
	Effects: func(in EnsureDirInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "mkdir", Target: in.Path}}
	},
	Run: func(ctx context.Context, env *Env, in EnsureDirInput) (Result, error) {
		res, err := ensureDir(ctx, env, in)
		if errors.Is(err, system.ErrExists) {
			// Another operation made it since ensureDir looked, for
			// something that needs the same directory.
			return ensureDir(ctx, env, in)
		}
		return res, err
	},
})

func ensureDir(ctx context.Context, env *Env, in EnsureDirInput) (Result, error) {
	f, err := beneathRoot(env.System.Files, in.Path, false)
	if err != nil {
		return Result{}, err
	}
	// The core's own roots are as the installer and the agent's unit
	// made them; nobody outside the agent's process changes them.
	platformRoot := slices.Contains(platformRoots, in.Path) && !env.InProcess
	info, err := f.Stat(ctx, in.Path)
	if err == nil {
		if !info.IsDir() {
			return Result{}, fmt.Errorf("%s exists and isn't a directory: %w", in.Path, system.ErrExists)
		}
		want := in.Mode.FileMode()
		sameMode := info.Perm() == want.Perm() && info.Mode&fs.ModeSticky == want&fs.ModeSticky
		if sameMode && ownedBy(info, in.Owner) {
			return Unchanged(), nil
		}
		if platformRoot {
			return Result{}, ErrNotAllowed.New("op", "EnsureDir", "target", in.Path)
		}
		effect := system.Effect{Type: system.EffectFile, Action: "chmod", Target: in.Path}
		if env.Check {
			return Changed(effect), nil
		}
		if err := f.Chown(ctx, in.Path, in.Owner); err != nil {
			return Result{}, err
		}
		if err := f.Chmod(ctx, in.Path, in.Mode.FileMode()); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	}
	if !errors.Is(err, system.ErrNotFound) {
		return Result{}, err
	}
	if platformRoot && !rootsOnly(in.Mode, in.Owner) {
		return Result{}, ErrNotAllowed.New("op", "EnsureDir", "target", in.Path)
	}
	var missing []string
	if in.Parents {
		for dir := path.Dir(in.Path); checkManaged(dir) == nil; dir = path.Dir(dir) {
			if _, err := f.Stat(ctx, dir); err == nil {
				break
			}
			missing = append([]string{dir}, missing...)
		}
	}
	var effects []system.Effect
	for _, dir := range append(missing, in.Path) {
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "mkdir", Target: dir})
	}
	if env.Check {
		return Changed(effects...), nil
	}
	for _, dir := range missing {
		if err := f.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return Result{}, err
		}
	}
	if err := f.Mkdir(ctx, in.Path, in.Mode.FileMode(), in.Owner); err != nil {
		return Result{}, err
	}
	return Changed(effects...), nil
}

// RemovePathInput removes a file or directory.
type RemovePathInput struct {
	Path      string `json:"path" doc:"Absolute path to remove"`
	Recursive bool   `json:"recursive,omitempty" doc:"Remove a directory with everything in it"`
}

// Validate implements Input. Removing never puts anything where a
// guarded directory was, since only root's own directories can be made
// there again, so it is allowed at and above one, and inside one of
// releases. Inside a directory of files its module checks, such as keys,
// it isn't: each file there is one root reads, which only the module's
// own operations change. A private directory is its module's alone to
// remove, with what it holds.
func (in RemovePathInput) Validate() error {
	if err := checkManaged(in.Path); err != nil {
		return err
	}
	if isWriteRoot(in.Path) {
		return fmt.Errorf("%s is a Racksail root directory and can't be removed", in.Path)
	}
	if guardOf(in.Path) == inGuarded && checkedFiles(in.Path) {
		return errGuarded(in.Path)
	}
	if in.Recursive && holdsPrivate(in.Path) {
		return errPrivate(in.Path)
	}
	return nil
}

// RemovePath deletes a file, a link or a directory.
var RemovePath = Register(Def[RemovePathInput, Result]{
	Name:        "RemovePath",
	Summary:     "Remove a file or directory",
	Description: "Removes a file, a symbolic link or a directory. Directories must be empty unless recursive is set.",
	Effects: func(in RemovePathInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: in.Path, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in RemovePathInput) (Result, error) {
		f, err := beneathRoot(env.System.Files, in.Path, false)
		if err != nil {
			return Result{}, err
		}
		if _, err := f.Stat(ctx, in.Path); errors.Is(err, system.ErrNotFound) {
			env.forget(ctx, in.Path)
			return Unchanged(), nil
		} else if err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: in.Path, Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		if in.Recursive {
			err = f.RemoveAll(ctx, in.Path)
		} else {
			err = f.Remove(ctx, in.Path)
		}
		if err != nil {
			return Result{}, err
		}
		env.forget(ctx, in.Path)
		return Changed(effect), nil
	},
})

// EnsureSymlinkInput creates a symbolic link.
type EnsureSymlinkInput struct {
	Path   string `json:"path" doc:"Where the link is"`
	Target string `json:"target" doc:"What the link points to"`
}

// Validate implements Input.
func (in EnsureSymlinkInput) Validate() error {
	if err := checkManaged(in.Path); err != nil {
		return err
	}
	if guardOf(in.Path) != unguarded && !releaseLink(in) {
		return errGuarded(in.Path)
	}
	if holdsPrivate(in.Path) {
		return errPrivate(in.Path)
	}
	if mountPointParent(path.Dir(in.Path)) {
		return fmt.Errorf("%s is where data disks are mounted, so it holds directories only", path.Dir(in.Path))
	}
	target := in.Target
	if !path.IsAbs(target) {
		target = path.Join(path.Dir(in.Path), target)
	}
	return checkRead(path.Clean(target))
}

// releaseLink reports whether a link is the one the generic operations
// make inside a guarded directory: a line of a directory of releases
// pointing at a release a pinned archive unpacks into beside it, such as
// 0.9 at 0.9.5. It never replaces a release, and never links a file, so
// it can't make a name root reads, such as a daemon's settings, lead to
// one the panel chose.
func releaseLink(in EnsureSymlinkInput) bool {
	dir, t := path.Dir(in.Path), in.Target
	if guardOf(dir) != atGuarded || checkedFiles(dir) || t == "" || t == "." || t == ".." || strings.Contains(t, "/") {
		return false
	}
	return pinnedRelease(path.Join(dir, t)) && !pinnedRelease(in.Path)
}

// checkRelease makes sure a line's link in a guarded directory points at
// a release directory, which the archive's own step installs first: a
// preview may come before it, so a missing one is left to the step.
func checkRelease(ctx context.Context, env *Env, f system.Files, in EnsureSymlinkInput) error {
	target := path.Join(path.Dir(in.Path), in.Target)
	info, err := f.Stat(ctx, target)
	switch {
	case errors.Is(err, system.ErrNotFound) && env.Check:
		return nil
	case errors.Is(err, system.ErrNotFound):
		return fmt.Errorf("the release %s isn't installed: %w", target, err)
	case err != nil:
		return err
	case info.IsSymlink() || !info.IsDir():
		return fmt.Errorf("%s isn't a release's directory: %w", target, system.ErrInvalid)
	}
	return nil
}

// EnsureSymlink points a symbolic link at a target, replacing an existing
// link with a different target. Releases switch atomically this way.
var EnsureSymlink = Register(Def[EnsureSymlinkInput, Result]{
	Name:        "EnsureSymlink",
	Summary:     "Point a symbolic link at a target",
	Description: "Creates a symbolic link, or repoints an existing one. Regular files and directories are never replaced.",
	Effects: func(in EnsureSymlinkInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "link", Target: in.Path, Detail: in.Target}}
	},
	Run: func(ctx context.Context, env *Env, in EnsureSymlinkInput) (Result, error) {
		f, err := beneathRoot(env.System.Files, in.Path, false)
		if err != nil {
			return Result{}, err
		}
		if guardOf(in.Path) != unguarded {
			if err := checkRelease(ctx, env, f, in); err != nil {
				return Result{}, err
			}
		}
		effect := system.Effect{Type: system.EffectFile, Action: "link", Target: in.Path, Detail: in.Target}
		info, err := f.Stat(ctx, in.Path)
		switch {
		case err == nil && info.IsSymlink() && info.Target == in.Target:
			return Unchanged(), nil
		case err == nil && !info.IsSymlink():
			return Result{}, fmt.Errorf("%s exists and isn't a symbolic link: %w", in.Path, system.ErrExists)
		case err != nil && !errors.Is(err, system.ErrNotFound):
			return Result{}, err
		}
		if env.Check {
			return Changed(effect), nil
		}
		if err == nil {
			// Build the new link beside the old one and rename it over, so the
			// link is never missing.
			tmp := in.Path + ".racksail-new"
			if err := f.Remove(ctx, tmp); err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, err
			}
			if err := f.Symlink(ctx, in.Target, tmp); err != nil {
				return Result{}, err
			}
			if err := f.Rename(ctx, tmp, in.Path); err != nil {
				return Result{}, err
			}
			return Changed(effect), nil
		}
		if err := f.Symlink(ctx, in.Target, in.Path); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// ReadFileInput reads a file.
type ReadFileInput struct {
	Path     string `json:"path" doc:"Absolute path of the file"`
	MaxBytes int64  `json:"maxBytes,omitempty" doc:"Fail when the file is larger; defaults to 16 MiB"`
}

// Validate implements Input.
func (in ReadFileInput) Validate() error {
	if in.MaxBytes < 0 || in.MaxBytes > maxFileContent {
		return fmt.Errorf("maxBytes must be at most %d", maxFileContent)
	}
	return checkRead(in.Path)
}

// FileContent is the contents of a file.
type FileContent struct {
	Content []byte `json:"content"`
}

// ReadFile returns the contents of a regular file, reached without
// following a symbolic link anywhere below its managed root.
var ReadFile = Register(Def[ReadFileInput, FileContent]{
	Name:     "ReadFile",
	Summary:  "Read a file",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in ReadFileInput) (FileContent, error) {
		limit := in.MaxBytes
		if limit == 0 {
			limit = 16 << 20
		}
		f, err := beneath(env, in.Path, true)
		if err != nil {
			return FileContent{}, err
		}
		data, err := f.ReadFile(ctx, in.Path, limit)
		return FileContent{Content: data}, err
	},
})

// PathInput names one path.
type PathInput struct {
	Path string `json:"path" doc:"Absolute path"`
}

// Validate implements Input.
func (in PathInput) Validate() error { return checkRead(in.Path) }

// PathInfo describes a path that may not exist.
type PathInfo struct {
	Exists bool            `json:"exists"`
	Info   system.FileInfo `json:"info,omitzero"`
}

// StatPath describes a path without following a symbolic link anywhere
// below its managed root.
var StatPath = Register(Def[PathInput, PathInfo]{
	Name:     "StatPath",
	Summary:  "Describe a file or directory",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in PathInput) (PathInfo, error) {
		f, err := beneath(env, in.Path, true)
		if err != nil {
			return PathInfo{}, err
		}
		info, err := f.Stat(ctx, in.Path)
		if errors.Is(err, system.ErrNotFound) {
			return PathInfo{}, nil
		}
		return PathInfo{Exists: err == nil, Info: info}, err
	},
})

// DirListing lists a directory.
type DirListing struct {
	Entries []system.FileInfo `json:"entries"`
}

// ListDir lists the entries of a directory.
var ListDir = Register(Def[PathInput, DirListing]{
	Name:     "ListDir",
	Summary:  "List a directory",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in PathInput) (DirListing, error) {
		f, err := beneath(env, in.Path, true)
		if err != nil {
			return DirListing{}, err
		}
		entries, err := f.ReadDir(ctx, in.Path)
		if entries == nil {
			entries = []system.FileInfo{}
		}
		return DirListing{Entries: entries}, err
	},
})
