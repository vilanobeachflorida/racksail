package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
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
			run, err := system.SnapraidRun("media", args)
			if err != nil {
				t.Fatal(err)
			}
			run.Path = program
			var stdout, stderr bytes.Buffer
			err = runSnapraid(run, c.fix, &stdout, &stderr)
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
