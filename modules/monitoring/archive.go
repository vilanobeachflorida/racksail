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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Sites' access logs are kept in the panel's state as compressed daily
// files, one per site and day, as JSON lines the edge writes them in. Each
// minute's entries are appended as a gzip member of their own, which
// gzip reads as one stream, so nothing is rewritten and a file being
// written can be searched.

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
	locks *fileLocks
}

// archive returns the module's access log archive.
func (m *Module) archive(ds *dataStore) accessArchive {
	return accessArchive{dir: filepath.Join(ds.dir, "access"), locks: &m.archiveLocks}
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
	for _, day := range slices.Sorted(maps.Keys(byDay)) {
		if err := a.appendDay(filepath.Join(dir, day+".jsonl.gz"), byDay[day]); err != nil {
			return err
		}
	}
	return nil
}

func (a accessArchive) appendDay(name string, entries []edge.AccessEntry) error {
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
	defer a.locks.lock(name)()
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	if _, err := f.Write(member.Bytes()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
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
	days, err := a.days(dir)
	if err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	grep := strings.ToLower(q.Grep)
	out := []edge.AccessEntry{}
	for i := len(days) - 1; i >= 0 && len(out) < limit; i-- {
		day := days[i]
		if !q.From.IsZero() && day < q.From.UTC().Format(time.DateOnly) {
			break
		}
		if !q.To.IsZero() && day > q.To.UTC().Format(time.DateOnly) {
			continue
		}
		// The last of a day's matches are its newest, kept in a ring.
		ring := make([]edge.AccessEntry, 0, limit-len(out))
		next := 0
		err := readArchive(filepath.Join(dir, day+".jsonl.gz"), func(e edge.AccessEntry) {
			if !q.matches(e, grep) {
				return
			}
			if len(ring) < cap(ring) {
				ring = append(ring, e)
				return
			}
			ring[next] = e
			next = (next + 1) % len(ring)
		})
		if err != nil {
			return nil, err
		}
		ordered := append(slices.Clone(ring[next:]), ring[:next]...)
		slices.SortStableFunc(ordered, func(x, y edge.AccessEntry) int { return y.Time.Compare(x.Time) })
		out = append(out, ordered...)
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

// ArchiveDay is one day's file of a site's archive.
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
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []ArchiveDay{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []ArchiveDay{}
	for _, e := range entries {
		day, ok := strings.CutSuffix(e.Name(), ".jsonl.gz")
		if !ok || e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, ArchiveDay{Day: day, Size: info.Size()})
	}
	slices.SortFunc(out, func(x, y ArchiveDay) int { return strings.Compare(x.Day, y.Day) })
	return out, nil
}

func (a accessArchive) days(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if day, ok := strings.CutSuffix(e.Name(), ".jsonl.gz"); ok && !e.IsDir() {
			out = append(out, day)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Prune removes the files of days older than the days kept.
func (a accessArchive) Prune(now time.Time, keepDays int) error {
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
		days, err := a.days(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, day := range days {
			if day < oldest {
				if err := os.Remove(filepath.Join(dir, day+".jsonl.gz")); err != nil && !errors.Is(err, fs.ErrNotExist) {
					errs = append(errs, err)
				}
			}
		}
		if rest, err := os.ReadDir(dir); err == nil && len(rest) == 0 {
			_ = os.Remove(dir)
		}
	}
	return errors.Join(errs...)
}

// Forget removes a site's archive, as when the site is deleted.
func (a accessArchive) Forget(site store.ID) error {
	dir, err := a.siteDir(site)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// Clear removes every site's archive.
func (a accessArchive) Clear() error { return os.RemoveAll(a.dir) }
