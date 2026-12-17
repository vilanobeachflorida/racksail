package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server runs SnapRAID as this: a sync writes the parity
// and content files, a status says whether they are there, and a scrub or
// a fix finds nothing wrong. As SnapRAID does, every run refuses to start
// while the content files list a data disk the configuration no longer
// has. A file on a data disk whose name ends in .part is one that is being
// downloaded: a sync leaves it out, as it does one that changes while it
// runs. SnapRAID's runs take their pool's lock first, which the simulator,
// running one program at a time, always finds free, and syncs, scrubs and
// fixes go through racksail parity-run.
func init() {
	sim.RegisterProgram("/usr/bin/snapraid", simulateSnapraid)
	sim.RegisterCommand("parity-run", simulateParityRun)
	sim.RegisterProgram("/usr/bin/flock", simulateFlock)
	sim.RegisterProgram("/usr/bin/find", simulateFind)
}

// moverFind is what the mover runs find with after a cache's directory:
// it removes the directories below it that are empty, as those the files
// it moved leave.
var moverFind = []string{"-xdev", "-mindepth", "1", "-type", "d", "-empty", "-delete"}

// simulateFind runs the mover's find, removing the empty directories below
// a cache's directory, deepest first, so one that held only empty ones
// goes too. The simulator runs no other find.
func simulateFind(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) != len(moverFind)+1 || !slices.Equal(cmd.Args[1:], moverFind) {
		return system.Output{}, &system.ExitError{Program: "find", ExitCode: 1, Stderr: "find: the simulator runs only the mover's removal of empty directories"}
	}
	files := m.Backend().Files
	var prune func(dir string) (bool, error)
	prune = func(dir string) (bool, error) {
		entries, err := files.ReadDir(ctx, dir)
		if err != nil {
			return false, err
		}
		empty := true
		for _, e := range entries {
			if !e.IsDir() {
				empty = false
				continue
			}
			gone, err := prune(e.Path)
			if err != nil {
				return false, err
			}
			if !gone {
				empty = false
				continue
			}
			if err := files.Remove(ctx, e.Path); err != nil {
				return false, err
			}
		}
		return empty, nil
	}
	if _, err := prune(cmd.Args[0]); err != nil {
		return system.Output{}, &system.ExitError{Program: "find", ExitCode: 1, Stderr: "find: " + err.Error()}
	}
	return system.Output{}, nil
}

// simulateFlock runs the command after the lock file, as flock does once
// it holds the lock.
func simulateFlock(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	args := cmd.Args
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		args = args[1:]
	}
	if len(args) < 2 {
		return system.Output{}, &system.ExitError{Program: "flock", ExitCode: 64, Stderr: "flock: not enough arguments"}
	}
	return m.Backend().Exec.Run(ctx, system.Command{Path: args[1], Args: args[2:]})
}

// simulateParityRun runs the sync, scrub or fix racksail parity-run was
// given: its first argument is the command itself, then --lock, the pool's
// name, two dashes and what SnapRAID is to do. As the real one, it ends a
// sync or a scrub at once, as told to stop, while the agent notes one of
// the pool's disks held for a rebuild.
func simulateParityRun(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	args := slices.DeleteFunc(slices.Clone(cmd.Args[1:]), func(a string) bool { return a == "--lock" })
	if len(args) < 3 || args[1] != "--" {
		return system.Output{}, &system.ExitError{Program: "racksail", ExitCode: 1, Stderr: "racksail: parity-run needs a pool and what to do"}
	}
	run, err := system.SnapraidRun(args[0], args[2:])
	if err != nil {
		return system.Output{}, &system.ExitError{Program: "racksail", ExitCode: 1, Stderr: "racksail: " + err.Error()}
	}
	if args[2] != "fix" {
		if raw, err := m.Backend().Files.ReadFile(ctx, system.SnapraidRebuildPath(args[0]), 4096); err == nil && len(system.ParseSnapraidRebuild(raw)) > 0 {
			return system.Output{ExitCode: system.SnapraidStopped, Stderr: []byte("Not running: one of the pool's disks is being rebuilt from parity.\n")},
				&system.ExitError{Program: "racksail", ExitCode: system.SnapraidStopped}
		}
	}
	out, err := m.Backend().Exec.Run(ctx, run)
	var said bytes.Buffer
	if log, readErr := system.ReadSnapraidLog(bytes.NewReader(out.Stderr), &said); readErr != nil {
		return out, readErr
	} else if args[2] == "fix" && log.Stopped {
		out.ExitCode, err = system.SnapraidStopped, &system.ExitError{Program: "racksail", ExitCode: system.SnapraidStopped}
	} else if log.OnlyChanges() && args[2] != "fix" {
		out.ExitCode, err = 0, nil
	}
	out.Stderr = said.Bytes()
	return out, err
}

// snapraidFiles are what a configuration names.
type snapraidFiles struct {
	parity, content, data []string
	// names are the data disks' names, in the order of data.
	names []string
}

func readSnapraidConfig(ctx context.Context, files system.Files, path string) (snapraidFiles, error) {
	raw, err := files.ReadFile(ctx, path, 1<<20)
	if err != nil {
		return snapraidFiles{}, err
	}
	var out snapraidFiles
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 2 && strings.HasSuffix(f[0], "parity"):
			out.parity = append(out.parity, f[1])
		case len(f) == 2 && f[0] == "content":
			out.content = append(out.content, f[1])
		case len(f) == 3 && f[0] == "data":
			out.data = append(out.data, strings.TrimSuffix(f[2], "/"))
			out.names = append(out.names, f[1])
		}
	}
	return out, nil
}

func simulateSnapraid(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	conf, command := "/etc/snapraid.conf", ""
	for i := 0; i < len(cmd.Args); i++ {
		switch a := cmd.Args[i]; {
		case a == "--conf" || a == "-c":
			if i+1 < len(cmd.Args) {
				conf = cmd.Args[i+1]
				i++
			}
		case a == "--log":
			i++
		case command == "" && !strings.HasPrefix(a, "-"):
			command = a
		}
	}
	files := m.Backend().Files
	cfg, err := readSnapraidConfig(ctx, files, conf)
	if err != nil {
		return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Error opening the configuration file '%s'\n", conf))}, nil
	}
	// SnapRAID reads what it knows from the first content file it finds,
	// as one a new disk is to hold, and a sync writes them all.
	synced, found := len(cfg.content) > 0, false
	for _, c := range cfg.content {
		if _, err := files.Stat(ctx, c); err != nil {
			synced = false
		} else {
			found = true
		}
	}
	var left bool
	for _, c := range cfg.content {
		raw, err := files.ReadFile(ctx, c, 1<<20)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			left = left || line == simLeftOut
			if name, ok := strings.CutPrefix(line, "disk "); ok && !slices.Contains(cfg.names, name) {
				return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Disk '%s' with uuid '%s' not present in the configuration file!\n"+
					"If you have removed it from the configuration file, please restore it\n", name, simDiskUUID(name)))}, nil
			}
		}
	}
	switch command {
	case "sync":
		var size int
		var growing []string
		for i, d := range cfg.data {
			entries, err := files.ReadDir(ctx, d)
			if err == nil {
				size = max(size, len(entries))
			}
			for _, e := range entries {
				if strings.HasSuffix(e.Path, ".part") {
					growing = append(growing, cfg.names[i]+":"+path.Base(e.Path))
				}
			}
		}
		for _, p := range cfg.parity {
			if err := files.WriteFile(ctx, p, []byte(strings.Repeat("p", 64*(size+1))), 0o600, system.Owner{}); err != nil {
				return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
			}
		}
		stamp := []byte("synced " + time.Now().UTC().Format(time.RFC3339) + "\n")
		for _, name := range cfg.names {
			stamp = append(stamp, "disk "+name+"\n"...)
		}
		if len(growing) > 0 {
			stamp = append(stamp, simLeftOut+"\n"...)
		}
		for _, c := range cfg.content {
			if err := files.WriteFile(ctx, c, stamp, 0o600, system.Owner{}); err != nil {
				return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
			}
		}
		out := "Self test...\nLoading state from content files...\nSyncing...\n"
		if len(growing) == 0 {
			return system.Output{Stdout: []byte(out + "Everything OK\n")}, nil
		}
		var log strings.Builder
		for i, f := range growing {
			fmt.Fprintf(&log, "error:%d:%s: Unexpected attribute change\n", i, f)
		}
		fmt.Fprintf(&log, "WARNING! Unexpected file errors!\nsummary:error_file:%d\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:error\n", len(growing))
		return system.Output{ExitCode: 1, Stdout: fmt.Appendf(nil, "%s%8d file errors\n", out, len(growing)), Stderr: []byte(log.String())}, nil
	case "status":
		if !synced {
			// Before the first sync SnapRAID takes the array for empty,
			// and ends well.
			return system.Output{Stdout: []byte("Self test...\nNo content file found. Assuming empty.\nSnapRAID status report:\nWARNING! Free space info will be valid after the first sync.\nThe array is empty.\n")}, nil
		}
		if left {
			return system.Output{Stdout: []byte("Loading state from content files...\nWARNING! The array is NOT fully synced.\nYou have a sync in progress at 99%.\nNo error detected.\n")}, nil
		}
		return system.Output{Stdout: []byte("Loading state from content files...\nThe oldest block was scrubbed 0 days ago, the median 0, the newest 0.\nNo sync is in progress.\n0% of the array is not scrubbed.\nNo error detected.\n")}, nil
	case "scrub", "fix", "check":
		if !found {
			return system.Output{ExitCode: 1, Stderr: []byte("No content file found. Run a sync first.\n")}, nil
		}
		return system.Output{Stdout: []byte("Loading state from content files...\nEverything OK\n")}, nil
	case "diff":
		return system.Output{Stdout: []byte("No differences\n")}, nil
	}
	return system.Output{}, errors.New("snapraid: the simulator doesn't know " + command)
}

// simLeftOut marks the content files of a sync that left out files that
// changed while it ran.
const simLeftOut = "left out"

// simDiskUUID stands in for the filesystem UUID SnapRAID records of a data
// disk.
func simDiskUUID(name string) string {
	return fmt.Sprintf("%08x-0000-4000-8000-000000000000", len(name)*2654435761%(1<<32))
}
