package edge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/logspace"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The edge keeps an access log per owner, as JSON lines in a file a day, or
// several when a day has many, under its state directory, which no route
// serves. Site logs read it back through the admin API, and the monitoring
// module reads it for analytics and bandwidth.
//
// Anyone can have it write as much as they can send requests, so an entry
// holds only so much of what the client chose, and all the logs together
// take only so much of the disk.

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
	maxAccessLimit    = 5000
	// maxAccessPart is what one file holds before its day goes on in the
	// next, and maxAccessRead how much of them one question looks at.
	maxAccessPart = 64 << 20
	maxAccessRead = 256 << 20
	// A line is never longer than maxAccessLine, as what a client sends is
	// cut to these.
	maxAccessLine    = 16 << 10
	maxAccessMethod  = 32
	maxAccessHost    = 256
	maxAccessPath    = 1 << 10
	maxAccessReferer = 1 << 10
	maxAccessAgent   = 512
	// accessWarnings is how often what goes wrong with them is logged.
	accessWarnings = time.Minute
)

type accessLog struct {
	dir  string
	days int
	// part is what one file may take, and room all of them, given what
	// they take now.
	part int64
	room func(used int64) int64
	log  *slog.Logger

	mu    sync.Mutex
	files map[store.ID]*accessFile
	// used is what all files take, once measured is set, and most what
	// they may take until some have to go.
	measured   bool
	used, most int64
	warned     time.Time
}

type accessFile struct {
	accessPart
	f *os.File
}

// accessPart is one file of an owner's log: a day's first, second and so on.
type accessPart struct {
	dir  string
	day  string
	n    int
	size int64
}

func (p accessPart) name() string {
	if p.n == 1 {
		return filepath.Join(p.dir, p.day+".jsonl")
	}
	return filepath.Join(p.dir, p.day+"."+strconv.Itoa(p.n)+".jsonl")
}

// compare puts the files of a log in the order they were written in.
func (p accessPart) compare(other accessPart) int {
	return cmp.Or(cmp.Compare(p.day, other.day), cmp.Compare(p.n, other.n))
}

func newAccessLog(dir string, days int, log *slog.Logger) *accessLog {
	if days <= 0 {
		days = defaultAccessDays
	}
	room := func(used int64) int64 { return logspace.Room(dir, used) }
	return &accessLog{dir: dir, days: days, part: maxAccessPart, room: room, log: log, files: map[store.ID]*accessFile{}}
}

// write appends an entry to its owner's file of the day.
func (a *accessLog) write(owner store.ID, entry AccessEntry) {
	if a == nil || !owner.Valid() {
		return
	}
	entry.Method = cut(entry.Method, maxAccessMethod)
	entry.Host = cut(entry.Host, maxAccessHost)
	entry.Path = cut(entry.Path, maxAccessPath)
	entry.Referer = cut(entry.Referer, maxAccessReferer)
	entry.UserAgent = cut(entry.UserAgent, maxAccessAgent)
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entry); err != nil {
		return
	}
	day := entry.Time.UTC().Format(time.DateOnly)
	a.mu.Lock()
	defer a.mu.Unlock()
	cur, ok := a.files[owner]
	if !ok || cur.day != day || cur.size >= a.part {
		if ok {
			cur.f.Close()
			delete(a.files, owner)
		}
		dir := filepath.Join(a.dir, string(owner))
		next, err := a.open(dir, day)
		if err != nil {
			a.warn("writing the access log", "owner", owner, "error", err)
			return
		}
		cur = next
		a.files[owner] = cur
		a.prune(dir, entry.Time)
	}
	n, err := cur.f.Write(line.Bytes())
	if err != nil {
		a.warn("writing the access log", "owner", owner, "error", err)
	}
	cur.size += int64(n)
	a.used += int64(n)
	if a.used > a.most {
		a.trim()
	}
}

// warn logs what went wrong with the files. Every request can run into it,
// as when the disk is full, so it does so only now and then.
func (a *accessLog) warn(msg string, args ...any) {
	if now := time.Now(); now.Sub(a.warned) >= accessWarnings {
		a.warned = now
		a.log.Warn(msg, args...)
	}
}

// cut returns the start of what a client sent, in at most so many bytes,
// with a mark when it isn't all of it.
func cut(s string, most int) string {
	const mark = "…"
	if len(s) > 4*most {
		s = s[:4*most]
	}
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= most {
		return s
	}
	end := most - len(mark)
	for !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + mark
}

// open opens an owner's file to go on with for a day: the last one, or the
// next once that is full.
func (a *accessLog) open(dir, day string) (*accessFile, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	a.measure()
	parts, err := accessParts(dir)
	if err != nil {
		return nil, err
	}
	p := accessPart{dir: dir, day: day, n: 1}
	for _, other := range parts {
		if other.day == day && other.n >= p.n {
			p = other
		}
	}
	if p.size >= a.part {
		p.n, p.size = p.n+1, 0
	}
	f, err := os.OpenFile(p.name(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	return &accessFile{accessPart: p, f: f}, nil
}

// accessParts lists the files of an owner's log, oldest first.
func accessParts(dir string) ([]accessPart, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []accessPart
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".jsonl")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		p := accessPart{dir: dir, n: 1}
		day, number, several := strings.Cut(name, ".")
		if p.day = day; several {
			if p.n, err = strconv.Atoi(number); err != nil || p.n < 2 {
				continue
			}
		}
		info, err := e.Info()
		if err != nil {
			// It went meanwhile.
			continue
		}
		p.size = info.Size()
		out = append(out, p)
	}
	slices.SortFunc(out, accessPart.compare)
	return out, nil
}

// prune removes an owner's files older than the days kept.
func (a *accessLog) prune(dir string, now time.Time) {
	oldest := now.UTC().AddDate(0, 0, -a.days).Format(time.DateOnly)
	parts, err := accessParts(dir)
	if err != nil {
		return
	}
	for _, p := range parts {
		if p.day < oldest && os.Remove(p.name()) == nil {
			a.used -= p.size
		}
	}
}

// measure works out how much all files take, the first time, and may take.
func (a *accessLog) measure() {
	if !a.measured {
		a.measured = true
		for _, f := range a.all() {
			a.used += f.Size
		}
	}
	a.most = a.room(a.used)
}

// all lists the files of every owner's log, each log's oldest first.
func (a *accessLog) all() []logspace.File {
	owners, err := os.ReadDir(a.dir)
	if err != nil {
		return nil
	}
	var out []logspace.File
	for _, o := range owners {
		parts, err := accessParts(filepath.Join(a.dir, o.Name()))
		if err != nil {
			continue
		}
		for _, p := range parts {
			out = append(out, logspace.File{Log: o.Name(), Name: p.name(), Size: p.size})
		}
	}
	return out
}

// trim removes files until the rest take a little less than they may: the
// oldest of whoever has the most, so a flood of requests to one site costs
// that site its older log rather than the others theirs.
func (a *accessLog) trim() {
	files := a.all()
	a.used = 0
	for _, f := range files {
		a.used += f.Size
	}
	a.most = a.room(a.used)
	removed := map[string]int64{}
	for _, f := range logspace.Excess(files, a.most-a.most/16) {
		if cur, ok := a.files[store.ID(f.Log)]; ok && cur.name() == f.Name {
			cur.f.Close()
			delete(a.files, store.ID(f.Log))
		}
		if err := os.Remove(f.Name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			a.warn("making room in the access logs", "owner", f.Log, "error", err)
			continue
		}
		a.used -= f.Size
		removed[f.Log] += f.Size
	}
	for owner, size := range removed {
		a.log.Warn("the access logs took too much of the disk, so the oldest of the largest was removed", "owner", owner, "bytes", size, "most", a.most)
	}
	// Files that can't be removed mustn't have every request try again.
	a.most = max(a.most, a.used+a.most/16)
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
	parts, err := accessParts(filepath.Join(a.dir, string(owner)))
	if errors.Is(err, fs.ErrNotExist) {
		return []AccessEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	slices.Reverse(parts)
	grep := strings.ToLower(q.Grep)
	out := []AccessEntry{}
	left := int64(maxAccessRead)
	for _, p := range parts {
		if !q.Since.IsZero() && p.day < q.Since.UTC().Format(time.DateOnly) {
			break
		}
		if !q.Before.IsZero() && p.day > q.Before.UTC().Format(time.DateOnly) {
			continue
		}
		looked, err := backwards(p.name(), left, func(line []byte) bool {
			if at, ok := lineTime(line); ok && !q.Before.IsZero() && !at.Before(q.Before) {
				return true
			}
			var e AccessEntry
			if json.Unmarshal(line, &e) != nil {
				return true
			}
			switch {
			case !q.Since.IsZero() && e.Time.Before(q.Since):
				// Requests are written down once they are answered, so what
				// comes before one that was answered by then started before
				// it too.
				answered := e.Time.Add(time.Duration(e.DurationMS * float64(time.Millisecond)))
				return !answered.Add(accessSlack).Before(q.Since)
			case !q.Before.IsZero() && !e.Time.Before(q.Before):
				return true
			case q.Errors && e.Status < 400:
				return true
			case grep != "" && !strings.Contains(strings.ToLower(e.Path+" "+e.Host+" "+e.IP+" "+e.UserAgent+" "+e.Page), grep):
				return true
			}
			out = append(out, e)
			return len(out) < limit
		})
		if errors.Is(err, fs.ErrNotExist) {
			// It made room meanwhile.
			continue
		}
		if err != nil {
			return nil, err
		}
		if left -= looked; len(out) == limit || left <= 0 {
			break
		}
	}
	return out, nil
}

// accessSlack is how far the order of the log may be from that of its times,
// as when the clock was set right.
const accessSlack = time.Minute

// lineTime reads when the request of a line arrived, which is its first
// field, without reading the rest. Whoever reads a busy log page by page
// passes over what the pages before had many times.
func lineTime(line []byte) (time.Time, bool) {
	rest, ok := bytes.CutPrefix(line, []byte(`{"time":"`))
	if !ok {
		return time.Time{}, false
	}
	at, _, _ := bytes.Cut(rest[:min(len(rest), 64)], []byte(`"`))
	t, err := time.Parse(time.RFC3339Nano, string(at))
	return t, err == nil
}

// backwards calls fn with the lines of a file, the last one first, until it
// returns false or most bytes were looked at, and says how many were. It
// leaves out lines longer than any the log writes.
func backwards(name string, most int64, fn func(line []byte) bool) (int64, error) {
	f, err := os.Open(name)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	const block = 256 << 10
	size := info.Size()
	stop := max(size-most, 0)
	// rest is the end of a line whose start is in the block before, unless
	// it is too long already.
	var rest []byte
	long := false
	for at := size; at > stop; {
		n := min(at-stop, block)
		at -= n
		buf := make([]byte, n, int(n)+len(rest))
		if _, err := f.ReadAt(buf, at); err != nil && !errors.Is(err, io.EOF) {
			return size - at, err
		}
		buf = append(buf, rest...)
		for {
			i := bytes.LastIndexByte(buf, '\n')
			if i < 0 {
				break
			}
			line := buf[i+1:]
			buf = buf[:i]
			if ok := !long && len(line) > 0 && len(line) <= maxAccessLine; ok && !fn(line) {
				return size - at, nil
			}
			long = false
		}
		if rest = buf; len(rest) > maxAccessLine {
			rest, long = nil, true
		}
	}
	if stop == 0 && !long && len(rest) > 0 && len(rest) <= maxAccessLine {
		fn(rest)
	}
	return size - stop, nil
}

// AccessLog returns an owner's access log entries matching q, newest
// first.
func (e *Edge) AccessLog(owner store.ID, q AccessQuery) ([]AccessEntry, error) {
	return e.access.read(owner, q)
}
