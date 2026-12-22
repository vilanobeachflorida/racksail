package system

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// What SnapRAID 12.4 writes of a fix -e that repaired one file and renamed
// another, and of check -e -a, shortened.
const (
	snapraidFixLog = `msg:progress: Loading state from /mnt/racksail/media.disk1/.snapraid.content...
fixed:3:disk1:films/a.mkv: Fixed data error at position 3
status:recovered:disk1:films/a.mkv
parity_fixed:7:parity: Fixed data error
error:9:disk2:tv/b\dc.mkv: Data error at position 0, diff bits 64/128
unrecoverable:9:disk2:tv/b\dc.mkv: Unrecoverable error at position 0
status:unrecoverable:disk2:tv/b\dc.mkv
msg:fatal: DANGER! Unrecoverable errors detected!
summary:error:3
summary:error_recovered:2
summary:error_unrecoverable:1
summary:exit:unrecoverable
`
	snapraidCheckLog = `error:20:disk1:c.mkv: Data error at position 0, diff bits 64/128
status:damaged:disk1:c.mkv
status:correct:disk2:d.mkv
summary:error:1
summary:exit:error
`
)

// A fix's and a check's log say which files were repaired, renamed or are
// damaged, and how many blocks a fix rewrote; a scrub's what it marked bad.
func TestReadSnapraidLogFiles(t *testing.T) {
	var said strings.Builder
	fix, err := ReadSnapraidLog(strings.NewReader(snapraidFixLog), &said)
	if err != nil {
		t.Fatal(err)
	}
	if fix.Fixed != 2 || fix.Found != 3 || fix.Exit != "unrecoverable" || fix.Unrecoverable != 1 ||
		!slices.Equal(fix.Recovered.Files, []SnapraidFile{{Disk: "disk1", Path: "films/a.mkv"}}) || fix.Recovered.Count != 1 ||
		!slices.Equal(fix.Lost.Files, []SnapraidFile{{Disk: "disk2", Path: "tv/b:c.mkv"}}) || fix.Lost.Count != 1 {
		t.Errorf("read %+v", fix)
	}
	for _, line := range []string{"Repaired: films/a.mkv on disk1\n", "Couldn't repair, so renamed with .unrecoverable added: tv/b:c.mkv on disk2\n"} {
		if !strings.Contains(said.String(), line) {
			t.Errorf("said:\n%s\nwithout %q", said.String(), line)
		}
	}
	check, err := ReadSnapraidLog(strings.NewReader(snapraidCheckLog), &said)
	if err != nil || check.Found != 1 || check.Exit != "error" || !slices.Equal(check.Damaged.Files, []SnapraidFile{{Disk: "disk1", Path: "c.mkv"}}) {
		t.Errorf("read %+v, %v", check, err)
	}
	scrub, err := ReadSnapraidLog(strings.NewReader("summary:error_file:2\nsummary:error_io:3\nsummary:error_data:4\nsummary:exit:error\n"), &said)
	if err != nil || scrub.IOErrors != 3 || scrub.DataErrors != 4 || scrub.Bad() != 7 || scrub.Finished {
		t.Errorf("read %+v, %v", scrub, err)
	}
}

// Of thousands of files a check finds damaged, a note keeps the first and
// counts them all, and the journal hears of the first 200.
func TestReadSnapraidLogKeepsFilesShort(t *testing.T) {
	var log strings.Builder
	for i := range 3000 {
		log.WriteString("status:damaged:disk1:film" + strings.Repeat("x", i%7) + "/" + string(rune('a'+i%26)) + ".mkv\n")
	}
	var said strings.Builder
	got, err := ReadSnapraidLog(strings.NewReader(log.String()), &said)
	if err != nil || got.Damaged.Count != 3000 || len(got.Damaged.Files) != snapraidFilesKept {
		t.Fatalf("read %d of %d files, %v", len(got.Damaged.Files), got.Damaged.Count, err)
	}
	if lines := strings.Count(said.String(), "\n"); lines != 201 {
		t.Errorf("said %d lines, want 200 files and that there are more", lines)
	}
}

// A repair and the check of what is left run what SnapRAID is given, and
// its notes are read back as written; a note that says what can't be is
// refused.
func TestSnapraidNotes(t *testing.T) {
	for _, args := range [][]string{snapraidFixBad, snapraidRescrub, snapraidCheckBad} {
		if _, err := SnapraidRun("media", args); err != nil {
			t.Errorf("%q: %v", args, err)
		}
	}
	for _, args := range [][]string{{"check", "-e"}, {"fix", "-e", "-d", "disk1"}, {"check", "-a", "-e"}} {
		if _, err := SnapraidRun("media", args); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", args, err)
		}
	}
	if PoolTaskUnit("media", "repair", "") != "racksail-snapraid-media-repair.service" || SnapraidNotesDir("media") != "/var/lib/racksail-agent/parity/media" {
		t.Error("where a repair runs and notes")
	}
	when := time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)
	rep := SnapraidRepair{Finished: when, Fixed: 2, Recovered: SnapraidFiles{Files: []SnapraidFile{{Disk: "disk1", Path: "a b/c:d.mkv"}}, Count: 4}, Left: 1}
	data, err := FormatSnapraidNote(rep)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseSnapraidRepair(data)
	if err != nil || !back.Finished.Equal(when) || back.Recovered.Count != 4 || back.Recovered.Files[0].Path != "a b/c:d.mkv" || back.Left != 1 {
		t.Errorf("read back %+v, %v", back, err)
	}
	for _, bad := range []string{
		`{"recovered":{"files":[{"disk":"../x","path":"a"}],"count":1}}`,
		`{"unrecoverable":{"files":[{"disk":"disk1","path":"a"}],"count":0}}`,
		`{"fixed":-1}`,
		`not json`,
	} {
		if _, err := ParseSnapraidRepair([]byte(bad)); err == nil {
			t.Errorf("read %s", bad)
		}
	}
	if _, err := ParseSnapraidDamage([]byte(`{"blocks":1,"files":{"files":[{"disk":"disk1","path":""}],"count":1}}`)); err == nil {
		t.Error("read a damaged file without a path")
	}
	if d, err := ParseSnapraidDamage([]byte(`{"checked":"2026-12-21T03:00:00Z","blocks":0,"files":{"count":0}}`)); err != nil || d.Files.Count != 0 {
		t.Errorf("a check that found nothing: %+v, %v", d, err)
	}
}

// fakeRunner runs SnapRAID as told for each command, noting what it ran.
type fakeRunner struct {
	ran  []string
	logs map[string]string
	errs map[string]error
}

func (f *fakeRunner) run(args []string) (SnapraidLog, int, error) {
	command := strings.Join(args, " ")
	f.ran = append(f.ran, command)
	if err := f.errs[command]; err != nil {
		return SnapraidLog{}, 0, err
	}
	l, err := ReadSnapraidLog(strings.NewReader(f.logs[command]), &strings.Builder{})
	return l, 0, err
}

// A repair fixes, scrubs the blocks marked bad and, when some are still
// damaged, checks which files hold them, leaving out those it renamed; it
// stops where SnapRAID stopped or failed, saying what failed.
func TestRepairSnapraid(t *testing.T) {
	const whole = "summary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n"
	renamedAndLeft := "status:damaged:disk2:tv/b\\dc.mkv\nstatus:damaged:disk1:c.mkv\nsummary:error:2\nsummary:exit:error\n"
	now := func() time.Time { return time.Date(2026, 12, 21, 4, 0, 0, 0, time.Local) }
	for name, c := range map[string]struct {
		logs    map[string]string
		errs    map[string]error
		ran     []string
		exit    int
		damaged []string
		known   bool
		failed  bool
	}{
		"nothing left": {
			logs: map[string]string{"fix -e": snapraidFixLog, "scrub -p bad": whole}, ran: []string{"fix -e", "scrub -p bad"}, exit: SnapraidPartial, known: true,
		},
		"blocks left": {
			logs: map[string]string{"fix -e": snapraidFixLog, "scrub -p bad": "summary:error_file:1\nsummary:error_io:0\nsummary:error_data:1\nsummary:exit:error\n", "check -e -a": renamedAndLeft},
			ran:  []string{"fix -e", "scrub -p bad", "check -e -a"}, exit: SnapraidPartial, damaged: []string{"disk1:c.mkv"}, known: true,
		},
		"the scrub told to stop": {
			logs: map[string]string{"fix -e": snapraidFixLog, "scrub -p bad": "sigint:5: SIGINT received\n" + whole}, ran: []string{"fix -e", "scrub -p bad"}, exit: SnapraidStopped,
		},
		"the fix not coming to its end": {
			logs: map[string]string{"fix -e": "msg:fatal: Error opening the parity file\n"}, ran: []string{"fix -e"}, exit: 1, failed: true,
		},
		"SnapRAID not reading its list": {
			logs: map[string]string{"fix -e": "CRC mismatch in '/mnt/racksail/media.disk1/.snapraid.content'\n"}, ran: []string{"fix -e"}, exit: 1, failed: true,
		},
		"SnapRAID not starting": {
			errs: map[string]error{"fix -e": errors.New("no snapraid")}, ran: []string{"fix -e"}, exit: 1, failed: true,
		},
		// What the repair did stands when the check after it fails.
		"the check failing": {
			logs: map[string]string{"fix -e": snapraidFixLog, "scrub -p bad": "summary:error_file:0\nsummary:error_io:1\nsummary:error_data:0\nsummary:exit:error\n"},
			errs: map[string]error{"check -e -a": errors.New("gone")}, ran: []string{"fix -e", "scrub -p bad", "check -e -a"}, exit: SnapraidPartial,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeRunner{logs: c.logs, errs: c.errs}
			rep, damage, err := RepairSnapraid(f.run, now)
			if !slices.Equal(f.ran, c.ran) {
				t.Errorf("ran %q, want %q", f.ran, c.ran)
			}
			if rep.Exit() != c.exit || (rep.Failed != "") != c.failed || rep.Finished.Location() != time.UTC || rep.Finished.IsZero() {
				t.Errorf("repaired %+v, ending with %d", rep, rep.Exit())
			}
			if (err != nil) != (c.errs != nil) {
				t.Errorf("failed with %v", err)
			}
			if (damage != nil) != c.known {
				t.Fatalf("damage %+v", damage)
			}
			if damage == nil {
				return
			}
			var got []string
			for _, file := range damage.Files.Files {
				got = append(got, file.Disk+":"+file.Path)
			}
			if !slices.Equal(got, c.damaged) || damage.Files.Count != len(c.damaged) || !damage.Checked.Equal(rep.Finished) {
				t.Errorf("damaged %+v, want %q", damage, c.damaged)
			}
		})
	}
}

// A repair's service binds every disk of the pool, reads what the agent
// notes of rebuilds and writes the pool's notes; it runs only Racksail's
// own program.
func TestSnapraidRepairUnit(t *testing.T) {
	task := PoolTask{Pool: "media", Kind: "repair", Type: PoolParity, Program: InstalledRacksail, Mounts: []string{"/mnt/racksail/media.disk1", "/mnt/racksail/media.parity1"}}
	name, unit, err := task.Unit()
	if err != nil || name != "racksail-snapraid-media-repair.service" {
		t.Fatalf("%s: %v", name, err)
	}
	for _, want := range []string{
		"ExecStart=" + InstalledRacksail + " parity-run --lock media -- repair\n",
		" /var/lib/racksail-agent/parity\n",
		"BindPaths=-/var/lib/racksail-agent/parity/media\n",
		"SuccessExitStatus=75 65\n",
	} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("the unit has no %q:\n%s", want, unit)
		}
	}
	// A rebuild notes only whether SnapRAID could read its list, and reads
	// no note of the disks being rebuilt, as it is one of those.
	fix := task
	fix.Kind, fix.Disk = "fix", "disk1"
	if _, unit, err := fix.Unit(); err != nil || !strings.Contains(string(unit), "BindPaths=-/var/lib/racksail-agent/parity/media\n") || strings.Contains(string(unit), " /var/lib/racksail-agent/parity\n") {
		t.Errorf("a rebuild's unit, %v:\n%s", err, unit)
	}
	task.Program = "/tmp/racksail"
	if _, _, err := task.Unit(); !errors.Is(err, ErrInvalid) {
		t.Errorf("a program elsewhere: %v", err)
	}
	if _, _, err := (PoolTask{Pool: "tank", Kind: "repair", Type: PoolBtrfs}).Unit(); !errors.Is(err, ErrInvalid) {
		t.Errorf("a Btrfs pool's repair: %v", err)
	}
}
