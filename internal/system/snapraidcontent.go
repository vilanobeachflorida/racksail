package system

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
)

// A parity pool's content files are SnapRAID's list of the pool's files,
// with where each block is in the parity and its checksum. Without the
// list the parity gives nothing back, so every disk of the pool keeps a
// copy. SnapRAID reads the first copy there is, writes them all anew when
// it saves, and ends with "Please use an alternate copy" when the one it
// reads is damaged, even if every other is whole.

// SnapraidUnreadable is what racksail parity-run ends with when SnapRAID
// can't read its list of the pool's files on any of the pool's disks: a
// failure of its service that no later run mends, only building the
// pool's parity from scratch.
const SnapraidUnreadable = 74

// Notes in SnapraidNotesDir that hold nothing, and say something by being
// there.
const (
	// SnapraidUnreadableNote is there while SnapRAID can't read its list
	// of the pool's files on any disk: the run that finds that writes it,
	// and the next one that can read the list takes it away.
	SnapraidUnreadableNote = "unreadable"
	// SnapraidBuildNote is there while the pool's parity is built from
	// scratch: the agent writes it as it removes the content files, and
	// the sync that comes to its end takes it away, however often one was
	// stopped before.
	SnapraidBuildNote = "building"
)

// SnapraidContentWhole reads a content file to its end and reports whether
// it is as SnapRAID wrote it: it begins with SnapRAID's mark, and ends
// with the CRC-32C of all before that, in four bytes, the lowest first.
func SnapraidContentWhole(r io.Reader) (bool, error) {
	var sum uint32
	buf := make([]byte, 1<<20)
	kept, began := 0, false
	for {
		n, err := io.ReadFull(r, buf[kept:])
		n += kept
		if !began && !bytes.HasPrefix(buf[:n], []byte("SNAPCNT")) {
			if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
				return false, err
			}
			return false, nil
		}
		began = true
		// The last four bytes read so far may be the file's checksum.
		kept = min(n, 4)
		sum = crc32.Update(sum, castagnoli, buf[:n-kept])
		copy(buf, buf[n-kept:n])
		switch {
		case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
			return kept == 4 && binary.LittleEndian.Uint32(buf) == sum, nil
		case err != nil:
			return false, err
		}
	}
}

// SkipDamagedContent has SnapRAID begin with a copy of a pool's content
// file that is whole: it looks for the first one, and removes the damaged
// ones before it, which SnapRAID writes anew the next time it saves. It
// reports how many it removed, and whether there is a whole one; when
// there is none it removes nothing. whole reads a copy, and remove removes
// one; what happens to each is written to log.
func SkipDamagedContent(content []string, whole func(file string) (bool, error), remove func(file string) error, log io.Writer) (removed int, found bool, err error) {
	var damaged []string
	for _, file := range content {
		ok, err := whole(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !ok {
			why := "it is damaged"
			if err != nil {
				why = err.Error()
			}
			fmt.Fprintf(log, "SnapRAID's list of the pool's files can't be read from %s: %s.\n", file, why)
			damaged = append(damaged, file)
			continue
		}
		for _, d := range damaged {
			if err := remove(d); err != nil {
				return removed, true, err
			}
			removed++
			fmt.Fprintf(log, "Removed %s, which SnapRAID writes anew from the copy it goes on with, %s.\n", d, file)
		}
		return removed, true, nil
	}
	return 0, false, nil
}

// OnWholeContent is run, but for a content file SnapRAID can't read: skip,
// as SkipDamagedContent does it, has it begin with a copy that is whole,
// and it runs again. What it returns says Unreadable only when there is no
// copy SnapRAID can read.
func OnWholeContent(run SnapraidRunner, skip func() (removed int, found bool, err error), log io.Writer) SnapraidRunner {
	return func(args []string) (SnapraidLog, int, error) {
		for again := false; ; again = true {
			said, code, err := run(args)
			if err != nil || !said.Unreadable {
				return said, code, err
			}
			removed, found, err := skip()
			switch {
			case err != nil:
				// There is a whole copy, but the damaged one is still in
				// its way, as on a disk that turned read-only.
				fmt.Fprintf(log, "SnapRAID can't go on with another copy: %v\n", err)
				said.Unreadable = false
				return said, code, nil
			case !found || again && removed == 0:
				return said, code, nil
			}
			fmt.Fprintln(log, "Running SnapRAID again, with a copy that is whole.")
		}
	}
}
