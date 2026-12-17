package system

import (
	"errors"
	"fmt"
	"strings"
	"testing"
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
		})
	}
}

// A run that goes wrong in many places says so in a few hundred lines.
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
