package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A run that only met files that changed ends well; any other that SnapRAID
// ends with an error fails as it did.
func TestRunSnapraid(t *testing.T) {
	changed := "error:1032:disk3:downloads/film.part: Unexpected attribute change\nsummary:error_file:1\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:error\n"
	fixed := "error:0:disk2:a.mkv: Open ENOENT error. No such file or directory\nfixed:0:disk2:a.mkv: Fixed data error\nsummary:error:1\nsummary:error_recovered:1\nsummary:error_unrecoverable:0\nsummary:exit:recovered\n"
	for name, c := range map[string]struct {
		log  string
		exit string
		code int
		says string
		fix  bool
	}{
		"nothing wrong":                         {"summary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n", "0", 0, "", false},
		"a file that changed":                   {changed, "1", 0, "Changed while SnapRAID ran: downloads/film.part on disk3\nNothing else went wrong.", false},
		"damaged data":                          {"error:4:disk1:a.mkv: Data error at position 4, diff bits 61/128\nsummary:error_file:0\nsummary:error_io:0\nsummary:error_data:1\n", "1", 1, "error:4:disk1:a.mkv: Data error", false},
		"stopped part way":                      {"error:4:disk1:a.mkv: Unexpected attribute change\n", "1", 1, "Changed while SnapRAID ran: a.mkv on disk1\n", false},
		"can't start":                           {"Error opening the configuration file\n", "3", 3, "Error opening the configuration file\n", false},
		"killed":                                {changed, "kill", 1, "", false},
		"told to stop":                          {"Stopping for interruption at block 6897\nsigint:6897: SIGINT received\nsummary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n", "0", 75, "Stopping for interruption at block 6897\n", false},
		"told to stop, and a file that changed": {"sigint:6897: SIGINT received\n" + changed, "1", 75, "Changed while SnapRAID ran: downloads/film.part on disk3\nNothing else went wrong.", false},
		// What SnapRAID 12.4 wrote when its content file couldn't be saved
		// once it had synced, shortened.
		"a file that changed, and no room for the content file": {
			changed + "msg:progress: Saving state to /mnt/racksail/media.disk2/.snapraid.content...\nmsg:fatal: Error writing the content file '/mnt/racksail/media.disk2/.snapraid.content.tmp' (in flush before crc). No space left on device.\n",
			"1", 1, "Changed while SnapRAID ran: downloads/film.part on disk3\nmsg:fatal: Error writing the content file", false,
		},
		"a rebuild that finished": {fixed, "0", 0, "Changed while SnapRAID ran: a.mkv on disk2\n", true},
		// SnapRAID ends a fix it is told to stop as one that finished.
		"a rebuild told to stop": {"msg:fatal: Stopping for interruption at block 94\nsigint:94: SIGINT received\n" + fixed, "0", 75, "Changed while SnapRAID ran: a.mkv on disk2\nThe rebuild stopped before its end.", true},
		"a rebuild that couldn't rebuild all": {
			"error:7:disk2:b.mkv: Read error\nunrecoverable:7:disk2:b.mkv: Unrecoverable error\nmsg:fatal: DANGER! Unrecoverable errors detected!\nDANGER! Unrecoverable errors detected!\n" +
				"summary:error:1\nsummary:error_recovered:0\nsummary:error_unrecoverable:1\nsummary:exit:unrecoverable\n",
			"1", system.SnapraidPartial, "error:7:disk2:b.mkv: Read error\nunrecoverable:7:disk2:b.mkv: Unrecoverable error\nDANGER! Unrecoverable errors detected!\n" +
				"The rebuild came to its end, but the parity couldn't give back 1 blocks.", true,
		},
		// A file another disk no longer has leaves the blocks of the one
		// rebuilt that share its parity to a second parity level, when the
		// pool has one.
		"a rebuild that met a file that went": {"error:0:disk1:c.mkv: Open ENOENT error. No such file or directory\nfixed:0:disk2:d.mkv: Fixed data error\nsummary:error:1\nsummary:error_recovered:1\nsummary:error_unrecoverable:0\nsummary:exit:recovered\n", "0", 0, "", true},
		// What SnapRAID 12.4 wrote of a sync whose parity disk was smaller
		// than a data disk's files at their full size, shortened.
		"no room for the parity": {
			"msg:progress: Resizing...\nmsg:fatal: Failed to allocate all the required parity space. You miss 2458386432 bytes.\nFailed to allocate all the required parity space. You miss 2458386432 bytes.\n" +
				"outofparity:disk4:domains/vm\\d1/disk.img\nmsg:fatal: outofparity /mnt/racksail/media.disk4/domains/vm:1/disk.img\noutofparity /mnt/racksail/media.disk4/domains/vm:1/disk.img\n" +
				"msg:fatal: \nmsg:fatal: Insufficient parity space. Data requires more parity than available.\n\nInsufficient parity space. Data requires more parity than available.\n" +
				"msg:fatal: WARNING! Without a usable Parity file, it isn't possible to sync.\nWARNING! Without a usable Parity file, it isn't possible to sync.\n",
			"1", system.SnapraidNoRoom, "Failed to allocate all the required parity space. You miss 2458386432 bytes.\nNo room in the parity for: domains/vm:1/disk.img on disk4\n", false,
		},
		// SnapRAID writes what is fatal to its log and to the standard error,
		// which its log goes to as well.
		"a rebuild that couldn't start": {"msg:fatal: Error opening the parity file\nError opening the parity file\n", "1", 1, "Error opening the parity file\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "log"), []byte(c.log), 0o600); err != nil {
				t.Fatal(err)
			}
			end := "exit " + c.exit
			if c.exit == "kill" {
				end = "kill -KILL $$"
			}
			program := filepath.Join(dir, "snapraid")
			if err := os.WriteFile(program, []byte("#!/bin/sh\necho \"$@\"\ncat '"+filepath.Join(dir, "log")+"' >&2\n"+end+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			args := []string{"sync"}
			if c.fix {
				args = []string{"fix", "-d", "disk2"}
			}
			var stdout, stderr bytes.Buffer
			run := snapraidRunner("media", parityPlaces{snapraid: program}, notesDir{dir: t.TempDir(), log: &stderr}, &stdout, &stderr)
			_, err := runSnapraid(run, args, &stderr)
			var exit exitError
			if code := 0; errors.As(err, &exit) {
				code = exit.code
				if code != c.code {
					t.Errorf("ended with %d, want %d", code, c.code)
				}
			} else if err != nil || c.code != 0 {
				t.Errorf("ended with %v, want %d", err, c.code)
			}
			if got := stdout.String(); got != "--conf /etc/snapraid/racksail-media.conf --log >&2 "+strings.Join(args, " ")+"\n" {
				t.Errorf("ran snapraid %s", got)
			}
			if !strings.HasPrefix(stderr.String(), c.says) {
				t.Errorf("said:\n%s\nwant it to begin with:\n%s", stderr.String(), c.says)
			}
			if c.code == system.SnapraidNoRoom && !strings.Contains(stderr.String(), "no room for the parity of all the files: it takes 2.5 GB more than they hold") {
				t.Errorf("didn't say why:\n%s", stderr.String())
			}
		})
	}
}

// A run waits for the one that holds the pool's lock, and one told to stop
// meanwhile ends without running.
func TestLockPool(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "media.lock")
	f, err := os.OpenFile(lock, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	var said bytes.Buffer
	ended := make(chan error, 1)
	go func() {
		_, err := lockPool(ctx, lock, &said)
		ended <- err
	}()
	select {
	case err := <-ended:
		t.Fatalf("took a lock another run holds: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	stop()
	var exit exitError
	if err := <-ended; !errors.As(err, &exit) || exit.code != system.SnapraidStopped {
		t.Fatalf("told to stop while waiting, it ended with %v", err)
	}
	if !strings.Contains(said.String(), "Waiting for the pool's run before this one to end.") {
		t.Errorf("said %q", said.String())
	}

	go func() {
		unlock, err := lockPool(t.Context(), lock, &said)
		if err == nil {
			unlock()
		}
		ended <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("didn't take the lock once the run before let it go")
	}
}

// What the agent notes of a rebuild is read as it notes it; nothing noted
// is no rebuild.
func TestReadRebuild(t *testing.T) {
	file := filepath.Join(t.TempDir(), "media.rebuild")
	if got, err := readRebuild(file); err != nil || len(got) != 0 {
		t.Fatalf("with nothing noted: %v, %v", got, err)
	}
	if err := os.WriteFile(file, []byte("disk2\n2-parity\n../x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readRebuild(file); err != nil || strings.Join(got, ",") != "2-parity,disk2" {
		t.Fatalf("read %v, %v", got, err)
	}
}

// fakeSnapraid writes a stand-in for SnapRAID that says what it was run
// with, writes the log given for the command it ends with, and ends with
// the status given for it.
func fakeSnapraid(t *testing.T, logs map[string]string, exits map[string]int) string {
	t.Helper()
	dir := t.TempDir()
	var script strings.Builder
	script.WriteString("#!/bin/sh\necho \"$@\"\ncase \"$*\" in\n")
	for command, log := range logs {
		file := filepath.Join(dir, strings.ReplaceAll(command, " ", "_")+".log")
		if err := os.WriteFile(file, []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&script, "*' %s') cat '%s' >&2; exit %d ;;\n", command, file, exits[command])
	}
	script.WriteString("esac\necho 'Unknown command' >&2\nexit 3\n")
	program := filepath.Join(dir, "snapraid")
	if err := os.WriteFile(program, []byte(script.String()), 0o700); err != nil {
		t.Fatal(err)
	}
	return program
}

// readNote reads one of the notes a run wrote, or nil.
func readNote(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func names(f system.SnapraidFiles) string {
	var out []string
	for _, file := range f.Files {
		out = append(out, file.Disk+":"+file.Path)
	}
	return strings.Join(out, ",")
}

// A repair rewrites what it can from parity, checks the blocks again and,
// when some are still damaged, which files hold them, noting all of it
// for the agent, and ends as a rebuild does. What SnapRAID 12.4 writes is
// shortened.
func TestRepairPool(t *testing.T) {
	const (
		recovered = "fixed:3:disk1:a.mkv: Fixed data error at position 3\nstatus:recovered:disk1:a.mkv\n"
		lost      = "unrecoverable:9:disk2:tv/b\\dc.mkv: Unrecoverable error at position 0\nstatus:unrecoverable:disk2:tv/b\\dc.mkv\n"
		parity    = "parity_fixed:12:parity: Fixed data error\n"
		whole     = "summary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n"
		// The renamed file is gone, which a scrub tells as a file that
		// went, and leaves its blocks marked.
		renamed = "error:9:disk2:tv/b\\dc.mkv: Open error. No such file or directory\nsummary:error_file:1\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:error\n"
		left    = "error:20:disk1:c.mkv: Data error at position 0, diff bits 64/128\nsummary:error_file:0\nsummary:error_io:0\nsummary:error_data:1\nsummary:exit:error\n"
	)
	for name, c := range map[string]struct {
		fix, scrub, check string
		exits             map[string]int
		code              int
		ran               []string
		recovered, lost   string
		fixed, left       int
		damaged           string
		noDamage, stopped bool
		failed            bool
		says              string
	}{
		"all repaired": {
			fix: recovered + parity + "summary:error:2\nsummary:error_recovered:2\nsummary:error_unrecoverable:0\nsummary:exit:recovered\n", scrub: whole,
			ran: []string{"fix -e", "scrub -p bad"}, recovered: "disk1:a.mkv", fixed: 2, says: "Repaired: a.mkv on disk1\n",
		},
		"a file the parity couldn't give back": {
			fix:   recovered + lost + "msg:fatal: DANGER! Unrecoverable errors detected!\nsummary:error:2\nsummary:error_recovered:1\nsummary:error_unrecoverable:1\nsummary:exit:unrecoverable\n",
			scrub: renamed, exits: map[string]int{"fix -e": 1, "scrub -p bad": 1}, code: system.SnapraidPartial,
			ran: []string{"fix -e", "scrub -p bad"}, recovered: "disk1:a.mkv", lost: "disk2:tv/b:c.mkv", fixed: 1,
			says: "Repaired: a.mkv on disk1\nCouldn't repair, so renamed with .unrecoverable added: tv/b:c.mkv on disk2\n" +
				"The repair came to its end. It rewrote 1 block from parity and repaired 1 file. 1 file couldn't be repaired, and now end in .unrecoverable. The check after it found 0 blocks still damaged.\n",
		},
		// A file that changed since the last sync isn't repaired, and stays
		// damaged; the check names it.
		"blocks still damaged": {
			fix: "summary:error:0\nsummary:error_recovered:0\nsummary:error_unrecoverable:0\nsummary:exit:ok\n", scrub: left,
			check: "error:20:disk1:c.mkv: Data error at position 0, diff bits 64/128\nstatus:damaged:disk1:c.mkv\nsummary:error:1\nsummary:exit:error\n",
			exits: map[string]int{"scrub -p bad": 1, "check -e -a": 1}, code: system.SnapraidPartial,
			ran: []string{"fix -e", "scrub -p bad", "check -e -a"}, left: 1, damaged: "disk1:c.mkv", says: "Damaged: c.mkv on disk1\n",
		},
		"told to stop": {
			fix:  "msg:fatal: Stopping for interruption at block 94\nsigint:94: SIGINT received\n" + recovered + "summary:error:1\nsummary:error_recovered:1\nsummary:error_unrecoverable:0\nsummary:exit:recovered\n",
			code: system.SnapraidStopped, ran: []string{"fix -e"}, recovered: "disk1:a.mkv", fixed: 1, noDamage: true, stopped: true,
		},
		"a fix that couldn't start": {
			fix: "msg:fatal: Error opening the parity file\nError opening the parity file\n", exits: map[string]int{"fix -e": 1}, code: 1,
			ran: []string{"fix -e"}, noDamage: true, failed: true, says: "Error opening the parity file\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs := map[string]string{"fix -e": c.fix, "scrub -p bad": c.scrub}
			if c.check != "" {
				logs["check -e -a"] = c.check
			}
			program := fakeSnapraid(t, logs, c.exits)
			notes := t.TempDir()
			var stdout, stderr bytes.Buffer
			err := runParity("media", []string{"repair"}, parityPlaces{snapraid: program, rebuild: filepath.Join(notes, "none"), notes: notes}, &stdout, &stderr)
			var exit exitError
			if code := 0; errors.As(err, &exit) {
				code = exit.code
				if code != c.code {
					t.Errorf("ended with %d, want %d", code, c.code)
				}
			} else if err != nil || c.code != 0 {
				t.Errorf("ended with %v, want %d", err, c.code)
			}
			var ran []string
			for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
				ran = append(ran, strings.TrimPrefix(line, "--conf /etc/snapraid/racksail-media.conf --log >&2 "))
			}
			if !slices.Equal(ran, c.ran) {
				t.Errorf("ran snapraid %q, want %q", ran, c.ran)
			}
			for _, line := range strings.Split(strings.TrimSpace(c.says), "\n") {
				if !strings.Contains(stderr.String(), line+"\n") {
					t.Errorf("said:\n%s\nwant it to say:\n%s", stderr.String(), line)
				}
			}
			rep, err := system.ParseSnapraidRepair(readNote(t, notes, system.SnapraidRepairNote))
			if err != nil {
				t.Fatal(err)
			}
			if names(rep.Recovered) != c.recovered || names(rep.Unrecoverable) != c.lost || rep.Fixed != c.fixed || rep.Left != c.left ||
				rep.Stopped != c.stopped || (rep.Failed != "") != c.failed || rep.Finished.IsZero() {
				t.Errorf("noted %+v", rep)
			}
			data := readNote(t, notes, system.SnapraidDamageNote)
			if c.noDamage {
				if data != nil {
					t.Errorf("noted damaged files %s", data)
				}
				return
			}
			damage, err := system.ParseSnapraidDamage(data)
			if err != nil || names(damage.Files) != c.damaged || damage.Files.Count != strings.Count(c.damaged, ":") {
				t.Errorf("noted damaged files %+v, %v", damage, err)
			}
		})
	}
}

// A scrub or a sync that marks blocks bad checks which files hold them and
// notes those for the agent; it fails as it did. One that marks nothing
// checks nothing, and a repair waits for a disk's rebuild as syncs do.
func TestRunParityNotesDamage(t *testing.T) {
	scrub := "error:4:disk1:a.mkv: Data error at position 4, diff bits 61/128\nerror:5:disk1:a.mkv: Read EIO error at position 5. Input/output error\n" +
		"msg:fatal: DANGER! Unexpected data errors! The failing blocks are now marked as bad!\nsummary:error_file:0\nsummary:error_io:1\nsummary:error_data:1\nsummary:exit:error\n"
	check := "error:4:disk1:a.mkv: Data error at position 4, diff bits 61/128\nstatus:damaged:disk1:a.mkv\nsummary:error:1\nsummary:exit:error\n"
	program := fakeSnapraid(t, map[string]string{"scrub --plan 8": scrub, "check -e -a": check, "sync": "summary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n"},
		map[string]int{"scrub --plan 8": 1, "check -e -a": 1})
	notes := t.TempDir()
	at := parityPlaces{snapraid: program, rebuild: filepath.Join(notes, "media.rebuild"), notes: notes}
	var stdout, stderr bytes.Buffer
	err := runParity("media", []string{"scrub", "--plan", "8"}, at, &stdout, &stderr)
	if exit := (exitError{}); !errors.As(err, &exit) || exit.code != 1 {
		t.Errorf("the scrub ended with %v", err)
	}
	for _, line := range []string{"SnapRAID marked 2 blocks bad. Checking which files hold them.", "Damaged: a.mkv on disk1", "1 file holds damaged blocks. The pool's page lists them, and repairs them from parity."} {
		if !strings.Contains(stderr.String(), line+"\n") {
			t.Errorf("said:\n%s\nwant it to say:\n%s", stderr.String(), line)
		}
	}
	if !strings.Contains(stdout.String(), " check -e -a\n") {
		t.Errorf("ran %q", stdout.String())
	}
	damage, err := system.ParseSnapraidDamage(readNote(t, notes, system.SnapraidDamageNote))
	if err != nil || names(damage.Files) != "disk1:a.mkv" || damage.Blocks != 1 {
		t.Errorf("noted %+v, %v", damage, err)
	}

	stdout.Reset()
	if err := runParity("media", []string{"sync"}, at, &stdout, &stderr); err != nil || strings.Contains(stdout.String(), "check") {
		t.Errorf("a sync that marked nothing: %v, ran %q", err, stdout.String())
	}

	if err := os.WriteFile(at.rebuild, []byte("disk2 -\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	err = runParity("media", []string{"repair"}, at, &stdout, &stderr)
	if exit := (exitError{}); !errors.As(err, &exit) || exit.code != system.SnapraidStopped || stdout.Len() > 0 {
		t.Errorf("a repair while a disk is rebuilt: %v, ran %q", err, stdout.String())
	}
}

// contentFile is a content file as SnapRAID writes one: its mark, what it
// holds and the checksum of both.
func contentFile(body string) []byte {
	out := append([]byte("SNAPCNT3\n\x03\x00\x00"), body...)
	return binary.LittleEndian.AppendUint32(out, crc32.Checksum(out, crc32.MakeTable(crc32.Castagnoli)))
}

// A run whose list of the pool's files is damaged on the disk SnapRAID
// reads it from goes on with a copy that is whole, whatever it runs. When
// no copy is, it says what that takes, and removes none.
func TestRunParityWithDamagedList(t *testing.T) {
	const ok = "summary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n"
	const fixed = "summary:error:0\nsummary:error_recovered:0\nsummary:error_unrecoverable:0\nsummary:exit:ok\n"
	whole, damaged := contentFile("disk1 disk2"), contentFile("disk1 disk2")
	damaged[14] ^= 0x20
	for name, c := range map[string]struct {
		what   []string
		copies map[string][]byte
		link   string
		ran    []string
		code   int
		left   string
		built  bool
	}{
		"a sync": {
			what: []string{"sync"}, copies: map[string][]byte{"disk1": damaged, "disk2": whole, "parity1": whole},
			ran: []string{"sync", "sync"}, left: "disk2 parity1", built: true,
		},
		"a scrub with two damaged copies": {
			what: []string{"scrub", "--plan", "8"}, copies: map[string][]byte{"disk1": damaged, "disk2": damaged[:20], "parity1": whole},
			ran: []string{"scrub --plan 8", "scrub --plan 8"}, left: "parity1",
		},
		"a rebuild onto a new disk": {
			what: []string{"fix", "-d", "disk1"}, copies: map[string][]byte{"disk2": damaged, "parity1": whole},
			ran: []string{"fix -d disk1", "fix -d disk1"}, left: "parity1",
		},
		"a repair": {
			what: []string{"repair"}, copies: map[string][]byte{"disk1": damaged, "disk2": whole, "parity1": whole},
			ran: []string{"fix -e", "fix -e", "scrub -p bad"}, left: "disk2 parity1",
		},
		"nothing damaged": {
			what: []string{"sync"}, copies: map[string][]byte{"disk1": whole, "disk2": damaged, "parity1": whole},
			ran: []string{"sync"}, left: "disk1 disk2 parity1", built: true,
		},
		"a sync with no whole copy": {
			what: []string{"sync"}, copies: map[string][]byte{"disk1": damaged, "disk2": damaged, "parity1": make([]byte, 40)},
			ran: []string{"sync"}, code: system.SnapraidUnreadable, left: "disk1 disk2 parity1",
		},
		"a rebuild with no whole copy": {
			what: []string{"fix", "-d", "disk1"}, copies: map[string][]byte{"disk2": damaged},
			ran: []string{"fix -d disk1"}, code: system.SnapraidUnreadable, left: "disk2",
		},
		"a repair with no whole copy": {
			what: []string{"repair"}, copies: map[string][]byte{"disk1": damaged},
			ran: []string{"fix -e"}, code: system.SnapraidUnreadable, left: "disk1",
		},
		// A link someone put there is no copy of SnapRAID's, and what it
		// leads to stays.
		"a link in the place of a copy": {
			what: []string{"sync"}, copies: map[string][]byte{"disk2": whole}, link: "disk1",
			ran: []string{"sync", "sync"}, left: "disk2", built: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, dir := t.TempDir(), t.TempDir()
			at := parityPlaces{snapraid: filepath.Join(dir, "snapraid"), config: filepath.Join(dir, "conf"), rebuild: filepath.Join(dir, "none"), notes: dir, root: root}
			content := func(disk string) string { return "/mnt/racksail/media." + disk + "/.snapraid.content" }
			config := system.SnapraidConfig{Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"}}
			// It reads the first list there is, and only one that is whole.
			script := "#!/bin/sh\necho \"$@\"\nfor f in"
			for _, disk := range []string{"disk1", "disk2", "parity1"} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(root, content(disk))), 0o755); err != nil {
					t.Fatal(err)
				}
				config.Content = append(config.Content, content(disk))
				if disk != "parity1" {
					config.Data = append(config.Data, system.SnapraidData{Name: disk, Dir: "/mnt/racksail/media." + disk})
				}
				if data, ok := c.copies[disk]; ok {
					if err := os.WriteFile(filepath.Join(root, content(disk)), data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				script += " '" + filepath.Join(root, content(disk)) + "'"
			}
			elsewhere := filepath.Join(dir, "elsewhere")
			if c.link != "" {
				if err := errors.Join(os.WriteFile(elsewhere, damaged, 0o600), os.Symlink(elsewhere, filepath.Join(root, content(c.link)))); err != nil {
					t.Fatal(err)
				}
			}
			good := filepath.Join(dir, "good")
			script += "; do\n  [ -e \"$f\" ] || continue\n  cmp -s \"$f\" '" + good + "' && break\n" +
				"  echo \"msg:fatal: CRC mismatch in '$f'\" >&2\n  echo \"CRC mismatch in '$f'\" >&2\n  exit 1\ndone\n" +
				"case \"$*\" in *fix*) printf '" + strings.ReplaceAll(fixed, "\n", `\n`) + "' >&2 ;; *) printf '" + strings.ReplaceAll(ok, "\n", `\n`) + "' >&2 ;; esac\n"
			rendered, err := config.Render()
			if err != nil {
				t.Fatal(err)
			}
			// The last run is noted to have read none, so what this one
			// found is told from what it left.
			noted := func(name string) bool {
				_, err := os.Stat(filepath.Join(dir, name))
				return err == nil
			}
			if err := errors.Join(os.WriteFile(at.config, rendered, 0o600), os.WriteFile(good, whole, 0o600), os.WriteFile(at.snapraid, []byte(script), 0o700),
				os.WriteFile(filepath.Join(dir, system.SnapraidBuildNote), nil, 0o600)); err != nil {
				t.Fatal(err)
			}
			if c.code != system.SnapraidUnreadable {
				if err := os.WriteFile(filepath.Join(dir, system.SnapraidUnreadableNote), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			var stdout, stderr bytes.Buffer
			err = runParity("media", c.what, at, &stdout, &stderr)
			var exit exitError
			if errors.As(err, &exit); exit.code != c.code || (err != nil) != (c.code != 0) {
				t.Errorf("ended with %v, want %d:\n%s", err, c.code, stderr.String())
			}
			var ran []string
			for line := range strings.Lines(stdout.String()) {
				ran = append(ran, strings.TrimPrefix(strings.TrimSpace(line), "--conf /etc/snapraid/racksail-media.conf --log >&2 "))
			}
			if !slices.Equal(ran, c.ran) {
				t.Errorf("ran snapraid %q, want %q", ran, c.ran)
			}
			var left []string
			for _, disk := range []string{"disk1", "disk2", "parity1"} {
				if _, err := os.Lstat(filepath.Join(root, content(disk))); err == nil {
					left = append(left, disk)
				}
			}
			if got := strings.Join(left, " "); got != c.left {
				t.Errorf("left the lists of %s, want %s", got, c.left)
			}
			if _, err := os.Stat(elsewhere); c.link != "" && err != nil {
				t.Error("removed what the link led to")
			}
			if said := strings.Contains(stderr.String(), "Build it from scratch on the pool's page.\n"); said != (c.code == system.SnapraidUnreadable) {
				t.Errorf("said:\n%s", stderr.String())
			}
			if noted(system.SnapraidUnreadableNote) != (c.code == system.SnapraidUnreadable) {
				t.Errorf("noted that the list can't be read: %v", noted(system.SnapraidUnreadableNote))
			}
			// Only a sync that came to its end built the parity.
			if noted(system.SnapraidBuildNote) == c.built {
				t.Errorf("noted that the parity is being built: %v", noted(system.SnapraidBuildNote))
			}
		})
	}
}

// A sync that stops or fails leaves the parity to be built by the next one.
// One that failed before SnapRAID read its list doesn't say it can be read.
func TestSyncLeavesParityBuilding(t *testing.T) {
	const ok = "summary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n"
	for name, c := range map[string]struct {
		log         string
		exit        int
		built, read bool
		// failed is the status noted of a sync that failed, 9 being that of
		// the sync before.
		failed int
	}{
		"came to its end":        {ok, 0, true, true, 0},
		"left out a changed one": {"error:1:disk1:a.part: Unexpected attribute change\n" + ok, 1, true, true, 0},
		"told to stop":           {"sigint:6897: SIGINT received\n" + ok, 0, false, true, 9},
		"failed on the way":      {"summary:error_file:0\nsummary:error_io:1\nsummary:error_data:0\nsummary:exit:error\n", 1, false, true, 1},
		"failed":                 {"Error opening the parity file\n", 3, false, false, 3},
	} {
		t.Run(name, func(t *testing.T) {
			notes := t.TempDir()
			for note, says := range map[string]string{system.SnapraidBuildNote: "", system.SnapraidUnreadableNote: "", system.SnapraidFailedNote: `{"exit":9}`} {
				if err := os.WriteFile(filepath.Join(notes, note), []byte(says), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			at := parityPlaces{snapraid: fakeSnapraid(t, map[string]string{"sync": c.log}, map[string]int{"sync": c.exit}), rebuild: filepath.Join(notes, "none"), notes: notes}
			err := runParity("media", []string{"sync"}, at, io.Discard, io.Discard)
			if (err == nil) != c.built {
				t.Errorf("ended with %v", err)
			}
			for note, gone := range map[string]bool{system.SnapraidBuildNote: c.built, system.SnapraidUnreadableNote: c.read} {
				if _, err := os.Stat(filepath.Join(notes, note)); errors.Is(err, fs.ErrNotExist) != gone {
					t.Errorf("the note %s: %v", note, err)
				}
			}
			var failure system.SnapraidFailure
			if data, err := os.ReadFile(filepath.Join(notes, system.SnapraidFailedNote)); err == nil {
				if err := json.Unmarshal(data, &failure); err != nil {
					t.Fatal(err)
				}
			}
			if failure.Exit != c.failed {
				t.Errorf("noted that the sync failed with %d, want %d", failure.Exit, c.failed)
			}
		})
	}
}

// A note goes where the agent reads it whole or not at all, and a run that
// can't write it, as one whose service an earlier release wrote, goes on.
func TestNotesDir(t *testing.T) {
	dir := t.TempDir()
	var said bytes.Buffer
	notes := notesDir{dir: dir, log: &said}
	notes.write(system.SnapraidDamageNote, system.SnapraidDamage{Blocks: 1, Files: system.SnapraidFiles{Files: []system.SnapraidFile{{Disk: "disk1", Path: "a.mkv"}}, Count: 1}})
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != system.SnapraidDamageNote || said.Len() > 0 {
		t.Fatalf("wrote %v, %v, said %q", entries, err, said.String())
	}
	notesDir{dir: filepath.Join(dir, "gone"), log: &said}.write(system.SnapraidRepairNote, system.SnapraidRepair{})
	if !strings.HasPrefix(said.String(), "Couldn't note what the run found for the panel: ") {
		t.Errorf("said %q", said.String())
	}
}

// While SnapRAID goes through the data, the agent finds how far it is in a
// note, which goes with the run, and none that a run that was killed left is
// taken for it. The journal gets what else SnapRAID says.
func TestRunParityNotesProgress(t *testing.T) {
	dir, notes := t.TempDir(), t.TempDir()
	note, seen := filepath.Join(notes, system.SnapraidProgressNote), filepath.Join(dir, "seen")
	if err := os.WriteFile(note, []byte(`{"run":"scrub","percent":77}`), 0o600); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "snapraid")
	script := fmt.Sprintf(`#!/bin/sh
echo 'Syncing...'
[ -e '%[1]s' ] && echo 'a note was there'
printf '12%%%%, 2520000 MB, 280 MB/s, 1100 stripe/s, CPU 3%%%%, 24:31 ETA\r'
for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
	[ -e '%[1]s' ] && break
	sleep 0.2
done
cp '%[1]s' '%[2]s'
echo '100%% completed, 2521000 MB accessed in 25:01'
printf 'summary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n' >&2
`, note, seen)
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	if err := runParity("media", []string{"sync"}, parityPlaces{snapraid: program, rebuild: filepath.Join(notes, "none"), notes: notes}, &said, io.Discard); err != nil {
		t.Fatal(err)
	}
	if want := "Syncing...\n100% completed, 2521000 MB accessed in 25:01\n"; said.String() != want {
		t.Errorf("said %q, want %q", said.String(), want)
	}
	var far system.SnapraidProgress
	data, err := os.ReadFile(seen)
	if err != nil || json.Unmarshal(data, &far) != nil || far != (system.SnapraidProgress{Run: "sync", Percent: 12, MinutesLeft: 24*60 + 31}) {
		t.Errorf("noted %q, %v", data, err)
	}
	if left := readNote(t, notes, system.SnapraidProgressNote); left != nil {
		t.Errorf("the note outlived the run: %s", left)
	}
}

// Of what SnapRAID says each second, the agent gets a note now and then, and
// the journal a line when a long run got some way further.
func TestProgressTeller(t *testing.T) {
	notes := t.TempDir()
	at := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	var said strings.Builder
	far := &progressTeller{notes: notesDir{dir: notes, log: io.Discard}, run: "sync", stdout: &said, now: func() time.Time { return at }}
	noted := 0
	var last string
	const minutes = 200
	for second := range minutes * 60 {
		done := second * 100 / (minutes * 60)
		left := minutes - second/60
		if second < 5 {
			left = 0
		}
		far.tell(system.SnapraidProgress{Percent: done, MinutesLeft: left})
		if note := string(readNote(t, notes, system.SnapraidProgressNote)); note != last {
			noted, last = noted+1, note
		}
		at = at.Add(time.Second)
	}
	lines := strings.Split(strings.TrimSpace(said.String()), "\n")
	if len(lines) != 20 || lines[0] != "0% done, about 3 hours left." || lines[1] != "5% done, about 3 hours left." || lines[10] != "50% done, about 100 minutes left." {
		t.Errorf("said %d lines: %q", len(lines), lines)
	}
	if noted < minutes || noted > minutes*3+1 {
		t.Errorf("noted %d times in %d minutes", noted, minutes)
	}
	far.done()
	if left := readNote(t, notes, system.SnapraidProgressNote); left != nil {
		t.Errorf("the note stayed: %s", left)
	}
}

// A sync that is soon through says nothing of its progress.
func TestProgressTellerShortRun(t *testing.T) {
	at := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	var said strings.Builder
	far := &progressTeller{notes: notesDir{dir: filepath.Join(t.TempDir(), "gone"), log: &said}, run: "sync", stdout: &said, now: func() time.Time { return at }}
	for second := range 50 {
		far.tell(system.SnapraidProgress{Percent: second * 2, MinutesLeft: 1})
		at = at.Add(time.Second)
	}
	far.done()
	if said.Len() > 0 {
		t.Errorf("said %q", said.String())
	}
}

// While something else keeps the disks busy, SnapRAID comes to weeks, as it
// goes by the last minutes alone.
func TestUsualLeft(t *testing.T) {
	for _, tt := range []struct {
		name          string
		percent, left int
		took          time.Duration
		want          int
	}{
		{"as fast as before", 35, 1130, 10 * time.Hour, 1130},
		{"faster than before", 35, 600, 10 * time.Hour, 600},
		{"at half its pace", 35, 2300, 10 * time.Hour, 2300},
		{"behind a program that reads for hours", 35, 48000, 10 * time.Hour, 1114},
		{"the same just after its start", 1, 48000, 15 * time.Minute, 48000},
		{"not measured yet", 35, 0, 10 * time.Hour, 0},
		{"soon done", 99, 2, 15 * time.Minute, 2},
		{"done", 100, 0, 10 * time.Hour, 0},
	} {
		if got := usualLeft(system.SnapraidProgress{Percent: tt.percent, MinutesLeft: tt.left}, tt.took); got != tt.want {
			t.Errorf("%s: %d minutes left, want %d", tt.name, got, tt.want)
		}
	}
}

// What the pool's page shows during a standstill stays near what it showed
// before, and the journal doesn't repeat it.
func TestProgressTellerStandstill(t *testing.T) {
	notes, at := t.TempDir(), time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	var said strings.Builder
	far := &progressTeller{notes: notesDir{dir: notes, log: io.Discard}, run: "sync", stdout: &said, now: func() time.Time { return at }}
	for minute := range 360 {
		far.tell(system.SnapraidProgress{Percent: minute / 15, MinutesLeft: 1500 - minute})
		at = at.Add(time.Minute)
	}
	lines := strings.Count(said.String(), "\n")
	for range 180 {
		far.tell(system.SnapraidProgress{Percent: 23, MinutesLeft: 60000})
		at = at.Add(time.Minute)
		var p system.SnapraidProgress
		if err := json.Unmarshal(readNote(t, notes, system.SnapraidProgressNote), &p); err != nil || p.Percent != 23 || p.MinutesLeft < 1100 || p.MinutesLeft > 1900 {
			t.Fatalf("at %s the page says %+v, %v", at.Format("15:04"), p, err)
		}
	}
	if more := strings.Count(said.String(), "\n") - lines; more != 0 {
		t.Errorf("said %d more lines while it stood still:\n%s", more, said.String())
	}
}
