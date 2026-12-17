package system

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strings"
)

// SnapraidRun is the command that syncs or scrubs a parity pool, writing
// the log ReadSnapraidLog reads to its standard error.
func SnapraidRun(pool string, args []string) (Command, error) {
	if !snapraidNamePattern.MatchString(pool) {
		return Command{}, fmt.Errorf("pool name %q: %w", pool, ErrInvalid)
	}
	if len(args) == 0 || (args[0] != "sync" && args[0] != "scrub") {
		return Command{}, fmt.Errorf("a parity pool is synced or scrubbed, not %q: %w", strings.Join(args, " "), ErrInvalid)
	}
	return Command{Path: "/usr/bin/snapraid", Args: append([]string{"--conf", SnapraidConfigPath(pool), "--log", ">&2"}, args...)}, nil
}

// SnapraidLog is what SnapRAID's log of a sync or a scrub says went wrong.
type SnapraidLog struct {
	// Changed is how many blocks the run left out because their files
	// changed or went while it ran.
	Changed int
	// Errors is how many other errors it names.
	Errors int
	// Finished says the run came to its end and found nothing wrong with
	// the disks or the data on them.
	Finished bool
	// Stopped says it was told to stop, as when the server shuts down, and
	// saved how far it got for the next one to go on from.
	Stopped bool
}

// SnapraidStopped is what a run that was told to stop ends with, which is no
// failure of its service. SnapRAID itself ends as if it had done it all.
const SnapraidStopped = 75

// OnlyChanges reports whether all that went wrong is that files changed or
// went while SnapRAID ran. It ends with an error then too, but on a pool in
// use, one something is being downloaded to, that is any night's business:
// the parity of such a file waits for the next sync, as that of a file
// written a minute later does.
func (l SnapraidLog) OnlyChanges() bool { return l.Finished && l.Changed > 0 && l.Errors == 0 }

// What ReadSnapraidLog passes on of the files that changed and of the
// other errors, at most.
const (
	snapraidFilesNamed  = 20
	snapraidErrorsNamed = 200
)

// snapraidChanges begin the errors SnapRAID has for a file that changed or
// went while it ran.
var snapraidChanges = []string{"Unexpected attribute change", "Open ENOENT error.", "Open error. No such file or directory"}

// snapraidPath takes back what SnapRAID's log escapes in a file's name.
// Line breaks stay as they are written there.
var snapraidPath = strings.NewReplacer(`\\`, `\`, `\d`, ":")

// ReadSnapraidLog reads SnapRAID's log of a sync or a scrub to its end, and
// passes on to w what is worth keeping of it. SnapRAID names a file once
// for every block that went wrong, hundreds of thousands of times for a
// large download, which would push everything else out of the journal, so
// each file that changed is named once, and the first of them only. Its
// other errors are passed on as they are, as is what isn't of the log,
// such as a message that SnapRAID can't start.
func ReadSnapraidLog(r io.Reader, w io.Writer) (SnapraidLog, error) {
	var l SnapraidLog
	var disks, data bool
	named := map[string]bool{}
	in := bufio.NewReaderSize(r, 64<<10)
	for {
		raw, more, err := in.ReadLine()
		if err == io.EOF {
			l.Finished = disks && data
			return l, nil
		}
		if err != nil {
			return l, err
		}
		line := string(raw)
		for more && err == nil {
			// No file's name makes a line this long.
			_, more, err = in.ReadLine()
		}
		tag, rest, _ := strings.Cut(line, ":")
		switch {
		case line == "summary:error_io:0":
			disks = true
		case line == "summary:error_data:0":
			data = true
		case tag == "sigint":
			l.Stopped = true
		case tag == "error" || tag == "parity_error":
			disk, file, changed := snapraidChanged(tag, rest)
			if !changed {
				if l.Errors++; l.Errors <= snapraidErrorsNamed {
					fmt.Fprintln(w, line)
				} else if l.Errors == snapraidErrorsNamed+1 {
					fmt.Fprintln(w, "There are more errors than these.")
				}
				continue
			}
			l.Changed++
			if key := disk + ":" + file; !named[key] && len(named) <= snapraidFilesNamed {
				if named[key] = true; len(named) <= snapraidFilesNamed {
					fmt.Fprintf(w, "Changed while SnapRAID ran: %s on %s\n", snapraidPath.Replace(file), disk)
				} else {
					fmt.Fprintln(w, "More files than these changed.")
				}
			}
		case line == "WARNING! Unexpected file errors!" || snapraidTag(line, tag):
		default:
			fmt.Fprintln(w, line)
		}
	}
}

// snapraidChanged reads an error of the log, <block>:<disk>:<file>:
// <message>, and reports whether it is a file's that changed or went.
func snapraidChanged(tag, rest string) (disk, file string, changed bool) {
	f := strings.SplitN(rest, ":", 4)
	if tag != "error" || len(f) != 4 {
		return "", "", false
	}
	message := strings.TrimSpace(f[3])
	return f[1], f[2], slices.ContainsFunc(snapraidChanges, func(c string) bool { return strings.HasPrefix(message, c) })
}

// snapraidTag reports whether a line is one of the log's, which begins with
// a tag in lower case, such as msg:progress:, rather than one SnapRAID
// wrote for people beside it. Its own name begins what it says of options
// it doesn't know.
func snapraidTag(line, tag string) bool {
	return len(tag) < len(line) && tag != "" && tag != "snapraid" && strings.Trim(tag, "abcdefghijklmnopqrstuvwxyz_") == ""
}
