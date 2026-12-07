package files

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// PathInput names a path within an account's files.
type PathInput struct {
	accountInput
	Path string `json:"path,omitempty" doc:"The path within the account's files; the account's folder when empty"`
}

// Validate implements agent.Input.
func (in PathInput) Validate() error {
	if err := in.check(); err != nil {
		return err
	}
	return checkRel("path", in.Path)
}

// Listing is a folder's entries.
type Listing struct {
	Path      string  `json:"path" doc:"The folder, within the account's files"`
	Folder    Entry   `json:"folder" doc:"The folder itself"`
	Entries   []Entry `json:"entries" doc:"What is in it, folders first, then by name"`
	Truncated bool    `json:"truncated,omitempty" doc:"Whether the folder has more entries than a listing shows"`
}

// List lists a folder of an account's files.
var List = agent.Register(agent.Def[PathInput, Listing]{
	Name:        "files.List",
	Summary:     "List a folder of an account's files",
	Description: "Lists a folder within an account's directory as the account's user would see it, without following symbolic links.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in PathInput) (Listing, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return Listing{}, err
		}
		info, err := a.readable(ctx, in.Path)
		if err != nil {
			return Listing{}, err
		}
		if !info.IsDir() {
			return Listing{}, ErrNotDir.New("path", shown(in.Path))
		}
		children, err := a.reads.ReadDir(ctx, a.abs(in.Path))
		if err != nil {
			return Listing{}, readErr(in.Path, err)
		}
		out := Listing{Path: in.Path, Folder: a.entryOf(in.Path, info), Entries: []Entry{}}
		for _, c := range children {
			name := path.Base(c.Path)
			rel := path.Join(in.Path, name)
			if (in.Path == "" && name == trashDir) || strings.HasPrefix(name, system.TreeTempPrefix) {
				continue
			}
			if len(out.Entries) == maxListing {
				out.Truncated = true
				break
			}
			out.Entries = append(out.Entries, a.entryOf(rel, c))
		}
		sortEntries(out.Entries)
		return out, nil
	},
})

// sortEntries puts folders first, then sorts by name.
func sortEntries(entries []Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		fi, fj := entries[i].Type == "folder", entries[j].Type == "folder"
		if fi != fj {
			return fi
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}

// Stat describes one path of an account's files.
var Stat = agent.Register(agent.Def[PathInput, Entry]{
	Name:     "files.Stat",
	Summary:  "Describe a file of an account",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in PathInput) (Entry, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return Entry{}, err
		}
		info, err := a.stat(ctx, in.Path)
		if err != nil {
			return Entry{}, err
		}
		return a.entryOf(in.Path, info), nil
	},
})

// ReadInput reads a file of an account, or a piece of it.
type ReadInput struct {
	PathInput
	Offset int64 `json:"offset,omitempty" doc:"Where to start reading, in bytes"`
	Length int64 `json:"length,omitempty" doc:"How many bytes to read, up to 4 MiB; 4 MiB when zero"`
	// Version reads the file as a snapshot has it.
	Version string `json:"version,omitempty" doc:"A snapshot to read the file from, as files.Versions lists them; the file as it is now when empty"`
}

// Validate implements agent.Input.
func (in ReadInput) Validate() error {
	if err := in.PathInput.Validate(); err != nil {
		return err
	}
	switch {
	case in.Path == "":
		return fmt.Errorf("a file to read is needed")
	case in.Offset < 0 || in.Length < 0 || in.Length > maxRead:
		return fmt.Errorf("a read starts at 0 or later and takes up to %d bytes", maxRead)
	case in.Version != "" && !versionPattern.MatchString(in.Version):
		return fmt.Errorf("%q isn't a snapshot", in.Version)
	}
	return nil
}

// FileContent is what a read returned.
type FileContent struct {
	Content []byte    `json:"content" doc:"The bytes read, base64-encoded"`
	Size    int64     `json:"size" doc:"The whole file's size in bytes"`
	ModTime time.Time `json:"modTime" doc:"When the file last changed"`
	// SHA256 is the whole file's, when the read covered all of it.
	SHA256 string `json:"sha256,omitempty" doc:"The SHA-256 of the whole file, when the read covered all of it"`
	// Binary says the start of what was read doesn't look like text.
	Binary bool `json:"binary,omitempty" doc:"Whether what was read looks like binary data rather than text"`
}

// Read reads a file of an account, as it is or as a snapshot has it.
var Read = agent.Register(agent.Def[ReadInput, FileContent]{
	Name:        "files.Read",
	Summary:     "Read a file of an account",
	Description: "Reads a file, or up to 4 MiB of it from an offset, as the account's user may, from the account's files or from a snapshot of them.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ReadInput) (FileContent, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return FileContent{}, err
		}
		files, dir := a.files, a.root
		if in.Version != "" {
			if files, dir, err = a.inVersion(env, a.snapshotRoots(ctx, env), in.Version); err != nil {
				return FileContent{}, err
			}
		}
		full := path.Join(dir, in.Path)
		info, err := files.Stat(ctx, full)
		if err != nil {
			if in.Version != "" && errors.Is(err, system.ErrNotFound) {
				return FileContent{}, ErrVersion.Wrap(err, "path", in.Path)
			}
			return FileContent{}, fileErr(in.Path, err)
		}
		if !info.Mode.IsRegular() {
			return FileContent{}, ErrNotFile.New("path", in.Path)
		}
		if err := a.reach(ctx, files, dir, in.Path); err != nil {
			return FileContent{}, err
		}
		if !a.may(info, accessRead) {
			return FileContent{}, ErrFileDenied.New("action", "read", "path", in.Path)
		}
		reads, err := a.readingAs(files)
		if err != nil {
			return FileContent{}, err
		}
		f, err := reads.OpenRandom(ctx, full)
		if err != nil {
			return FileContent{}, readErr(in.Path, err)
		}
		defer f.Close()
		size := f.Size()
		length := in.Length
		if length == 0 {
			length = maxRead
		}
		out := FileContent{Size: size, ModTime: info.ModTime.UTC(), Content: []byte{}}
		if in.Offset < size {
			buf := make([]byte, min(length, size-in.Offset))
			n, err := f.ReadAt(buf, in.Offset)
			if err != nil && !errors.Is(err, io.EOF) {
				return FileContent{}, err
			}
			out.Content = buf[:n]
		}
		if in.Offset == 0 && int64(len(out.Content)) == size {
			sum := sha256.Sum256(out.Content)
			out.SHA256 = hex.EncodeToString(sum[:])
		}
		out.Binary = looksBinary(out.Content)
		return out, nil
	},
})

// looksBinary reports whether data looks like something other than text:
// a NUL in its first 8000 bytes, as git decides.
func looksBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0
}

// WriteInput saves a file of an account whole.
type WriteInput struct {
	PathInput
	Content []byte `json:"content" doc:"The file's new contents, base64-encoded, up to 16 MiB"`
	// Create refuses to replace a file that is there.
	Create bool `json:"create,omitempty" doc:"Make a new file, refusing one that is there already"`
	// Expect is the SHA-256 of the contents the editor started from.
	Expect string `json:"expect,omitempty" doc:"The SHA-256 of the contents the change started from; when the file has other contents now, nothing is written"`
	Mode   uint32 `json:"mode,omitempty" doc:"The permission bits of a new file, such as 420 for 0644; a file that is there keeps its own"`
}

var sha256Pattern = lazyregexp.New(`^[0-9a-f]{64}$`)

// Validate implements agent.Input.
func (in WriteInput) Validate() error {
	if err := in.PathInput.Validate(); err != nil {
		return err
	}
	switch {
	case in.Path == "" || inTrash(in.Path):
		return fmt.Errorf("a file to write is needed, outside the trash")
	case len(in.Content) > maxWrite:
		return fmt.Errorf("a file saved whole is up to %d bytes", maxWrite)
	case in.Expect != "" && !sha256Pattern.MatchString(in.Expect):
		return fmt.Errorf("the expected SHA-256 is 64 hexadecimal digits")
	case in.Mode&^0o777 != 0:
		return fmt.Errorf("permission bits are up to 0777")
	}
	return nil
}

// Write saves a file of an account.
var Write = agent.Register(agent.Def[WriteInput, Entry]{
	Name:    "files.Write",
	Summary: "Save a file of an account",
	Description: "Writes a file whole, as the account's user, replacing it in one step so nothing sees half of it. A file that changed since the " +
		"contents the change started from is left alone.",
	Effects: func(in WriteInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: path.Join(system.AccountDir(in.Account), in.Path), DiskBytes: int64(len(in.Content))}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WriteInput) (Entry, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return Entry{}, err
		}
		dir, err := a.folder(ctx, parentOf(in.Path))
		if err != nil {
			return Entry{}, err
		}
		mode := fs.FileMode(in.Mode)
		if mode == 0 {
			mode = 0o644
		}
		info, err := a.files.Stat(ctx, a.abs(in.Path))
		switch {
		case err == nil && in.Create:
			return Entry{}, ErrFileExists.New("path", in.Path)
		case err == nil && !info.Mode.IsRegular():
			return Entry{}, ErrNotFile.New("path", in.Path)
		case err == nil:
			// The new contents replace the file in one step.
			if !a.may(info, accessWrite) || !a.mayUnlink(dir, info) {
				return Entry{}, ErrFileDenied.New("action", "write", "path", in.Path)
			}
			if in.Expect != "" {
				if sum, err := fileSum(ctx, a.files, a.abs(in.Path)); err != nil {
					return Entry{}, fileErr(in.Path, err)
				} else if sum != in.Expect {
					return Entry{}, ErrFileChanged.New("path", in.Path)
				}
			}
			mode = info.Mode.Perm()
		case !errors.Is(err, system.ErrNotFound):
			return Entry{}, fileErr(in.Path, err)
		}
		if env.Check {
			return Entry{Path: in.Path, Name: path.Base(in.Path), Type: "file", Size: int64(len(in.Content)), Mode: uint32(mode)}, nil
		}
		if err := a.files.WriteFile(ctx, a.abs(in.Path), in.Content, mode, a.owner()); err != nil {
			return Entry{}, fileErr(in.Path, err)
		}
		return statEntry(ctx, a, in.Path)
	},
})

// parentOf returns the folder a path is in, "" for the account's top.
func parentOf(rel string) string {
	d := path.Dir(rel)
	if d == "." || d == "/" {
		return ""
	}
	return d
}

// fileSum returns the SHA-256 of a file.
func fileSum(ctx context.Context, files system.Files, p string) (string, error) {
	f, err := files.Open(ctx, p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func statEntry(ctx context.Context, a accountFS, rel string) (Entry, error) {
	info, err := a.stat(ctx, rel)
	if err != nil {
		return Entry{}, err
	}
	return a.entryOf(rel, info), nil
}

// MakeDirInput makes a folder in an account's files.
type MakeDirInput struct {
	PathInput
	// Parents makes the folders above it that are missing too.
	Parents bool   `json:"parents,omitempty" doc:"Make the folders above it that aren't there too"`
	Mode    uint32 `json:"mode,omitempty" doc:"The permission bits of the folders made, such as 493 for 0755"`
}

// Validate implements agent.Input.
func (in MakeDirInput) Validate() error {
	if err := in.PathInput.Validate(); err != nil {
		return err
	}
	if in.Path == "" || inTrash(in.Path) {
		return fmt.Errorf("a folder to make is needed, outside the trash")
	}
	if in.Mode&^0o777 != 0 {
		return fmt.Errorf("permission bits are up to 0777")
	}
	return nil
}

// MakeDir makes a folder in an account's files.
var MakeDir = agent.Register(agent.Def[MakeDirInput, agent.Result]{
	Name:        "files.MakeDir",
	Summary:     "Make a folder in an account's files",
	Description: "Makes a folder, and with parents the folders above it that are missing, as the account's user. A folder that is there is left as it is.",
	Effects: func(in MakeDirInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "mkdir", Target: path.Join(system.AccountDir(in.Account), in.Path)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in MakeDirInput) (agent.Result, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "mkdir", Target: a.abs(in.Path)}
		var missing []string
		for d := in.Path; d != ""; d = parentOf(d) {
			info, err := a.files.Stat(ctx, a.abs(d))
			if err == nil {
				if !info.IsDir() {
					return agent.Result{}, ErrNotDir.New("path", d)
				}
				break
			}
			if !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, fileErr(d, err)
			}
			missing = append([]string{d}, missing...)
			if !in.Parents {
				break
			}
		}
		if len(missing) == 0 {
			return agent.Unchanged(), nil
		}
		if err := a.writableDir(ctx, parentOf(missing[0])); err != nil {
			return agent.Result{}, err
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		mode := fs.FileMode(in.Mode)
		if mode == 0 {
			mode = 0o755
		}
		for _, d := range missing {
			if err := a.files.Mkdir(ctx, a.abs(d), mode|0o700, a.owner()); err != nil && !errors.Is(err, system.ErrExists) {
				return agent.Result{}, fileErr(d, err)
			}
		}
		return agent.Changed(effect), nil
	},
})

// MoveInput moves or renames something within an account's files.
type MoveInput struct {
	accountInput
	From string `json:"from" doc:"What to move, within the account's files"`
	To   string `json:"to" doc:"Where it goes, within the account's files: its new path, not the folder it goes into"`
	// Replace replaces a file at To; a folder there is never replaced.
	Replace bool `json:"replace,omitempty" doc:"Replace a file that is where it goes"`
}

// Validate implements agent.Input.
func (in MoveInput) Validate() error {
	if err := in.check(); err != nil {
		return err
	}
	for what, p := range map[string]string{"from": in.From, "to": in.To} {
		if err := checkRel(what, p); err != nil {
			return err
		}
		if p == "" {
			return fmt.Errorf("the account's folder itself can't be moved or replaced")
		}
		// What is in the trash comes out with Restore, which knows where
		// it was, and goes in with Trash, which remembers it.
		if inTrash(p) {
			return fmt.Errorf("nothing is moved into or out of the trash; trash it or restore it instead")
		}
	}
	return nil
}

// Move moves or renames a file or folder within an account's files.
var Move = agent.Register(agent.Def[MoveInput, Entry]{
	Name:        "files.Move",
	Summary:     "Move or rename an account's file",
	Description: "Moves or renames a file or folder within an account's files, as the account's user may.",
	Effects: func(in MoveInput) []system.Effect {
		root := system.AccountDir(in.Account)
		return []system.Effect{{Type: system.EffectFile, Action: "move", Target: path.Join(root, in.To), Detail: path.Join(root, in.From)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in MoveInput) (Entry, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return Entry{}, err
		}
		if in.From == in.To {
			return statEntry(ctx, a, in.From)
		}
		if strings.HasPrefix(in.To, in.From+"/") {
			return Entry{}, ErrIntoItself.New("path", in.From)
		}
		info, err := a.stat(ctx, in.From)
		if err != nil {
			return Entry{}, err
		}
		from, err := a.folder(ctx, parentOf(in.From))
		if err != nil {
			return Entry{}, err
		}
		to, err := a.folder(ctx, parentOf(in.To))
		if err != nil {
			return Entry{}, err
		}
		// As the kernel has it, a folder that moves to another folder
		// needs writing too, since its entry for its parent changes.
		if !a.mayUnlink(from, info) || info.IsDir() && parentOf(in.From) != parentOf(in.To) && !a.may(info, accessWrite) {
			return Entry{}, ErrFileDenied.New("action", "move", "path", in.From)
		}
		if there, err := a.files.Stat(ctx, a.abs(in.To)); err == nil {
			if !in.Replace || there.IsDir() || info.IsDir() {
				return Entry{}, ErrFileExists.New("path", in.To)
			}
			if !a.mayUnlink(to, there) {
				return Entry{}, ErrFileDenied.New("action", "write", "path", in.To)
			}
		} else if !errors.Is(err, system.ErrNotFound) {
			return Entry{}, fileErr(in.To, err)
		}
		if env.Check {
			return a.entryOf(in.To, info), nil
		}
		if err := a.files.Rename(ctx, a.abs(in.From), a.abs(in.To)); err != nil {
			return Entry{}, fileErr(in.From, err)
		}
		return statEntry(ctx, a, in.To)
	},
})

// CopyInput copies something within an account's files.
type CopyInput struct {
	accountInput
	From string `json:"from" doc:"What to copy, within the account's files"`
	To   string `json:"to" doc:"Where the copy goes: its path, not the folder it goes into"`
}

// Validate implements agent.Input.
func (in CopyInput) Validate() error {
	if err := in.check(); err != nil {
		return err
	}
	for what, p := range map[string]string{"from": in.From, "to": in.To} {
		if err := checkRel(what, p); err != nil {
			return err
		}
		if p == "" {
			return fmt.Errorf("the account's folder itself can't be copied or replaced")
		}
		if inTrash(p) {
			return fmt.Errorf("nothing is copied into or out of the trash; restore it first")
		}
	}
	return nil
}

// CopyResult says what a copy copied.
type CopyResult struct {
	agent.Result
	Entry Entry `json:"entry" doc:"The copy"`
	Files int   `json:"files" doc:"How many files were copied"`
	Bytes int64 `json:"bytes" doc:"How many bytes were copied"`
}

// maxCopyEntries bounds what one copy takes.
const maxCopyEntries = 200000

// Copy copies a file or folder within an account's files.
var Copy = agent.Register(agent.Def[CopyInput, CopyResult]{
	Name:    "files.Copy",
	Summary: "Copy an account's file or folder",
	Description: "Copies a file, or a folder with everything in it, within an account's files as the account's user. Symbolic links are " +
		"copied as links when they point within the account's files, and left out otherwise; nothing is ever followed.",
	Effects: func(in CopyInput) []system.Effect {
		root := system.AccountDir(in.Account)
		return []system.Effect{{Type: system.EffectFile, Action: "copy", Target: path.Join(root, in.To), Detail: path.Join(root, in.From)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in CopyInput) (CopyResult, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return CopyResult{}, err
		}
		if in.To == in.From || strings.HasPrefix(in.To, in.From+"/") {
			return CopyResult{}, ErrIntoItself.New("path", in.From)
		}
		info, err := a.readable(ctx, in.From)
		if err != nil {
			return CopyResult{}, err
		}
		if err := a.writableDir(ctx, parentOf(in.To)); err != nil {
			return CopyResult{}, err
		}
		if _, err := a.files.Stat(ctx, a.abs(in.To)); err == nil {
			return CopyResult{}, ErrFileExists.New("path", in.To)
		} else if !errors.Is(err, system.ErrNotFound) {
			return CopyResult{}, fileErr(in.To, err)
		}
		effect := system.Effect{Type: system.EffectFile, Action: "copy", Target: a.abs(in.To), Detail: a.abs(in.From)}
		if env.Check {
			return CopyResult{Result: agent.Changed(effect), Entry: a.entryOf(in.To, info)}, nil
		}
		out := CopyResult{Result: agent.Changed(effect)}
		entries := 0
		var copyOne func(from, to string, info system.FileInfo) error
		copyOne = func(from, to string, info system.FileInfo) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if entries++; entries > maxCopyEntries {
				return ErrTooLarge.New("path", in.From, "limit", maxCopyEntries)
			}
			switch {
			case info.IsDir():
				if !a.may(info, accessRead|accessExecute) {
					return ErrFileDenied.New("action", "read", "path", from)
				}
				if err := a.files.Mkdir(ctx, a.abs(to), info.Mode.Perm()|0o700, a.owner()); err != nil {
					return fileErr(to, err)
				}
				children, err := a.reads.ReadDir(ctx, a.abs(from))
				if err != nil {
					return readErr(from, err)
				}
				for _, c := range children {
					name := path.Base(c.Path)
					if err := copyOne(path.Join(from, name), path.Join(to, name), c); err != nil {
						return err
					}
				}
			case info.IsSymlink():
				if system.LinkStaysInside(to, info.Target) {
					if err := a.files.Symlink(ctx, info.Target, a.abs(to)); err != nil {
						return fileErr(to, err)
					}
				}
			case info.Mode.IsRegular():
				if !a.may(info, accessRead) {
					return ErrFileDenied.New("action", "read", "path", from)
				}
				f, err := a.reads.Open(ctx, a.abs(from))
				if err != nil {
					return readErr(from, err)
				}
				counted := &countingReader{r: f}
				err = a.files.WriteFrom(ctx, a.abs(to), counted, info.Mode.Perm(), a.owner())
				f.Close()
				if err != nil {
					return fileErr(to, err)
				}
				out.Files++
				out.Bytes += counted.n
			}
			return nil
		}
		if err := copyOne(in.From, in.To, info); err != nil {
			return out, err
		}
		entry, err := statEntry(ctx, a, in.To)
		out.Entry = entry
		return out, err
	},
})

// countingReader counts what passes through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// Remove deletes a file or folder of an account for good.
var Remove = agent.Register(agent.Def[PathInput, agent.Result]{
	Name:    "files.Remove",
	Summary: "Delete an account's file for good",
	Description: "Deletes a file, or a folder with everything in it, without keeping it in the trash, when the account's user could delete " +
		"all of it itself.",
	Effects: func(in PathInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "remove", Target: path.Join(system.AccountDir(in.Account), in.Path), Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PathInput) (agent.Result, error) {
		if in.Path == "" {
			return agent.Result{}, ErrBadPath.New("path", shown(in.Path))
		}
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return agent.Result{}, err
		}
		info, err := a.files.Stat(ctx, a.abs(in.Path))
		if errors.Is(err, system.ErrNotFound) {
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, fileErr(in.Path, err)
		}
		dir, err := a.folder(ctx, parentOf(in.Path))
		if err != nil {
			return agent.Result{}, err
		}
		if err := a.removable(ctx, dir, in.Path, info); err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "remove", Target: a.abs(in.Path), Destructive: true}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := a.files.RemoveAll(ctx, a.abs(in.Path)); err != nil {
			return agent.Result{}, fileErr(in.Path, err)
		}
		return agent.Changed(effect), nil
	},
})

// TrashItem is something deleted that the trash keeps.
type TrashItem struct {
	ID string `json:"id" doc:"The item, as restoring and deleting it for good name it"`
	// Path is where it was.
	Path      string    `json:"path" doc:"Where it was within the account's files"`
	Type      string    `json:"type" enum:"file,folder,link,other" doc:"What it is"`
	Size      int64     `json:"size" doc:"Its size in bytes; a folder's own entry only"`
	DeletedAt time.Time `json:"deletedAt" doc:"When it was deleted"`
	DeletedBy string    `json:"deletedBy,omitempty" doc:"Who deleted it"`
}

// trashInfo is what the trash keeps beside an item.
type trashInfo struct {
	Path      string    `json:"path"`
	DeletedAt time.Time `json:"deletedAt"`
	DeletedBy string    `json:"deletedBy,omitempty"`
}

var trashIDPattern = lazyregexp.New(`^[0-9]{14}-[0-9a-f]{8}$`)

// trashItemDir is where an item's directory is in the trash.
func trashItemDir(id string) string { return path.Join(trashDir, id) }

// TrashInput puts something in an account's trash.
type TrashInput struct {
	PathInput
	By string `json:"by,omitempty" maxLength:"200" doc:"Who deletes it, as the trash shows it"`
}

// Validate implements agent.Input.
func (in TrashInput) Validate() error {
	if err := in.PathInput.Validate(); err != nil {
		return err
	}
	switch {
	case in.Path == "" || inTrash(in.Path):
		return fmt.Errorf("something outside the trash is needed")
	case strings.ContainsAny(in.By, "\r\n\x00"):
		return fmt.Errorf("who deletes it is one line")
	}
	return nil
}

// Trash moves a file or folder of an account into its trash.
var Trash = agent.Register(agent.Def[TrashInput, TrashItem]{
	Name:    "files.Trash",
	Summary: "Put an account's file in the trash",
	Description: "Moves a file or folder into the trash at the top of the account's files, where it stays until it is restored or the trash is " +
		"emptied, which happens on its own after the days the module's settings keep it. Only what the account's user could delete itself " +
		"goes in.",
	Effects: func(in TrashInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "move", Target: path.Join(system.AccountDir(in.Account), trashDir), Detail: path.Join(system.AccountDir(in.Account), in.Path)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in TrashInput) (TrashItem, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return TrashItem{}, err
		}
		info, err := a.stat(ctx, in.Path)
		if err != nil {
			return TrashItem{}, err
		}
		parent, err := a.folder(ctx, parentOf(in.Path))
		if err != nil {
			return TrashItem{}, err
		}
		// What goes in the trash is deleted for good once it is emptied.
		if err := a.removable(ctx, parent, in.Path, info); err != nil {
			return TrashItem{}, err
		}
		now := time.Now().UTC()
		id := now.Format("20060102150405") + "-" + randomHex(4)
		item := TrashItem{ID: id, Path: in.Path, Type: a.entryOf(in.Path, info).Type, Size: info.Size, DeletedAt: now, DeletedBy: in.By}
		if env.Check {
			return item, nil
		}
		if err := ensureTrash(ctx, a); err != nil {
			return TrashItem{}, err
		}
		dir := trashItemDir(id)
		if err := a.files.Mkdir(ctx, a.abs(dir), 0o700, a.owner()); err != nil {
			return TrashItem{}, fileErr(dir, err)
		}
		meta, err := json.Marshal(trashInfo{Path: in.Path, DeletedAt: now, DeletedBy: in.By})
		if err != nil {
			return TrashItem{}, err
		}
		if err := a.files.WriteFile(ctx, a.abs(path.Join(dir, "info.json")), meta, 0o600, a.owner()); err != nil {
			return TrashItem{}, fileErr(dir, err)
		}
		if err := a.files.Rename(ctx, a.abs(in.Path), a.abs(path.Join(dir, "item"))); err != nil {
			_ = a.files.RemoveAll(ctx, a.abs(dir))
			return TrashItem{}, fileErr(in.Path, err)
		}
		return item, nil
	},
})

// ensureTrash makes the trash's folder, which only the account's user
// reads.
func ensureTrash(ctx context.Context, a accountFS) error {
	info, err := a.files.Stat(ctx, a.abs(trashDir))
	switch {
	case err == nil && info.IsDir():
		return nil
	case err == nil:
		return ErrNotDir.New("path", trashDir)
	case !errors.Is(err, system.ErrNotFound):
		return fileErr(trashDir, err)
	}
	if err := a.files.Mkdir(ctx, a.abs(trashDir), 0o700, a.owner()); err != nil && !errors.Is(err, system.ErrExists) {
		return fileErr(trashDir, err)
	}
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// TrashListing is what an account's trash holds.
type TrashListing struct {
	Items []TrashItem `json:"items" doc:"What the trash holds, the latest first"`
	Bytes int64       `json:"bytes" doc:"How many bytes the files directly in the trash's items take"`
}

// ListTrash lists what an account's trash holds.
var ListTrash = agent.Register(agent.Def[PathInput, TrashListing]{
	Name:     "files.ListTrash",
	Summary:  "List an account's trash",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in PathInput) (TrashListing, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return TrashListing{}, err
		}
		out := TrashListing{Items: []TrashItem{}}
		items, err := trashItems(ctx, a)
		if err != nil {
			return out, err
		}
		for _, it := range items {
			out.Items = append(out.Items, it)
			out.Bytes += it.Size
		}
		return out, nil
	},
})

// trashItems reads the trash's items, the latest first. Items whose
// directory isn't one the trash made are left out.
func trashItems(ctx context.Context, a accountFS) ([]TrashItem, error) {
	children, err := a.files.ReadDir(ctx, a.abs(trashDir))
	if errors.Is(err, system.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fileErr(trashDir, err)
	}
	var out []TrashItem
	for _, c := range children {
		id := path.Base(c.Path)
		if !c.IsDir() || !trashIDPattern.MatchString(id) {
			continue
		}
		it, err := trashItemOf(ctx, a, id)
		if err != nil {
			continue
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeletedAt.After(out[j].DeletedAt) })
	return out, nil
}

// trashItemOf reads one item of the trash.
func trashItemOf(ctx context.Context, a accountFS, id string) (TrashItem, error) {
	dir := trashItemDir(id)
	raw, err := a.files.ReadFile(ctx, a.abs(path.Join(dir, "info.json")), 64<<10)
	if err != nil {
		return TrashItem{}, ErrTrashItem.New()
	}
	var meta trashInfo
	if json.Unmarshal(raw, &meta) != nil {
		return TrashItem{}, ErrTrashItem.New()
	}
	if clean, err := cleanDir(meta.Path); err != nil || clean != meta.Path || meta.Path == "" || inTrash(meta.Path) {
		return TrashItem{}, ErrTrashItem.New()
	}
	info, err := a.files.Stat(ctx, a.abs(path.Join(dir, "item")))
	if err != nil {
		return TrashItem{}, ErrTrashItem.New()
	}
	return TrashItem{ID: id, Path: meta.Path, Type: a.entryOf(meta.Path, info).Type, Size: info.Size, DeletedAt: meta.DeletedAt, DeletedBy: meta.DeletedBy}, nil
}

// RestoreInput takes something back out of an account's trash.
type RestoreInput struct {
	accountInput
	Item string `json:"item" doc:"The item of the trash"`
	// To restores it elsewhere than where it was.
	To string `json:"to,omitempty" doc:"Where it goes back to, within the account's files; where it was when empty"`
}

// Validate implements agent.Input.
func (in RestoreInput) Validate() error {
	if err := in.check(); err != nil {
		return err
	}
	if !trashIDPattern.MatchString(in.Item) {
		return fmt.Errorf("%q isn't an item of the trash", in.Item)
	}
	if err := checkRel("to", in.To); err != nil {
		return err
	}
	if inTrash(in.To) {
		return fmt.Errorf("an item goes back outside the trash")
	}
	return nil
}

// Restore takes something back out of an account's trash.
var Restore = agent.Register(agent.Def[RestoreInput, Entry]{
	Name:        "files.Restore",
	Summary:     "Restore an account's file from the trash",
	Description: "Moves an item of the trash back to where it was, or elsewhere, refusing to replace what is there now.",
	Run: func(ctx context.Context, env *agent.Env, in RestoreInput) (Entry, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return Entry{}, err
		}
		it, err := trashItemOf(ctx, a, in.Item)
		if err != nil {
			return Entry{}, err
		}
		to := in.To
		if to == "" {
			to = it.Path
		}
		if _, err := a.files.Stat(ctx, a.abs(to)); err == nil {
			return Entry{}, ErrFileExists.New("path", to)
		} else if !errors.Is(err, system.ErrNotFound) {
			return Entry{}, fileErr(to, err)
		}
		if err := a.writableDir(ctx, parentOf(to)); err != nil {
			return Entry{}, err
		}
		dir := trashItemDir(in.Item)
		if info, err := a.files.Stat(ctx, a.abs(path.Join(dir, "item"))); err != nil {
			return Entry{}, ErrTrashItem.New()
		} else if info.IsDir() && !a.may(info, accessWrite) {
			return Entry{}, ErrFileDenied.New("action", "move", "path", it.Path)
		}
		if env.Check {
			return Entry{Name: path.Base(to), Path: to, Type: it.Type}, nil
		}
		if err := a.files.Rename(ctx, a.abs(path.Join(dir, "item")), a.abs(to)); err != nil {
			return Entry{}, fileErr(to, err)
		}
		if err := a.files.RemoveAll(ctx, a.abs(dir)); err != nil {
			return Entry{}, fileErr(dir, err)
		}
		return statEntry(ctx, a, to)
	},
})

// EmptyTrashInput deletes items of an account's trash for good.
type EmptyTrashInput struct {
	accountInput
	// Items are the items to delete; every item when empty.
	Items []string `json:"items,omitempty" maxItems:"10000" doc:"The items to delete for good; every item when left out"`
	// Before keeps what was deleted later.
	Before time.Time `json:"before,omitzero" doc:"Delete only what was put in the trash before this time"`
}

// Validate implements agent.Input.
func (in EmptyTrashInput) Validate() error {
	if err := in.check(); err != nil {
		return err
	}
	for _, id := range in.Items {
		if !trashIDPattern.MatchString(id) {
			return fmt.Errorf("%q isn't an item of the trash", id)
		}
	}
	return nil
}

// TrashEmptied says what emptying the trash deleted.
type TrashEmptied struct {
	agent.Result
	Items int   `json:"items" doc:"How many items were deleted for good"`
	Bytes int64 `json:"bytes" doc:"How many bytes they took, counting files directly in them"`
	// Kept are items left in the trash, since they hold what the
	// account's user may not delete.
	Kept int `json:"kept,omitempty" doc:"How many items were left in the trash, since they hold what the account's user may not delete"`
}

// EmptyTrash deletes items of an account's trash for good.
var EmptyTrash = agent.Register(agent.Def[EmptyTrashInput, TrashEmptied]{
	Name:        "files.EmptyTrash",
	Summary:     "Empty an account's trash",
	Description: "Deletes items of an account's trash for good: the ones named, those put there before a time, or all of them.",
	Effects: func(in EmptyTrashInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "remove", Target: path.Join(system.AccountDir(in.Account), trashDir), Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in EmptyTrashInput) (TrashEmptied, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return TrashEmptied{}, err
		}
		items, err := trashItems(ctx, a)
		if err != nil {
			return TrashEmptied{}, err
		}
		var out TrashEmptied
		var trash system.FileInfo
		if len(items) > 0 {
			if trash, err = a.folder(ctx, trashDir); err != nil {
				return out, err
			}
		}
		for _, it := range items {
			if len(in.Items) > 0 && !slices.Contains(in.Items, it.ID) {
				continue
			}
			if !in.Before.IsZero() && !it.DeletedAt.Before(in.Before) {
				continue
			}
			// The trash can be reached over SFTP and the account's
			// shell, so what is in it may not be what Trash put there.
			dir := trashItemDir(it.ID)
			info, err := a.files.Stat(ctx, a.abs(dir))
			if err != nil {
				return out, fileErr(dir, err)
			}
			if err := a.removable(ctx, trash, dir, info); ErrFileDenied.Is(err) {
				out.Kept++
				continue
			} else if err != nil {
				return out, err
			}
			out.Items++
			out.Bytes += it.Size
			if env.Check {
				continue
			}
			if err := a.files.RemoveAll(ctx, a.abs(trashItemDir(it.ID))); err != nil {
				return out, fileErr(trashItemDir(it.ID), err)
			}
		}
		if out.Items > 0 {
			out.Result = agent.Changed(system.Effect{Type: system.EffectFile, Action: "remove", Target: a.abs(trashDir), Destructive: true})
		}
		return out, nil
	},
})

// ChmodInput changes the permission bits of an account's files.
type ChmodInput struct {
	PathInput
	Mode uint32 `json:"mode" doc:"The permission bits, such as 420 for 0644"`
	// Recursive changes what is inside a folder too, files to FileMode
	// and folders to DirMode.
	Recursive bool   `json:"recursive,omitempty" doc:"Change what is inside a folder too: its files to fileMode and its folders to dirMode"`
	FileMode  uint32 `json:"fileMode,omitempty" doc:"The permission bits of the files inside, when recursive"`
	DirMode   uint32 `json:"dirMode,omitempty" doc:"The permission bits of the folders inside, when recursive"`
}

// Validate implements agent.Input.
func (in ChmodInput) Validate() error {
	if err := in.PathInput.Validate(); err != nil {
		return err
	}
	for _, m := range []uint32{in.Mode, in.FileMode, in.DirMode} {
		if m&^0o777 != 0 {
			return fmt.Errorf("permission bits are up to 0777")
		}
	}
	return nil
}

// ChmodResult says how many entries changed.
type ChmodResult struct {
	agent.Result
	Count int `json:"count" doc:"How many files and folders changed"`
	// Skipped are what is inside that the account's user doesn't own.
	Skipped int `json:"skipped,omitempty" doc:"How many files and folders inside were left as they were, since the account's user doesn't own them"`
}

// Chmod changes the permission bits of an account's files.
var Chmod = agent.Register(agent.Def[ChmodInput, ChmodResult]{
	Name:    "files.Chmod",
	Summary: "Change the permissions of an account's files",
	Description: "Sets the permission bits of a file or folder, and with recursive of what is in a folder, as the account's user may: only " +
		"of what the account's user owns. Set-ID bits are never set.",
	Run: func(ctx context.Context, env *agent.Env, in ChmodInput) (ChmodResult, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return ChmodResult{}, err
		}
		var out ChmodResult
		var walk func(rel string, info system.FileInfo, mode fs.FileMode, top bool) error
		walk = func(rel string, info system.FileInfo, mode fs.FileMode, top bool) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if info.IsSymlink() {
				return nil
			}
			if info.UID != a.uid {
				if top {
					return ErrNotOwner.New("path", shown(rel))
				}
				out.Skipped++
				return nil
			}
			if info.Mode.Perm() != mode {
				out.Count++
				if !env.Check {
					if err := a.files.Chmod(ctx, a.abs(rel), mode); err != nil {
						return fileErr(rel, err)
					}
				}
			}
			if !in.Recursive || !info.IsDir() {
				return nil
			}
			children, err := a.files.ReadDir(ctx, a.abs(rel))
			if err != nil {
				return fileErr(rel, err)
			}
			for _, c := range children {
				child := path.Join(rel, path.Base(c.Path))
				if rel == "" && path.Base(c.Path) == trashDir {
					continue
				}
				next := fs.FileMode(in.FileMode)
				if c.IsDir() {
					next = fs.FileMode(in.DirMode)
				}
				if next == 0 {
					next = c.Mode.Perm()
				}
				if err := walk(child, c, next, false); err != nil {
					return err
				}
			}
			return nil
		}
		info, err := a.stat(ctx, in.Path)
		if err != nil {
			return out, err
		}
		if err := walk(in.Path, info, fs.FileMode(in.Mode), true); err != nil {
			return out, err
		}
		if out.Count > 0 {
			out.Result = agent.Changed(system.Effect{Type: system.EffectFile, Action: "chmod", Target: a.abs(in.Path)})
		}
		return out, nil
	},
})
