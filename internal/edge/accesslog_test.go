package edge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/logspace"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var accessDay = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

// logEntry is the i-th entry of a log, a second after the one before.
func logEntry(i int) AccessEntry {
	return AccessEntry{Time: accessDay.Add(time.Duration(i) * time.Second), Route: "web", Host: "blog.test", Method: "GET", Path: fmt.Sprintf("/page/%d", i), Status: 200, IP: "203.0.113.7"}
}

// paths are what entries asked for, and sizes what the files of a directory
// take, by name.
func paths(entries []AccessEntry) []string {
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Path)
	}
	return out
}

func sizes(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = info.Size()
	}
	return out
}

// A request can't make the log hold more than a line of a few kilobytes,
// whatever its headers are.
func TestAccessLogCutsWhatClientsSend(t *testing.T) {
	a := newAccessLog(t.TempDir(), 0, slog.New(slog.DiscardHandler))
	defer a.close()
	owner := store.NewID("site")
	long := logEntry(1)
	long.Method = strings.Repeat("M", 9000)
	long.Host = strings.Repeat("h", 9000)
	long.Path = "/" + strings.Repeat("\x01", 500_000)
	long.Referer = "https://example.com/" + strings.Repeat("é", 20_000)
	long.UserAgent = strings.Repeat("a\xff", 20_000)
	a.write(owner, logEntry(0))
	a.write(owner, long)
	a.write(owner, logEntry(2))

	dir := filepath.Join(a.dir, string(owner))
	raw, err := os.ReadFile(filepath.Join(dir, "2026-11-20.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.Lines(raw) {
		if len(line) > maxAccessLine || !utf8.Valid(line) {
			t.Errorf("a line has %d bytes", len(line))
		}
	}
	got, err := a.read(owner, AccessQuery{})
	if err != nil || len(got) != 3 {
		t.Fatalf("read %d entries, %v", len(got), err)
	}
	e := got[1]
	for name, f := range map[string]struct {
		got  string
		most int
	}{
		"method": {e.Method, maxAccessMethod}, "host": {e.Host, maxAccessHost}, "path": {e.Path, maxAccessPath},
		"referer": {e.Referer, maxAccessReferer}, "user agent": {e.UserAgent, maxAccessAgent},
	} {
		if len(f.got) > f.most || len(f.got) < f.most-5 || !strings.HasSuffix(f.got, "…") {
			t.Errorf("the %s was cut to %d bytes of %d: …%q", name, len(f.got), f.most, f.got[max(0, len(f.got)-8):])
		}
	}
	if !strings.HasPrefix(e.Referer, "https://example.com/é") {
		t.Errorf("the referer starts with %.30q", e.Referer)
	}
}

// Lines no log writes any more, as those of before entries were cut, don't
// hide the ones before them or after.
func TestAccessLogReadsPastLongLines(t *testing.T) {
	a := newAccessLog(t.TempDir(), 0, slog.New(slog.DiscardHandler))
	owner := store.NewID("site")
	dir := filepath.Join(a.dir, string(owner))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	line := func(e AccessEntry) {
		b, _ := json.Marshal(e)
		raw.Write(append(b, '\n'))
	}
	line(logEntry(0))
	line(logEntry(1))
	for _, size := range []int{maxAccessLine, 300_000, 3_000_000} {
		long := logEntry(2)
		long.UserAgent = strings.Repeat("x", size)
		line(long)
	}
	line(logEntry(3))
	raw.WriteString(`{"time":"2026-11-20T09:00:04Z","path":"/cut sho`)
	if err := os.WriteFile(filepath.Join(dir, "2026-11-20.jsonl"), raw.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}
	got, err := a.read(owner, AccessQuery{})
	if want := []string{"/page/3", "/page/1", "/page/0"}; err != nil || !slices.Equal(paths(got), want) {
		t.Errorf("read %v, %v; want %v", paths(got), err, want)
	}
}

// A day with many requests goes on in more files, which are read as one.
func TestAccessLogGoesOnInParts(t *testing.T) {
	a := newAccessLog(t.TempDir(), 3, slog.New(slog.DiscardHandler))
	a.part = 2000
	owner := store.NewID("site")
	var want []string
	for i := range 300 {
		if i == 150 {
			// The edge starts again in between.
			a.close()
		}
		a.write(owner, logEntry(i))
		want = append(want, logEntry(i).Path)
	}
	a.close()
	slices.Reverse(want)
	dir := filepath.Join(a.dir, string(owner))
	files := sizes(t, dir)
	if len(files) < 10 || files["2026-11-20.jsonl"] == 0 || files["2026-11-20.2.jsonl"] == 0 || files["2026-11-20.11.jsonl"] == 0 {
		t.Fatalf("the files are %v", files)
	}
	for name, size := range files {
		if size > a.part+maxAccessLine {
			t.Errorf("%s has %d bytes", name, size)
		}
	}
	if got, err := a.read(owner, AccessQuery{Limit: 1000}); err != nil || !slices.Equal(paths(got), want) {
		t.Errorf("read %d entries, %v: %v", len(got), err, paths(got))
	}
	if got, err := a.read(owner, AccessQuery{Limit: 20}); err != nil || !slices.Equal(paths(got), want[:20]) {
		t.Errorf("the last 20 = %v, %v", paths(got), err)
	}
	from, to := logEntry(100).Time, logEntry(200).Time
	if got, err := a.read(owner, AccessQuery{Since: from, Before: to, Limit: 1000}); err != nil || !slices.Equal(paths(got), want[100:200]) {
		t.Errorf("those of a while = %v, %v", paths(got), err)
	}

	// Each of an old day's files goes with it.
	later := logEntry(0)
	later.Time = accessDay.AddDate(0, 0, 4)
	a.write(owner, later)
	a.close()
	if files := sizes(t, dir); len(files) != 1 || files["2026-11-24.jsonl"] == 0 || files["2026-11-24.jsonl"] != a.used {
		t.Errorf("days later the files are %v, and take %d", files, a.used)
	}
}

// A request that took long is written down once it is answered, after those
// that came later.
func TestAccessLogKeepsTheOrderOfAnswers(t *testing.T) {
	a := newAccessLog(t.TempDir(), 0, slog.New(slog.DiscardHandler))
	defer a.close()
	owner := store.NewID("site")
	entry := func(name string, start, took time.Duration) {
		e := logEntry(0)
		e.Path, e.Time, e.DurationMS = name, accessDay.Add(start), float64(took.Milliseconds())
		a.write(owner, e)
	}
	entry("old", 0, 0)
	entry("recent", 58*time.Minute, 0)
	entry("download", 5*time.Minute, 54*time.Minute)
	entry("new", time.Hour, time.Second)
	got, err := a.read(owner, AccessQuery{Since: accessDay.Add(57 * time.Minute)})
	if want := []string{"new", "recent"}; err != nil || !slices.Equal(paths(got), want) {
		t.Errorf("since three minutes ago = %v, %v; want %v", paths(got), err, want)
	}
	got, err = a.read(owner, AccessQuery{Since: accessDay.Add(time.Minute)})
	if want := []string{"new", "download", "recent"}; err != nil || !slices.Equal(paths(got), want) {
		t.Errorf("since an hour ago = %v, %v; want %v", paths(got), err, want)
	}
}

// A flood of requests to one site leaves the disk and the others' logs
// alone.
func TestAccessLogsMakeRoom(t *testing.T) {
	a := newAccessLog(t.TempDir(), 0, slog.New(slog.DiscardHandler))
	a.part = 2000
	most := int64(20_000)
	a.room = func(int64) int64 { return most }
	quiet, flooded := store.NewID("site"), store.NewID("site")
	total := func() int64 {
		var n int64
		for _, o := range []store.ID{quiet, flooded} {
			for _, size := range sizes(t, filepath.Join(a.dir, string(o))) {
				n += size
			}
		}
		return n
	}
	a.write(flooded, logEntry(0))
	for i := range 10 {
		a.write(quiet, logEntry(i))
	}
	for i := range 2000 {
		a.write(flooded, logEntry(i))
		if i%100 == 0 {
			if n := total(); n > most || n != a.used {
				t.Fatalf("after %d requests the logs take %d bytes of %d, and count %d", i, n, most, a.used)
			}
		}
	}
	a.close()
	if got, err := a.read(quiet, AccessQuery{}); err != nil || len(got) != 10 {
		t.Errorf("the quiet site has %d entries left, %v", len(got), err)
	}
	got, err := a.read(flooded, AccessQuery{Limit: 50})
	if err != nil || len(got) != 50 || got[0].Path != "/page/1999" || got[49].Path != "/page/1950" {
		t.Errorf("the flooded one's last are %v, %v", paths(got), err)
	}

	// What is there when the edge starts counts, and a file that is being
	// written goes as well when it has to.
	next := newAccessLog(a.dir, 0, slog.New(slog.DiscardHandler))
	next.part, next.room, most = 1<<20, a.room, 9000
	for i := range 200 {
		next.write(flooded, logEntry(i))
		if n := total(); n > most+maxAccessLine || n != next.used {
			t.Fatalf("after %d requests the logs take %d bytes of %d, and count %d", i, n, most, next.used)
		}
	}
	next.close()
	if got, err := next.read(flooded, AccessQuery{Limit: 1}); err != nil || len(got) != 1 || got[0].Path != "/page/199" {
		t.Errorf("the last one = %v, %v", paths(got), err)
	}

	// A log goes by its disk.
	plain := newAccessLog(t.TempDir(), 0, slog.New(slog.DiscardHandler))
	plain.write(quiet, logEntry(0))
	plain.close()
	if plain.most < logspace.Least || plain.most > 16<<30 {
		t.Errorf("the logs may take %d bytes", plain.most)
	}
}

// What can't be written or removed is said now and then, not with every
// request.
func TestAccessLogTroubleIsSaidOnce(t *testing.T) {
	var said bytes.Buffer
	a := newAccessLog(t.TempDir(), 0, slog.New(slog.NewTextHandler(&said, nil)))
	owner := store.NewID("site")
	if err := os.WriteFile(filepath.Join(a.dir, string(owner)), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		a.write(owner, logEntry(i))
	}
	if n := strings.Count(said.String(), "writing the access log"); n != 1 {
		t.Errorf("it was said %d times", n)
	}
	a.warned = time.Now().Add(-2 * accessWarnings)
	a.write(owner, logEntry(0))
	if n := strings.Count(said.String(), "writing the access log"); n != 2 {
		t.Errorf("minutes later it was said %d times", n)
	}
}

func TestLineTime(t *testing.T) {
	line, err := json.Marshal(logEntry(4))
	if err != nil {
		t.Fatal(err)
	}
	if at, ok := lineTime(line); !ok || !at.Equal(logEntry(4).Time) {
		t.Errorf("the line %s is of %s, %v", line, at, ok)
	}
	for _, line := range []string{"", "{}", `{"time":`, `{"time":"`, `{"time":"2026-11-20`, `{"time":"soon"}`, `{"path":"/","time":"2026-11-20T09:00:04Z"}`, `{"time":"` + strings.Repeat("2", 100)} {
		if at, ok := lineTime([]byte(line)); ok {
			t.Errorf("the line %q is of %s", line, at)
		}
	}
}

// Reading backwards finds the lines reading forwards does.
func TestBackwards(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	name := filepath.Join(t.TempDir(), "log")
	for range 200 {
		var raw bytes.Buffer
		var want []string
		for range r.IntN(40) {
			size := r.IntN(200)
			switch r.IntN(12) {
			case 0:
				size = maxAccessLine - 1 + r.IntN(3)
			case 1:
				size = r.IntN(700_000)
			}
			line := strings.Repeat(string(rune('a'+r.IntN(26))), size)
			raw.WriteString(line + "\n")
			if size > 0 && size <= maxAccessLine {
				want = append(want, line)
			}
		}
		if r.IntN(2) == 0 {
			raw.WriteString("cut")
			want = append(want, "cut")
		}
		slices.Reverse(want)
		if err := os.WriteFile(name, raw.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		var got []string
		all := func(line []byte) bool { got = append(got, string(line)); return true }
		if looked, err := backwards(name, 1<<30, all); err != nil || looked != int64(raw.Len()) || !slices.Equal(got, want) {
			t.Fatalf("read %d lines of %d and %d bytes of %d, %v", len(got), len(want), looked, raw.Len(), err)
		}
		// Part of it gives the last of them, whole.
		most := int64(r.IntN(raw.Len() + 1))
		got = nil
		if looked, err := backwards(name, most, all); err != nil || looked != most || len(got) > len(want) || !slices.Equal(got, want[:len(got)]) {
			t.Fatalf("the last %d bytes of %d gave %d lines, %v", most, raw.Len(), len(got), err)
		}
		if len(want) > 1 {
			got = nil
			if _, err := backwards(name, 1<<30, func(line []byte) bool { got = append(got, string(line)); return false }); err != nil || !slices.Equal(got, want[:1]) {
				t.Fatalf("stopping at once gave %d lines, %v", len(got), err)
			}
		}
	}
}
