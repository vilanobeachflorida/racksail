package system

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestParseSnapraidProgress(t *testing.T) {
	for line, want := range map[string]SnapraidProgress{
		"0%, 0 MB": {},
		"0%, 1523 MB, 280 MB/s, 1100 stripe/s, CPU 3%, 28:07 ETA":        {MinutesLeft: 28*60 + 7},
		"12%, 2520000 MB, 280 MB/s, 1100 stripe/s, CPU 3%, 24:31 ETA   ": {Percent: 12, MinutesLeft: 24*60 + 31},
		"73%, 812 MB, 95 MB/s, CPU 11%, 0:04 ETA":                        {Percent: 73, MinutesLeft: 4},
		"99%, 812 MB, 95 MB/s, 370 stripe/s, CPU 11%, 0:00 ETA":          {Percent: 99},
		"5%, 90 MB, 1 MB/s, 4 stripe/s, CPU 0%, 1207:59 ETA":             {Percent: 5, MinutesLeft: 1207*60 + 59},
	} {
		got, ok := ParseSnapraidProgress(line)
		if !ok || got != want {
			t.Errorf("%q: %+v, %v, want %+v", line, got, ok, want)
		}
	}
	for _, line := range []string{"", "Syncing...", "100% completed, 2521 MB accessed in 0:09", "10% of the array is not scrubbed.", "Using 80 MiB of memory for 64 cached blocks."} {
		if got, ok := ParseSnapraidProgress(line); ok {
			t.Errorf("%q taken for progress: %+v", line, got)
		}
	}
}

func TestSnapraidProgressLeft(t *testing.T) {
	for minutes, want := range map[int]string{0: "", 1: "about 1 minute left", 45: "about 45 minutes left", 119: "about 119 minutes left", 120: "about 2 hours left", 149: "about 2 hours left", 150: "about 3 hours left", 28*60 + 7: "about 28 hours left"} {
		if got := (SnapraidProgress{Percent: 3, MinutesLeft: minutes}).Left(); got != want {
			t.Errorf("%d minutes: %q, want %q", minutes, got, want)
		}
	}
}

// SnapRAID's lines are passed on as they are, however it writes them, and
// its progress goes to whoever asks for it instead.
func TestSnapraidOutput(t *testing.T) {
	printed := "Loading state...\nSyncing...\n" +
		"0%, 40 MB\r1%, 90 MB, 45 MB/s, 180 stripe/s, CPU 2%, 1:20 ETA\r2%, 140 MB, 45 MB/s, 180 stripe/s, CPU 2%, 1:19 ETA\r" +
		"100% completed, 2521 MB accessed in 0:09    \n\nEverything OK\nSaved"
	passed := "Loading state...\nSyncing...\n100% completed, 2521 MB accessed in 0:09    \n\nEverything OK\nSaved\n"
	progress := []SnapraidProgress{{}, {Percent: 1, MinutesLeft: 80}, {Percent: 2, MinutesLeft: 79}}
	for _, size := range []int{1, 7, 64, len(printed)} {
		t.Run(fmt.Sprintf("%d bytes at a time", size), func(t *testing.T) {
			var to strings.Builder
			var got []SnapraidProgress
			out := &SnapraidOutput{To: &to, Progress: func(p SnapraidProgress) { got = append(got, p) }}
			for rest := []byte(printed); len(rest) > 0; {
				n := min(size, len(rest))
				if m, err := out.Write(rest[:n]); m != n || err != nil {
					t.Fatal(m, err)
				}
				rest = rest[n:]
			}
			out.Flush()
			if to.String() != passed || !slices.Equal(got, progress) {
				t.Fatalf("passed on %q\nprogress %+v", to.String(), got)
			}
		})
	}
}

// Told to stop, SnapRAID ends the line of its progress first. What it says
// then stays, and the empty line doesn't.
func TestSnapraidOutputStopped(t *testing.T) {
	var to strings.Builder
	out := &SnapraidOutput{To: &to}
	if _, err := io.WriteString(out, "Syncing...\n31%, 90 MB\r\nStopping for interruption at block 77\n32%, 9 MB"); err != nil {
		t.Fatal(err)
	}
	out.Flush()
	if want := "Syncing...\nStopping for interruption at block 77\n"; to.String() != want {
		t.Fatalf("passed on %q, want %q", to.String(), want)
	}
}

// Something printed without an end of line isn't kept without end.
func TestSnapraidOutputWithoutLines(t *testing.T) {
	var to strings.Builder
	out := &SnapraidOutput{To: &to}
	for range 3 {
		if _, err := out.Write([]byte(strings.Repeat("x", snapraidLongest))); err != nil {
			t.Fatal(err)
		}
	}
	if len(out.line) > snapraidLongest || to.Len() < 2*snapraidLongest {
		t.Fatalf("%d bytes kept, %d passed on", len(out.line), to.Len())
	}
}

// A line that can't be passed on doesn't end the run, which goes on telling
// how far it is.
func TestSnapraidOutputLosesALine(t *testing.T) {
	read, write := io.Pipe()
	read.Close()
	var far SnapraidProgress
	out := &SnapraidOutput{To: write, Progress: func(p SnapraidProgress) { far = p }}
	printed := []byte("Syncing...\n7%, 90 MB\r8%, 100 MB\r")
	if n, err := out.Write(printed); n != len(printed) || err != nil || far.Percent != 8 {
		t.Fatalf("wrote %d of %d, %v, progress %+v", n, len(printed), err, far)
	}
}
