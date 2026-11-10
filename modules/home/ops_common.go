package home

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// maxConfigBytes bounds the configuration files the module's operations
// read back to compare.
const maxConfigBytes = 1 << 20

// fileWrite is one file an operation keeps as it should be.
type fileWrite struct {
	path  string
	data  []byte
	mode  fs.FileMode
	owner system.Owner
}

// pending reports whether a file differs from what it should be: its
// contents, its mode or who owns it.
func (w fileWrite) pending(ctx context.Context, files system.Files) (bool, error) {
	info, err := files.Stat(ctx, w.path)
	if errors.Is(err, system.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if info.Perm() != w.mode || info.Owner != ownerName(w.owner.User) || info.Group != groupName(w.owner) {
		return true, nil
	}
	have, err := files.ReadFile(ctx, w.path, maxConfigBytes)
	if err != nil {
		return false, err
	}
	return !bytes.Equal(have, w.data), nil
}

func ownerName(user string) string {
	if user == "" {
		return "root"
	}
	return user
}

func groupName(o system.Owner) string {
	switch {
	case o.Group != "":
		return o.Group
	case o.User != "":
		return o.User
	}
	return "root"
}

// write puts the file in place.
func (w fileWrite) write(ctx context.Context, files system.Files) error {
	return files.WriteFile(ctx, w.path, w.data, w.mode, w.owner)
}

// ensureDir makes a directory with its mode and owner, or gives it them,
// making the missing ones above it below root, owned by root.
func ensureDir(ctx context.Context, files system.Files, root, dir string, mode fs.FileMode, owner system.Owner) error {
	if dir == root || !strings.HasPrefix(dir, root+"/") {
		return fmt.Errorf("%s isn't below %s: %w", dir, root, system.ErrInvalid)
	}
	if err := makeParents(ctx, files, root, path.Dir(dir)); err != nil {
		return err
	}
	info, err := files.Stat(ctx, dir)
	switch {
	case errors.Is(err, system.ErrNotFound):
		return files.Mkdir(ctx, dir, mode, owner)
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s isn't a directory: %w", dir, system.ErrExists)
	case info.Perm() == mode && info.Owner == ownerName(owner.User) && info.Group == groupName(owner):
		return nil
	}
	if err := files.Chmod(ctx, dir, mode); err != nil {
		return err
	}
	return files.Chown(ctx, dir, owner)
}

// dirPending reports whether ensureDir would change anything.
func dirPending(ctx context.Context, files system.Files, dir string, mode fs.FileMode, owner system.Owner) (bool, error) {
	info, err := files.Stat(ctx, dir)
	if errors.Is(err, system.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return info.Perm() != mode || info.Owner != ownerName(owner.User) || info.Group != groupName(owner), nil
}

// makeParents makes the missing directories down to dir, below root.
func makeParents(ctx context.Context, files system.Files, root, dir string) error {
	if dir == root || !strings.HasPrefix(dir, root+"/") {
		return nil
	}
	if _, err := files.Stat(ctx, dir); err == nil {
		return nil
	} else if !errors.Is(err, system.ErrNotFound) {
		return err
	}
	if err := makeParents(ctx, files, root, path.Dir(dir)); err != nil {
		return err
	}
	if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// removeIfThere removes a file or a directory with what is in it, and
// reports whether there was one.
func removeIfThere(ctx context.Context, files system.Files, p string) (bool, error) {
	if _, err := files.Stat(ctx, p); errors.Is(err, system.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, files.RemoveAll(ctx, p)
}

// unitActive reports whether a unit is loaded and running.
func unitActive(ctx context.Context, units system.Units, name string) (bool, system.UnitState, error) {
	st, err := units.Status(ctx, name)
	if err != nil {
		return false, st, err
	}
	return st.LoadState != "not-found" && st.Active(), st, nil
}

// keepRunning makes a unit enabled and started, restarting it when what it
// reads changed, and returns what that did.
func keepRunning(ctx context.Context, env *agent.Env, name string, changed bool) ([]system.Effect, error) {
	units := env.System.Units
	active, st, err := unitActive(ctx, units, name)
	if err != nil {
		return nil, err
	}
	var effects []system.Effect
	if st.UnitFileState != "enabled" {
		effects = append(effects, system.Effect{Type: system.EffectService, Action: "enable", Target: name})
	}
	switch {
	case !active:
		effects = append(effects, system.Effect{Type: system.EffectService, Action: "start", Target: name})
	case changed:
		effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: name})
	}
	if env.Check || len(effects) == 0 {
		return effects, nil
	}
	if st.UnitFileState != "enabled" {
		if err := units.Enable(ctx, name); err != nil {
			return nil, err
		}
	}
	switch {
	case !active:
		err = units.Start(ctx, name)
	case changed:
		err = units.Restart(ctx, name)
	}
	return effects, err
}

// keepStopped makes a unit stopped and disabled, and returns what that did.
func keepStopped(ctx context.Context, env *agent.Env, name string) ([]system.Effect, error) {
	units := env.System.Units
	active, st, err := unitActive(ctx, units, name)
	if err != nil {
		return nil, err
	}
	if st.LoadState == "not-found" {
		return nil, nil
	}
	var effects []system.Effect
	if active {
		effects = append(effects, system.Effect{Type: system.EffectService, Action: "stop", Target: name, MemoryBytes: -st.MemoryBytes})
	}
	if st.UnitFileState == "enabled" {
		effects = append(effects, system.Effect{Type: system.EffectService, Action: "disable", Target: name})
	}
	if env.Check || len(effects) == 0 {
		return effects, nil
	}
	if active {
		if err := units.Stop(ctx, name); err != nil {
			return nil, err
		}
	}
	if st.UnitFileState == "enabled" {
		if err := units.Disable(ctx, name); err != nil {
			return nil, err
		}
	}
	return effects, nil
}

// result turns what an operation did into its result.
func result(effects []system.Effect) agent.Result {
	if len(effects) == 0 {
		return agent.Unchanged()
	}
	return agent.Changed(effects...)
}

// exitMessage is what a program said when it failed.
func exitMessage(err error) string {
	var exit *system.ExitError
	if errors.As(err, &exit) {
		if msg := strings.TrimSpace(exit.Stderr); msg != "" {
			if len(msg) > 300 {
				msg = msg[:300]
			}
			return msg
		}
	}
	return err.Error()
}
