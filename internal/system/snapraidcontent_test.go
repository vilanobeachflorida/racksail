package system

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// snapraidContent is a content file as SnapRAID writes one: its mark, what
// it holds, and the CRC-32C of both, worked out a bit at a time here.
func snapraidContent(body string) []byte {
	out := append([]byte("SNAPCNT3\n\x03\x00\x00"), body...)
	sum := ^uint32(0)
	for _, b := range out {
		sum ^= uint32(b)
		for range 8 {
			if sum&1 != 0 {
				sum = sum>>1 ^ 0x82f63b78
			} else {
				sum >>= 1
			}
		}
	}
	return binary.LittleEndian.AppendUint32(out, ^sum)
}

func TestSnapraidContentWhole(t *testing.T) {
	whole := snapraidContent("z\x00\x00\x04disk1 and what its files are")
	changed := func(at int, by byte) []byte {
		out := slices.Clone(whole)
		out[at] ^= by
		return out
	}
	for name, c := range map[string]struct {
		file  []byte
		whole bool
	}{
		"as SnapRAID wrote it":      {whole, true},
		"with nothing in it":        {snapraidContent(""), true},
		"a bit flipped":             {changed(20, 0x10), false},
		"a bit flipped in its mark": {changed(0, 0x01), false},
		"a bit flipped in its sum":  {changed(len(whole)-1, 0x80), false},
		"cut short":                 {whole[:len(whole)-9], false},
		"cut off after its mark":    {whole[:8], false},
		"longer than it was":        {append(slices.Clone(whole), 0), false},
		"zeros":                     {make([]byte, len(whole)), false},
		"four zeros":                {make([]byte, 4), false},
		"empty":                     {nil, false},
		"text":                      {[]byte("# a list SnapRAID 8 wrote\n"), false},
	} {
		t.Run(name, func(t *testing.T) {
			for how, r := range map[string]io.Reader{"at once": bytes.NewReader(c.file), "a byte at a time": iotest.OneByteReader(bytes.NewReader(c.file))} {
				if got, err := SnapraidContentWhole(r); err != nil || got != c.whole {
					t.Errorf("read %s: %v, %v, want %v", how, got, err, c.whole)
				}
			}
		})
	}
	// A list of a large pool is read in pieces, whose last can be shorter
	// than its checksum.
	const piece = 1 << 20
	head := len(snapraidContent("")) // Its mark and its checksum.
	for _, size := range []int{piece - 5, piece - 1, piece, piece + 1, piece + 3, piece + 4, piece + 5, 2*piece - 4, 2*piece + 2} {
		file := snapraidContent(strings.Repeat("b", size-head))
		if got, err := SnapraidContentWhole(bytes.NewReader(file)); len(file) != size || err != nil || !got {
			t.Errorf("a list of %d bytes: %v, %v", len(file), got, err)
		}
		file[size/2] ^= 0x04
		if got, err := SnapraidContentWhole(bytes.NewReader(file)); err != nil || got {
			t.Errorf("a list of %d bytes with a bit flipped: %v, %v", len(file), got, err)
		}
	}
	// A disk that fails is told from a file that is damaged.
	bad := errors.New("input/output error")
	for _, read := range [][]byte{nil, whole[:3], whole[:30]} {
		if got, err := SnapraidContentWhole(io.MultiReader(bytes.NewReader(read), iotest.ErrReader(bad))); got || !errors.Is(err, bad) {
			t.Errorf("a disk that fails after %d bytes: %v, %v", len(read), got, err)
		}
	}
}

// Damaged copies go only when another is whole, and only those SnapRAID
// would read before it.
func TestSkipDamagedContent(t *testing.T) {
	unreadable, stuck := errors.New("input/output error"), errors.New("read-only file system")
	for name, c := range map[string]struct {
		// copies are what each copy is, in the order SnapRAID looks.
		copies  []string
		removed string
		found   bool
		err     error
		says    string
	}{
		"the first is damaged":      {[]string{"damaged", "whole", "whole"}, "0", true, nil, "SnapRAID's list of the pool's files can't be read from 0: it is damaged.\nRemoved 0, which SnapRAID writes anew from the copy it goes on with, 1.\n"},
		"two are":                   {[]string{"damaged", "damaged", "whole", "damaged"}, "0 1", true, nil, "Removed 1, which"},
		"one can't be read":         {[]string{"fails", "whole"}, "0", true, nil, "can't be read from 0: input/output error.\n"},
		"one isn't there":           {[]string{"gone", "damaged", "gone", "whole"}, "1", true, nil, "Removed 1, which"},
		"the first is whole":        {[]string{"whole", "damaged"}, "", true, nil, ""},
		"none is whole":             {[]string{"damaged", "gone", "fails"}, "", false, nil, "can't be read from 0: it is damaged.\n"},
		"none is there":             {[]string{"gone", "gone"}, "", false, nil, ""},
		"the damaged one won't go":  {[]string{"stuck", "whole"}, "", true, stuck, "can't be read from 0: it is damaged.\n"},
		"the second one won't go":   {[]string{"damaged", "stuck", "whole"}, "0", true, stuck, "Removed 0, which"},
		"the pool has no such file": {nil, "", false, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var content, removed []string
			for i := range c.copies {
				content = append(content, string(rune('0'+i)))
			}
			what := func(file string) string { return c.copies[file[0]-'0'] }
			var log strings.Builder
			n, found, err := SkipDamagedContent(content, func(file string) (bool, error) {
				switch what(file) {
				case "gone":
					return false, &fs.PathError{Op: "open", Path: file, Err: fs.ErrNotExist}
				case "fails":
					return false, unreadable
				}
				return what(file) == "whole", nil
			}, func(file string) error {
				if what(file) == "stuck" {
					return stuck
				}
				removed = append(removed, file)
				return nil
			}, &log)
			if got := strings.Join(removed, " "); got != c.removed || n != len(removed) || found != c.found || !errors.Is(err, c.err) {
				t.Errorf("removed %q, %d, found %v, %v; want %q, %v, %v", got, n, found, err, c.removed, c.found, c.err)
			}
			if !strings.Contains(log.String(), c.says) || c.says == "" && log.Len() > 0 {
				t.Errorf("said %q, want %q", log.String(), c.says)
			}
		})
	}
}

// SnapRAID runs again only when it could read a copy this time, and what
// it can't read at all is told from a copy that couldn't be put aside.
func TestOnWholeContent(t *testing.T) {
	type skipped struct {
		removed int
		found   bool
		err     error
	}
	for name, c := range map[string]struct {
		// unreadable is how many runs can't read the copy they begin with.
		unreadable int
		skips      []skipped
		runs       int
		stays      bool
	}{
		"reads its list":                    {0, nil, 1, false},
		"goes on with another copy":         {1, []skipped{{1, true, nil}}, 2, false},
		"another copy goes meanwhile":       {2, []skipped{{1, true, nil}, {1, true, nil}}, 3, false},
		"reads it whole the second time":    {1, []skipped{{0, true, nil}}, 2, false},
		"no copy is whole":                  {9, []skipped{{0, false, nil}}, 1, true},
		"a whole copy SnapRAID can't read":  {9, []skipped{{0, true, nil}, {0, true, nil}}, 2, true},
		"none whole after the first":        {9, []skipped{{1, true, nil}, {0, false, nil}}, 2, true},
		"the damaged copy can't be removed": {9, []skipped{{0, true, errors.New("read-only file system")}}, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			runs, skips := 0, 0
			var log strings.Builder
			run := OnWholeContent(func(args []string) (SnapraidLog, int, error) {
				if !slices.Equal(args, []string{"sync"}) {
					t.Errorf("ran %q", args)
				}
				if runs++; runs <= c.unreadable {
					return SnapraidLog{Unreadable: true}, 1, nil
				}
				return SnapraidLog{Finished: true}, 0, nil
			}, func() (int, bool, error) {
				s := c.skips[skips]
				skips++
				return s.removed, s.found, s.err
			}, &log)
			said, code, err := run([]string{"sync"})
			failed := runs <= c.unreadable
			if err != nil || runs != c.runs || skips != len(c.skips) || said.Unreadable != c.stays || (code != 0) != failed || said.Finished == failed {
				t.Errorf("ran %d times, looked %d times, said %+v, %d, %v\n%s", runs, skips, said, code, err, log.String())
			}
		})
	}
	// SnapRAID that can't be run at all isn't run again.
	gone := errors.New("gone")
	run := OnWholeContent(func([]string) (SnapraidLog, int, error) { return SnapraidLog{Unreadable: true}, 0, gone }, func() (int, bool, error) {
		t.Error("looked for another copy")
		return 0, false, nil
	}, io.Discard)
	if _, _, err := run([]string{"sync"}); !errors.Is(err, gone) {
		t.Errorf("ended with %v", err)
	}
}
