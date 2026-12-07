package containers

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Apps' data is theirs: other users of the server, such as accounts' SSH
// users and sites' processes, mustn't read what apps write, nor the
// secrets stacks are given as files. The server's apps keep their data
// below a directory only root may enter, which the engines, running as
// root, mount from all the same; an app's or a stack's own data directory
// is for its owner alone. Inside it, the directories volumes mount are made
// once and then left to the containers, which give them the owners and
// modes they run with, as a database does its data directory.

// Modes of what Racksail makes for apps' data.
const (
	appsRootMode = 0o700
	dataDirMode  = 0o700
	volumeMode   = 0o755
)

// maxDataDirs bounds the directories one step makes.
const maxDataDirs = 256

// appsRoot is the directory the server's app data directories are made
// in, when an owner's is: the engine's app data location, or the default
// one on the system disk.
func appsRoot(settings EngineSpec, dataDir string) (string, bool) {
	for _, root := range []string{settings.DataPath, serverAppsDir} {
		if root != "" && path.Dir(dataDir) == root {
			return root, true
		}
	}
	return "", false
}

// dataDirSteps make an owner's data directory and the directories of its
// volumes that are missing; the server's app data location is kept for
// root alone first, by a step of its own, which the step that makes the
// data directories then leaves it to.
func dataDirSteps(e system.EngineRef, settings EngineSpec, dataDir string, dirs []string) []agent.Step {
	var steps []agent.Step
	in := DataDirsInput{Engine: e, DataDir: dataDir}
	if root, ok := appsRoot(settings, dataDir); ok && !e.Rootless() {
		steps = append(steps, agent.EnsureDir.Titled("Keep "+root+" for root alone", agent.EnsureDirInput{Path: root, Mode: appsRootMode, Parents: true}))
		in.Root = root
	}
	var below []string
	for _, d := range dirs {
		if d != dataDir {
			below = append(below, d)
		}
	}
	slices.Sort(below)
	in.Dirs = slices.Compact(below)
	return append(steps, MakeDataDirs.Titled("Make the data directories of "+path.Base(dataDir), in))
}

// DataDirsInput makes the directories an app or a stack keeps its data in.
type DataDirsInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine whose containers mount them"`
	// DataDir is the owner's data directory; Dirs are below it.
	DataDir string   `json:"dataDir" doc:"The app's or the stack's data directory"`
	Dirs    []string `json:"dirs,omitempty" doc:"The directories below it its volumes are kept in"`
	// Root is the directory the data directory is in when a step before
	// this one makes it, as the server's app data location is kept for
	// root alone: a check leaves it, and what is above it, to that step.
	Root string `json:"root,omitempty" doc:"The directory the data directory is in, when a step before makes it: a check doesn't say it makes it, or what is above it"`
}

// Validate implements agent.Input.
func (in DataDirsInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if _, err := dataBase(in.Engine, in.DataDir); err != nil {
		return err
	}
	if in.Root != "" && (!path.IsAbs(in.Root) || path.Clean(in.Root) != in.Root || !under(in.DataDir, in.Root)) {
		return fmt.Errorf("%s isn't a directory %s is in", in.Root, in.DataDir)
	}
	if len(in.Dirs) > maxDataDirs {
		return fmt.Errorf("at most %d directories at once", maxDataDirs)
	}
	for _, d := range in.Dirs {
		if !path.IsAbs(d) || path.Clean(d) != d || !under(d, in.DataDir) {
			return fmt.Errorf("%s isn't a directory in %s", d, in.DataDir)
		}
	}
	return nil
}

// dataBase is where making an owner's data directory starts, which is
// there already: the account's directory for an account's engine, and for
// the server's, the part of the server its apps keep data in, out of every
// account's directory.
func dataBase(e system.EngineRef, dataDir string) (string, error) {
	if !path.IsAbs(dataDir) || path.Clean(dataDir) != dataDir {
		return "", fmt.Errorf("%s isn't a clean absolute path", dataDir)
	}
	if e.Rootless() {
		home := system.AccountDir(e.User)
		if !under(dataDir, home) {
			return "", fmt.Errorf("an account's apps keep their data in its own directory, not %s", dataDir)
		}
		return home, nil
	}
	switch {
	case dataDir == system.AccountsDir || under(dataDir, system.AccountsDir):
		return "", fmt.Errorf("the server's apps keep no data in an account's directory, as %s is", dataDir)
	case under(dataDir, system.RunDir) || reservedAgentPath(dataDir):
		return "", fmt.Errorf("%s holds Racksail's own sockets and state", dataDir)
	case under(dataDir, "/srv/racksail"):
		return "/srv/racksail", nil
	case under(dataDir, system.DataDisksDir):
		return system.DataDisksDir, nil
	}
	return "", fmt.Errorf("the server's apps keep their data below /srv/racksail or on a data disk, not %s", dataDir)
}

// MakeDataDirs makes the data directory of an app or a stack, and the
// directories its volumes mount, where they're missing.
var MakeDataDirs = agent.Register(agent.Def[DataDirsInput, agent.Result]{
	Name:    "containers.MakeDataDirs",
	Summary: "Make an app's data directories",
	Description: "Makes the data directory of an app or a stack, for its owner alone, and the directories its volumes mount below it, " +
		"owned by root for the server's apps and by the account's user for an account's. " +
		"Directories that are there are left as they are, since containers give theirs the owners and modes they run with. " +
		"No symbolic link is followed on the way.",
	Effects: func(in DataDirsInput) []system.Effect {
		out := []system.Effect{{Type: system.EffectFile, Action: "mkdir", Target: in.DataDir}}
		for _, d := range in.Dirs {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "mkdir", Target: d})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in DataDirsInput) (agent.Result, error) {
		base, err := dataBase(in.Engine, in.DataDir)
		if err != nil {
			return agent.Result{}, err
		}
		owner := system.Owner{}
		if in.Engine.Rootless() {
			owner = system.Owner{User: in.Engine.User, Group: in.Engine.User}
		}
		files := env.System.Files.Beneath(base)
		var effects []system.Effect
		made := map[string]bool{}
		// ensure makes a directory and those above it, up to the base,
		// where they're missing; the directory gets mode, those above it
		// what volumes' do.
		ensure := func(dir string, mode fs.FileMode) error {
			var levels []string
			for d := dir; d != base && under(d, base); d = path.Dir(d) {
				levels = append([]string{d}, levels...)
			}
			for _, d := range levels {
				if made[d] {
					continue
				}
				// The step before makes the root and what is above it, which
				// a check, made without it, would say this one makes too.
				if env.Check && in.Root != "" && !under(d, in.Root) {
					made[d] = true
					continue
				}
				m := fs.FileMode(volumeMode)
				switch {
				case d == dir:
					m = mode
				case d == in.DataDir:
					m = dataDirMode
				}
				info, err := files.Stat(ctx, d)
				switch {
				case err == nil && info.IsSymlink():
					return fmt.Errorf("%s is a symbolic link, which isn't followed here: %w", d, system.ErrInvalid)
				case err == nil && !info.IsDir():
					return fmt.Errorf("%s exists and isn't a directory: %w", d, system.ErrExists)
				case err == nil:
					made[d] = true
					continue
				case !errors.Is(err, system.ErrNotFound):
					return err
				}
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "mkdir", Target: d})
				made[d] = true
				if env.Check {
					continue
				}
				if err := files.Mkdir(ctx, d, m, owner); err != nil && !errors.Is(err, system.ErrExists) {
					return err
				}
			}
			return nil
		}
		if err := ensure(in.DataDir, dataDirMode); err != nil {
			return agent.Result{}, err
		}
		for _, d := range in.Dirs {
			if err := ensure(d, volumeMode); err != nil {
				return agent.Result{}, err
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})
