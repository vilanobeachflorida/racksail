package system

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// ArchiveFormat names a format Racksail packs and unpacks.
type ArchiveFormat string

// Archive formats.
const (
	FormatTar    ArchiveFormat = "tar"
	FormatTarGz  ArchiveFormat = "tar.gz"
	FormatTarZst ArchiveFormat = "tar.zst"
	FormatZip    ArchiveFormat = "zip"
)

// Valid reports whether f is a known format.
func (f ArchiveFormat) Valid() bool {
	switch f {
	case FormatTar, FormatTarGz, FormatTarZst, FormatZip:
		return true
	}
	return false
}

// FormatOf guesses the format from a file name, or returns "".
func FormatOf(name string) ArchiveFormat {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return FormatTarGz
	case strings.HasSuffix(lower, ".tar.zst"), strings.HasSuffix(lower, ".tzst"):
		return FormatTarZst
	case strings.HasSuffix(lower, ".tar"):
		return FormatTar
	case strings.HasSuffix(lower, ".zip"):
		return FormatZip
	}
	return ""
}

// PackSpec describes an archive made from a directory of a tree.
type PackSpec struct {
	// Source is the directory to pack and Dest the archive to write, both
	// names inside the tree.
	Source string
	Dest   string
	Format ArchiveFormat
	// Exclude holds glob patterns matched against each path relative to
	// Source and against its last element, such as ".git" or "*.log"; one
	// that starts with a slash, such as "/.cache", only against the path
	// relative to Source, so it leaves out what is at Source's top alone.
	Exclude []string
	// Only names the entries directly in Source the archive holds, such as
	// the files someone picked; everything in Source when empty.
	Only  []string
	Perm  fs.FileMode
	Owner Owner
	// MaxBytes bounds the contents packed; zero means DefaultArchiveMaxBytes.
	MaxBytes int64
	// First names entries at the top of Source that are packed before the
	// rest, in this order, so a reader finds them without reading through
	// everything else, as an account archive's manifest.
	First []string
}

// UnpackSpec describes an archive unpacked into a directory of a tree.
type UnpackSpec struct {
	Archive string
	// From is the tree the archive is read from, when it isn't the one
	// unpacked into, as when it is read for a user who isn't root.
	From   Tree
	Dest   string
	Format ArchiveFormat
	// StripComponents drops leading path elements from every entry.
	StripComponents int
	// Owner owns everything unpacked.
	Owner Owner
	// Merge allows unpacking into a directory that isn't empty, replacing
	// files with the same names.
	Merge bool
	// MaxBytes and MaxEntries bound what the archive may unpack to, against
	// archives that expand to far more than they weigh. Zero means the
	// defaults.
	MaxBytes   int64
	MaxEntries int
	// Allow, when set, is asked before the unpack makes or replaces an
	// entry of a directory it didn't make itself, with that directory as
	// it is, the entry's name in the tree and the file or link the entry
	// replaces, nil when it replaces none. An error stops the unpack, so a
	// caller can hold it to what a user may change of what was there.
	Allow func(dir FileInfo, name string, replaced *FileInfo) error
}

// ArchiveStats counts what was packed or unpacked.
type ArchiveStats struct {
	Files   int   `json:"files" doc:"Regular files"`
	Dirs    int   `json:"dirs" doc:"Directories"`
	Links   int   `json:"links" doc:"Symbolic links"`
	Skipped int   `json:"skipped,omitempty" doc:"Entries left out: devices, sockets and pipes"`
	Bytes   int64 `json:"bytes" doc:"Bytes of file contents"`
}

// Archive limits.
const (
	DefaultArchiveMaxBytes   = 64 << 30
	DefaultArchiveMaxEntries = 1_000_000
	// TreeTempPrefix starts the names of files trees write before renaming
	// them into place; packing leaves them out (TreeTemp).
	TreeTempPrefix = ".racksail-"
	// RestoreDir is the directory at the top of a disk that restores bring
	// data back to before it goes in its place. Nothing that copies, moves
	// or protects what is on the disk takes it along.
	RestoreDir = TreeTempPrefix + "restore"
)

// TreeTemp reports whether a name is one trees give a file they write before
// renaming it into place. The records Racksail keeps beside other files, as in
// the releases of sites, start the same way, end in .json and aren't.
func TreeTemp(name string) bool {
	return strings.HasPrefix(name, TreeTempPrefix) && !strings.HasSuffix(name, ".json")
}

func (s PackSpec) maxBytes() int64 {
	if s.MaxBytes > 0 {
		return s.MaxBytes
	}
	return DefaultArchiveMaxBytes
}

func (s UnpackSpec) maxBytes() int64 {
	if s.MaxBytes > 0 {
		return s.MaxBytes
	}
	return DefaultArchiveMaxBytes
}

func (s UnpackSpec) maxEntries() int {
	if s.MaxEntries > 0 {
		return s.MaxEntries
	}
	return DefaultArchiveMaxEntries
}

// Pack writes the archive described by spec. The archive replaces Dest
// atomically, and Dest is left out when it lies inside Source.
func Pack(ctx context.Context, t Tree, spec PackSpec) (ArchiveStats, error) {
	var stats ArchiveStats
	if !spec.Format.Valid() {
		return stats, fmt.Errorf("archive format %q: %w", spec.Format, ErrInvalid)
	}
	src, err := CleanTreeName(spec.Source)
	if err != nil {
		return stats, err
	}
	dest, err := CleanTreeName(spec.Dest)
	if err != nil {
		return stats, err
	}
	if dest == "." {
		return stats, fmt.Errorf("the archive needs a file name: %w", ErrInvalid)
	}
	if info, err := t.Lstat(src); err != nil {
		return stats, err
	} else if !info.IsDir() {
		return stats, fmt.Errorf("%s isn't a directory: %w", src, ErrInvalid)
	}
	for _, p := range spec.Exclude {
		if _, err := path.Match(p, ""); err != nil {
			return stats, fmt.Errorf("exclude pattern %q: %w", p, ErrInvalid)
		}
	}
	perm := spec.Perm
	if perm == 0 {
		perm = 0o640
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := writeArchive(ctx, t, spec, src, dest, pw, &stats)
		pw.CloseWithError(err)
		done <- err
	}()
	_, createErr := t.Create(dest, pr, perm, spec.Owner)
	pr.CloseWithError(createErr)
	packErr := <-done
	if packErr != nil {
		return stats, packErr
	}
	return stats, createErr
}

// packEntry is one entry to pack, in walk order.
type packEntry struct {
	name string // inside the tree
	rel  string // inside the archive
	info FileInfo
}

func writeArchive(ctx context.Context, t Tree, spec PackSpec, src, dest string, w io.Writer, stats *ArchiveStats) error {
	var entries []packEntry
	var walk func(dir, rel string) error
	walk = func(dir, rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		children, err := t.ReadDir(dir)
		if err != nil {
			return err
		}
		sort.Slice(children, func(i, j int) bool { return children[i].Path < children[j].Path })
		for _, c := range children {
			base := path.Base(c.Path)
			name := path.Join(dir, base)
			childRel := path.Join(rel, base)
			if name == dest || TreeTemp(base) || excluded(spec.Exclude, childRel, base) ||
				(dir == src && len(spec.Only) > 0 && !slices.Contains(spec.Only, base)) {
				continue
			}
			entries = append(entries, packEntry{name: name, rel: childRel, info: c})
			if c.IsDir() {
				if err := walk(name, childRel); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(src, ""); err != nil {
		return err
	}
	if len(spec.First) > 0 {
		rank := func(e packEntry) int {
			if i := slices.Index(spec.First, e.rel); i >= 0 {
				return i
			}
			return len(spec.First)
		}
		slices.SortStableFunc(entries, func(a, b packEntry) int { return rank(a) - rank(b) })
	}

	switch spec.Format {
	case FormatZip:
		zw := zip.NewWriter(w)
		if err := packZip(ctx, t, entries, zw, spec.maxBytes(), stats); err != nil {
			return err
		}
		return zw.Close()
	default:
		cw, err := compressor(spec.Format, w)
		if err != nil {
			return err
		}
		tw := tar.NewWriter(cw)
		if err := packTar(ctx, t, entries, tw, spec.maxBytes(), stats); err != nil {
			return err
		}
		if err := tw.Close(); err != nil {
			return err
		}
		return cw.Close()
	}
}

func excluded(patterns []string, rel, base string) bool {
	for _, p := range patterns {
		if top, anchored := strings.CutPrefix(p, "/"); anchored {
			if ok, _ := path.Match(top, rel); ok {
				return true
			}
			continue
		}
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
		if ok, _ := path.Match(p, base); ok {
			return true
		}
	}
	return false
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func compressor(f ArchiveFormat, w io.Writer) (io.WriteCloser, error) {
	switch f {
	case FormatTarGz:
		return gzip.NewWriter(w), nil
	case FormatTarZst:
		return zstd.NewWriter(w)
	case FormatTar:
		return nopWriteCloser{w}, nil
	}
	return nil, fmt.Errorf("archive format %q: %w", f, ErrInvalid)
}

func packTar(ctx context.Context, t Tree, entries []packEntry, tw *tar.Writer, limit int64, stats *ArchiveStats) error {
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr := &tar.Header{Name: e.rel, Mode: int64(e.info.Perm()), ModTime: e.info.ModTime.UTC(), Format: tar.FormatPAX}
		switch {
		case e.info.IsDir():
			hdr.Typeflag, hdr.Name = tar.TypeDir, e.rel+"/"
			stats.Dirs++
		case e.info.IsSymlink():
			hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, e.info.Target
			stats.Links++
		case e.info.Mode.IsRegular():
			hdr.Typeflag, hdr.Size = tar.TypeReg, e.info.Size
			if stats.Bytes+e.info.Size > limit {
				return fmt.Errorf("the files to pack are larger than %d bytes: %w", limit, ErrTooLarge)
			}
		default:
			stats.Skipped++
			continue
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		n, err := copyFile(t, e.name, tw, e.info.Size)
		if err != nil {
			return err
		}
		stats.Files++
		stats.Bytes += n
	}
	return nil
}

func packZip(ctx context.Context, t Tree, entries []packEntry, zw *zip.Writer, limit int64, stats *ArchiveStats) error {
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr := &zip.FileHeader{Name: e.rel, Method: zip.Deflate, Modified: e.info.ModTime.UTC()}
		switch {
		case e.info.IsDir():
			hdr.Name += "/"
			hdr.Method = zip.Store
			hdr.SetMode(fs.ModeDir | e.info.Perm())
			if _, err := zw.CreateHeader(hdr); err != nil {
				return err
			}
			stats.Dirs++
		case e.info.IsSymlink():
			hdr.Method = zip.Store
			hdr.SetMode(fs.ModeSymlink | 0o777)
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			if _, err := io.WriteString(w, e.info.Target); err != nil {
				return err
			}
			stats.Links++
		case e.info.Mode.IsRegular():
			if stats.Bytes+e.info.Size > limit {
				return fmt.Errorf("the files to pack are larger than %d bytes: %w", limit, ErrTooLarge)
			}
			hdr.SetMode(e.info.Perm())
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			n, err := copyFile(t, e.name, w, e.info.Size)
			if err != nil {
				return err
			}
			stats.Files++
			stats.Bytes += n
		default:
			stats.Skipped++
		}
	}
	return nil
}

// copyFile copies exactly size bytes, the size the header announced; a file
// that changes while it is packed must not corrupt the archive.
func copyFile(t Tree, name string, w io.Writer, size int64) (int64, error) {
	r, err := t.Open(name)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	n, err := io.Copy(w, io.LimitReader(r, size))
	if err != nil {
		return n, err
	}
	if n < size {
		// The file shrank; pad so the archive stays well-formed.
		pad, err := io.CopyN(w, zeroReader{}, size-n)
		return n + pad, err
	}
	return n, nil
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// Unpack unpacks the archive described by spec. Entries can't leave Dest:
// absolute names, names with "..", and links that point out of Dest are
// refused, and the tree never follows a link out of itself.
func Unpack(ctx context.Context, t Tree, spec UnpackSpec) (ArchiveStats, error) {
	var stats ArchiveStats
	if !spec.Format.Valid() {
		return stats, fmt.Errorf("archive format %q: %w", spec.Format, ErrInvalid)
	}
	if spec.StripComponents < 0 || spec.StripComponents > 16 {
		return stats, fmt.Errorf("strip components %d: %w", spec.StripComponents, ErrInvalid)
	}
	archive, err := CleanTreeName(spec.Archive)
	if err != nil {
		return stats, err
	}
	dest, err := CleanTreeName(spec.Dest)
	if err != nil {
		return stats, err
	}
	u := &unpacker{
		ctx: ctx, t: t, spec: spec, dest: dest, stats: &stats,
		made: map[string]bool{}, created: map[string]bool{}, dirs: map[string]FileInfo{}, unpacked: map[string]bool{},
	}
	if err := u.prepareDest(); err != nil {
		return stats, err
	}
	from := t
	if spec.From != nil {
		from = spec.From
	}
	if spec.Format == FormatZip {
		r, err := from.OpenRandom(archive)
		if err != nil {
			return stats, err
		}
		defer r.Close()
		zr, err := zip.NewReader(r, r.Size())
		if err != nil {
			return stats, fmt.Errorf("reading %s: %v: %w", archive, err, ErrInvalid)
		}
		return stats, u.zip(zr)
	}
	r, err := from.Open(archive)
	if err != nil {
		return stats, err
	}
	defer r.Close()
	dr, err := decompressor(spec.Format, r)
	if err != nil {
		return stats, fmt.Errorf("reading %s: %v: %w", archive, err, ErrInvalid)
	}
	defer dr.Close()
	return stats, u.tar(tar.NewReader(dr))
}

// Decompress reads a tar archive of a format as the plain tar it holds,
// for reading an archive without unpacking it.
func Decompress(f ArchiveFormat, r io.Reader) (io.ReadCloser, error) {
	if f == FormatZip {
		return nil, fmt.Errorf("a zip archive isn't a tar: %w", ErrInvalid)
	}
	return decompressor(f, r)
}

func decompressor(f ArchiveFormat, r io.Reader) (io.ReadCloser, error) {
	switch f {
	case FormatTarGz:
		return gzip.NewReader(r)
	case FormatTarZst:
		d, err := zstd.NewReader(r)
		if err != nil {
			return nil, err
		}
		return d.IOReadCloser(), nil
	case FormatTar:
		return io.NopCloser(r), nil
	}
	return nil, fmt.Errorf("archive format %q: %w", f, ErrInvalid)
}

type unpacker struct {
	ctx   context.Context
	t     Tree
	spec  UnpackSpec
	dest  string
	stats *ArchiveStats
	// made are the directories known to be there, created the ones the
	// unpack made itself, and dirs how the others were when it first
	// wrote in them.
	made    map[string]bool
	created map[string]bool
	dirs    map[string]FileInfo
	// unpacked are the regular files the unpack wrote, the only ones a
	// hard link may copy.
	unpacked map[string]bool
	count    int
}

// prepareDest makes sure the destination exists and, unless merging, that
// it is empty.
func (u *unpacker) prepareDest() error {
	info, err := u.t.Lstat(u.dest)
	switch {
	case errors.Is(err, ErrNotFound):
		return u.mkdirAll(u.dest)
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s isn't a directory: %w", u.dest, ErrExists)
	}
	u.made[u.dest] = true
	if u.spec.Merge {
		return nil
	}
	children, err := u.t.ReadDir(u.dest)
	if err != nil {
		return err
	}
	if len(children) > 0 {
		return fmt.Errorf("%s isn't empty: %w", u.dest, ErrNotEmpty)
	}
	return nil
}

// mkdirAll creates name and its missing parents.
func (u *unpacker) mkdirAll(name string) error {
	if name == "." || u.made[name] {
		return nil
	}
	info, err := u.t.Lstat(name)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s exists and isn't a directory: %w", name, ErrExists)
		}
		u.made[name] = true
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	if err := u.mkdirAll(path.Dir(name)); err != nil {
		return err
	}
	if err := u.allow(name, nil); err != nil {
		return err
	}
	switch err := u.t.Mkdir(name, 0o755, u.spec.Owner); {
	case err == nil:
		u.created[name] = true
	case !errors.Is(err, ErrExists):
		return err
	}
	u.made[name] = true
	return nil
}

// allow asks the spec's Allow before name is made or replaced, unless the
// unpack made the directory it is in.
func (u *unpacker) allow(name string, replaced *FileInfo) error {
	dir := path.Dir(name)
	if u.spec.Allow == nil || u.created[dir] {
		return nil
	}
	info, ok := u.dirs[dir]
	if !ok {
		var err error
		if info, err = u.t.Lstat(dir); err != nil {
			return err
		}
		u.dirs[dir] = info
	}
	return u.spec.Allow(info, name, replaced)
}

// target maps an archive entry to a name in the tree, or "" when the entry
// is stripped away. A tar has the names its files had, a backslash in one
// included; in a zip that is how some programs separate directories, which
// is refused rather than unpacked as files with odd names.
func (u *unpacker) target(entry string) (string, error) {
	entry = strings.TrimSuffix(entry, "/")
	if entry == "" || entry == "." {
		return "", nil
	}
	check := TreeName
	if u.spec.Format == FormatZip {
		check = CleanTreeName
	}
	clean, err := check(entry)
	if err != nil {
		return "", err
	}
	parts := strings.Split(clean, "/")
	if len(parts) <= u.spec.StripComponents {
		return "", nil
	}
	return path.Join(u.dest, path.Join(parts[u.spec.StripComponents:]...)), nil
}

func (u *unpacker) next() error {
	if err := u.ctx.Err(); err != nil {
		return err
	}
	u.count++
	if u.count > u.spec.maxEntries() {
		return fmt.Errorf("the archive has more than %d entries: %w", u.spec.maxEntries(), ErrTooLarge)
	}
	return nil
}

func filePerm(mode fs.FileMode) fs.FileMode { return mode.Perm() | 0o600 }

func dirPerm(mode fs.FileMode) fs.FileMode { return mode.Perm() | 0o700 }

func (u *unpacker) dir(name string, perm fs.FileMode) error {
	if err := u.mkdirAll(path.Dir(name)); err != nil {
		return err
	}
	if !u.made[name] {
		info, err := u.t.Lstat(name)
		switch {
		case err == nil && !info.IsDir():
			return fmt.Errorf("%s exists and isn't a directory: %w", name, ErrExists)
		case errors.Is(err, ErrNotFound):
			if err := u.allow(name, nil); err != nil {
				return err
			}
			if err := u.t.Mkdir(name, perm, u.spec.Owner); err != nil {
				return err
			}
			u.created[name] = true
		case err != nil:
			return err
		}
		u.made[name] = true
	}
	u.stats.Dirs++
	return nil
}

// existing describes what is at name that an entry would replace: nil
// when nothing is, and an error when it is a directory.
func (u *unpacker) existing(name string) (*FileInfo, error) {
	info, err := u.t.Lstat(name)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	case info.IsDir():
		return nil, fmt.Errorf("%s exists and is a directory: %w", name, ErrExists)
	}
	return &info, nil
}

func (u *unpacker) file(name string, r io.Reader, perm fs.FileMode) error {
	if err := u.mkdirAll(path.Dir(name)); err != nil {
		return err
	}
	replaced, err := u.existing(name)
	if err != nil {
		return err
	}
	if err := u.allow(name, replaced); err != nil {
		return err
	}
	room := u.spec.maxBytes() - u.stats.Bytes
	n, err := u.t.Create(name, io.LimitReader(r, room+1), perm, u.spec.Owner)
	if err != nil {
		return err
	}
	if n > room {
		u.t.Remove(name)
		return fmt.Errorf("the archive unpacks to more than %d bytes: %w", u.spec.maxBytes(), ErrTooLarge)
	}
	u.unpacked[name] = true
	u.stats.Files++
	u.stats.Bytes += n
	return nil
}

func (u *unpacker) symlink(name, target string) error {
	// The link must stay inside the destination, not just inside the tree.
	rel := strings.TrimPrefix(strings.TrimPrefix(name, u.dest), "/")
	if u.dest == "." {
		rel = name
	}
	if !LinkStaysInside(rel, target) {
		return fmt.Errorf("the archive links %s to %q, outside the destination: %w", rel, target, ErrInvalid)
	}
	if err := u.mkdirAll(path.Dir(name)); err != nil {
		return err
	}
	replaced, err := u.existing(name)
	if err != nil {
		return err
	}
	if err := u.allow(name, replaced); err != nil {
		return err
	}
	if replaced != nil {
		if err := u.t.Remove(name); err != nil {
			return err
		}
		delete(u.unpacked, name)
	}
	if err := u.t.Symlink(target, name, u.spec.Owner); err != nil {
		return err
	}
	u.stats.Links++
	return nil
}

// keepTime gives an unpacked file the time the archive recorded for it,
// when the tree can set times. A build from unpacked sources would
// otherwise take the files a release ships generated for older than what
// they're generated from.
func (u *unpacker) keepTime(name string, mtime time.Time) error {
	t, ok := u.t.(TreeTimes)
	if !ok || mtime.IsZero() {
		return nil
	}
	return t.SetModTime(name, mtime)
}

func (u *unpacker) tar(tr *tar.Reader) error {
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the archive: %v: %w", err, ErrInvalid)
		}
		if err := u.next(); err != nil {
			return err
		}
		name, err := u.target(hdr.Name)
		if err != nil {
			return err
		}
		if name == "" {
			continue
		}
		mode := fs.FileMode(hdr.Mode).Perm()
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = u.dir(name, dirPerm(mode))
		case tar.TypeReg:
			if err = u.file(name, tr, filePerm(mode)); err == nil {
				err = u.keepTime(name, hdr.ModTime)
			}
		case tar.TypeSymlink:
			err = u.symlink(name, hdr.Linkname)
		case tar.TypeLink:
			err = u.hardLink(name, hdr.Linkname, filePerm(mode))
		case tar.TypeXGlobalHeader, tar.TypeXHeader:
		default:
			u.stats.Skipped++
		}
		if err != nil {
			return err
		}
	}
}

// hardLink unpacks a hard link as a copy of the file it names, which must
// already be unpacked; copies can't be used to reach outside the archive,
// such as a file of the destination that was there before.
func (u *unpacker) hardLink(name, linkname string, perm fs.FileMode) error {
	source, err := u.target(linkname)
	if err != nil {
		return err
	}
	if source == "" {
		return fmt.Errorf("hard link %s points at a stripped entry: %w", name, ErrInvalid)
	}
	if !u.unpacked[source] {
		return fmt.Errorf("hard link %s to %s, which the archive didn't unpack before it: %w", name, linkname, ErrInvalid)
	}
	info, err := u.t.Lstat(source)
	if err != nil {
		return fmt.Errorf("hard link %s to %s: %w", name, linkname, err)
	}
	if !info.Mode.IsRegular() {
		return fmt.Errorf("hard link %s to %s, which isn't a regular file: %w", name, linkname, ErrInvalid)
	}
	r, err := u.t.Open(source)
	if err != nil {
		return err
	}
	defer r.Close()
	return u.file(name, r, perm)
}

func (u *unpacker) zip(zr *zip.Reader) error {
	for _, f := range zr.File {
		if err := u.next(); err != nil {
			return err
		}
		name, err := u.target(f.Name)
		if err != nil {
			return err
		}
		if name == "" {
			continue
		}
		mode := f.Mode()
		switch {
		case mode.IsDir():
			err = u.dir(name, dirPerm(mode))
		case mode&fs.ModeSymlink != 0:
			err = u.zipSymlink(f, name)
		case mode.IsRegular():
			if err = u.zipFile(f, name, filePerm(mode)); err == nil {
				err = u.keepTime(name, f.Modified)
			}
		default:
			u.stats.Skipped++
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (u *unpacker) zipFile(f *zip.File, name string, perm fs.FileMode) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("reading %s from the archive: %v: %w", f.Name, err, ErrInvalid)
	}
	defer rc.Close()
	return u.file(name, rc, perm)
}

func (u *unpacker) zipSymlink(f *zip.File, name string) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("reading %s from the archive: %v: %w", f.Name, err, ErrInvalid)
	}
	defer rc.Close()
	target, err := io.ReadAll(io.LimitReader(rc, 4096))
	if err != nil {
		return err
	}
	return u.symlink(name, string(target))
}
