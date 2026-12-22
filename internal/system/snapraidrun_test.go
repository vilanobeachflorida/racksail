package system

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// What SnapRAID 12.4 wrote while a file grew, shortened.
const snapraidGrowingLog = `version:none
argv:0:snapraid
mode:par1
statfs:xfs: 58465342 /mnt/racksail/media.disk3
selftest:
msg:progress: Self test...
scan:add:disk3:downloads/film.part
summary:added:1
summary:exit:diff
msg:progress: Syncing...
error:1032:disk3:downloads/film.part: Unexpected attribute change
msg:error: Unexpected size change at file '/mnt/racksail/media.disk3/downloads/film.part' from 8400000 to 24400000.
msg:error: WARNING! You cannot modify files during a sync.
msg:error: Rerun the sync command when finished.
error:1033:disk3:downloads/film.part: Unexpected attribute change
msg:error: Unexpected size change at file '/mnt/racksail/media.disk3/downloads/film.part' from 8400000 to 24400000.
error:1034:disk1:tv/a\d b.mkv: Open ENOENT error. No such file or directory
msg:status:        3 file errors
msg:fatal: WARNING! Unexpected file errors!
WARNING! Unexpected file errors!
summary:error_file:3
summary:error_io:0
summary:error_data:0
summary:exit:error
`

func TestReadSnapraidLog(t *testing.T) {
	const end = "summary:error_file:1\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:error\n"
	for name, c := range map[string]struct {
		log         string
		onlyChanges bool
		says        string
	}{
		"files that changed or went": {snapraidGrowingLog, true, "Changed while SnapRAID ran: downloads/film.part on disk3\nChanged while SnapRAID ran: tv/a: b.mkv on disk1\n"},
		"a file gone before a scrub": {"error:7:disk2:old.iso: Open error. No such file or directory\n" + end, true, "Changed while SnapRAID ran: old.iso on disk2\n"},
		"nothing wrong":              {"msg:progress: Syncing...\nsummary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n", false, ""},
		"damaged data beside a file that changed": {
			"error:1:disk1:a: Unexpected attribute change\nerror:2:disk1:b: Data error at position 0, diff bits 60/128\nsummary:error_file:1\nsummary:error_io:0\nsummary:error_data:1\nsummary:exit:error\n",
			false, "Changed while SnapRAID ran: a on disk1\nerror:2:disk1:b: Data error at position 0, diff bits 60/128\n",
		},
		"a disk that can't be read": {
			"error:2:disk1:b: Read EIO error at position 0. Input/output error\nDANGER! Unexpected input/output read error in a data disk, it isn't possible to sync.\nsummary:error_file:0\nsummary:error_io:1\nsummary:error_data:0\n",
			false, "error:2:disk1:b: Read EIO error at position 0. Input/output error\nDANGER! Unexpected input/output read error in a data disk, it isn't possible to sync.\n",
		},
		"damaged parity":                           {"error:1:disk1:a: Unexpected attribute change\nparity_error:3:parity: Data error, diff bits 5/2048\n" + end, false, "Changed while SnapRAID ran: a on disk1\nparity_error:3:parity: Data error, diff bits 5/2048\n"},
		"a file whose data changed by itself":      {"error:3:disk1:a: Unexpected data change\n" + end, false, "error:3:disk1:a: Unexpected data change\n"},
		"a file that can't be opened":              {"error:3:disk1:a: Open error. Too many open files\n" + end, false, "error:3:disk1:a: Open error. Too many open files\n"},
		"a name that reads like a change":          {"error:3:disk1:Unexpected attribute change: Open EACCES error. Permission denied\n" + end, false, "error:3:disk1:Unexpected attribute change: Open EACCES error. Permission denied\n"},
		"a run that stopped before its end":        {"error:3:disk1:a: Unexpected attribute change\n", false, "Changed while SnapRAID ran: a on disk1\n"},
		"a configuration it doesn't take":          {"Error opening the configuration file '/etc/snapraid/x.conf'\n", false, "Error opening the configuration file '/etc/snapraid/x.conf'\n"},
		"an option it doesn't know":                {"snapraid: unrecognized option '--plain'\n", false, "snapraid: unrecognized option '--plain'\n"},
		"a line longer than any file's name":       {"msg:error: " + strings.Repeat("x", 200<<10) + "\nerror:3:disk1:a: Unexpected attribute change\n" + end, true, "Changed while SnapRAID ran: a on disk1\n"},
		"a file's name with a backslash and a \\d": {`error:3:disk1:a\\d\d.mkv: Unexpected attribute change` + "\n" + end, true, "Changed while SnapRAID ran: a\\d:.mkv on disk1\n"},
		// SnapRAID 12.4 warns of disks without UUIDs as fatal on every
		// run, before it sums up; once it has, it only saves its state.
		"a warning before the summary": {"msg:fatal: WARNING! UUID is unsupported for disks: 'disk1'\nerror:3:disk1:a: Unexpected attribute change\n" + end, true, "Changed while SnapRAID ran: a on disk1\n"},
		"a content file that couldn't be written": {
			"error:3:disk1:a: Unexpected attribute change\n" + end + "msg:progress: Saving state to /mnt/racksail/media.disk1/.snapraid.content...\nmsg:fatal: Error writing the content file '/mnt/racksail/media.disk1/.snapraid.content.tmp' (in flush before crc). No space left on device.\n",
			false, "Changed while SnapRAID ran: a on disk1\nmsg:fatal: Error writing the content file '/mnt/racksail/media.disk1/.snapraid.content.tmp' (in flush before crc). No space left on device.\n",
		},
		"blocks a fix couldn't rebuild": {
			"unrecoverable:7:disk2:b.mkv: Unrecoverable error\nsummary:error:1\nsummary:error_recovered:0\nsummary:error_unrecoverable:1\nsummary:exit:unrecoverable\n",
			false, "unrecoverable:7:disk2:b.mkv: Unrecoverable error\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var said strings.Builder
			got, err := ReadSnapraidLog(strings.NewReader(c.log), &said)
			if err != nil {
				t.Fatal(err)
			}
			if got.OnlyChanges() != c.onlyChanges {
				t.Errorf("only changes: %v, want %v (%+v)", got.OnlyChanges(), c.onlyChanges, got)
			}
			if said.String() != c.says {
				t.Errorf("said:\n%s\nwant:\n%s", said.String(), c.says)
			}
			want := ""
			for line := range strings.Lines(c.log) {
				if exit, ok := strings.CutPrefix(strings.TrimSpace(line), "summary:exit:"); ok {
					want = exit
				}
			}
			if got.Exit != want {
				t.Errorf("summed up as %q, want %q", got.Exit, want)
			}
		})
	}
}

// A run that goes wrong in many places says so in a few hundred lines.
// What SnapRAID 12.4 says of a list it can't read is told from what it says
// of one it can't write, or that isn't there, which it goes on without.
func TestReadSnapraidLogUnreadable(t *testing.T) {
	const file = "/mnt/racksail/media.disk1/.snapraid.content"
	for _, line := range []string{
		"Error decoding '" + file + "' at offset 8412\n",
		"CRC mismatch in '" + file + "'\nThe content file is damaged! Please use an alternate copy.\n",
		"Error reading the CRC in '" + file + "' at offset 97\nThis content file is damaged! Use an alternate copy.\n",
		"Unexpected end of content file '" + file + "' at offset 4096\nThis content file is truncated. Please use an alternate copy.\n",
		"Error reading the content file '" + file + "' at offset 65536\n",
		"From SnapRAID v9.0 the text content file is not supported anymore.\n",
	} {
		for _, log := range []string{line, "msg:fatal: " + line} {
			var said strings.Builder
			got, err := ReadSnapraidLog(strings.NewReader("content:"+file+"\nmsg:progress: Loading state from "+file+"...\n"+log), &said)
			if err != nil || !got.Unreadable || got.Finished {
				t.Errorf("%q: %+v, %v", log, got, err)
			}
			if log == line && said.String() != line {
				t.Errorf("said %q of %q", said.String(), line)
			}
		}
	}
	for _, log := range []string{
		"No content file found. Assuming empty.\n",
		"WARNING! Content file '" + file + "' not found, attempting with another copy...\n",
		"WARNING! Content files '" + file + "' and '/mnt/racksail/media.disk2/.snapraid.content' have a different size!\nLikely one of the two is broken!\n",
		"summary:error_data:0\nmsg:fatal: Error writing the content file '" + file + ".tmp' (in flush before crc). No space left on device.\n",
		"DANGER! Wrong file CRC in '" + file + ".tmp'\n",
		"error:3:disk1:CRC mismatch in 'a': Data error at position 0, diff bits 60/128\n",
	} {
		if got, err := ReadSnapraidLog(strings.NewReader(log), io.Discard); err != nil || got.Unreadable {
			t.Errorf("%q: %+v, %v", log, got, err)
		}
	}
}

func TestReadSnapraidLogKeepsItShort(t *testing.T) {
	var log strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&log, "error:%d:disk1:film%d: Unexpected attribute change\n", i, i/10)
		fmt.Fprintf(&log, "error:%d:disk2:b: Data error at position %d, diff bits 60/128\n", i, i)
	}
	var said strings.Builder
	got, err := ReadSnapraidLog(strings.NewReader(log.String()), &said)
	if err != nil || got.Changed != 5000 || got.Errors != 5000 {
		t.Fatalf("read %+v, %v", got, err)
	}
	if lines := strings.Count(said.String(), "\n"); lines != 222 {
		t.Errorf("said %d lines, want 20 files, 200 errors and that there are more of each", lines)
	}
}

func TestSnapraidRun(t *testing.T) {
	run, err := SnapraidRun("media", []string{"scrub", "--plan", "8", "--older-than", "10"})
	if err != nil || run.Path != "/usr/bin/snapraid" || strings.Join(run.Args, " ") != "--conf /etc/snapraid/racksail-media.conf --log >&2 scrub --plan 8 --older-than 10" {
		t.Errorf("runs %+v, %v", run, err)
	}
	for _, c := range []struct {
		pool string
		args []string
	}{{"../media", []string{"sync"}}, {"media", nil}, {"media", []string{"fix"}}, {"media", []string{"--force-empty", "sync"}}} {
		if _, err := SnapraidRun(c.pool, c.args); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s %q: %v, want it refused", c.pool, c.args, err)
		}
	}
}

// What the agent notes of a rebuild is read back as names SnapRAID gives
// disks, each once and in order; anything else is left out.
func TestParseSnapraidRebuild(t *testing.T) {
	ended := time.Date(2026, 12, 17, 22, 30, 0, 123456000, time.UTC)
	got := ParseSnapraidRebuild([]byte("disk2 2026-12-17T22:30:00.123456Z\n 2-parity - \ndisk2 -\n../etc -\nparity\n7-parity -\n\nDisk1 -\n"))
	if want := []SnapraidHold{{Disk: "2-parity"}, {Disk: "disk2", Ended: ended}, {Disk: "parity"}}; !slices.Equal(got, want) {
		t.Fatalf("read %+v, want %+v", got, want)
	}
	if names := SnapraidHeld(got); !slices.Equal(names, []string{"2-parity", "disk2", "parity"}) {
		t.Errorf("held %q", names)
	}
	note := FormatSnapraidRebuild(append([]SnapraidHold{{Disk: "disk1"}, {Disk: "../x"}}, got...))
	if want := "2-parity -\ndisk1 -\ndisk2 2026-12-17T22:30:00.123456Z\nparity -\n"; string(note) != want {
		t.Errorf("wrote %q, want %q", note, want)
	}
	if back := ParseSnapraidRebuild(note); len(back) != 4 || !back[2].Ended.Equal(ended) {
		t.Errorf("read back %+v", back)
	}
	for _, c := range []struct {
		name string
		ok   bool
	}{{"disk1", true}, {"parity", true}, {"2-parity", true}, {"6-parity", true}, {"7-parity", false}, {"", false}, {"a/b", false}, {"-x", false}} {
		if SnapraidDiskName(c.name) != c.ok {
			t.Errorf("SnapraidDiskName(%q) = %v", c.name, !c.ok)
		}
	}
	if SnapraidParityLevel(0) != "parity" || SnapraidParityLevel(1) != "2-parity" || SnapraidParityLevel(6) != "" || SnapraidParityLevel(-1) != "" {
		t.Error("parity levels")
	}
}

// A fix rebuilds a data disk or builds a parity level anew, and through
// parity-run tells one told to stop from one that finished.
func TestSnapraidFix(t *testing.T) {
	cfg := SnapraidConfig{Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity", "/mnt/racksail/media.parity2/snapraid.parity"}}
	if dir, ok := cfg.ParityDir("2-parity"); !ok || dir != "/mnt/racksail/media.parity2" {
		t.Errorf("2-parity is in %q, %v", dir, ok)
	}
	if _, ok := cfg.ParityDir("3-parity"); ok {
		t.Error("a level the pool hasn't has a place")
	}
	if _, err := SnapraidRun("media", []string{"fix", "-d", "2-parity"}); err != nil {
		t.Error(err)
	}
	for _, args := range [][]string{{"fix"}, {"fix", "-d", "../x"}, {"fix", "-d", "disk1", "-e"}, {"check"}} {
		if _, err := SnapraidRun("media", args); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", args, err)
		}
	}
	task := PoolTask{Pool: "media", Kind: "fix", Type: PoolParity, Disk: "2-parity", Program: InstalledRacksail, Mounts: []string{"/mnt/racksail/media.disk1", "/mnt/racksail/media.parity2"}}
	_, unit, err := task.Unit()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Description=Build the 2-parity of the pool media from its data\n",
		"ExecStart=" + InstalledRacksail + " parity-run --lock media -- fix -d 2-parity\n",
		"SuccessExitStatus=75 65\n",
	} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("the unit has no %q:\n%s", want, unit)
		}
	}
	task.Program = "/tmp/racksail"
	if _, _, err := task.Unit(); !errors.Is(err, ErrInvalid) {
		t.Errorf("a program elsewhere: %v", err)
	}
}
