package cluster

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// On a simulated server Litestream restores a database from a replica
// directory by writing what the replica's newest file holds, and finds
// nothing to restore in an empty or missing replica, as Litestream does.
// Its service runs as any simulated service does.

func init() {
	sim.RegisterProgram(LitestreamBinary(), simLitestream)
}

func simLitestream(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	fail := func(msg string) (system.Output, error) {
		return system.Output{Stderr: []byte(msg + "\n"), ExitCode: 1}, nil
	}
	args := cmd.Args
	if len(args) != 4 || args[0] != "restore" || args[1] != "-o" || !strings.HasPrefix(args[3], "file://") {
		return fail("usage: litestream restore -o PATH file://REPLICA")
	}
	out, replica := args[2], strings.TrimPrefix(args[3], "file://")
	files := m.Backend().Files
	if _, err := files.Stat(ctx, out); err == nil {
		return fail("output file already exists: " + out)
	}
	var newest string
	var walk func(dir string) error
	walk = func(dir string) error {
		list, err := files.ReadDir(ctx, dir)
		if err != nil {
			return err
		}
		for _, e := range list {
			p := path.Join(dir, path.Base(e.Path))
			if e.IsDir() {
				if err := walk(p); err != nil {
					return err
				}
			} else if e.Mode.IsRegular() && (newest == "" || p > newest) {
				newest = p
			}
		}
		return nil
	}
	if err := walk(replica); err != nil && !errors.Is(err, system.ErrNotFound) {
		return system.Output{}, err
	}
	if newest == "" {
		return fail("no matching backups found")
	}
	data, err := files.ReadFile(ctx, newest, 0)
	if err != nil {
		return system.Output{}, err
	}
	if err := files.WriteFile(ctx, out, slices.Clone(data), 0o600, system.Owner{}); err != nil {
		return system.Output{}, err
	}
	return system.Output{}, nil
}
