package system

import (
	"context"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Where systemd keeps the drop-ins `systemctl set-property` writes, one per
// property, which removing a unit clears with its own drop-ins, so a unit
// made later under its name doesn't inherit what an earlier one was set.
const (
	ControlDir = "/etc/systemd/system.control"
	// RuntimeControlDir holds those of `set-property --runtime`, which a
	// reboot empties.
	RuntimeControlDir = "/run/systemd/system.control"
)

// Units manages systemd units: services, slices, sockets, timers, mounts and
// paths. Unit files live in /etc/systemd/system.
type Units interface {
	// WriteUnit writes a unit file. Call DaemonReload before using it.
	WriteUnit(ctx context.Context, name string, content []byte) error
	ReadUnit(ctx context.Context, name string) ([]byte, error)
	RemoveUnit(ctx context.Context, name string) error
	// WriteDropIn writes /etc/systemd/system/<unit>.d/<name>.conf, which
	// adjusts a unit Racksail doesn't own, such as a distribution service.
	WriteDropIn(ctx context.Context, unit, name string, content []byte) error
	// RemoveDropIn removes it, and the unit's directory of drop-ins with
	// the last one.
	RemoveDropIn(ctx context.Context, unit, name string) error
	DaemonReload(ctx context.Context) error
	// Start, Stop, Restart and Reload wait until systemd has finished the job
	// and fail if it didn't succeed.
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
	Restart(ctx context.Context, name string) error
	Reload(ctx context.Context, name string) error
	Enable(ctx context.Context, names ...string) error
	Disable(ctx context.Context, names ...string) error
	Status(ctx context.Context, name string) (UnitState, error)
	// List returns units whose names match any of the glob patterns, such as
	// "racksail-*".
	List(ctx context.Context, patterns ...string) ([]UnitState, error)
	Kill(ctx context.Context, name string, signal Signal) error
	ResetFailed(ctx context.Context, name string) error
	// Freeze suspends every process of an active unit and of the units
	// below it, as systemctl freeze does with the cgroup freezer, without
	// stopping anything; Thaw lets them run again. A frozen slice keeps
	// what starts in it frozen too.
	Freeze(ctx context.Context, name string) error
	Thaw(ctx context.Context, name string) error
}

// UnitState is the state of a unit as systemd reports it.
type UnitState struct {
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	LoadState     string `json:"loadState" doc:"loaded, not-found, masked or error"`
	ActiveState   string `json:"activeState" doc:"active, inactive, failed, activating, deactivating or reloading"`
	SubState      string `json:"subState"`
	UnitFileState string `json:"unitFileState,omitempty" doc:"enabled, disabled, static, masked or empty"`
	MainPID       int    `json:"mainPid,omitempty"`
	MemoryBytes   int64  `json:"memoryBytes,omitempty"`
	// CPUTime is the CPU time used since the unit started.
	CPUTime     time.Duration `json:"cpuTime,omitempty"`
	Tasks       int           `json:"tasks,omitempty"`
	Restarts    int           `json:"restarts,omitempty"`
	ActiveSince time.Time     `json:"activeSince,omitzero"`
	// FinishedAt is when the unit's main process last ended, the zero time
	// while one runs and when none has ended since the server started.
	FinishedAt time.Time `json:"finishedAt,omitzero" doc:"When the unit's main process last ended, since the server started"`
	// ExitStatus is what that process ended with, which can be other than
	// zero for a unit that didn't fail.
	ExitStatus int `json:"exitStatus,omitempty" doc:"The exit status the unit's main process last ended with"`
	// FreezerState is running, freezing, frozen or thawing for a unit
	// that runs, and empty otherwise.
	FreezerState string `json:"freezerState,omitempty" doc:"running, freezing, frozen or thawing; empty for a unit that doesn't run"`
	// Slice is the slice a service, socket or scope runs in, such as an
	// account's racksail-accounts-<slug>.slice; empty for other units.
	Slice string `json:"slice,omitempty" doc:"The slice the unit runs in, for services, sockets and scopes"`
}

// InSlice reports whether the unit runs in slice or in a slice below it,
// which systemd names by extending the parent's name with a dash.
func (s UnitState) InSlice(slice string) bool {
	if s.Slice == "" || !strings.HasSuffix(slice, ".slice") {
		return false
	}
	return s.Slice == slice || strings.HasPrefix(s.Slice, strings.TrimSuffix(slice, ".slice")+"-")
}

// Active reports whether the unit is running.
func (s UnitState) Active() bool { return s.ActiveState == "active" || s.ActiveState == "reloading" }

// Failed reports whether the unit is in the failed state.
func (s UnitState) Failed() bool { return s.ActiveState == "failed" }

// Frozen reports whether the unit's processes are frozen, or being frozen.
func (s UnitState) Frozen() bool { return s.FreezerState == "frozen" || s.FreezerState == "freezing" }

var unitNamePattern = lazyregexp.New(`^[A-Za-z0-9:_.@-]{1,250}\.(service|socket|slice|timer|mount|automount|path|target|scope|swap)$`)

// ValidUnitName reports whether name is a well-formed systemd unit name.
func ValidUnitName(name string) bool { return unitNamePattern.MatchString(name) }
