package storage

import (
	"context"
	"errors"
	"fmt"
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
// has. SnapRAID's runs take their pool's lock with flock first, which the
// simulator, running one program at a time, always finds free.
func init() {
	sim.RegisterProgram("/usr/bin/snapraid", simulateSnapraid)
	sim.RegisterProgram("/usr/bin/flock", simulateFlock)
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
		case command == "" && !strings.HasPrefix(a, "-"):
			command = a
		}
	}
	files := m.Backend().Files
	cfg, err := readSnapraidConfig(ctx, files, conf)
	if err != nil {
		return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Error opening the configuration file '%s'\n", conf))}, nil
	}
	synced := len(cfg.content) > 0
	for _, c := range cfg.content {
		if _, err := files.Stat(ctx, c); err != nil {
			synced = false
		}
	}
	for _, c := range cfg.content {
		raw, err := files.ReadFile(ctx, c, 1<<20)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if name, ok := strings.CutPrefix(line, "disk "); ok && !slices.Contains(cfg.names, name) {
				return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Disk '%s' with uuid '%s' not present in the configuration file!\n"+
					"If you have removed it from the configuration file, please restore it\n", name, simDiskUUID(name)))}, nil
			}
		}
	}
	switch command {
	case "sync":
		var size int
		for _, d := range cfg.data {
			entries, err := files.ReadDir(ctx, d)
			if err == nil {
				size = max(size, len(entries))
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
		for _, c := range cfg.content {
			if err := files.WriteFile(ctx, c, stamp, 0o600, system.Owner{}); err != nil {
				return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
			}
		}
		return system.Output{Stdout: []byte("Self test...\nLoading state from content files...\nSyncing...\nEverything OK\n")}, nil
	case "status":
		if !synced {
			return system.Output{ExitCode: 1, Stdout: []byte("No content file found. Assuming empty.\nWARNING! The array is NOT fully synced.\n")}, nil
		}
		return system.Output{Stdout: []byte("Loading state from content files...\nThe oldest block was scrubbed 0 days ago, the median 0, the newest 0.\nNo sync is in progress.\n0% of the array is not scrubbed.\nNo error detected.\n")}, nil
	case "scrub", "fix", "check":
		if !synced {
			return system.Output{ExitCode: 1, Stderr: []byte("No content file found. Run a sync first.\n")}, nil
		}
		return system.Output{Stdout: []byte("Loading state from content files...\nEverything OK\n")}, nil
	case "diff":
		return system.Output{Stdout: []byte("No differences\n")}, nil
	}
	return system.Output{}, errors.New("snapraid: the simulator doesn't know " + command)
}

// simDiskUUID stands in for the filesystem UUID SnapRAID records of a data
// disk.
func simDiskUUID(name string) string {
	return fmt.Sprintf("%08x-0000-4000-8000-000000000000", len(name)*2654435761%(1<<32))
}
