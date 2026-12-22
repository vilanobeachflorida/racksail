package storage

import (
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Events the storage module publishes beyond its kinds' own.
const (
	EventDiskFailing       = "storage.disk.health_failed"
	EventDiskWarning       = "storage.disk.health_warned"
	EventDiskHealthy       = "storage.disk.health_recovered"
	EventDiskMissing       = "storage.disk.disappeared"
	EventDiskBack          = "storage.disk.returned"
	EventBurnInPassed      = "storage.disk.burn_in_passed"
	EventBurnInFailed      = "storage.disk.burn_in_failed"
	EventPoolFailing       = "storage.pool.faulted"
	EventPoolDegraded      = "storage.pool.degraded"
	EventPoolHealthy       = "storage.pool.recovered"
	EventPoolRebuilt       = "storage.pool.rebuilt"
	EventPoolRebuildFailed = "storage.pool.rebuild_failed"
	EventDiskRemoved       = "storage.pool.disk_removed"
	EventDiskRemovalFailed = "storage.pool.disk_removal_failed"
	EventPoolRepaired      = "storage.pool.repaired"
	EventPoolRepairFailed  = "storage.pool.repair_failed"
)

// DiskHealthEvent is what a disk's health events carry.
type DiskHealthEvent struct {
	Serial       string   `json:"serial" doc:"The disk's serial number"`
	Label        string   `json:"label,omitempty" doc:"What you call the disk"`
	Model        string   `json:"model,omitempty" doc:"Its model"`
	Health       string   `json:"health" doc:"Its health now: healthy, warning, failing or unknown"`
	Was          string   `json:"was,omitempty" doc:"Its health before"`
	Problems     []string `json:"problems,omitempty" doc:"Why it isn't healthy"`
	TemperatureC int      `json:"temperatureC,omitempty" doc:"Its temperature, in °C"`
}

// BurnInEvent is what a burn-in's events carry.
type BurnInEvent struct {
	Serial    string `json:"serial" doc:"The disk's serial number"`
	BadBlocks int64  `json:"badBlocks" doc:"The blocks that didn't read back as written"`
	// SelfTest is the long self-test's result after the surface test.
	SelfTest string `json:"selfTest,omitempty" doc:"The long self-test's result: passed, failed or aborted"`
	// NewReallocated and NewPending are sectors the disk took out of use
	// or couldn't read while it was tested.
	NewReallocated int64  `json:"newReallocated" doc:"Sectors the disk moved during the test"`
	NewPending     int64  `json:"newPending" doc:"Sectors the disk couldn't read during the test"`
	Reason         string `json:"reason,omitempty" doc:"Why the disk failed"`
}

// PoolHealthEvent is what a pool's health events carry.
type PoolHealthEvent struct {
	Name     string   `json:"name" doc:"The pool's name"`
	Type     string   `json:"type" doc:"The pool's type"`
	Health   string   `json:"health" doc:"Its health now: healthy, degraded or failing"`
	Was      string   `json:"was,omitempty" doc:"Its health before"`
	Problems []string `json:"problems,omitempty" doc:"Why it isn't healthy"`
}

// RebuildEvent is what a replacement's events carry.
type RebuildEvent struct {
	Pool   string   `json:"pool" doc:"The pool's name"`
	Serial string   `json:"serial" doc:"The serial number of the disk that was replaced"`
	With   string   `json:"with" doc:"The serial number of the new disk"`
	Job    store.ID `json:"job,omitempty" doc:"The job that followed the rebuild"`
	Reason string   `json:"reason,omitempty" doc:"Why the rebuild failed"`
	// Unrecovered says a parity pool's rebuild came to its end without
	// giving back all: SnapRAID renamed the files it couldn't, adding
	// .unrecoverable to their names.
	Unrecovered bool `json:"unrecovered,omitempty" doc:"Whether the parity couldn't give back some of the disk's files in full, which now end in .unrecoverable"`
}

// RepairEvent is what the events of a parity pool's repair carry, and
// what its job ends with.
type RepairEvent struct {
	Pool          string               `json:"pool" doc:"The pool's name"`
	Job           store.ID             `json:"job,omitempty" doc:"The job that followed the repair"`
	Fixed         int                  `json:"fixed" doc:"How many blocks it rewrote from parity, of files or of the parity itself"`
	Recovered     system.SnapraidFiles `json:"recovered" doc:"The files it repaired"`
	Unrecoverable system.SnapraidFiles `json:"unrecoverable" doc:"The files the parity couldn't repair, which now end in .unrecoverable"`
	Left          int                  `json:"left" doc:"How many blocks the check after the repair still found damaged"`
	Reason        string               `json:"reason,omitempty" doc:"Why the repair failed"`
}

// RemovalEvent is what the events of a disk leaving a pool carry.
type RemovalEvent struct {
	Pool   string   `json:"pool" doc:"The pool's name"`
	Serial string   `json:"serial" doc:"The serial number of the disk that left, or was to leave"`
	Job    store.ID `json:"job,omitempty" doc:"The job that followed the disk's data onto the pool's other disks"`
	Reason string   `json:"reason,omitempty" doc:"Why the disk couldn't leave"`
}

// Besides their pool, the events of rebuilds say which disk was replaced
// by which, and those of removals which disk left, as a pool can rebuild
// and lose more than one disk at a time.
var (
	rebuildAbout = []string{"serial", "with"}
	removalAbout = []string{"serial"}
)

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventDiskFailing, Description: "A disk started to fail: SMART, a self-test, its sectors or its temperature say so.", Severity: events.SeverityCritical, Data: DiskHealthEvent{},
			Ends: []string{EventDiskWarning, EventDiskMissing}},
		{Name: EventDiskWarning, Description: "A disk needs attention: it moved sectors, couldn't read some, wears out or runs hot.", Severity: events.SeverityWarning, Data: DiskHealthEvent{},
			Ends: []string{EventDiskFailing, EventDiskMissing}},
		{Name: EventDiskHealthy, Description: "A disk that needed attention is healthy again.", Severity: events.SeverityInfo, Data: DiskHealthEvent{},
			Ends: []string{EventDiskFailing, EventDiskWarning, EventDiskMissing}},
		{Name: EventDiskMissing, Description: "A disk Racksail watches is gone from the server.", Severity: events.SeverityError, Data: DiskHealthEvent{}},
		{Name: EventDiskBack, Description: "A disk that was gone is back in the server.", Severity: events.SeverityNotice, Data: DiskHealthEvent{}, Ends: []string{EventDiskMissing}},
		{Name: EventBurnInPassed, Description: "A disk passed its burn-in test.", Severity: events.SeverityInfo, Data: BurnInEvent{}, Ends: []string{EventBurnInFailed}},
		{Name: EventBurnInFailed, Description: "A disk failed its burn-in test.", Severity: events.SeverityError, Data: BurnInEvent{}},
		{Name: EventPoolFailing, Description: "A pool can't keep its data: it isn't mounted or lost more disks than its redundancy covers.", Severity: events.SeverityCritical, Data: PoolHealthEvent{},
			Ends: []string{EventPoolDegraded}},
		{Name: EventPoolDegraded, Description: "A pool runs without all its redundancy, or found errors in its data.", Severity: events.SeverityError, Data: PoolHealthEvent{},
			Ends: []string{EventPoolFailing}},
		{Name: EventPoolHealthy, Description: "A pool that was degraded is healthy again.", Severity: events.SeverityInfo, Data: PoolHealthEvent{},
			Ends: []string{EventPoolFailing, EventPoolDegraded}},
		{Name: EventPoolRebuilt, Description: "A pool finished rebuilding onto a new disk.", Severity: events.SeverityInfo, Data: RebuildEvent{}, Ends: []string{EventPoolRebuildFailed}, About: rebuildAbout},
		{Name: EventPoolRebuildFailed, Description: "Rebuilding a pool onto a new disk failed.", Severity: events.SeverityError, Data: RebuildEvent{}, About: rebuildAbout},
		{Name: EventDiskRemoved, Description: "A disk left a pool: what it held is on the pool's other disks, and it is out of the pool's settings.", Severity: events.SeverityInfo, Data: RemovalEvent{}, Ends: []string{EventDiskRemovalFailed}, About: removalAbout},
		{Name: EventDiskRemovalFailed, Description: "Taking a disk out of a pool failed; the disk stays in the pool with what it holds.", Severity: events.SeverityError, Data: RemovalEvent{}, About: removalAbout},
		{Name: EventPoolRepaired, Description: "The repair of a parity pool's damaged files came to its end, with what it repaired and the files the parity couldn't give back.", Severity: events.SeverityInfo, Data: RepairEvent{},
			Ends: []string{EventPoolRepairFailed}},
		{Name: EventPoolRepairFailed, Description: "Repairing a parity pool's damaged files failed.", Severity: events.SeverityError, Data: RepairEvent{}},
	}
}
