package logspace

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Cut returns the start of what a client sent, in at most so many bytes,
// with a mark when it isn't all of it.
func Cut(s string, most int) string {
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

// A sparing handler hands on so many lines at once, and so many a second
// after that. While it leaves some out, a line a minute says how many.
const (
	linesAtOnce  = 600
	linesASecond = 2
	tellEvery    = time.Minute
)

// Sparing returns a handler for lines that anyone who reaches the server
// can cause, such as those about requests of people who aren't signed in.
// It hands them on to h until there are too many, so nobody can push
// everything else out of the system's journal, or have the journal drop
// other lines of the service because of theirs.
func Sparing(h slog.Handler) slog.Handler {
	return sparing{h, &budget{tokens: linesAtOnce}}
}

type sparing struct {
	slog.Handler
	lines *budget
}

// budget is what a sparing handler and those made from it may write together.
type budget struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
	// out is how many lines were left out since the handler last said so,
	// the first of them at since.
	out   int
	since time.Time
}

func (h sparing) Handle(ctx context.Context, r slog.Record) error {
	at := r.Time
	if at.IsZero() {
		at = time.Now()
	}
	ok, out, since := h.lines.take(at)
	if !ok {
		return nil
	}
	if out > 0 {
		note := slog.NewRecord(at, slog.LevelWarn, "left out lines about requests, since there were too many", 0)
		note.AddAttrs(slog.Int("lines", out), slog.Time("since", since))
		if err := h.Handler.Handle(ctx, note); err != nil {
			return err
		}
	}
	return h.Handler.Handle(ctx, r)
}

// take says whether a line may go on, and how many were left out when it is
// time to tell.
func (b *budget) take(at time.Time) (ok bool, out int, since time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if past := at.Sub(b.last); past > 0 {
		b.tokens = min(linesAtOnce, b.tokens+past.Seconds()*linesASecond)
	}
	b.last = at
	if b.tokens < 1 {
		if b.out == 0 {
			b.since = at
		}
		b.out++
		return false, 0, time.Time{}
	}
	b.tokens--
	if b.out > 0 && at.Sub(b.since) >= tellEvery {
		out, since = b.out, b.since
		b.out = 0
	}
	return true, out, since
}

func (h sparing) WithAttrs(attrs []slog.Attr) slog.Handler {
	return sparing{h.Handler.WithAttrs(attrs), h.lines}
}

func (h sparing) WithGroup(name string) slog.Handler {
	return sparing{h.Handler.WithGroup(name), h.lines}
}
