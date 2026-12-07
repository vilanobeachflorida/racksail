package remote

import (
	"errors"
	"strings"
	"testing"
)

// What rsync prints is read however it arrives: the files it is about to
// write are counted, other items and the statistics aren't, and once the
// files come to more than the copy may write it is stopped, at the line
// of the file that takes it past.
func TestRsyncLogCountsWhatRsyncWrites(t *testing.T) {
	out := ">f+++++++++ 600\ncd+++++++++ 4096\n.d..t...... 4096\ncL+++++++++ 9\n>f.st...... 300\n*deleting   0\n" +
		"\nNumber of files: 4 (reg: 2, dir: 2)\nNumber of regular files transferred: 2\nTotal file size: 900 bytes\nTotal transferred file size: 900 bytes\n"
	for _, size := range []int{1, 7, len(out)} {
		var cause error
		l := &rsyncLog{room: &copyRoom{room: 900}, stop: func(err error) { cause = err }}
		for rest := out; rest != ""; {
			n := min(size, len(rest))
			if w, err := l.Write([]byte(rest[:n])); err != nil || w != n {
				t.Fatalf("writes of %d: %d, %v", size, w, err)
			}
			rest = rest[n:]
		}
		if cause != nil || l.room.added != 900 {
			t.Errorf("writes of %d: %d counted, stopped by %v", size, l.room.added, cause)
		}
		if s := ParseRsyncStats(l.kept); s.Files != 4 || s.Transferred != 2 || s.Bytes != 900 || s.Sent != 900 {
			t.Errorf("writes of %d: the statistics read %+v", size, s)
		}
		if strings.Contains(string(l.kept), ">f") {
			t.Errorf("writes of %d kept the items: %q", size, l.kept)
		}
	}

	var cause error
	l := &rsyncLog{room: &copyRoom{room: 899}, stop: func(err error) { cause = err }}
	n, err := l.Write([]byte(">f+++++++++ 600\n>f+++++++++ 300\n>f+++++++++ 5\n"))
	if !errors.Is(err, errPastRoom) || !errors.Is(cause, errPastRoom) || n != len(">f+++++++++ 600\n>f+++++++++ 300\n") {
		t.Errorf("past the room: wrote %d, %v, stopped by %v", n, err, cause)
	}
}

// A copy again writes each changed file whole, but the copy it replaces
// goes once it is in place, and what the source no longer has goes too:
// once the count passes the room, what the copy really added is measured,
// and the copy only stops at a file that doesn't fit that either.
func TestRsyncLogCountsWhatACopyGaveBack(t *testing.T) {
	changed := ">f.st...... 400\n>f.st...... 400\n>f.st...... 400\n>f.st...... 400\n"
	measured := 0
	var added int64
	var cause error
	l := &rsyncLog{room: &copyRoom{room: 1000, measure: func() (int64, bool) { measured++; return added, true }}, stop: func(err error) { cause = err }}
	if n, err := l.Write([]byte(changed)); err != nil || n != len(changed) || cause != nil {
		t.Fatalf("a copy again of changed files: wrote %d, %v, stopped by %v", n, err, cause)
	}
	// The first two fit the count; each later one passed it and was
	// measured, finding the replaced copies gone.
	if measured != 1 || l.room.added != 800 {
		t.Errorf("measured %d times, %d counted", measured, l.room.added)
	}

	// Files that really take room stop the copy once the room is used.
	added = 900
	if _, err := l.Write([]byte(">f+++++++++ 300\n")); !errors.Is(err, errPastRoom) || !errors.Is(cause, errPastRoom) || measured != 2 {
		t.Errorf("a file past what the disk holds: %v, stopped by %v, measured %d times", err, cause, measured)
	}

	// When the server can't tell, the count stands.
	cause = nil
	l = &rsyncLog{room: &copyRoom{room: 1000, measure: func() (int64, bool) { return 0, false }}, stop: func(err error) { cause = err }}
	if _, err := l.Write([]byte(changed)); !errors.Is(err, errPastRoom) || !errors.Is(cause, errPastRoom) {
		t.Errorf("a copy whose disk can't be measured: %v, stopped by %v", err, cause)
	}
}

// The room holds however large it is, and a file as large as any size
// rsync prints is refused rather than wrapping the count.
func TestCopyRoomHoldsAnySize(t *testing.T) {
	r := &copyRoom{room: MaxCopyBytes}
	if !r.take(8<<40) || !r.take(MaxCopyBytes-8<<40) || r.take(1) {
		t.Errorf("a room of %d: %d counted", int64(MaxCopyBytes), r.added)
	}
	r.give(8 << 40)
	if !r.take(8<<40) || r.take(1<<63-1) {
		t.Errorf("after giving back: %d counted", r.added)
	}
	r = &copyRoom{room: 10, measure: func() (int64, bool) { return -1 << 40, true }}
	if !r.take(1<<40) || r.take(1<<63-1) {
		t.Errorf("after the disk freed more than the copy wrote: %d counted", r.added)
	}
}

func FuzzRsyncLog(f *testing.F) {
	f.Add([]byte(">f+++++++++ 600\ncd+++++++++ 4096\n>f.st...... 300\nTotal file size: 900 bytes\n"), int64(1000), 3)
	f.Add([]byte(">f+++++++++ -5\n>f 9223372036854775807\n>f+++++++++ 1,024\n"), int64(1), 1)
	f.Fuzz(func(t *testing.T, data []byte, left int64, size int) {
		if left < 0 || size <= 0 {
			return
		}
		stopped := false
		l := &rsyncLog{room: &copyRoom{room: left}, stop: func(error) { stopped = true }}
		var err error
		for rest := data; len(rest) > 0 && err == nil; {
			n := min(size, len(rest))
			_, err = l.Write(rest[:n])
			rest = rest[n:]
		}
		if (err != nil) != stopped || err != nil && !errors.Is(err, errPastRoom) {
			t.Fatalf("stopped %v, %v", stopped, err)
		}
		if !stopped && l.room.added > l.room.room {
			t.Fatalf("%d counted of %d, but the copy went on", l.room.added, l.room.room)
		}
		if len(l.line) > maxRsyncLine || len(l.kept) > maxOutput+maxRsyncLine {
			t.Fatalf("kept %d and %d bytes", len(l.line), len(l.kept))
		}
		_ = ParseRsyncStats(l.kept)
	})
}
