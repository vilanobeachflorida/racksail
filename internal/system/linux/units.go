package linux

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Systemd is the part of systemd's D-Bus API the units adapter needs.
type Systemd interface {
	DaemonReload(ctx context.Context) error
	// Start, Stop, Restart and Reload queue a job and wait for its result.
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
	Restart(ctx context.Context, name string) error
	Reload(ctx context.Context, name string) error
	Enable(ctx context.Context, names []string) error
	Disable(ctx context.Context, names []string) error
	// Properties returns the unit's properties, merged with the type-specific
	// ones (for example Service) when the unit is loaded.
	Properties(ctx context.Context, name string) (map[string]any, error)
	// List returns the names of loaded units and installed unit files that
	// match any of the patterns.
	List(ctx context.Context, patterns []string) ([]string, error)
	Kill(ctx context.Context, name string, signal int32) error
	ResetFailed(ctx context.Context, name string) error
	// Freeze and Thaw use the cgroup freezer, which needs cgroup v2, as
	// Debian 13 has.
	Freeze(ctx context.Context, name string) error
	Thaw(ctx context.Context, name string) error
}

// Linux signal numbers, which differ from other systems for USR1 and USR2.
var signalNumbers = map[system.Signal]int32{
	system.SIGHUP: 1, system.SIGINT: 2, system.SIGKILL: 9, system.SIGUSR1: 10, system.SIGUSR2: 12, system.SIGTERM: 15,
}

type units struct {
	h       *host
	systemd Systemd
}

func checkUnit(name string) error {
	if !system.ValidUnitName(name) {
		return fmt.Errorf("unit name %q: %w", name, system.ErrInvalid)
	}
	return nil
}

func (u *units) fs() *files { return &files{u.h} }

func (u *units) WriteUnit(ctx context.Context, name string, content []byte) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	return u.fs().WriteFile(ctx, path.Join(system.UnitDir, name), content, 0o644, system.Owner{})
}

func (u *units) ReadUnit(ctx context.Context, name string) ([]byte, error) {
	if err := checkUnit(name); err != nil {
		return nil, err
	}
	return u.fs().ReadFile(ctx, path.Join(system.UnitDir, name), 1<<20)
}

// RemoveUnit removes the unit file with its drop-ins, the ones set-property
// wrote included, so a unit of the same name made later doesn't inherit
// the limits of this one.
func (u *units) RemoveUnit(ctx context.Context, name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	if err := u.fs().Remove(ctx, path.Join(system.UnitDir, name)); err != nil {
		return err
	}
	for _, dir := range []string{system.UnitDir, system.ControlDir, system.RuntimeControlDir} {
		err := u.fs().RemoveAll(ctx, path.Join(dir, name+".d"))
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
	}
	return nil
}

var dropInPattern = lazyregexp.New(`^[A-Za-z0-9_.-]{1,64}$`)

func (u *units) WriteDropIn(ctx context.Context, unit, name string, content []byte) error {
	if err := checkUnit(unit); err != nil {
		return err
	}
	if !dropInPattern.MatchString(name) {
		return fmt.Errorf("drop-in name %q: %w", name, system.ErrInvalid)
	}
	dir := path.Join(system.UnitDir, unit+".d")
	if err := u.fs().Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return u.fs().WriteFile(ctx, path.Join(dir, name+".conf"), content, 0o644, system.Owner{})
}

func (u *units) RemoveDropIn(ctx context.Context, unit, name string) error {
	if err := checkUnit(unit); err != nil {
		return err
	}
	if !dropInPattern.MatchString(name) {
		return fmt.Errorf("drop-in name %q: %w", name, system.ErrInvalid)
	}
	dir := path.Join(system.UnitDir, unit+".d")
	if err := u.fs().Remove(ctx, path.Join(dir, name+".conf")); err != nil {
		return err
	}
	// A directory that holds others stays, which is no error.
	_ = u.fs().Remove(ctx, dir)
	return nil
}

func (u *units) DaemonReload(ctx context.Context) error { return u.systemd.DaemonReload(ctx) }

func (u *units) Start(ctx context.Context, name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	return u.systemd.Start(ctx, name)
}

func (u *units) Stop(ctx context.Context, name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	return u.systemd.Stop(ctx, name)
}

func (u *units) Restart(ctx context.Context, name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	return u.systemd.Restart(ctx, name)
}

func (u *units) Reload(ctx context.Context, name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	return u.systemd.Reload(ctx, name)
}

func (u *units) Enable(ctx context.Context, names ...string) error {
	for _, n := range names {
		if err := checkUnit(n); err != nil {
			return err
		}
	}
	return u.systemd.Enable(ctx, names)
}

func (u *units) Disable(ctx context.Context, names ...string) error {
	for _, n := range names {
		if err := checkUnit(n); err != nil {
			return err
		}
	}
	return u.systemd.Disable(ctx, names)
}

func (u *units) Status(ctx context.Context, name string) (system.UnitState, error) {
	if err := checkUnit(name); err != nil {
		return system.UnitState{}, err
	}
	props, err := u.systemd.Properties(ctx, name)
	if err != nil {
		return system.UnitState{}, fmt.Errorf("status of %s: %w", name, err)
	}
	return unitStateFromProperties(name, props), nil
}

func (u *units) List(ctx context.Context, patterns ...string) ([]system.UnitState, error) {
	names, err := u.systemd.List(ctx, patterns)
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	out := make([]system.UnitState, 0, len(names))
	for _, n := range names {
		st, err := u.Status(ctx, n)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func (u *units) Kill(ctx context.Context, name string, signal system.Signal) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	n, ok := signalNumbers[signal]
	if !ok {
		return fmt.Errorf("signal %q: %w", signal, system.ErrInvalid)
	}
	return u.systemd.Kill(ctx, name, n)
}

func (u *units) ResetFailed(ctx context.Context, name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	return u.systemd.ResetFailed(ctx, name)
}

func (u *units) Freeze(ctx context.Context, name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	if err := u.systemd.Freeze(ctx, name); err != nil {
		return fmt.Errorf("freezing %s: %w", name, err)
	}
	return nil
}

func (u *units) Thaw(ctx context.Context, name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	if err := u.systemd.Thaw(ctx, name); err != nil {
		return fmt.Errorf("thawing %s: %w", name, err)
	}
	return nil
}

// unitStateFromProperties converts D-Bus properties to a UnitState.
func unitStateFromProperties(name string, p map[string]any) system.UnitState {
	st := system.UnitState{
		Name:          name,
		Description:   str(p["Description"]),
		LoadState:     str(p["LoadState"]),
		ActiveState:   str(p["ActiveState"]),
		SubState:      str(p["SubState"]),
		UnitFileState: str(p["UnitFileState"]),
		MainPID:       int(num(p["MainPID"])),
		Restarts:      int(num(p["NRestarts"])),
		Slice:         str(p["Slice"]),
	}
	if st.ActiveState == "active" || st.ActiveState == "reloading" {
		st.FreezerState = str(p["FreezerState"])
	}
	if mem := num(p["MemoryCurrent"]); mem > 0 && mem < 1<<62 {
		st.MemoryBytes = int64(mem)
	}
	if cpu := num(p["CPUUsageNSec"]); cpu > 0 && cpu < 1<<62 {
		st.CPUTime = time.Duration(cpu)
	}
	if tasks := num(p["TasksCurrent"]); tasks > 0 && tasks < 1<<62 {
		st.Tasks = int(tasks)
	}
	if usec := num(p["ActiveEnterTimestamp"]); usec > 0 && st.ActiveState == "active" {
		st.ActiveSince = time.UnixMicro(int64(usec)).UTC()
	}
	if usec := num(p["ExecMainExitTimestamp"]); usec > 0 && usec < 1<<62 {
		st.FinishedAt = time.UnixMicro(int64(usec)).UTC()
		st.ExitStatus = int(num(p["ExecMainStatus"]))
	}
	return st
}

func str(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// num reads the unsigned integer types D-Bus uses. Unset values are the
// maximum of their type, which callers filter out.
func num(v any) uint64 {
	switch n := v.(type) {
	case uint64:
		return n
	case uint32:
		return uint64(n)
	case int64:
		if n > 0 {
			return uint64(n)
		}
	case int32:
		if n > 0 {
			return uint64(n)
		}
	case int:
		if n > 0 {
			return uint64(n)
		}
	}
	return 0
}
