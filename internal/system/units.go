package system

import (
	"context"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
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
	// SetProperties changes resource-control properties of a running unit,
	// such as MemoryMax on an account slice. runtime changes don't persist
	// across reboots.
	SetProperties(ctx context.Context, name string, runtime bool, props ...UnitProperty) error
	// ResourceControl returns the unit's resource-control limits, each value
	// reduced to the base-unit form CanonicalLimit produces, so a caller can
	// tell whether a limit it would set is already in place. With runtime
	// true it returns the effective live values; with runtime false the
	// values that survive a reboot, so a persistent change still writes its
	// drop-in when a runtime override is the only thing that currently
	// matches. Limits that aren't set, or can't be reduced with certainty,
	// are left out.
	ResourceControl(ctx context.Context, name string, runtime bool) (map[string]string, error)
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

// UnitProperty is one property for SetProperties, such as MemoryMax=512M.
type UnitProperty struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

var unitNamePattern = lazyregexp.New(`^[A-Za-z0-9:_.@-]{1,250}\.(service|socket|slice|timer|mount|automount|path|target|scope|swap)$`)

// ValidUnitName reports whether name is a well-formed systemd unit name.
func ValidUnitName(name string) bool { return unitNamePattern.MatchString(name) }
