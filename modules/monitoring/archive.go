package monitoring

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/logspace"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Sites' access logs are kept in the panel's state as compressed daily
// files, one per site and day, as JSON lines the edge writes them in. Each
// minute's entries are appended as a gzip member of their own, which
// gzip reads as one stream, so nothing is rewritten and a file being
// written can be searched.
//
// The access logs an account archive brings for a site it makes are
// unpacked under the site's directory, in importedDir, and read with the
// site's own: a day is every file of that day under the site's directory.
// So what the site logged since it was made and what the archive brought
// of the same day are both kept, neither replacing the other. A site
// exported with what an archive brought carries it a level deeper.
//
// Anyone can make a site's access log grow, by asking it for pages. So all
// sites' together take only so much of the disk, past which the oldest days
// of whichever site has the most go, and one day of one site only so much
// of that.

// importedDir is where in a site's archive the access logs an account
// archive brought are unpacked.
const importedDir = "imported"

// dayFile is the suffix of a day's file.
const dayFile = ".jsonl.gz"

// dayShare is the part of what all sites' files may take that one day's
// file may.
const dayShare = 8

// fileLocks keeps appends to one file from interleaving. A file's lock is
// kept only while someone holds it or waits for it, so the locks of past
// days don't pile up.
type fileLocks struct {
	mu    sync.Mutex
	files map[string]*fileLock
}

type fileLock struct {
	sync.Mutex
	users int
}

// lock locks a file and returns what unlocks it.
func (l *fileLocks) lock(name string) (unlock func()) {
	l.mu.Lock()
	if l.files == nil {
		l.files = map[string]*fileLock{}
	}
	fl := l.files[name]
	if fl == nil {
		fl = &fileLock{}
		l.files[name] = fl
	}
	fl.users++
	l.mu.Unlock()
	fl.Lock()
	return func() {
		fl.Unlock()
		l.mu.Lock()
		if fl.users--; fl.users == 0 {
			delete(l.files, name)
		}
		l.mu.Unlock()
	}
}

// held is how many files are locked or waited for.
func (l *fileLocks) held() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.files)
}

// accessArchive is the archive under one directory.
type accessArchive struct {
	dir   string
	state *archiveState
	// room is what all files may take, given what they take now.
	room func(used int64) int64
	log  *slog.Logger
}

// archiveState is what everything that changes the archive shares.
type archiveState struct {
	// locks keep appends to the archive's files from interleaving.
	locks fileLocks
	mu    sync.Mutex
	// used is what all files take, while measured is set.
	measured bool
	used     int64
}

// add counts bytes more, or fewer, in the files.
func (s *archiveState) add(bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used += bytes
}

// forget has the files measured again the next time.
func (s *archiveState) forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.measured = false
}

// archive returns the module's access log archive.
func (m *Module) archive(ds *dataStore) accessArchive {
	log := slog.New(slog.DiscardHandler)
	if svc := m.services(); svc != nil && svc.Log != nil {
		log = svc.Log
	}
	return newArchive(filepath.Join(ds.dir, "access"), &m.archived, log)
}

func newArchive(dir string, state *archiveState, log *slog.Logger) accessArchive {
	return accessArchive{dir: dir, state: state, log: log, room: func(used int64) int64 { return logspace.Room(dir, used) }}
}

func (a accessArchive) siteDir(site store.ID) (string, error) {
	if !site.Valid() {
		return "", fmt.Errorf("%q isn't a site's ID", site)
	}
	return filepath.Join(a.dir, string(site)), nil
}

// Append adds entries to their days' files.
func (a accessArchive) Append(site store.ID, entries []edge.AccessEntry) error {
	if len(entries) == 0 {
		return nil
	}
	dir, err := a.siteDir(site)
	if err != nil {
		return err
	}
	byDay := map[string][]edge.AccessEntry{}
	for _, e := range entries {
		day := e.Time.UTC().Format(time.DateOnly)
		byDay[day] = append(byDay[day], e)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	used, err := a.used()
	if err != nil {
		return err
	}
	most := a.room(used) / dayShare
	for _, day := range slices.Sorted(maps.Keys(byDay)) {
		if err := a.appendDay(filepath.Join(dir, day+dayFile), byDay[day], most); err != nil {
			return err
		}
	}
	return nil
}

// appendDay adds entries to a day's file, unless it takes as much as it
// may already.
func (a accessArchive) appendDay(name string, entries []edge.AccessEntry, most int64) error {
	var member bytes.Buffer
	zw := gzip.NewWriter(&member)
	enc := json.NewEncoder(zw)
	for _, e := range entries {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	defer a.state.locks.lock(name)()
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil || info.Size() >= most {
		f.Close()
		return err
	}
	n, err := f.Write(member.Bytes())
	a.state.add(int64(n))
	if err != nil {
		f.Close()
		return err
	}
	if size := info.Size() + int64(n); size >= most {
		a.log.Warn("a site's access log of the day takes as much as it may, so the rest of the day isn't kept", "file", name, "bytes", size)
	}
	return f.Close()
}

// used is what all files take.
func (a accessArchive) used() (int64, error) {
	a.state.mu.Lock()
	defer a.state.mu.Unlock()
	if !a.state.measured {
		files, err := a.files()
		if err != nil {
			return 0, err
		}
		a.state.used = 0
		for _, f := range files {
			a.state.used += f.Size
		}
		a.state.measured = true
	}
	return a.state.used, nil
}

// files lists every site's files, each site's oldest first.
func (a accessArchive) files() ([]logspace.File, error) {
	sites, err := os.ReadDir(a.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []logspace.File
	for _, s := range sites {
		if !s.IsDir() {
			continue
		}
		days, err := a.dayFiles(filepath.Join(a.dir, s.Name()))
		if err != nil {
			return nil, err
		}
		for _, day := range slices.Sorted(maps.Keys(days)) {
			for _, name := range days[day] {
				if info, err := os.Stat(name); err == nil {
					out = append(out, logspace.File{Log: s.Name(), Name: name, Size: info.Size()})
				}
			}
		}
	}
	return out, nil
}

// Trim removes the oldest days of whichever site has the most until all
// files take a little less than they may.
func (a accessArchive) Trim() error {
	used, err := a.used()
	if err != nil || used <= a.room(used) {
		return err
	}
	files, err := a.files()
	if err != nil {
		return err
	}
	defer a.state.forget()
	most := a.room(used)
	var errs []error
	removed := map[string]int64{}
	for _, f := range logspace.Excess(files, most-most/16) {
		unlock := a.state.locks.lock(f.Name)
		err := os.Remove(f.Name)
		unlock()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		removed[f.Log] += f.Size
	}
	for site, bytes := range removed {
		a.log.Warn("sites' access logs took too much of the disk, so the oldest days of the largest were removed", "site", site, "bytes", bytes, "most", most)
	}
	return errors.Join(errs...)
}

// AccessQuery selects entries of a site's archive.
type AccessQuery struct {
	From, To time.Time
	// Grep keeps entries whose path, host, address, referrer or user agent
	// contain the text, ignoring case.
	Grep string
	// Status keeps answers of one class, such as 4 for 4xx, or one status.
	Status int
	Limit  int
}

// matches reports whether an entry passes the query, apart from the limit.
func (q AccessQuery) matches(e edge.AccessEntry, grep string) bool {
	switch {
	case !q.From.IsZero() && e.Time.Before(q.From):
		return false
	case !q.To.IsZero() && !e.Time.Before(q.To):
		return false
	case q.Status >= 1 && q.Status <= 5 && e.Status/100 != q.Status:
		return false
	case q.Status >= 100 && e.Status != q.Status:
		return false
	case grep != "" && !strings.Contains(strings.ToLower(e.Path+" "+e.Host+" "+e.IP+" "+e.Referer+" "+e.UserAgent), grep):
		return false
	}
	return true
}

// Search returns a site's entries the query selects, newest first.
func (a accessArchive) Search(site store.ID, q AccessQuery) ([]edge.AccessEntry, error) {
	dir, err := a.siteDir(site)
	if err != nil {
		return nil, err
	}
	files, err := a.dayFiles(dir)
	if err != nil {
		return nil, err
	}
	days := slices.Sorted(maps.Keys(files))
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	grep := strings.ToLower(q.Grep)
	newestFirst := func(list []edge.AccessEntry) {
		slices.SortStableFunc(list, func(x, y edge.AccessEntry) int { return y.Time.Compare(x.Time) })
	}
	out := []edge.AccessEntry{}
	for i := len(days) - 1; i >= 0 && len(out) < limit; i-- {
		day := days[i]
		if !q.From.IsZero() && day < q.From.UTC().Format(time.DateOnly) {
			break
		}
		if !q.To.IsZero() && day > q.To.UTC().Format(time.DateOnly) {
			continue
		}
		// A day's newest matches, by their times rather than where they are
		// in its files, since what an archive brought of the day sits in a
		// file of its own.
		keep := limit - len(out)
		var matches []edge.AccessEntry
		for _, name := range files[day] {
			err := readArchive(name, func(e edge.AccessEntry) {
				if !q.matches(e, grep) {
					return
				}
				matches = append(matches, e)
				if len(matches) >= 2*keep+64 {
					newestFirst(matches)
					matches = matches[:keep]
				}
			})
			if err != nil {
				return nil, err
			}
		}
		newestFirst(matches)
		out = append(out, matches[:min(keep, len(matches))]...)
	}
	return out, nil
}

// readArchive reads a day's file, calling fn with each entry. A member cut
// short at the end, being written, ends it.
func readArchive(name string, fn func(edge.AccessEntry)) error {
	f, err := os.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(bufio.NewReader(f))
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var e edge.AccessEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			fn(e)
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, bufio.ErrTooLong) {
		return err
	}
	return nil
}

// ArchiveDay is one day of a site's archive, whose size counts what an
// account archive brought of the day too.
type ArchiveDay struct {
	Day  string `json:"day" format:"date" doc:"The day, as YYYY-MM-DD in UTC" example:"2026-10-19"`
	Size int64  `json:"size" doc:"The file's size, compressed, in bytes"`
}

// Days lists the days a site's archive has, oldest first.
func (a accessArchive) Days(site store.ID) ([]ArchiveDay, error) {
	dir, err := a.siteDir(site)
	if err != nil {
		return nil, err
	}
	files, err := a.dayFiles(dir)
	if err != nil {
		return nil, err
	}
	out := []ArchiveDay{}
	for _, day := range slices.Sorted(maps.Keys(files)) {
		d := ArchiveDay{Day: day}
		for _, name := range files[day] {
			if info, err := os.Stat(name); err == nil {
				d.Size += info.Size()
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// dayFiles lists the files of a site's archive by day: the site's own and
// what account archives brought, under its subdirectories, the site's own
// first.
func (a accessArchive) dayFiles(dir string) (map[string][]string, error) {
	out := map[string][]string{}
	err := filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist) && name == dir:
			return fs.SkipAll
		case err != nil:
			return err
		case d.IsDir():
			return nil
		}
		if day, ok := strings.CutSuffix(d.Name(), dayFile); ok && d.Type().IsRegular() {
			out[day] = append(out[day], name)
		}
		return nil
	})
	for _, names := range out {
		slices.SortStableFunc(names, func(x, y string) int {
			return strings.Count(x, string(filepath.Separator)) - strings.Count(y, string(filepath.Separator))
		})
	}
	return out, err
}

// Prune removes the files of days older than the days kept, and the
// directories that leaves empty.
func (a accessArchive) Prune(now time.Time, keepDays int) error {
	defer a.state.forget()
	sites, err := os.ReadDir(a.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	oldest := now.UTC().AddDate(0, 0, -keepDays).Format(time.DateOnly)
	var errs []error
	for _, s := range sites {
		if !s.IsDir() {
			continue
		}
		dir := filepath.Join(a.dir, s.Name())
		files, err := a.dayFiles(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for day, names := range files {
			if day >= oldest {
				continue
			}
			for _, name := range names {
				if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
					errs = append(errs, err)
				}
			}
		}
		removeEmptyDirs(dir)
	}
	return errors.Join(errs...)
}

// removeEmptyDirs removes dir and the directories under it that hold
// nothing, deepest first.
func removeEmptyDirs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	left := len(entries)
	for _, e := range entries {
		if e.IsDir() {
			removeEmptyDirs(filepath.Join(dir, e.Name()))
			if _, err := os.Lstat(filepath.Join(dir, e.Name())); errors.Is(err, fs.ErrNotExist) {
				left--
			}
		}
	}
	if left == 0 {
		_ = os.Remove(dir)
	}
}

// Forget removes a site's archive, as when the site is deleted.
func (a accessArchive) Forget(site store.ID) error {
	dir, err := a.siteDir(site)
	if err != nil {
		return err
	}
	defer a.state.forget()
	return os.RemoveAll(dir)
}

// Clear removes every site's archive.
func (a accessArchive) Clear() error {
	defer a.state.forget()
	return os.RemoveAll(a.dir)
}
