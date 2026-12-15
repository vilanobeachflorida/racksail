package sim

import (
	"context"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The storage tools that services run on their own, such as a pool's
// scheduled scrub or a balance started in the background, do on the
// simulated server what the adapters do when the agent asks.
func init() {
	RegisterProgram("/usr/bin/btrfs", btrfsProgram)
	RegisterProgram("/usr/sbin/zpool", zpoolProgram)
	RegisterProgram("/usr/sbin/mdadm", mdadmProgram)
	RegisterProgram("/usr/bin/udevadm", udevadmProgram)
}

// udevadmProgram reloads udev's rules and has it look at devices again,
// which the simulator does each time a device is mounted: what the rules
// say then is what holds.
func udevadmProgram(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) == 0 {
		return exitWith(1, "udevadm: missing command")
	}
	switch cmd.Args[0] {
	case "control", "trigger", "settle":
		return system.Output{}, nil
	}
	return exitWith(1, "udevadm: the simulator doesn't know %s", strings.Join(cmd.Args, " "))
}

// operands returns the arguments after a "--", or those that aren't
// options.
func operands(args []string) []string {
	for i, a := range args {
		if a == "--" {
			return args[i+1:]
		}
	}
	var out []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return out
}

func failed(err error) (system.Output, error) {
	return system.Output{ExitCode: 1, Stderr: []byte("ERROR: " + err.Error() + "\n")}, nil
}

func btrfsProgram(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	b := m.Backend().Btrfs
	args := cmd.Args
	switch {
	case len(args) >= 2 && args[0] == "scrub" && args[1] == "start":
		ops := operands(args[2:])
		if len(ops) != 1 {
			return exitWith(1, "btrfs scrub start takes one path")
		}
		if err := b.ScrubStart(ctx, ops[0]); err != nil {
			return failed(err)
		}
		return system.Output{Stdout: []byte("scrub done for " + ops[0] + "\n")}, nil
	case len(args) >= 2 && args[0] == "balance" && args[1] == "start":
		var p system.BtrfsProfiles
		for _, a := range args[2:] {
			// What follows the profile filters which chunks convert, such as
			// soft for those that don't have it yet.
			if v, ok := strings.CutPrefix(a, "-dconvert="); ok {
				p.Data, _, _ = strings.Cut(v, ",")
			}
			if v, ok := strings.CutPrefix(a, "-mconvert="); ok {
				p.Metadata, _, _ = strings.Cut(v, ",")
			}
		}
		ops := operands(args[2:])
		if len(ops) != 1 {
			return exitWith(1, "btrfs balance start takes one path")
		}
		if err := b.Balance(ctx, ops[0], p); err != nil {
			return failed(err)
		}
		return system.Output{Stdout: []byte("Done, had to relocate the filesystem's chunks\n")}, nil
	case len(args) >= 2 && args[0] == "device" && args[1] == "remove":
		ops := operands(args[2:])
		if len(ops) != 2 {
			return exitWith(1, "btrfs device remove takes a device and a path")
		}
		if err := b.RemoveDevice(ctx, ops[1], ops[0]); err != nil {
			return failed(err)
		}
		return system.Output{}, nil
	}
	return exitWith(1, "btrfs: the simulator doesn't know %s", strings.Join(args, " "))
}

func zpoolProgram(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) >= 1 && cmd.Args[0] == "scrub" {
		ops := operands(cmd.Args[1:])
		if len(ops) != 1 {
			return exitWith(1, "zpool scrub takes one pool")
		}
		if err := m.Backend().ZFS.Scrub(ctx, ops[0]); err != nil {
			return failed(err)
		}
		return system.Output{}, nil
	}
	return exitWith(1, "zpool: the simulator doesn't know %s", strings.Join(cmd.Args, " "))
}

func mdadmProgram(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	if slices.Contains(cmd.Args, "--") {
		return exitWith(2, "mdadm: No devices given.")
	}
	action := ""
	for _, a := range cmd.Args {
		if v, ok := strings.CutPrefix(a, "--action="); ok {
			action = v
		}
	}
	ops := operands(cmd.Args)
	if action == "" || len(ops) != 1 {
		return exitWith(1, "mdadm: the simulator doesn't know %s", strings.Join(cmd.Args, " "))
	}
	if err := m.Backend().RAID.Action(ctx, strings.TrimPrefix(ops[0], "/dev/md/"), action); err != nil {
		return failed(err)
	}
	return system.Output{}, nil
}
