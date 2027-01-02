package logspace

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// However many lines strangers cause, only so many are written, and one
// says how many weren't.
func TestSparing(t *testing.T) {
	var out bytes.Buffer
	h := Sparing(slog.NewTextHandler(&out, nil))
	at := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	say := func(h slog.Handler, n int) (lines []string) {
		t.Helper()
		out.Reset()
		for range n {
			if err := h.Handle(context.Background(), slog.NewRecord(at, slog.LevelInfo, "request", 0)); err != nil {
				t.Fatal(err)
			}
		}
		if out.Len() == 0 {
			return nil
		}
		return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	}
	if got := say(h, 1000); len(got) != linesAtOnce {
		t.Errorf("%d of 1,000 lines at once are written", len(got))
	}
	// What is made from a handler counts with it.
	named := h.WithAttrs([]slog.Attr{slog.String("part", "sign-in")}).WithGroup("more")
	if got := say(named, 10); len(got) != 0 {
		t.Errorf("more are written at once: %q", got)
	}
	// A minute is told of in one line.
	told := 0
	for range 60 {
		at = at.Add(time.Second)
		for _, line := range say(named, 100) {
			if strings.Contains(line, "left out") {
				told++
				if !strings.Contains(line, `level=WARN msg="left out lines about requests, since there were too many" part=sign-in more.lines=6192 more.since=2026-06-01T00:00:00.000Z`) {
					t.Errorf("what was left out is told as %s", line)
				}
				continue
			}
			told += 1000
		}
	}
	if told != 120_001 {
		t.Errorf("a minute of it is %d lines, and %d that say what was left out", told/1000, told%1000)
	}
	// After a quiet while there is as much room as before, and the rest is
	// told of too.
	at = at.Add(time.Hour)
	if got := say(h, 1000); len(got) != linesAtOnce+1 || !strings.Contains(got[0], "left out") || strings.Contains(got[1], "left out") {
		t.Errorf("an hour later %d lines are written, the first %q", len(got), got[0])
	}
	// A clock set back gives nothing away.
	at = at.Add(-time.Hour)
	if got := say(h, 10); len(got) != 0 {
		t.Errorf("with the clock set back, %d lines are written", len(got))
	}
}

func TestCut(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"/wp-login":              "/wp-login",
		"/wp-login.php":          "/wp-log…",
		"/wp-loü-ö":              "/wp-lo…",
		"/\xff\xfe":              "/\uFFFD",
		strings.Repeat("ü", 100): "üüü…",
	} {
		got := Cut(in, 10)
		if got != want || !utf8.ValidString(got) || len(got) > 10 {
			t.Errorf("%q is cut to %q, want %q", in, got, want)
		}
	}
}
