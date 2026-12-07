package remote

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/klauspost/compress/zstd"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An archive a migration reads, uploaded to it or fetched for it, is in
// its staging directory: a file, or the directory of the pieces an upload
// came in, read as the file they make one after the other. The agent
// reads it and takes data out of it as root, on the migration's own
// files alone, refusing entries whose names would leave where they go,
// leaving out links that lead out and devices, and stopping an archive
// that expands past what the migration allows.

// UploadChunkBytes is the size of every piece of an upload but the last.
const UploadChunkBytes = 8 << 20

// Limits of what is read out of an archive.
const (
	maxListed      = 100_000
	maxArchiveRead = 32 << 20
	// MaxExtractBytes bounds what one extraction writes, whatever room the
	// migration has.
	MaxExtractBytes = 1 << 40
	maxExtractEntry = 5_000_000
)

// maxReadTotal bounds what one read of files answers with, so the answer
// fits the agent's body in base64 with their names; the files past it are
// left for the next read. Tests make it small.
var maxReadTotal int64 = 48 << 20

// ArchiveEntry is an entry of an archive, or of a mounted directory.
type ArchiveEntry struct {
	Name string `json:"name" doc:"Its path, relative and clean"`
	// Type is file, dir, link, or other for devices, pipes and the like,
	// which nothing takes out.
	Type   string `json:"type" enum:"file,dir,link,other" doc:"What it is"`
	Size   int64  `json:"size,omitempty" doc:"A file's size, in bytes"`
	Mode   uint32 `json:"mode,omitempty" doc:"Its permissions"`
	Target string `json:"target,omitempty" doc:"Where a link points"`
}

// Entry types.
const (
	EntryFile  = "file"
	EntryDir   = "dir"
	EntryLink  = "link"
	EntryOther = "other"
)

// ArchiveRef names an archive in a migration's staging directory.
type ArchiveRef struct {
	// Path is the archive's file, or the directory of an upload's pieces.
	Path string `json:"path" doc:"The archive, or the directory of its pieces, in a migration's staging directory"`
	// Within names a file of the archive that is itself a tar, compressed
	// or not, read in its place as it streams by and never taken out, such
	// as the home directory a cPanel backup keeps as homedir.tar.
	Within string `json:"within,omitempty" doc:"A file of the archive that is itself a tar, compressed or not, read in its place without taking it out" example:"cpmove-acme/homedir.tar"`
}

// Validate checks the archive is in a staging directory.
func (in ArchiveRef) Validate() error {
	if in.Within != "" {
		if c, err := cleanEntry(in.Within); err != nil || c != in.Within {
			return fmt.Errorf("%q isn't a clean path in the archive", in.Within)
		}
	}
	return checkStaging(in.Path)
}

// staging splits the path into the migration's staging directory and the
// name below it.
func (in ArchiveRef) staging() (dir, name string) {
	rel := strings.TrimPrefix(in.Path, StagingRoot+"/")
	id, name, _ := strings.Cut(rel, "/")
	return StagingRoot + "/" + id, name
}

// ListArchiveInput lists an archive.
type ListArchiveInput struct {
	Archive ArchiveRef `json:"archive" doc:"The archive"`
}

// Validate implements agent.Input.
func (in ListArchiveInput) Validate() error { return in.Archive.Validate() }

// ListArchiveOutput is what an archive holds.
type ListArchiveOutput struct {
	Entries []ArchiveEntry `json:"entries" doc:"Its entries, in the order it keeps them"`
	// Truncated says it has more entries than are listed.
	Truncated bool `json:"truncated,omitempty" doc:"Whether it holds more than are listed"`
}

// ListArchive lists what an archive in a staging directory holds.
var ListArchive = agent.Register(agent.Def[ListArchiveInput, ListArchiveOutput]{
	Name:        "migration.ListArchive",
	Summary:     "List an archive a migration reads",
	Description: "Lists the entries of a tar, compressed tar or zip archive in a migration's staging directory, such as a panel's backup uploaded to it.",
	Effects:     func(ListArchiveInput) []system.Effect { return nil },
	Run: func(ctx context.Context, env *agent.Env, in ListArchiveInput) (ListArchiveOutput, error) {
		var out ListArchiveOutput
		err := walkArchive(ctx, env, in.Archive, func(e archiveItem) error {
			if len(out.Entries) == maxListed {
				out.Truncated = true
				return errStop
			}
			out.Entries = append(out.Entries, e.entry)
			return nil
		})
		return out, err
	},
})

// ReadArchiveInput reads files out of an archive.
type ReadArchiveInput struct {
	Archive ArchiveRef `json:"archive" doc:"The archive"`
	Names   []string   `json:"names" minItems:"1" maxItems:"1000" doc:"The files to read, by their paths in it"`
	// Max bounds each file; 8 MiB when left out.
	Max int64 `json:"max,omitempty" minimum:"0" doc:"The most read of each file, in bytes; 8 MiB when left out"`
	// Head reads a file larger than Max up to Max, as the start of a dump
	// tells what made it, rather than refusing it.
	Head bool `json:"head,omitempty" doc:"Whether a file larger than max is read up to max rather than refused"`
}

// Validate implements agent.Input.
func (in ReadArchiveInput) Validate() error {
	if len(in.Names) == 0 || len(in.Names) > 1000 {
		return errors.New("read 1 to 1000 files at a time")
	}
	for _, n := range in.Names {
		if _, err := cleanEntry(n); err != nil {
			return err
		}
	}
	if in.Max < 0 || in.Max > maxArchiveRead {
		return fmt.Errorf("a file is read up to %d bytes", maxArchiveRead)
	}
	return in.Archive.Validate()
}

// ReadOutput is the files read, by their names; a file that isn't there,
// or isn't a file, is left out.
type ReadOutput struct {
	Files map[string][]byte `json:"files" doc:"What each file holds, by its name; those that aren't there are left out"`
	// Left are files there that weren't read, since the answer had as much
	// as one holds; a read of those alone answers with them.
	Left []string `json:"left,omitempty" doc:"Files there that weren't read, as the answer was full; read them next"`
}

// readBudget keeps what one read answers with within maxReadTotal: a file
// that would take it past goes to Left, unless nothing was read yet, as one
// file within its own limit always fits.
type readBudget struct {
	out  *ReadOutput
	used int64
}

// fits reports whether a file of size bytes goes in the answer, putting
// it in Left otherwise.
func (b *readBudget) fits(name string, size int64) bool {
	if len(b.out.Files) > 0 && b.used+size > maxReadTotal {
		b.out.Left = append(b.out.Left, name)
		return false
	}
	return true
}

func (b *readBudget) add(name string, data []byte) {
	b.out.Files[name] = data
	b.used += int64(len(data))
}

// ReadArchive reads files out of an archive in a staging directory.
var ReadArchive = agent.Register(agent.Def[ReadArchiveInput, ReadOutput]{
	Name:        "migration.ReadArchive",
	Summary:     "Read files out of an archive a migration reads",
	Description: "Reads files out of a tar, compressed tar or zip archive in a migration's staging directory, without taking anything out.",
	Effects:     func(ReadArchiveInput) []system.Effect { return nil },
	Run: func(ctx context.Context, env *agent.Env, in ReadArchiveInput) (ReadOutput, error) {
		out := ReadOutput{Files: map[string][]byte{}}
		limit := in.Max
		if limit == 0 {
			limit = defaultOutput
		}
		want := map[string]bool{}
		for _, n := range in.Names {
			c, _ := cleanEntry(n)
			want[c] = true
		}
		budget := readBudget{out: &out}
		err := walkArchive(ctx, env, in.Archive, func(e archiveItem) error {
			if !want[e.entry.Name] || e.entry.Type != EntryFile {
				return nil
			}
			delete(want, e.entry.Name)
			// The size the archive gives goes first, so a file that can't
			// fit isn't read; what it holds counts once it is.
			if !budget.fits(e.entry.Name, min(max(e.entry.Size, 0), limit)) {
				return stopWhenDone(want)
			}
			data, err := io.ReadAll(io.LimitReader(e.open(), limit+1))
			if err != nil {
				return err
			}
			if int64(len(data)) > limit {
				if !in.Head {
					return fmt.Errorf("%s in the archive is larger than %d bytes", e.entry.Name, limit)
				}
				data = data[:limit]
			}
			if budget.fits(e.entry.Name, int64(len(data))) {
				budget.add(e.entry.Name, data)
			}
			return stopWhenDone(want)
		})
		return out, err
	},
})

// stopWhenDone ends a walk once every file wanted was found.
func stopWhenDone(want map[string]bool) error {
	if len(want) == 0 {
		return errStop
	}
	return nil
}

// ExtractMember is what an extraction takes out of an archive.
type ExtractMember struct {
	// Path is the directory or file in the archive.
	Path string `json:"path" doc:"The directory or file in the archive" example:"homedir/public_html"`
	// Dest is where it goes, in the same staging directory as the archive.
	Dest string `json:"dest" doc:"Where it goes, in the archive's staging directory"`
	// Directory takes a directory's contents into Dest, in place of what
	// was there.
	Directory bool     `json:"directory,omitempty" doc:"Whether it is a directory whose contents go into dest"`
	Exclude   []string `json:"exclude,omitempty" doc:"Patterns of what is left out"`
	// Decompress takes a file compressed with gzip or zstd out as what it
	// holds, as panels keep their dumps (shop.sql.zst); a file that isn't
	// is taken out as it is.
	Decompress bool `json:"decompress,omitempty" doc:"Whether a file compressed with gzip or zstd is taken out as what it holds"`
}

// ExtractInput takes directories and files out of an archive, in one
// pass over it.
type ExtractInput struct {
	Archive ArchiveRef      `json:"archive" doc:"The archive"`
	Members []ExtractMember `json:"members" minItems:"1" maxItems:"10000" doc:"What is taken out, and where each goes"`
	// MaxBytes stops an archive that expands past it, such as one made to
	// fill the disk.
	MaxBytes int64 `json:"maxBytes" minimum:"1" doc:"The most the extraction writes, in bytes"`
}

// Validate implements agent.Input.
func (in ExtractInput) Validate() error {
	if err := in.Archive.Validate(); err != nil {
		return err
	}
	if len(in.Members) == 0 || len(in.Members) > 10000 {
		return errors.New("take 1 to 10000 members out at a time")
	}
	if in.MaxBytes <= 0 || in.MaxBytes > MaxExtractBytes {
		return fmt.Errorf("an extraction writes 1 to %d bytes", int64(MaxExtractBytes))
	}
	dir, _ := in.Archive.staging()
	for _, m := range in.Members {
		if c, err := cleanEntry(m.Path); err != nil || c != m.Path {
			return fmt.Errorf("%q isn't a clean path in the archive", m.Path)
		}
		if err := checkStaging(m.Dest); err != nil {
			return err
		}
		if !strings.HasPrefix(m.Dest, dir+"/") || m.Dest == in.Archive.Path || strings.HasPrefix(in.Archive.Path, m.Dest+"/") || strings.HasPrefix(m.Dest, in.Archive.Path+"/") {
			return fmt.Errorf("%s isn't beside the archive in its staging directory", m.Dest)
		}
		if err := checkExcludes(m.Exclude); err != nil {
			return err
		}
		if m.Decompress && m.Directory {
			return fmt.Errorf("%s is a directory, and only a file is decompressed", m.Path)
		}
	}
	return nil
}

// ExtractStats is what an extraction took out for one member.
type ExtractStats struct {
	Files int64 `json:"files" doc:"Files taken out"`
	Dirs  int64 `json:"dirs,omitempty" doc:"Directories made"`
	Links int64 `json:"links,omitempty" doc:"Links kept, which stay inside"`
	Bytes int64 `json:"bytes" doc:"Bytes written"`
	// Skipped counts what was left out: links that lead outside the
	// member, devices, pipes and the like.
	Skipped int64 `json:"skipped,omitempty" doc:"What was left out: links leading outside, devices and pipes"`
	// Found says the member was in the archive.
	Found bool `json:"found" doc:"Whether the archive has the member"`
}

// ExtractOutput is what each member came to, in the input's order.
type ExtractOutput struct {
	Members []ExtractStats `json:"members" doc:"What each member came to, in order"`
}

// Extract takes directories and files out of an archive in a staging
// directory.
var Extract = agent.Register(agent.Def[ExtractInput, ExtractOutput]{
	Name:    "migration.Extract",
	Summary: "Take data out of an archive a migration reads",
	Description: "Takes directories and files out of a tar, compressed tar or zip archive in a migration's staging directory into the same " +
		"directory, owned by the migration's own user, in one pass over the archive. An entry named to leave where it goes stops the " +
		"extraction, as does an archive that expands past the bytes allowed; links that lead out of their member, devices and pipes are left " +
		"out, and set-ID bits dropped. A file taken out alone can be decompressed as it is, when it is gzip or zstd, such as a database's " +
		"dump in a panel's backup, and zstd is decoded with a bounded window.",
	Effects: func(in ExtractInput) []system.Effect {
		out := make([]system.Effect, len(in.Members))
		from := in.Archive.Path
		if in.Archive.Within != "" {
			from += ":" + in.Archive.Within
		}
		for i, m := range in.Members {
			out[i] = system.Effect{Type: system.EffectFile, Action: "copy", Target: m.Dest, Source: from + ":" + m.Path}
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in ExtractInput) (ExtractOutput, error) {
		out := ExtractOutput{Members: make([]ExtractStats, len(in.Members))}
		if env.Check {
			return out, nil
		}
		dir, _ := in.Archive.staging()
		files := env.System.Files.Beneath(StagingRoot)
		owner := system.Owner{User: User}
		// A directory member replaces what an earlier extraction left.
		for _, m := range in.Members {
			if err := stagingParents(ctx, files, m.Dest); err != nil {
				return out, err
			}
			if m.Directory {
				if err := files.RemoveAll(ctx, m.Dest); err != nil && !missing(err) {
					return out, err
				}
				if err := files.Mkdir(ctx, m.Dest, 0o700, owner); err != nil {
					return out, err
				}
			}
		}
		tree, err := files.OpenTree(ctx, dir)
		if err != nil {
			return out, err
		}
		defer tree.Close()
		x := &extraction{tree: tree, owner: owner, left: in.MaxBytes, made: map[string]bool{}, dirTimes: map[string]time.Time{}}
		x.times, _ = tree.(system.TreeTimes)
		var entries int
		err = walkArchive(ctx, env, in.Archive, func(e archiveItem) error {
			entries++
			if entries > maxExtractEntry {
				return fmt.Errorf("the archive has more than %d entries", maxExtractEntry)
			}
			for i, m := range in.Members {
				rel, ok := memberPath(m, e.entry.Name)
				if !ok {
					continue
				}
				out.Members[i].Found = true
				// What is below a directory left out is left out with it,
				// as rsync never goes into it.
				if rel != "" && excludedBelow(m.Exclude, rel, e.entry.Type == EntryDir) {
					continue
				}
				dest := strings.TrimPrefix(m.Dest, dir+"/")
				if rel != "" {
					dest += "/" + rel
				}
				if err := x.take(ctx, e, m, rel, dest, &out.Members[i]); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			// Directories keep their times once nothing more is written in
			// them.
			err = x.keepDirTimes()
		}
		return out, err
	},
})

// memberPath is where an entry is below a member: "" for the member
// itself, or the path below it.
func memberPath(m ExtractMember, name string) (string, bool) {
	if name == m.Path {
		return "", true
	}
	if m.Directory && strings.HasPrefix(name, m.Path+"/") {
		return name[len(m.Path)+1:], true
	}
	return "", false
}

// extraction writes what an archive's entries hold into the tree of the
// migration's staging directory.
type extraction struct {
	tree  system.Tree
	owner system.Owner
	left  int64
	made  map[string]bool
	// times keeps entries' modification times, as rsync -a does, when the
	// tree can; dirTimes waits for the end, since what is written in a
	// directory changes its time.
	times    system.TreeTimes
	dirTimes map[string]time.Time
}

// keepTime gives a name the modification time its entry had.
func (x *extraction) keepTime(name string, t time.Time) error {
	if x.times == nil || t.IsZero() {
		return nil
	}
	return x.times.SetModTime(name, t)
}

func (x *extraction) keepDirTimes() error {
	for _, dir := range slices.Sorted(maps.Keys(x.dirTimes)) {
		if err := x.keepTime(dir, x.dirTimes[dir]); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
	}
	return nil
}

func (x *extraction) take(ctx context.Context, e archiveItem, m ExtractMember, rel, dest string, st *ExtractStats) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch e.entry.Type {
	case EntryDir:
		if rel == "" {
			if !m.Directory {
				st.Skipped++
			} else {
				// The member's own directory keeps its time too, as rsync -a
				// gives the directory it copies into.
				x.dirTimes[dest] = e.modTime
			}
			return nil
		}
		if err := x.dirs(dest); err != nil {
			return err
		}
		x.dirTimes[dest] = e.modTime
		st.Dirs++
		return nil
	case EntryFile:
		if rel == "" && m.Directory {
			st.Skipped++
			return nil
		}
		if err := x.dirs(path.Dir(dest)); err != nil {
			return err
		}
		src := e.open()
		if m.Decompress && rel == "" {
			r, done, err := decompressed(src)
			if err != nil {
				return fmt.Errorf("taking %s out: %w", e.entry.Name, err)
			}
			defer done()
			src = r
		}
		// What is written counts, so a file that decompresses past the
		// room stops as an archive that expands past it does.
		n, err := x.tree.Create(dest, &capped{r: src, left: &x.left}, fs.FileMode(e.entry.Mode).Perm()|0o600, x.owner)
		if errors.Is(err, errExpands) {
			return err
		}
		if err != nil {
			return fmt.Errorf("taking %s out: %w", e.entry.Name, err)
		}
		if err := x.keepTime(dest, e.modTime); err != nil {
			return fmt.Errorf("taking %s out: %w", e.entry.Name, err)
		}
		st.Files++
		st.Bytes += n
		return nil
	case EntryLink:
		switch {
		case rel == "":
			st.Skipped++
			return nil
		case e.hardLink != "":
			// A hard link is taken as the file it names, when that is in
			// the member and was taken out already.
			return x.hardLink(e, m, rel, dest, st)
		case !system.LinkStaysInside(rel, e.entry.Target):
			st.Skipped++
			return nil
		}
		if err := x.dirs(path.Dir(dest)); err != nil {
			return err
		}
		_ = x.tree.Remove(dest)
		if err := x.tree.Symlink(e.entry.Target, dest, x.owner); err != nil {
			st.Skipped++
			return nil
		}
		st.Links++
		return nil
	}
	st.Skipped++
	return nil
}

// hardLink copies the file a hard link names, already taken out in the
// same member.
func (x *extraction) hardLink(e archiveItem, m ExtractMember, rel, dest string, st *ExtractStats) error {
	target, ok := memberPath(m, e.hardLink)
	if !ok || target == "" {
		st.Skipped++
		return nil
	}
	from := strings.TrimSuffix(dest, rel) + target
	info, err := x.tree.Lstat(from)
	if err != nil || info.Mode.Type() != 0 {
		st.Skipped++
		return nil
	}
	r, err := x.tree.Open(from)
	if err != nil {
		st.Skipped++
		return nil
	}
	defer r.Close()
	n, err := x.tree.Create(dest, &capped{r: r, left: &x.left}, info.Perm(), x.owner)
	if err != nil {
		return err
	}
	if err := x.keepTime(dest, info.ModTime); err != nil {
		return err
	}
	st.Files++
	st.Bytes += n
	return nil
}

// dirs makes a directory and those above it, in the tree.
func (x *extraction) dirs(dir string) error {
	if dir == "." || dir == "" || x.made[dir] {
		return nil
	}
	if err := x.dirs(path.Dir(dir)); err != nil {
		return err
	}
	info, err := x.tree.Lstat(dir)
	switch {
	case err == nil && info.IsDir():
	case err == nil:
		// A file or link where the archive has a directory: the
		// directory wins, as the later entry.
		if err := x.tree.Remove(dir); err != nil {
			return err
		}
		fallthrough
	default:
		if err := x.tree.Mkdir(dir, 0o700, x.owner); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
	}
	x.made[dir] = true
	return nil
}

// errExpands stops an archive that expands past what was allowed.
var errExpands = errors.New("the archive expands past the room the migration has for it")

// capped stops a reader once the bytes left run out.
type capped struct {
	r    io.Reader
	left *int64
}

func (c *capped) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	*c.left -= int64(n)
	if *c.left < 0 {
		return n, errExpands
	}
	return n, err
}

// errStop ends a walk early, without failing.
var errStop = errors.New("stop")

// archiveItem is an entry being walked, with what it holds.
type archiveItem struct {
	entry ArchiveEntry
	// hardLink is the name a tar's hard link names.
	hardLink string
	modTime  time.Time
	open     func() io.Reader
}

// cleanEntry checks an entry's name and returns it cleaned: a leading ./
// goes, and a name that is absolute or climbs out with .. is refused.
func cleanEntry(name string) (string, error) {
	n := strings.TrimSuffix(strings.TrimPrefix(name, "./"), "/")
	for strings.HasPrefix(n, "./") {
		n = strings.TrimPrefix(n, "./")
	}
	if n == "" || n == "." {
		return "", nil
	}
	if strings.HasPrefix(n, "/") || strings.ContainsFunc(n, unicode.IsControl) || strings.Contains(n, "\\") {
		return "", fmt.Errorf("the archive has an entry %q that leads outside where it is taken out", name)
	}
	c := path.Clean(n)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("the archive has an entry %q that leads outside where it is taken out", name)
	}
	// A name that climbs back to where it starts, such as a/.., is the
	// archive's top, as . is.
	if c == "." {
		return "", nil
	}
	return c, nil
}

// walkArchive calls fn with each entry of an archive, the format told by
// its first bytes, until fn returns errStop.
func walkArchive(ctx context.Context, env *agent.Env, ref ArchiveRef, fn func(archiveItem) error) error {
	dir, name := ref.staging()
	if name == "" {
		return errors.New("the archive is the staging directory itself")
	}
	// The staging directory is opened following no link below where every
	// migration's is, as everything else in it is.
	tree, err := env.System.Files.Beneath(StagingRoot).OpenTree(ctx, dir)
	if err != nil {
		return err
	}
	defer tree.Close()
	src, err := openStaged(tree, name)
	if err != nil {
		return err
	}
	defer src.Close()
	if ref.Within != "" {
		return walkWithin(ctx, src, ref.Within, fn)
	}
	return walkSource(ctx, src, fn)
}

// walkWithin calls fn with each entry of the tar the archive src reads
// keeps as the file within, as it streams by, until fn returns errStop.
func walkWithin(ctx context.Context, src system.RandomReader, within string, fn func(archiveItem) error) error {
	found := false
	var inner error
	err := walkSource(ctx, src, func(e archiveItem) error {
		if e.entry.Name != within {
			return nil
		}
		if e.entry.Type != EntryFile {
			return fmt.Errorf("%s in the archive isn't a file", within)
		}
		found = true
		br := bufio.NewReader(e.open())
		head, _ := br.Peek(512)
		inner = walkTarStream(ctx, head, br, fn)
		return errStop
	})
	switch {
	case err != nil:
		return err
	case !found:
		return fmt.Errorf("the archive has no %s", within)
	case errors.Is(inner, errNotTar):
		return fmt.Errorf("%s in the archive isn't a tar or a compressed tar", within)
	case errors.Is(inner, errStop):
		return nil
	}
	return inner
}

// walkSource calls fn with each entry of the archive src reads, the format
// told by its first bytes, until fn returns errStop.
func walkSource(ctx context.Context, src system.RandomReader, fn func(archiveItem) error) error {
	head := make([]byte, 512)
	n, _ := src.ReadAt(head, 0)
	head = head[:n]
	var walk error
	if bytes.HasPrefix(head, []byte("PK\x03\x04")) || bytes.HasPrefix(head, []byte("PK\x05\x06")) {
		walk = walkZip(ctx, src, fn)
	} else {
		walk = walkTar(ctx, head, src, fn)
	}
	if errors.Is(walk, errStop) {
		return nil
	}
	return walk
}

// The first bytes of what gzip and zstd write.
var (
	gzipMagic = []byte{0x1f, 0x8b}
	zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}
)

// maxZstdWindow bounds the window a zstd stream may have the decoder keep,
// as the zstd tool's own decoder does unless told otherwise, so a crafted
// archive can't have the agent allocate more than that.
const maxZstdWindow = 128 << 20

// newZstd reads a zstd stream with one decoder and the window bounded,
// rather than the decoders' defaults of several goroutines and a window
// of up to 512 MiB.
func newZstd(r io.Reader) (*zstd.Decoder, error) {
	return zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(maxZstdWindow))
}

// decompressed reads a file compressed with gzip or zstd as what it holds,
// told by its first bytes, and any other file as it is; done lets go of
// the decoder.
func decompressed(r io.Reader) (out io.Reader, done func(), err error) {
	br := bufio.NewReader(r)
	head, _ := br.Peek(len(zstdMagic))
	switch {
	case bytes.HasPrefix(head, gzipMagic):
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, err
		}
		return gz, func() { gz.Close() }, nil
	case bytes.HasPrefix(head, zstdMagic):
		zr, err := newZstd(br)
		if err != nil {
			return nil, nil, err
		}
		return zr, zr.Close, nil
	}
	return br, func() {}, nil
}

// errNotTar is what a walk of something neither tar nor zip ends with.
var errNotTar = errors.New("the archive isn't a tar, a compressed tar or a zip archive")

func walkTar(ctx context.Context, head []byte, src system.RandomReader, fn func(archiveItem) error) error {
	return walkTarStream(ctx, head, io.NewSectionReader(src, 0, src.Size()), fn)
}

// walkTarStream calls fn with each entry of the tar r reads, compressed
// with gzip or zstd as head, its first bytes, tells, or not.
func walkTarStream(ctx context.Context, head []byte, r io.Reader, fn func(archiveItem) error) error {
	switch {
	case bytes.HasPrefix(head, gzipMagic):
		gz, err := gzip.NewReader(r)
		if err != nil {
			return fmt.Errorf("reading the archive: %w", err)
		}
		defer gz.Close()
		r = gz
	case bytes.HasPrefix(head, zstdMagic):
		zr, err := newZstd(r)
		if err != nil {
			return fmt.Errorf("reading the archive: %w", err)
		}
		defer zr.Close()
		r = zr
	case len(head) < 262 || string(head[257:262]) != "ustar":
		return errNotTar
	}
	tr := tar.NewReader(r)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the archive: %w", err)
		}
		name, err := cleanEntry(h.Name)
		if err != nil {
			return err
		}
		if name == "" {
			continue
		}
		it := archiveItem{entry: ArchiveEntry{Name: name, Mode: uint32(fs.FileMode(h.Mode).Perm())}, modTime: h.ModTime, open: func() io.Reader { return tr }}
		switch h.Typeflag {
		case tar.TypeReg:
			it.entry.Type, it.entry.Size = EntryFile, h.Size
		case tar.TypeDir:
			it.entry.Type = EntryDir
		case tar.TypeSymlink:
			it.entry.Type, it.entry.Target = EntryLink, h.Linkname
		case tar.TypeLink:
			target, err := cleanEntry(h.Linkname)
			if err != nil {
				return err
			}
			it.entry.Type, it.entry.Target, it.hardLink = EntryLink, target, target
		case tar.TypeXGlobalHeader, tar.TypeXHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		default:
			it.entry.Type = EntryOther
		}
		if err := fn(it); err != nil {
			return err
		}
	}
}

func walkZip(ctx context.Context, src system.RandomReader, fn func(archiveItem) error) error {
	zr, err := zip.NewReader(src, src.Size())
	if err != nil {
		return fmt.Errorf("reading the archive: %w", err)
	}
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		name, err := cleanEntry(f.Name)
		if err != nil {
			return err
		}
		if name == "" {
			continue
		}
		mode := f.Mode()
		it := archiveItem{entry: ArchiveEntry{Name: name, Mode: uint32(mode.Perm())}, modTime: f.Modified}
		var rc io.ReadCloser
		it.open = func() io.Reader {
			if rc == nil {
				var err error
				if rc, err = f.Open(); err != nil {
					return errReader{err}
				}
			}
			return rc
		}
		switch {
		case mode.IsDir() || strings.HasSuffix(f.Name, "/"):
			it.entry.Type = EntryDir
		case mode&fs.ModeSymlink != 0:
			target, err := io.ReadAll(io.LimitReader(it.open(), 4097))
			if err != nil || len(target) > 4096 {
				it.entry.Type = EntryOther
			} else {
				it.entry.Type, it.entry.Target = EntryLink, string(target)
			}
		case mode.Type() == 0:
			it.entry.Type, it.entry.Size = EntryFile, int64(f.UncompressedSize64)
		default:
			it.entry.Type = EntryOther
		}
		err = fn(it)
		if rc != nil {
			rc.Close()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// openStaged opens an archive in a staging directory's tree: a file, or
// the directory of an upload's pieces, read as one file.
func openStaged(tree system.Tree, name string) (system.RandomReader, error) {
	info, err := tree.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return tree.OpenRandom(name)
	}
	list, err := tree.ReadDir(name)
	if err != nil {
		return nil, err
	}
	var parts []string
	for _, f := range list {
		if base := path.Base(f.Path); PartIndex(base) >= 0 {
			parts = append(parts, base)
		}
	}
	slices.Sort(parts)
	p := &pieces{}
	for i, base := range parts {
		if PartIndex(base) != i {
			p.Close()
			return nil, fmt.Errorf("the upload is missing its piece %d", i)
		}
		r, err := tree.OpenRandom(name + "/" + base)
		if err != nil {
			p.Close()
			return nil, err
		}
		if i < len(parts)-1 && r.Size() != UploadChunkBytes {
			r.Close()
			p.Close()
			return nil, fmt.Errorf("the upload's piece %d is cut short", i)
		}
		p.parts = append(p.parts, r)
		p.size += r.Size()
	}
	return p, nil
}

// PartName is the file of an upload's piece in its directory.
func PartName(i int) string { return fmt.Sprintf("%06d.part", i) }

// PartIndex is the number of the piece a file of an upload's directory
// holds, or -1 for another file.
func PartIndex(name string) int {
	var i int
	if n, err := fmt.Sscanf(name, "%06d.part", &i); err != nil || n != 1 || i < 0 || PartName(i) != name {
		return -1
	}
	return i
}

// pieces reads an upload's pieces as the one file they make.
type pieces struct {
	parts []system.RandomReader
	size  int64
}

func (p *pieces) Size() int64 { return p.size }

func (p *pieces) ReadAt(b []byte, off int64) (int, error) {
	if off >= p.size {
		return 0, io.EOF
	}
	read := 0
	for len(b) > 0 && off < p.size {
		i := int(off / UploadChunkBytes)
		n, err := p.parts[i].ReadAt(b, off-int64(i)*UploadChunkBytes)
		read += n
		b, off = b[n:], off+int64(n)
		if err != nil && err != io.EOF {
			return read, err
		}
		if n == 0 {
			break
		}
	}
	if len(b) > 0 {
		return read, io.EOF
	}
	return read, nil
}

func (p *pieces) Close() error {
	for _, r := range p.parts {
		r.Close()
	}
	return nil
}

// Archive is an archive a migration reads, in its staging directory.
type Archive struct {
	client agent.Client
	owner  store.ID
	ref    ArchiveRef
}

// OpenArchive returns the archive at p, a file or the directory of an
// upload's pieces in the migration's staging directory, once it reads.
func OpenArchive(ctx context.Context, client agent.Client, owner store.ID, p string) (*Archive, error) {
	a := &Archive{client: client, owner: owner, ref: ArchiveRef{Path: p}}
	if err := a.ref.Validate(); err != nil {
		return nil, err
	}
	return a, nil
}

// Path is the archive's file, or the directory of its pieces.
func (a *Archive) Path() string { return a.ref.Path }

// Within returns the tar this archive keeps as the file member, compressed
// or not, read in its place without taking it out: each read of it reads
// the archive up to the member and through it.
func (a *Archive) Within(member string) (*Archive, error) {
	if a.ref.Within != "" {
		return nil, fmt.Errorf("%s is read within %s already", a.ref.Within, a.ref.Path)
	}
	b := &Archive{client: a.client, owner: a.owner, ref: ArchiveRef{Path: a.ref.Path, Within: member}}
	if err := b.ref.Validate(); err != nil {
		return nil, err
	}
	return b, nil
}

func (a *Archive) opts() agent.CallOptions { return agent.CallOptions{Owner: a.owner} }

// List returns the archive's entries, and whether it holds more.
func (a *Archive) List(ctx context.Context) ([]ArchiveEntry, bool, error) {
	out, err := ListArchive.Call(ctx, a.client, ListArchiveInput{Archive: a.ref}, a.opts())
	return out.Entries, out.Truncated, err
}

// ReadFiles reads files out of the archive, each up to max bytes (8 MiB
// when zero), by their names; those it doesn't have are left out.
func (a *Archive) ReadFiles(ctx context.Context, max int64, names ...string) (map[string][]byte, error) {
	return readAll(names, func(batch []string) (ReadOutput, error) {
		return ReadArchive.Call(ctx, a.client, ReadArchiveInput{Archive: a.ref, Names: batch, Max: max}, a.opts())
	})
}

// ReadHeads reads the start of files out of the archive, up to max bytes
// of each (8 MiB when zero), by their names; those it doesn't have are
// left out.
func (a *Archive) ReadHeads(ctx context.Context, max int64, names ...string) (map[string][]byte, error) {
	return readAll(names, func(batch []string) (ReadOutput, error) {
		return ReadArchive.Call(ctx, a.client, ReadArchiveInput{Archive: a.ref, Names: batch, Max: max, Head: true}, a.opts())
	})
}

// readAll reads files a thousand names at a time, and again those an
// answer left for the next.
func readAll(names []string, read func([]string) (ReadOutput, error)) (map[string][]byte, error) {
	out := map[string][]byte{}
	queue := slices.Clone(names)
	for len(queue) > 0 {
		batch := queue[:min(1000, len(queue))]
		queue = queue[len(batch):]
		res, err := read(batch)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, res.Files)
		if len(res.Left) > 0 {
			if len(res.Files) == 0 {
				return nil, fmt.Errorf("reading %s answered with nothing", res.Left[0])
			}
			queue = append(slices.Clone(res.Left), queue...)
		}
	}
	return out, nil
}

// Extract takes members out of the archive into its staging directory, in
// one pass, writing no more than maxBytes, such as the room the migration
// has, nor than any one extraction writes.
func (a *Archive) Extract(ctx context.Context, members []ExtractMember, maxBytes int64) ([]ExtractStats, error) {
	var stats []ExtractStats
	maxBytes = min(maxBytes, MaxExtractBytes)
	for start := 0; start < len(members); start += 10000 {
		out, err := Extract.Call(ctx, a.client, ExtractInput{Archive: a.ref, Members: members[start:min(start+10000, len(members))], MaxBytes: maxBytes}, a.opts())
		if err != nil {
			return nil, err
		}
		stats = append(stats, out.Members...)
	}
	return stats, nil
}

// checkExcludes checks patterns of what a copy leaves out.
func checkExcludes(patterns []string) error {
	if len(patterns) > 256 {
		return errors.New("a copy leaves out at most 256 patterns")
	}
	for _, x := range patterns {
		if x == "" || len(x) > 1024 || strings.ContainsFunc(x, unicode.IsControl) {
			return fmt.Errorf("%q isn't a pattern", x)
		}
		if _, err := path.Match(strings.TrimPrefix(x, "/"), ""); err != nil {
			return fmt.Errorf("%q isn't a pattern", x)
		}
	}
	return nil
}

// excludedPath reports whether a path below what is copied matches a
// pattern, as rsync matches its excludes: one that starts with a slash
// against the whole path, one with a slash elsewhere against the end of the
// path at a directory's boundary, and one without against the last
// element; one that ends with a slash matches directories alone.
func excludedPath(patterns []string, rel string, dir bool) bool {
	for _, p := range patterns {
		p, dirOnly := strings.CutSuffix(p, "/")
		if dirOnly && !dir {
			continue
		}
		if anchored, ok := strings.CutPrefix(p, "/"); ok {
			if m, _ := path.Match(anchored, rel); m {
				return true
			}
			continue
		}
		for i := 0; i <= len(rel); i++ {
			if i > 0 && rel[i-1] != '/' {
				continue
			}
			if m, _ := path.Match(p, rel[i:]); m {
				return true
			}
		}
	}
	return false
}

// excludedBelow reports whether a path below what is copied is left out:
// it matches a pattern, or a directory it is in does, as a copy that walks
// the tree never goes into a directory left out.
func excludedBelow(patterns []string, rel string, dir bool) bool {
	if len(patterns) == 0 {
		return false
	}
	for i := 0; i < len(rel); i++ {
		if rel[i] == '/' && excludedPath(patterns, rel[:i], true) {
			return true
		}
	}
	return excludedPath(patterns, rel, dir)
}
