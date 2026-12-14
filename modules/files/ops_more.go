package files

import (
	"bufio"
	"bytes"
	"context"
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

// SearchInput finds files of an account by name or by what they hold.
type SearchInput struct {
	PathInput
	// Name is part of the names to find, or a pattern with * and ?.
	Name string `json:"name,omitempty" maxLength:"200" doc:"Part of the names to find, or a pattern with * and ?, ignoring case; any name when empty"`
	// Text is what the files must hold.
	Text  string `json:"text,omitempty" maxLength:"200" doc:"Text the files must hold, ignoring case; any file when empty"`
	Limit int    `json:"limit,omitempty" doc:"How many results to return, up to 500; 200 when zero"`
}

// Validate implements agent.Input.
func (in SearchInput) Validate() error {
	if err := in.PathInput.Validate(); err != nil {
		return err
	}
	switch {
	case in.Name == "" && in.Text == "":
		return fmt.Errorf("a name or a text to find is needed")
	case len(in.Name) > 200 || len(in.Text) > 200 || strings.ContainsAny(in.Name+in.Text, "\r\n\x00"):
		return fmt.Errorf("what to find is one line of up to 200 bytes")
	case in.Limit < 0 || in.Limit > 500:
		return fmt.Errorf("a search returns up to 500 results")
	}
	if strings.ContainsAny(in.Name, "*?[") {
		if _, err := path.Match(in.Name, ""); err != nil {
			return fmt.Errorf("%q isn't a pattern", in.Name)
		}
	}
	return nil
}

// Match is a file a search found, with the lines that hold the text.
type Match struct {
	Entry
	Lines []MatchLine `json:"lines,omitempty" doc:"The first lines that hold the text"`
}

// MatchLine is a line that holds the text searched for.
type MatchLine struct {
	Line int    `json:"line" doc:"The line's number, from 1"`
	Text string `json:"text" doc:"The line, cut to 240 characters"`
}

// SearchResult is what a search found.
type SearchResult struct {
	Matches []Match `json:"matches" doc:"What was found, in the order the folders were walked"`
	// Truncated says the search stopped before it looked everywhere.
	Truncated bool `json:"truncated,omitempty" doc:"Whether the search stopped before it looked at everything: it found as many as it returns, or looked at as much as one search does"`
	Scanned   int  `json:"scanned" doc:"How many files and folders it looked at"`
}

// Search limits.
const (
	searchMaxEntries  = 200000
	searchMaxFileSize = 4 << 20
	searchMaxLines    = 5
	searchTimeout     = 30 * time.Second
)

// Search finds files of an account by name or by what they hold.
var Search = agent.Register(agent.Def[SearchInput, SearchResult]{
	Name:    "files.Search",
	Summary: "Search an account's files",
	Description: "Finds files and folders below a folder of an account's files whose names match, or text files that hold some text, as the " +
		"account's user may read them, without following symbolic links. It looks at up to 200,000 entries and 30 seconds.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in SearchInput) (SearchResult, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return SearchResult{}, err
		}
		info, err := a.readable(ctx, in.Path)
		if err != nil {
			return SearchResult{}, err
		}
		if !info.IsDir() {
			return SearchResult{}, ErrNotDir.New("path", shown(in.Path))
		}
		limit := in.Limit
		if limit == 0 {
			limit = 200
		}
		ctx, cancel := context.WithTimeout(ctx, searchTimeout)
		defer cancel()
		name, text := strings.ToLower(in.Name), []byte(strings.ToLower(in.Text))
		out := SearchResult{Matches: []Match{}}
		var walk func(dir string) error
		walk = func(dir string) error {
			children, err := a.reads.ReadDir(ctx, a.abs(dir))
			if err != nil {
				return nil
			}
			sort.Slice(children, func(i, j int) bool { return children[i].Path < children[j].Path })
			for _, c := range children {
				if ctx.Err() != nil || len(out.Matches) >= limit || out.Scanned >= searchMaxEntries {
					out.Truncated = true
					return errStop
				}
				out.Scanned++
				base := path.Base(c.Path)
				rel := path.Join(dir, base)
				if (dir == "" && base == trashDir) || strings.HasPrefix(base, system.TreeTempPrefix) {
					continue
				}
				if name != "" && !nameMatches(name, strings.ToLower(base)) {
					if c.IsDir() && a.may(c, accessRead|accessExecute) {
						if err := walk(rel); err != nil {
							return err
						}
					}
					continue
				}
				m := Match{Entry: a.entryOf(rel, c)}
				if len(text) > 0 {
					if !c.Mode.IsRegular() || c.Size > searchMaxFileSize || !a.may(c, accessRead) {
						if c.IsDir() && a.may(c, accessRead|accessExecute) {
							if err := walk(rel); err != nil {
								return err
							}
						}
						continue
					}
					lines, err := grep(ctx, a, rel, text)
					if err != nil || len(lines) == 0 {
						continue
					}
					m.Lines = lines
				}
				out.Matches = append(out.Matches, m)
				if c.IsDir() && a.may(c, accessRead|accessExecute) {
					if err := walk(rel); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := walk(in.Path); err != nil && !errors.Is(err, errStop) {
			return out, err
		}
		return out, nil
	},
})

var errStop = errors.New("stop")

// nameMatches reports whether a lowercase name matches what was asked:
// a pattern with * and ?, or part of the name.
func nameMatches(want, name string) bool {
	if strings.ContainsAny(want, "*?[") {
		ok, _ := path.Match(want, name)
		return ok
	}
	return strings.Contains(name, want)
}

// grep returns the first lines of a text file that hold text, ignoring
// case; a file that looks binary has none.
func grep(ctx context.Context, a accountFS, rel string, text []byte) ([]MatchLine, error) {
	f, err := a.reads.Open(ctx, a.abs(rel))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	if head, _ := r.Peek(8000); looksBinary(head) {
		return nil, nil
	}
	var out []MatchLine
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Bytes()
		if bytes.Contains(bytes.ToLower(line), text) {
			shown := strings.ToValidUTF8(string(line), "�")
			if len([]rune(shown)) > 240 {
				shown = string([]rune(shown)[:240])
			}
			out = append(out, MatchLine{Line: n, Text: shown})
			if len(out) == searchMaxLines {
				break
			}
		}
	}
	return out, nil
}

// PackInput compresses some of an account's files into an archive.
type PackInput struct {
	accountInput
	// Dir is the folder the entries are in, and Names the entries.
	Dir   string   `json:"dir,omitempty" doc:"The folder the entries are in, within the account's files"`
	Names []string `json:"names,omitempty" maxItems:"10000" doc:"The entries of the folder the archive holds; all of them when left out"`
	Dest  string   `json:"dest" doc:"The archive to make, within the account's files"`
	// Format is zip, tar.gz, tar.zst or tar.
	Format system.ArchiveFormat `json:"format" enum:"zip,tar.gz,tar.zst,tar" doc:"The archive's format"`
}

// Validate implements agent.Input.
func (in PackInput) Validate() error {
	if err := in.check(); err != nil {
		return err
	}
	if err := checkRel("dir", in.Dir); err != nil {
		return err
	}
	if err := checkRel("dest", in.Dest); err != nil {
		return err
	}
	if in.Dest == "" || inTrash(in.Dest) || inTrash(in.Dir) {
		return fmt.Errorf("an archive to make, outside the trash, is needed")
	}
	if !in.Format.Valid() {
		return fmt.Errorf("archive format %q", in.Format)
	}
	for _, n := range in.Names {
		if n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\x00") {
			return fmt.Errorf("%q isn't the name of an entry of the folder", n)
		}
	}
	return nil
}

// ArchiveResult says what an archive holds, or what was unpacked.
type ArchiveResult struct {
	agent.Result
	Entry Entry               `json:"entry" doc:"The archive made, or the folder unpacked into"`
	Stats system.ArchiveStats `json:"stats" doc:"What was packed or unpacked"`
}

// Archive limits.
const (
	maxArchiveBytes   = 32 << 30
	maxArchiveEntries = 500000
)

// Pack compresses some of an account's files into an archive.
var Pack = agent.Register(agent.Def[PackInput, ArchiveResult]{
	Name:    "files.Pack",
	Summary: "Compress an account's files",
	Description: "Makes a zip or tar archive of entries of a folder of an account's files, as the account's user, without following " +
		"symbolic links, which it keeps as links.",
	Effects: func(in PackInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: path.Join(system.AccountDir(in.Account), in.Dest)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PackInput) (ArchiveResult, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return ArchiveResult{}, err
		}
		info, err := a.readable(ctx, in.Dir)
		if err != nil {
			return ArchiveResult{}, err
		}
		if !info.IsDir() {
			return ArchiveResult{}, ErrNotDir.New("path", shown(in.Dir))
		}
		if err := a.writableDir(ctx, parentOf(in.Dest)); err != nil {
			return ArchiveResult{}, err
		}
		if _, err := a.files.Stat(ctx, a.abs(in.Dest)); err == nil {
			return ArchiveResult{}, ErrFileExists.New("path", in.Dest)
		} else if !errors.Is(err, system.ErrNotFound) {
			return ArchiveResult{}, fileErr(in.Dest, err)
		}
		// Everything packed must be what the account's user may read, or
		// the archive would hand it what it can't read itself.
		if err := a.checkReadable(ctx, in.Dir, in.Names); err != nil {
			return ArchiveResult{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: a.abs(in.Dest)}
		if env.Check {
			return ArchiveResult{Result: agent.Changed(effect), Entry: Entry{Name: path.Base(in.Dest), Path: in.Dest, Type: "file"}}, nil
		}
		// The archive is read from a tree reading as the account's user,
		// which refuses what was swapped for what it may not read since.
		tree, err := a.reads.OpenTree(ctx, a.root)
		if err != nil {
			return ArchiveResult{}, readErr("", err)
		}
		defer tree.Close()
		src := in.Dir
		if src == "" {
			src = "."
		}
		stats, err := system.Pack(ctx, tree, system.PackSpec{
			Source: src, Dest: in.Dest, Format: in.Format, Only: in.Names, Exclude: []string{trashDir},
			Perm: 0o644, Owner: a.owner(), MaxBytes: maxArchiveBytes,
		})
		if errors.Is(err, system.ErrDenied) {
			return ArchiveResult{}, readErr(in.Dir, err)
		}
		if err != nil {
			return ArchiveResult{}, fileErr(in.Dest, err)
		}
		entry, err := statEntry(ctx, a, in.Dest)
		return ArchiveResult{Result: agent.Changed(effect), Entry: entry, Stats: stats}, err
	},
})

// checkReadable walks entries of a folder and refuses one the account's
// user may not read.
func (a accountFS) checkReadable(ctx context.Context, dir string, names []string) error {
	seen := 0
	var walk func(rel string, info system.FileInfo) error
	walk = func(rel string, info system.FileInfo) error {
		if seen++; seen > maxArchiveEntries {
			return ErrTooLarge.New("path", shown(dir), "limit", maxArchiveEntries)
		}
		switch {
		case info.IsDir():
			if !a.may(info, accessRead|accessExecute) {
				return ErrFileDenied.New("action", "read", "path", shown(rel))
			}
			children, err := a.files.ReadDir(ctx, a.abs(rel))
			if err != nil {
				return fileErr(rel, err)
			}
			for _, c := range children {
				base := path.Base(c.Path)
				if rel == "" && base == trashDir {
					continue
				}
				if rel == dir && len(names) > 0 && !slices.Contains(names, base) {
					continue
				}
				if err := walk(path.Join(rel, base), c); err != nil {
					return err
				}
			}
		case info.Mode.IsRegular():
			if !a.may(info, accessRead) {
				return ErrFileDenied.New("action", "read", "path", shown(rel))
			}
		}
		return nil
	}
	info, err := a.stat(ctx, dir)
	if err != nil {
		return err
	}
	if len(names) > 0 {
		for _, n := range names {
			if _, err := a.stat(ctx, path.Join(dir, n)); err != nil {
				return err
			}
		}
	}
	return walk(dir, info)
}

// UnpackInput unpacks an archive of an account's files.
type UnpackInput struct {
	accountInput
	Archive string `json:"archive" doc:"The archive, within the account's files: zip, tar, tar.gz or tar.zst"`
	Dest    string `json:"dest" doc:"The folder to unpack it into, within the account's files; made when it isn't there"`
	// Merge unpacks into a folder that isn't empty, replacing files with
	// the same names.
	Merge bool `json:"merge,omitempty" doc:"Unpack into a folder that isn't empty, replacing files with the same names"`
}

// Validate implements agent.Input.
func (in UnpackInput) Validate() error {
	if err := in.check(); err != nil {
		return err
	}
	for what, p := range map[string]string{"archive": in.Archive, "dest": in.Dest} {
		if err := checkRel(what, p); err != nil {
			return err
		}
		if inTrash(p) {
			return fmt.Errorf("%s is in the trash", what)
		}
	}
	if in.Archive == "" {
		return fmt.Errorf("an archive is needed")
	}
	if system.FormatOf(in.Archive) == "" {
		return fmt.Errorf("%s isn't a zip or tar archive by its name", in.Archive)
	}
	return nil
}

// unpackAllows holds an unpack, which the agent does as root, to what the
// account's user could change of what was there before it: a folder an
// entry goes in is one the user may reach and write, and a file or link an
// entry replaces is one it may write and remove from its folder, as saving
// over it would need. Folders the unpack made are the user's own.
func (a accountFS) unpackAllows(ctx context.Context) func(dir system.FileInfo, name string, replaced *system.FileInfo) error {
	checked := map[string]bool{}
	return func(dir system.FileInfo, name string, replaced *system.FileInfo) error {
		folder := parentOf(name)
		if !checked[folder] {
			if _, err := a.folder(ctx, folder); err != nil {
				return err
			}
			checked[folder] = true
		}
		if replaced != nil && (!a.may(*replaced, accessWrite) || !a.mayUnlink(dir, *replaced)) {
			return ErrFileDenied.New("action", "write", "path", name)
		}
		return nil
	}
}

// Unpack unpacks an archive of an account's files into a folder.
var Unpack = agent.Register(agent.Def[UnpackInput, ArchiveResult]{
	Name:    "files.Unpack",
	Summary: "Extract an archive of an account",
	Description: "Unpacks a zip or tar archive within an account's files into a folder, as the account's user. Nothing in it can land " +
		"outside the folder: names that climb out and links that point out are refused, and devices and set-ID bits are left out.",
	Effects: func(in UnpackInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: path.Join(system.AccountDir(in.Account), in.Dest), Detail: path.Join(system.AccountDir(in.Account), in.Archive)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in UnpackInput) (ArchiveResult, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return ArchiveResult{}, err
		}
		info, err := a.readable(ctx, in.Archive)
		if err != nil {
			return ArchiveResult{}, err
		}
		if !info.Mode.IsRegular() {
			return ArchiveResult{}, ErrNotFile.New("path", in.Archive)
		}
		dest, err := a.files.Stat(ctx, a.abs(in.Dest))
		switch {
		case err == nil && !dest.IsDir():
			return ArchiveResult{}, ErrNotDir.New("path", shown(in.Dest))
		case err == nil && !a.may(dest, accessWrite|accessExecute):
			return ArchiveResult{}, ErrFileDenied.New("action", "write", "path", shown(in.Dest))
		case err != nil && !errors.Is(err, system.ErrNotFound):
			return ArchiveResult{}, fileErr(in.Dest, err)
		case err != nil:
			if err := a.writableDir(ctx, parentOf(in.Dest)); err != nil {
				return ArchiveResult{}, err
			}
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: a.abs(in.Dest), Detail: a.abs(in.Archive)}
		if env.Check {
			return ArchiveResult{Result: agent.Changed(effect), Entry: Entry{Name: path.Base(in.Dest), Path: in.Dest, Type: "folder"}}, nil
		}
		if errors.Is(err, system.ErrNotFound) {
			if err := a.files.Mkdir(ctx, a.abs(in.Dest), 0o755, a.owner()); err != nil {
				return ArchiveResult{}, fileErr(in.Dest, err)
			}
		}
		tree, err := a.files.OpenTree(ctx, a.root)
		if err != nil {
			return ArchiveResult{}, fileErr("", err)
		}
		defer tree.Close()
		// The archive is read as the account's user, so one swapped for an
		// archive it may not read since the check isn't unpacked for it.
		from, err := a.reads.OpenTree(ctx, a.root)
		if err != nil {
			return ArchiveResult{}, readErr("", err)
		}
		defer from.Close()
		dst := in.Dest
		if dst == "" {
			dst = "."
		}
		stats, err := system.Unpack(ctx, tree, system.UnpackSpec{
			Archive: in.Archive, From: from, Dest: dst, Format: system.FormatOf(in.Archive), Owner: a.owner(), Merge: in.Merge,
			MaxBytes: maxArchiveBytes, MaxEntries: maxArchiveEntries, Allow: a.unpackAllows(ctx),
		})
		if errors.Is(err, system.ErrDenied) {
			return ArchiveResult{}, readErr(in.Archive, err)
		}
		if err != nil {
			if errors.Is(err, system.ErrInvalid) || errors.Is(err, system.ErrTooLarge) || errors.Is(err, system.ErrNotEmpty) {
				return ArchiveResult{}, ErrArchive.Wrap(err, "path", in.Archive, "reason", err.Error())
			}
			return ArchiveResult{}, fileErr(in.Archive, err)
		}
		entry, err := statEntry(ctx, a, in.Dest)
		return ArchiveResult{Result: agent.Changed(effect), Entry: entry, Stats: stats}, err
	},
})

// Version is a snapshot that holds a file.
type Version struct {
	// ID names the snapshot to read the file from.
	ID string `json:"id" doc:"The snapshot, as reading the file from it names it"`
	// Taken is when the snapshot was taken.
	Taken   time.Time `json:"taken" doc:"When the snapshot was taken"`
	Size    int64     `json:"size" doc:"The file's size in the snapshot"`
	ModTime time.Time `json:"modTime" doc:"When the file had last changed when the snapshot was taken"`
}

// VersionList lists the snapshots that hold a file.
type VersionList struct {
	Versions []Version `json:"versions" doc:"The snapshots that hold the file, the latest first"`
}

// maxVersions bounds how many snapshots a listing returns.
const maxVersions = 100

// Versions lists the snapshots that hold a file of an account.
var Versions = agent.Register(agent.Def[PathInput, VersionList]{
	Name:    "files.Versions",
	Summary: "List the snapshots of an account's file",
	Description: "Lists the Btrfs snapshots Racksail took that hold a file of an account, such as those taken before risky changes and by " +
		"backups, the latest first, so the file can be compared with how it was.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in PathInput) (VersionList, error) {
		out := VersionList{Versions: []Version{}}
		if in.Path == "" {
			return out, nil
		}
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return out, err
		}
		roots := a.snapshotRoots(ctx, env)
		for _, root := range roots {
			labels, err := env.System.Files.Beneath("/").Beneath(root).ReadDir(ctx, root)
			if err != nil {
				continue
			}
			for _, l := range labels {
				if !l.IsDir() {
					continue
				}
				for src := a.root; ; src = path.Dir(src) {
					snap := path.Join(root, path.Base(l.Path), agent.SnapshotOf(src))
					if v, ok := a.versionIn(ctx, env, roots, snap, in.Path, l.ModTime); ok {
						out.Versions = append(out.Versions, v)
					}
					if src == "/" {
						break
					}
				}
			}
		}
		sort.Slice(out.Versions, func(i, j int) bool { return out.Versions[i].Taken.After(out.Versions[j].Taken) })
		if len(out.Versions) > maxVersions {
			out.Versions = out.Versions[:maxVersions]
		}
		return out, nil
	},
})

// versionIn describes a file as a snapshot holds it, when the account's
// user could read it there.
func (a accountFS) versionIn(ctx context.Context, env *agent.Env, roots []string, snap, rel string, taken time.Time) (Version, bool) {
	files, dir, err := a.inVersion(env, roots, snap)
	if err != nil {
		return Version{}, false
	}
	info, err := files.Stat(ctx, path.Join(dir, rel))
	if err != nil || !info.Mode.IsRegular() || !a.may(info, accessRead) || a.reach(ctx, files, dir, rel) != nil {
		return Version{}, false
	}
	return Version{ID: snap, Taken: taken.UTC(), Size: info.Size, ModTime: info.ModTime.UTC()}, true
}

// sizedReader passes on exactly the bytes it is told and fails when what
// it reads holds fewer or more, so that a file written from it is dropped
// rather than put in place.
type sizedReader struct {
	r    io.Reader
	left int64
}

func (s *sizedReader) Read(p []byte) (int, error) {
	if s.left == 0 {
		// The end, as long as nothing follows.
		var b [1]byte
		for {
			n, err := s.r.Read(b[:])
			switch {
			case n > 0:
				return 0, errPiecesChanged()
			case errors.Is(err, io.EOF):
				return 0, io.EOF
			case err != nil:
				return 0, err
			}
		}
	}
	if int64(len(p)) > s.left {
		p = p[:s.left]
	}
	n, err := s.r.Read(p)
	s.left -= int64(n)
	if errors.Is(err, io.EOF) {
		if s.left > 0 {
			return n, errPiecesChanged()
		}
		err = nil
	}
	return n, err
}

func errPiecesChanged() error {
	return ErrUpload.New("reason", "its pieces changed while they were put together")
}

// UploadsDir holds uploads' pieces until they are put together.
const UploadsDir = "/srv/racksail/files/uploads"

var uploadIDPattern = lazyregexp.New(`^[0-9a-f]{32}$`)

// UploadDir is where an upload's pieces wait.
func UploadDir(id string) string { return path.Join(UploadsDir, id) }

// UploadPiece is where piece i of an upload waits.
func UploadPiece(id string, i int) string {
	return path.Join(UploadDir(id), fmt.Sprintf("%06d.part", i))
}

// FinishUploadInput puts an upload's pieces together into a file of an
// account.
type FinishUploadInput struct {
	accountInput
	Upload string `json:"upload" doc:"The upload"`
	Pieces int    `json:"pieces" doc:"How many pieces it has"`
	Size   int64  `json:"size" doc:"The whole file's size, in bytes"`
	Path   string `json:"path" doc:"Where the file goes, within the account's files"`
	// Replace replaces a file that is there.
	Replace bool   `json:"replace,omitempty" doc:"Replace a file that is there"`
	Mode    uint32 `json:"mode,omitempty" doc:"The permission bits of a new file, such as 420 for 0644; a file that is there keeps its own"`
}

// maxUpload bounds one uploaded file.
const maxUpload = 64 << 30

// Validate implements agent.Input.
func (in FinishUploadInput) Validate() error {
	if err := in.check(); err != nil {
		return err
	}
	switch {
	case !uploadIDPattern.MatchString(in.Upload):
		return fmt.Errorf("%q isn't an upload", in.Upload)
	case in.Pieces < 0 || in.Pieces > 100000 || in.Size < 0 || in.Size > maxUpload:
		return fmt.Errorf("an upload has up to 100000 pieces and %d bytes", int64(maxUpload))
	case in.Path == "" || inTrash(in.Path):
		return fmt.Errorf("where the file goes, outside the trash, is needed")
	case in.Mode&^0o777 != 0:
		return fmt.Errorf("permission bits are up to 0777")
	}
	return checkRel("path", in.Path)
}

// FinishUpload puts an upload's pieces together into a file of an account.
var FinishUpload = agent.Register(agent.Def[FinishUploadInput, Entry]{
	Name:    "files.FinishUpload",
	Summary: "Put an uploaded file in an account's files",
	Description: "Puts the pieces of an upload together, in order, into a file of an account as its user, and removes the pieces. " +
		"Nothing is written unless the pieces hold the whole file, so a file it replaces stays as it was when they don't.",
	Effects: func(in FinishUploadInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: path.Join(system.AccountDir(in.Account), in.Path), DiskBytes: in.Size}}
	},
	Run: func(ctx context.Context, env *agent.Env, in FinishUploadInput) (Entry, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return Entry{}, err
		}
		dir, err := a.folder(ctx, parentOf(in.Path))
		if err != nil {
			return Entry{}, err
		}
		mode := fs.FileMode(0o644)
		if in.Mode != 0 {
			mode = fs.FileMode(in.Mode)
		}
		if there, err := a.files.Stat(ctx, a.abs(in.Path)); err == nil {
			if !in.Replace || !there.Mode.IsRegular() {
				return Entry{}, ErrFileExists.New("path", in.Path)
			}
			if !a.may(there, accessWrite) || !a.mayUnlink(dir, there) {
				return Entry{}, ErrFileDenied.New("action", "write", "path", in.Path)
			}
			mode = there.Mode.Perm()
		} else if !errors.Is(err, system.ErrNotFound) {
			return Entry{}, fileErr(in.Path, err)
		}
		pieces := env.System.Files.Beneath(UploadsDir)
		var held int64
		for i := range in.Pieces {
			info, err := pieces.Stat(ctx, UploadPiece(in.Upload, i))
			if err != nil || !info.Mode.IsRegular() {
				return Entry{}, ErrUpload.New("reason", fmt.Sprintf("piece %d of %d isn't there", i+1, in.Pieces))
			}
			held += info.Size
		}
		if held != in.Size {
			return Entry{}, ErrUpload.New("reason", fmt.Sprintf("its pieces hold %d bytes, not %d", held, in.Size))
		}
		if env.Check {
			return Entry{Name: path.Base(in.Path), Path: in.Path, Type: "file", Size: in.Size}, nil
		}
		pr, pw := io.Pipe()
		go func() {
			for i := range in.Pieces {
				f, err := pieces.Open(ctx, UploadPiece(in.Upload, i))
				if err != nil {
					pw.CloseWithError(ErrUpload.New("reason", fmt.Sprintf("piece %d of %d can't be read", i+1, in.Pieces)))
					return
				}
				_, err = io.Copy(pw, f)
				f.Close()
				if err != nil {
					pw.CloseWithError(err)
					return
				}
			}
			pw.Close()
		}()
		// The file is written beside where it goes and put in place once
		// whole, so should a piece change in the meantime, the reader's
		// error drops it and a file it would replace stays.
		err = a.files.WriteFrom(ctx, a.abs(in.Path), &sizedReader{r: pr, left: in.Size}, mode, a.owner())
		pr.CloseWithError(io.ErrClosedPipe)
		if err != nil {
			return Entry{}, fileErr(in.Path, err)
		}
		if err := pieces.RemoveAll(ctx, UploadDir(in.Upload)); err != nil {
			return Entry{}, err
		}
		// The upload's manifest was written with agent.WriteFile, which the
		// drift ledger remembers, and would be reported missing otherwise.
		env.Forget(ctx, UploadDir(in.Upload))
		return statEntry(ctx, a, in.Path)
	},
})

// UploadRoomInput names the account an upload goes to.
type UploadRoomInput struct {
	accountInput
	// Measure has what the account's files take added up when no quota
	// of their own counts it, as a plan's limit on their space needs.
	Measure bool `json:"measure,omitempty" doc:"Add up what the account's files take when no quota of their own counts it"`
}

// Validate implements agent.Input.
func (in UploadRoomInput) Validate() error { return in.check() }

// UploadsRoom is the room an upload into an account has on the server the
// account's files are on, and the uploads under way there.
type UploadsRoom struct {
	// RoomBytes is what the filesystem the pieces wait on takes before it
	// cuts into what agent.KeptFree keeps free; RoomKnown is false when the
	// server can't tell.
	RoomBytes int64 `json:"roomBytes" doc:"What the filesystem uploads wait on takes before it cuts into what the server keeps free, in bytes"`
	RoomKnown bool  `json:"roomKnown" doc:"Whether the server says how much room that filesystem has"`
	// QuotaBytes is the quota of the account's files, a Btrfs subvolume of
	// their own, zero without one.
	QuotaBytes int64 `json:"quotaBytes,omitempty" doc:"The limit on the space the account's files take, in bytes, when they have one"`
	// UsedBytes is what the account's files take: their quota group's
	// count when they are a subvolume of their own, otherwise, when asked
	// to measure, the sum of their sizes; zero when neither counted it.
	UsedBytes int64 `json:"usedBytes,omitempty" doc:"The space the account's files take, in bytes, as their quota counts it or, when asked to measure, as their sizes add up"`
	// UsedPartial says adding the files up stopped at its limit, so they
	// take at least UsedBytes.
	UsedPartial bool `json:"usedPartial,omitempty" doc:"Whether there were too many files to add them all up, so they take at least that much"`
	// Uploads are every account's on the server, as their manifests say.
	Uploads []PendingUpload `json:"uploads" doc:"The uploads the server has pieces of, of every account"`
}

// PendingUpload is an upload the server has pieces of.
type PendingUpload struct {
	ID        string    `json:"id" doc:"The upload"`
	Account   string    `json:"account" doc:"The ID of the account it goes to"`
	Size      int64     `json:"size" doc:"The file's size, in bytes"`
	Bytes     int64     `json:"bytes" doc:"What its pieces hold so far, in bytes"`
	CreatedAt time.Time `json:"createdAt" doc:"When it started"`
	// ActiveAt is when its last piece arrived, or when it started while it
	// has none, by which an upload nobody carries on with is let go.
	ActiveAt time.Time `json:"activeAt" doc:"When its last piece arrived, or when it started while it has none"`
}

// UploadRoom says what room an upload into an account has.
var UploadRoom = agent.Register(agent.Def[UploadRoomInput, UploadsRoom]{
	Name:     "files.UploadRoom",
	Summary:  "Say what room an upload has",
	ReadOnly: true,
	Description: "Reports the room the filesystem uploads wait on has beyond what the server keeps free, the quota of an account's files and what " +
		"they take, added up when asked and no quota counts it, and the uploads the server has pieces of, so an upload is refused before its " +
		"pieces fill the server or the account's space.",
	Run: func(ctx context.Context, env *agent.Env, in UploadRoomInput) (UploadsRoom, error) {
		out := UploadsRoom{Uploads: []PendingUpload{}}
		out.RoomBytes, out.RoomKnown = roomUnder(ctx, env, UploadsDir)
		// The uploads are listed before the account's files are counted,
		// so one put in place meanwhile counts in both rather than in
		// neither.
		uploads, err := pendingUploads(ctx, env.System.Files.Beneath(UploadsDir))
		if err != nil {
			return out, err
		}
		out.Uploads = uploads
		dir := system.AccountDir(in.Account)
		counted := false
		if subs, err := env.System.Btrfs.Subvolumes(ctx, path.Dir(dir)); err == nil &&
			slices.ContainsFunc(subs, func(sv system.Subvolume) bool { return sv.Path == dir }) {
			if q, err := env.System.Btrfs.Quota(ctx, dir); err == nil {
				out.QuotaBytes, out.UsedBytes, counted = max(q.LimitBytes, 0), q.ReferencedBytes, true
			}
		}
		if !counted && in.Measure {
			out.UsedBytes, out.UsedPartial, err = filesSize(ctx, env.System.Files.Beneath(dir), dir)
			if err != nil {
				return out, err
			}
		}
		return out, nil
	},
})

// pendingUploads lists the uploads whose pieces wait under UploadsDir, as
// their manifests say, and what their pieces hold.
func pendingUploads(ctx context.Context, files system.Files) ([]PendingUpload, error) {
	out := []PendingUpload{}
	list, err := files.ReadDir(ctx, UploadsDir)
	if errors.Is(err, system.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	for _, e := range list {
		id := path.Base(e.Path)
		if !e.IsDir() || !uploadIDPattern.MatchString(id) {
			continue
		}
		u, err := readManifest(ctx, files, id)
		if err != nil {
			continue
		}
		p := PendingUpload{ID: id, Account: string(u.Account), Size: u.Size, CreatedAt: u.CreatedAt, ActiveAt: u.CreatedAt}
		pieces, err := files.ReadDir(ctx, UploadDir(id))
		if err != nil {
			continue
		}
		for _, piece := range pieces {
			if piece.Mode.IsRegular() && strings.HasSuffix(piece.Path, ".part") {
				p.Bytes += piece.Size
				if piece.ModTime.After(p.ActiveAt) {
					p.ActiveAt = piece.ModTime
				}
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// maxMeasured bounds how many entries adding up an account's files reads,
// as the hosting module's measure of them does.
const maxMeasured = 2_000_000

// filesSize adds up the sizes of the files under dir, following no
// symbolic link and reading at most maxMeasured entries; partial says it
// stopped there, so the files take at least total. A directory that went
// meanwhile, or that a link took the place of, holds nothing.
func filesSize(ctx context.Context, files system.Files, dir string) (total int64, partial bool, err error) {
	seen := 0
	stack := []string{dir}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return total, true, err
		}
		d := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entries, err := files.ReadDir(ctx, d)
		if errors.Is(err, system.ErrNotFound) || errors.Is(err, system.ErrInvalid) {
			continue
		}
		if err != nil {
			return total, false, err
		}
		for _, e := range entries {
			if seen++; seen > maxMeasured {
				return total, true, nil
			}
			switch {
			case e.IsSymlink():
			case e.IsDir():
				stack = append(stack, e.Path)
			default:
				total += e.Size
			}
		}
	}
	return total, false, nil
}

// maxManifest bounds what the panel keeps of an upload beside its pieces.
const maxManifest = 64 << 10

// WriteUploadManifestInput is what the panel keeps of an upload beside its
// pieces.
type WriteUploadManifestInput struct {
	Upload   string `json:"upload" doc:"The upload"`
	Manifest []byte `json:"manifest" doc:"What the panel keeps of the upload, as JSON"`
}

// Validate implements agent.Input.
func (in WriteUploadManifestInput) Validate() error {
	if !uploadIDPattern.MatchString(in.Upload) {
		return fmt.Errorf("%q isn't an upload", in.Upload)
	}
	if len(in.Manifest) > maxManifest {
		return fmt.Errorf("an upload's manifest has up to %d bytes", maxManifest)
	}
	var u uploadManifest
	if err := json.Unmarshal(in.Manifest, &u); err != nil || u.ID != in.Upload {
		return fmt.Errorf("the manifest isn't upload %s's", in.Upload)
	}
	return nil
}

// WriteUploadManifest writes an upload's manifest beside its pieces. The
// manifest goes with them, whether the upload is finished, cancelled or let
// go, and nothing puts it back, so unlike what WriteFile writes, the drift
// check doesn't remember it.
var WriteUploadManifest = agent.Register(agent.Def[WriteUploadManifestInput, agent.Result]{
	Name:        "files.WriteUploadManifest",
	Summary:     "Keep what an upload is",
	Description: "Writes what the panel keeps of an upload, where its file goes and how large it is, in the folder its pieces wait in.",
	Effects: func(in WriteUploadManifestInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: uploadManifestPath(in.Upload), DiskBytes: int64(len(in.Manifest))}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WriteUploadManifestInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: uploadManifestPath(in.Upload)}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := env.System.Files.Beneath(UploadsDir).WriteFile(ctx, uploadManifestPath(in.Upload), in.Manifest, 0o600, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

func init() { agent.OnStart("files.uploads", forgetUploadManifests) }

// forgetUploadManifests drops the manifests of uploads from what the drift
// check compares with the machine. Builds before this one wrote them with
// WriteFile, which remembers what it writes, and one of those builds
// didn't forget a manifest when its upload was finished, which the check
// then reported missing for ever. Nothing puts a manifest back, so none
// belongs there.
func forgetUploadManifests(ctx context.Context, env *agent.Env) error {
	env.Forget(ctx, UploadsDir)
	return nil
}

// readManifest reads what the panel keeps of an upload beside its pieces.
func readManifest(ctx context.Context, files system.Files, id string) (uploadManifest, error) {
	raw, err := files.ReadFile(ctx, uploadManifestPath(id), 64<<10)
	if err != nil {
		return uploadManifest{}, err
	}
	var u uploadManifest
	if err := json.Unmarshal(raw, &u); err != nil {
		return uploadManifest{}, err
	}
	if u.ID != id {
		return uploadManifest{}, fmt.Errorf("upload %s: its manifest names %s", id, u.ID)
	}
	return u, nil
}

// roomUnder is how much may still be written under dir before its
// filesystem cuts into what agent.KeptFree keeps, and false when the
// server can't tell.
func roomUnder(ctx context.Context, env *agent.Env, dir string) (int64, bool) {
	m, err := env.System.Metrics.System(ctx)
	if err != nil {
		return 0, false
	}
	return roomIn(m.Filesystems, dir)
}

// roomIn is how much may still be written under dir before the filesystem
// of those mounted that holds it cuts into what agent.KeptFree keeps, and
// false when none of them does.
func roomIn(filesystems []system.FSUsage, dir string) (int64, bool) {
	var fs *system.FSUsage
	for i, f := range filesystems {
		if (f.Mount == "/" || dir == f.Mount || strings.HasPrefix(dir, f.Mount+"/")) && (fs == nil || len(f.Mount) > len(fs.Mount)) {
			fs = &filesystems[i]
		}
	}
	if fs == nil {
		return 0, false
	}
	return fs.FreeBytes - agent.KeptFree(fs.SizeBytes), true
}
