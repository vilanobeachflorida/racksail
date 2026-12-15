// Package stick is the panel's side of a server that runs from a USB stick
// (decision R6): on which pool the server keeps its own data, who
// administers it, and how the stick is doing. internal/usb does the work on
// the machine, through the agent. On a server that was installed to a disk
// nothing here does anything.
package stick

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// USBStickSpec is what can be set about the stick.
type USBStickSpec struct{}

// Where the server's own data is.
const (
	// DataMemory says nobody has chosen a pool yet, so a restart forgets
	// everything.
	DataMemory = "memory"
	// DataPool says it is on a pool.
	DataPool = "pool"
)

// USBStickStatus is what the panel last saw of the server and its stick.
type USBStickStatus struct {
	store.Status
	Image string `json:"image,omitempty" doc:"The image the server runs: Racksail's version and the day its Debian system was built" example:"1.2.3+20261215"`
	// Data is memory or pool. The panel doesn't run while the pool is
	// missing.
	Data string `json:"data,omitempty" enum:"memory,pool" doc:"Where the server keeps its own data: on a pool, or in memory until one is chosen, which a restart clears"`
	Pool string `json:"pool,omitempty" doc:"The name of the pool with the server's own data"`
	// PoolID is the pool's resource, when the storage module has it.
	PoolID   store.ID `json:"poolId,omitempty" doc:"The pool with the server's own data, when the storage module manages it"`
	Degraded bool     `json:"degraded,omitempty" doc:"Whether that pool lacked a disk when the server started"`
	// MoveProblem says why the data didn't move to the pool chosen last.
	MoveProblem string `json:"moveProblem,omitempty" doc:"Why the server's data didn't move to the pool chosen last; it stayed where it was"`
	Admin       string `json:"admin,omitempty" doc:"The login that administers the server over SSH and at its screen"`
	Present     bool   `json:"present" doc:"Whether the stick is plugged in"`
	Pending     bool   `json:"pending,omitempty" doc:"Whether the stick lacks settings the server has, which are written once it is plugged in again"`
}

// UsePoolInput names the pool the server's own data goes on.
type UsePoolInput struct {
	Pool store.ID `json:"pool" doc:"The pool to keep the server's own data on"`
}

// Validate implements the check every action input gets.
func (in UsePoolInput) Validate() error {
	if in.Pool == "" {
		return i18n.Invalid(i18n.Field("input.pool", i18n.ErrRequired))
	}
	return nil
}

// Errors.
var (
	ErrNoStick   = i18n.Define("stick.none", http.StatusConflict, "This server runs from a disk, not from a USB stick.")
	ErrNoPool    = i18n.Define("stick.no_pool", http.StatusNotFound, "There is no such pool on this server.")
	ErrNoStorage = i18n.Define("stick.no_storage", http.StatusConflict, "Turn the storage module on first. It makes the pool the server keeps its own data on.")
	ErrSamePool  = i18n.Define("stick.same_pool", http.StatusConflict, "The server keeps its own data on the pool {pool} already.")
	ErrLogin     = i18n.Define("stick.login", http.StatusUnprocessableEntity, "The login needs a password or an SSH key to sign in with.")
)

// Kind is core.usb_stick.
var Kind = store.Define[USBStickSpec, USBStickStatus](store.KindInfo{
	Name: "core.usb_stick", Prefix: "usb", Scope: store.ScopeServer, Singleton: true,
	Title: "USB stick", Plural: "usb-stick",
	Description: "The USB stick a server runs from instead of a system disk: which pool of its disks keeps the server's own data, who administers the server, " +
		"and whether the stick has everything it should. A server that was installed to a disk has none.",
	Actions: []store.Action{{
		Name: "use_pool", Title: "Keep the server's data on a pool", ChangeTitle: "Move the server's own data to a pool", Summary: "Choose the pool that keeps the server's own data",
		Description: "Moves everything the server has to remember to a pool: Racksail's settings and users, its logs, and what its services and apps keep outside their " +
			"own volumes. It goes into a folder of its own, and the pool's other files stay as they are. The server restarts for it, which takes a few minutes, or " +
			"longer when there is much to move. If it doesn't work, the data stays where it was. An SSD suits it best, since it is written to all the time and hard disks won't sleep.",
		Risk: store.RiskHigh, Input: UsePoolInput{}, Past: "moved",
	}},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "usb", TitleField: "image", Hidden: true,
	},
	Backup: store.Backup{Exclude: true, Reason: "It says how this server starts. Its stick keeps that, and so does the pool with the server's own data."},
})

// Events.
var (
	EventMissing = events.Type{Name: "core.usb_stick.missing", Description: "The USB stick the server runs from was pulled out. The server goes on, and needs the stick to start again.", Severity: events.SeverityWarning, Data: USBStickStatus{}}
	EventBack    = events.Type{Name: "core.usb_stick.back", Description: "The USB stick the server runs from was plugged in again.", Severity: events.SeverityInfo, Data: USBStickStatus{}}
	EventMoved   = events.Type{Name: "core.usb_stick.data_moved", Description: "The server's own data moved to a pool.", Severity: events.SeverityNotice, Data: USBStickStatus{}}
	EventStayed  = events.Type{Name: "core.usb_stick.move_failed", Description: "The server's own data couldn't be moved to a pool, and stayed where it was.", Severity: events.SeverityError, Data: USBStickStatus{}}
)

func init() {
	store.RegisterKind(Kind)
	for _, t := range []events.Type{EventMissing, EventBack, EventMoved, EventStayed} {
		events.RegisterType(t)
	}
}

// dataOf says where the data is in the phase a start found.
func dataOf(phase string) string {
	if phase == system.StickNew {
		return DataMemory
	}
	return DataPool
}
