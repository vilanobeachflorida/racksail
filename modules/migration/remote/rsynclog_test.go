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
		l := &rsyncLog{left: 900, stop: func(err error) { cause = err }}
		for rest := out; rest != ""; {
			n := min(size, len(rest))
			if w, err := l.Write([]byte(rest[:n])); err != nil || w != n {
				t.Fatalf("writes of %d: %d, %v", size, w, err)
			}
			rest = rest[n:]
		}
		if cause != nil || l.left != 0 {
			t.Errorf("writes of %d: %d left, stopped by %v", size, l.left, cause)
		}
		if s := ParseRsyncStats(l.kept); s.Files != 4 || s.Transferred != 2 || s.Bytes != 900 || s.Sent != 900 {
			t.Errorf("writes of %d: the statistics read %+v", size, s)
		}
		if strings.Contains(string(l.kept), ">f") {
			t.Errorf("writes of %d kept the items: %q", size, l.kept)
		}
	}

	var cause error
	l := &rsyncLog{left: 899, stop: func(err error) { cause = err }}
	n, err := l.Write([]byte(">f+++++++++ 600\n>f+++++++++ 300\n>f+++++++++ 5\n"))
	if !errors.Is(err, errPastRoom) || !errors.Is(cause, errPastRoom) || n != len(">f+++++++++ 600\n>f+++++++++ 300\n") {
		t.Errorf("past the room: wrote %d, %v, stopped by %v", n, err, cause)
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
		l := &rsyncLog{left: left, stop: func(error) { stopped = true }}
		var err error
		for rest := data; len(rest) > 0 && err == nil; {
			n := min(size, len(rest))
			_, err = l.Write(rest[:n])
			rest = rest[n:]
		}
		if (err != nil) != stopped || err != nil && !errors.Is(err, errPastRoom) {
			t.Fatalf("stopped %v, %v", stopped, err)
		}
		if !stopped && l.left < 0 {
			t.Fatalf("%d left, but the copy went on", l.left)
		}
		if len(l.line) > maxRsyncLine || len(l.kept) > maxOutput+maxRsyncLine {
			t.Fatalf("kept %d and %d bytes", len(l.line), len(l.kept))
		}
		_ = ParseRsyncStats(l.kept)
	})
}
