package edge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The edge keeps an access log per owner, one file of JSON lines a day,
// under its state directory, which no route serves. Site logs read it back
// through the admin API, and the monitoring module reads it for analytics
// and bandwidth.

// AccessEntry is one request the edge answered.
type AccessEntry struct {
	Time       time.Time `json:"time" doc:"When the request arrived"`
	Route      string    `json:"route" doc:"The route that answered"`
	Host       string    `json:"host" doc:"The host asked for"`
	Method     string    `json:"method" doc:"The request's method"`
	Path       string    `json:"path" doc:"The path asked for, without the query"`
	Status     int       `json:"status" doc:"The status of the answer"`
	Bytes      int64     `json:"bytes" doc:"The bytes of the answer's body"`
	DurationMS float64   `json:"durationMs" doc:"How long the answer took, in milliseconds"`
	IP         string    `json:"ip" doc:"The client's address"`
	Referer    string    `json:"referer,omitempty" doc:"The page that linked to it"`
	UserAgent  string    `json:"userAgent,omitempty" doc:"The client's user agent"`
	// Bot is the class of client the bot policy saw: human, search, ai or
	// other.
	Bot   string `json:"bot,omitempty" doc:"The class of client: human, search, ai or other"`
	Cache string `json:"cache,omitempty" doc:"What the page cache did: hit, miss or bypass"`
	WAF   string `json:"waf,omitempty" doc:"What the firewall did: detected or blocked"`
	// Page is the ID of a page the edge answered with itself, which the
	// page shows.
	Page string `json:"page,omitempty" doc:"The ID of the page the edge answered with itself, such as a missing page's, which the page shows"`
}

// AccessQuery selects entries of an owner's access log.
type AccessQuery struct {
	// Since and Before bound when the requests arrived.
	Since  time.Time `json:"since,omitzero"`
	Before time.Time `json:"before,omitzero"`
	// Grep keeps entries whose path, host, address, user agent or page ID
	// contain the text, ignoring case.
	Grep string `json:"grep,omitempty"`
	// Errors keeps answers with a status of 400 or more.
	Errors bool `json:"errors,omitempty"`
	// Limit caps the entries returned, newest first; 200 when zero.
	Limit int `json:"limit,omitempty"`
}

// Limits of the access log.
const (
	defaultAccessDays = 14
	maxAccessRead     = 64 << 20
	maxAccessLimit    = 5000
	maxAccessLine     = 16 << 10
)

type accessLog struct {
	dir  string
	days int
	log  *slog.Logger

	mu    sync.Mutex
	files map[store.ID]*accessFile
}

type accessFile struct {
	day string
	f   *os.File
}

func newAccessLog(dir string, days int, log *slog.Logger) *accessLog {
	if days <= 0 {
		days = defaultAccessDays
	}
	return &accessLog{dir: dir, days: days, log: log, files: map[store.ID]*accessFile{}}
}

// write appends an entry to its owner's file of the day.
func (a *accessLog) write(owner store.ID, entry AccessEntry) {
	if a == nil || !owner.Valid() {
		return
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	line = append(line, '\n')
	day := entry.Time.UTC().Format(time.DateOnly)
	a.mu.Lock()
	defer a.mu.Unlock()
	cur, ok := a.files[owner]
	if !ok || cur.day != day {
		if ok {
			cur.f.Close()
		}
		dir := filepath.Join(a.dir, string(owner))
		if err := os.MkdirAll(dir, 0o750); err != nil {
			a.log.Warn("writing the access log", "owner", owner, "error", err)
			delete(a.files, owner)
			return
		}
		f, err := os.OpenFile(filepath.Join(dir, day+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
		if err != nil {
			a.log.Warn("writing the access log", "owner", owner, "error", err)
			delete(a.files, owner)
			return
		}
		cur = &accessFile{day: day, f: f}
		a.files[owner] = cur
		a.prune(dir, entry.Time)
	}
	if _, err := cur.f.Write(line); err != nil {
		a.log.Warn("writing the access log", "owner", owner, "error", err)
	}
}

// prune removes an owner's files older than the days kept.
func (a *accessLog) prune(dir string, now time.Time) {
	oldest := now.UTC().AddDate(0, 0, -a.days).Format(time.DateOnly)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		day, ok := strings.CutSuffix(e.Name(), ".jsonl")
		if ok && day < oldest {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// close closes the open files.
func (a *accessLog) close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for owner, f := range a.files {
		f.f.Close()
		delete(a.files, owner)
	}
}

// read returns an owner's entries matching q, newest first.
func (a *accessLog) read(owner store.ID, q AccessQuery) ([]AccessEntry, error) {
	if !owner.Valid() {
		return nil, fmt.Errorf("owner %q isn't an id", owner)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	limit = min(limit, maxAccessLimit)
	dir := filepath.Join(a.dir, string(owner))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []AccessEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	var days []string
	for _, e := range entries {
		if day, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok && !e.IsDir() {
			days = append(days, day)
		}
	}
	slices.Sort(days)
	slices.Reverse(days)
	grep := strings.ToLower(q.Grep)
	out := []AccessEntry{}
	for _, day := range days {
		if !q.Since.IsZero() && day < q.Since.UTC().Format(time.DateOnly) {
			break
		}
		if !q.Before.IsZero() && day > q.Before.UTC().Format(time.DateOnly) {
			continue
		}
		lines, err := tailLines(filepath.Join(dir, day+".jsonl"))
		if err != nil {
			return nil, err
		}
		for i := len(lines) - 1; i >= 0; i-- {
			var e AccessEntry
			if json.Unmarshal(lines[i], &e) != nil {
				continue
			}
			switch {
			case !q.Since.IsZero() && e.Time.Before(q.Since):
				continue
			case !q.Before.IsZero() && !e.Time.Before(q.Before):
				continue
			case q.Errors && e.Status < 400:
				continue
			case grep != "" && !strings.Contains(strings.ToLower(e.Path+" "+e.Host+" "+e.IP+" "+e.UserAgent+" "+e.Page), grep):
				continue
			}
			out = append(out, e)
			if len(out) == limit {
				return out, nil
			}
		}
	}
	return out, nil
}

// tailLines reads a file's lines, at most its last maxAccessRead bytes.
func tailLines(name string) ([][]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var r io.Reader = f
	if info.Size() > maxAccessRead {
		if _, err := f.Seek(info.Size()-maxAccessRead, io.SeekStart); err != nil {
			return nil, err
		}
		br := bufio.NewReader(f)
		// The first line is cut short; it starts the next one.
		if _, err := br.ReadBytes('\n'); err != nil {
			return nil, nil
		}
		r = br
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxAccessLine)
	var lines [][]byte
	for sc.Scan() {
		lines = append(lines, bytes.Clone(sc.Bytes()))
	}
	if err := sc.Err(); err != nil && !errors.Is(err, bufio.ErrTooLong) {
		return nil, err
	}
	return lines, nil
}

// AccessLog returns an owner's access log entries matching q, newest
// first.
func (e *Edge) AccessLog(owner store.ID, q AccessQuery) ([]AccessEntry, error) {
	return e.access.read(owner, q)
}
