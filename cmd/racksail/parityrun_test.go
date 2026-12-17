package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A run that only met files that changed ends well; any other that SnapRAID
// ends with an error fails as it did.
func TestRunSnapraid(t *testing.T) {
	changed := "error:1032:disk3:downloads/film.part: Unexpected attribute change\nsummary:error_file:1\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:error\n"
	for name, c := range map[string]struct {
		log  string
		exit string
		code int
		says string
	}{
		"nothing wrong":                         {"summary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n", "0", 0, ""},
		"a file that changed":                   {changed, "1", 0, "Changed while SnapRAID ran: downloads/film.part on disk3\nNothing else went wrong."},
		"damaged data":                          {"error:4:disk1:a.mkv: Data error at position 4, diff bits 61/128\nsummary:error_file:0\nsummary:error_io:0\nsummary:error_data:1\n", "1", 1, "error:4:disk1:a.mkv: Data error"},
		"stopped part way":                      {"error:4:disk1:a.mkv: Unexpected attribute change\n", "1", 1, "Changed while SnapRAID ran: a.mkv on disk1\n"},
		"can't start":                           {"Error opening the configuration file\n", "3", 3, "Error opening the configuration file\n"},
		"killed":                                {changed, "kill", 1, ""},
		"told to stop":                          {"Stopping for interruption at block 6897\nsigint:6897: SIGINT received\nsummary:error_file:0\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:ok\n", "0", 75, "Stopping for interruption at block 6897\n"},
		"told to stop, and a file that changed": {"sigint:6897: SIGINT received\n" + changed, "1", 75, "Changed while SnapRAID ran: downloads/film.part on disk3\nNothing else went wrong."},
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
			run, err := system.SnapraidRun("media", []string{"sync"})
			if err != nil {
				t.Fatal(err)
			}
			run.Path = program
			var stdout, stderr bytes.Buffer
			err = runSnapraid(run, &stdout, &stderr)
			var exit exitError
			if code := 0; errors.As(err, &exit) {
				code = exit.code
				if code != c.code {
					t.Errorf("ended with %d, want %d", code, c.code)
				}
			} else if err != nil || c.code != 0 {
				t.Errorf("ended with %v, want %d", err, c.code)
			}
			if got := stdout.String(); got != "--conf /etc/snapraid/racksail-media.conf --log >&2 sync\n" {
				t.Errorf("ran snapraid %s", got)
			}
			if !strings.HasPrefix(stderr.String(), c.says) {
				t.Errorf("said:\n%s\nwant it to begin with:\n%s", stderr.String(), c.says)
			}
		})
	}
}
