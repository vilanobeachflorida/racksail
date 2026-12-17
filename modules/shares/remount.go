package shares

import (
	"bytes"
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A file server keeps the directory of a share open for every client that
// is connected to it, so it stops while what the share is on is mounted
// another way. Clients connect again by themselves.

func init() { agent.OnRemount("shares", holdOn) }

// servers are the file servers: the units to stop, the one that starts them
// again and the files that say which directories they serve.
var servers = []struct {
	stop  []string
	start string
	confs func(ctx context.Context, files system.Files) ([]string, error)
}{
	{[]string{smbdUnit}, smbdUnit, func(context.Context, system.Files) ([]string, error) { return []string{sambaConfFile}, nil }},
	{[]string{nfsUnit}, nfsUnit, exportFiles},
	{webdavUnits, webdavUnits[0], func(context.Context, system.Files) ([]string, error) { return []string{webdavConf}, nil }},
}

// exportFiles lists the files with the NFS server's exports.
func exportFiles(ctx context.Context, files system.Files) ([]string, error) {
	entries, err := files.ReadDir(ctx, exportsDir)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, path.Join(exportsDir, path.Base(entry.Path)))
	}
	return out, nil
}

// holdOn finds the file servers that serve something at or below the mount
// points.
func holdOn(ctx context.Context, env *agent.Env, mounts []string) (*agent.Hold, error) {
	hold := &agent.Hold{}
	var starts []string
	for _, s := range servers {
		confs, err := s.confs(ctx, env.System.Files)
		if err != nil {
			return nil, err
		}
		serves := false
		for _, conf := range confs {
			raw, err := env.System.Files.ReadFile(ctx, conf, maxConfig)
			if err != nil && !errors.Is(err, system.ErrNotFound) {
				return nil, err
			}
			serves = serves || slices.ContainsFunc(mounts, func(dir string) bool { return namesDir(raw, dir) })
		}
		if !serves {
			continue
		}
		if on, err := unitActive(ctx, env, s.start); err != nil {
			return nil, err
		} else if !on {
			continue
		}
		starts, hold.Units = append(starts, s.start), append(hold.Units, s.stop...)
		hold.Effects = append(hold.Effects, system.Effect{Type: system.EffectService, Action: "restart", Target: s.start})
	}
	if len(starts) == 0 {
		return nil, nil
	}
	hold.LetGo = func(ctx context.Context) error {
		for _, u := range hold.Units {
			if on, err := unitActive(ctx, env, u); err != nil {
				return err
			} else if !on {
				continue
			}
			if err := env.System.Units.Stop(ctx, u); err != nil {
				return err
			}
		}
		return nil
	}
	hold.Again = func(ctx context.Context) error {
		var errs []error
		for _, u := range starts {
			errs = append(errs, env.System.Units.Start(ctx, u))
		}
		return errors.Join(errs...)
	}
	return hold, nil
}

// namesDir reports whether a configuration names a directory or something
// below it.
func namesDir(conf []byte, dir string) bool {
	for {
		_, after, ok := bytes.Cut(conf, []byte(dir))
		if !ok || len(after) == 0 {
			return ok
		}
		if strings.ContainsRune("/\"' \t\r\n", rune(after[0])) {
			return true
		}
		conf = after
	}
}
