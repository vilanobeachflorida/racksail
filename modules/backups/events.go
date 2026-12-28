package backups

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Events the module publishes beyond its kinds' own.
const (
	EventRunFinished      = "backups.run.finished"
	EventRunPartial       = "backups.run.partial"
	EventRunFailed        = "backups.run.failed"
	EventRunHeld          = "backups.run.held"
	EventSnapshotTaken    = "backups.snapshot.taken"
	EventSnapshotFailed   = "backups.snapshot.failed"
	EventCheckPassed      = "backups.check.passed"
	EventCheckFailed      = "backups.check.failed"
	EventTestPassed       = "backups.test.passed"
	EventTestFailed       = "backups.test.failed"
	EventRestoreCompleted = "backups.restore.completed"
	EventRestoreFailed    = "backups.restore.unfinished"
	EventReplicaSent      = "backups.replica.sent"
	EventReplicaFailed    = "backups.replica.failed"
	EventArchiveReady     = "backups.archive.ready"
	EventArchiveFailed    = "backups.archive.unfinished"
	EventKeyShown         = "backups.key.shown"
	EventKeyRotationDue   = "backups.key.rotation_due"
	EventServerRestored   = "backups.server.restored"
	EventServerBack       = "backups.server.completed"
	EventServerUnfinished = "backups.server.unfinished"
)

// RunEvent says how a backup went.
type RunEvent struct {
	Run       store.ID `json:"run" doc:"The backup's ID"`
	Policy    string   `json:"policy" doc:"The policy's name"`
	Outcome   string   `json:"outcome" doc:"How it went"`
	Added     int64    `json:"addedBytes,omitempty" doc:"What it added at its destinations, in bytes"`
	Processed int64    `json:"processedBytes,omitempty" doc:"What it read, in bytes"`
	Message   string   `json:"message,omitempty" doc:"What went wrong"`
	Duration  string   `json:"duration,omitempty" doc:"How long it ran"`
	// Frequency and Scopes say what the backup was of, which a later one
	// has to have been of too to say that the backup works again.
	Frequency string        `json:"frequency,omitempty" enum:"hourly,daily,weekly" doc:"Which of the policy's frequencies it ran at"`
	Scopes    []store.Scope `json:"scopes,omitempty" doc:"What it backed up: the server and the accounts, in a fixed order"`
}

// SnapshotEvent says what a snapshot schedule took.
type SnapshotEvent struct {
	Schedule  string   `json:"schedule" doc:"The schedule's name"`
	Label     string   `json:"label" doc:"The snapshots' label"`
	Snapshots int      `json:"snapshots" doc:"How many subvolumes it snapshotted"`
	Removed   int      `json:"removed,omitempty" doc:"How many older snapshots it deleted as the schedule's retention says"`
	Message   string   `json:"message,omitempty" doc:"What went wrong"`
	Skipped   []string `json:"skipped,omitempty" doc:"Paths no snapshot covers, such as those that aren't on Btrfs"`
}

// TestEvent says how a check or a restore test went.
type TestEvent struct {
	Test        store.ID `json:"test" doc:"The test's ID"`
	Destination string   `json:"destination" doc:"The destination's name"`
	Kind        string   `json:"kind" doc:"check or restore"`
	Message     string   `json:"message,omitempty" doc:"What it found wrong"`
}

// RestoreEvent says how a restore went.
type RestoreEvent struct {
	Restore store.ID `json:"restore" doc:"The restore"`
	Point   string   `json:"point" doc:"The restore point it restored from"`
	Files   int64    `json:"files,omitempty" doc:"How many files came back"`
	Bytes   int64    `json:"bytes,omitempty" doc:"How much came back, in bytes"`
	Lacking []string `json:"lacking,omitempty" doc:"What was to come back that the restore point holds nothing of, up to a hundred paths"`
	Kept    []string `json:"kept,omitempty" doc:"What was still on the server's storage pools and stayed as it was, up to a hundred paths"`
	Message string   `json:"message,omitempty" doc:"What went wrong"`
}

// ReplicaEvent says how a copy to a standby went.
type ReplicaEvent struct {
	Replication string `json:"replication" doc:"The replication's name"`
	Sent        int64  `json:"sentBytes,omitempty" doc:"What the copy sent, in bytes"`
	Message     string `json:"message,omitempty" doc:"What went wrong"`
}

// ArchiveEvent says how making an archive went.
type ArchiveEvent struct {
	Archive store.ID `json:"archive" doc:"The archive"`
	Size    int64    `json:"sizeBytes,omitempty" doc:"Its size, in bytes"`
	Message string   `json:"message,omitempty" doc:"What went wrong"`
}

// KeyEvent says something of the backup key, never the key itself.
type KeyEvent struct {
	Fingerprint string `json:"fingerprint" doc:"The key's fingerprint"`
	AgeDays     int    `json:"ageDays,omitempty" doc:"How old the key is, in days"`
}

// ServerRestoredEvent says the server was restored from a backup.
type ServerRestoredEvent struct {
	Snapshot string   `json:"snapshot" doc:"The backup of the server it was restored from"`
	Time     string   `json:"time" doc:"When that backup was taken"`
	Accounts int      `json:"accounts" doc:"How many accounts' data is put back"`
	Lacking  []string `json:"lacking,omitempty" doc:"What no backup holds anything of, and no disk of the server kept, up to a hundred names"`
}

// ServerDataEvent says how putting back a restored server's data ended.
type ServerDataEvent struct {
	Snapshot string     `json:"snapshot" doc:"The backup of the server it was restored from"`
	Time     string     `json:"time" doc:"When that backup was taken"`
	Missing  []string   `json:"missing,omitempty" doc:"What wasn't put back, or is in no backup, up to a hundred names"`
	Restores []store.ID `json:"restores,omitempty" doc:"The restores that failed"`
	Message  string     `json:"message,omitempty" doc:"Why the first of them failed"`
}

// runAbout tells backups of a policy apart: one that works says a failed
// one would work now only when it was of the same frequency and the same
// server and accounts.
var runAbout = []string{"frequency", "scopes"}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventRunFinished, Description: "A backup worked at every destination.", Severity: events.SeverityInfo, Data: RunEvent{},
			Ends: []string{EventRunFailed, EventRunPartial}, About: runAbout},
		{Name: EventRunPartial, Description: "A backup worked only in part: some of what it took, or some destinations, failed.", Severity: events.SeverityWarning, Data: RunEvent{}, About: runAbout},
		{Name: EventRunFailed, Description: "A backup failed.", Severity: events.SeverityError, Data: RunEvent{}, About: runAbout},
		{Name: EventRunHeld, Description: "A hook held a backup back; it runs at its next time.", Severity: events.SeverityNotice, Data: RunEvent{}},
		{Name: EventSnapshotTaken, Description: "A snapshot schedule took its snapshots.", Severity: events.SeverityInfo, Data: SnapshotEvent{}, Ends: []string{EventSnapshotFailed}},
		{Name: EventSnapshotFailed, Description: "A snapshot schedule couldn't take its snapshots.", Severity: events.SeverityError, Data: SnapshotEvent{}},
		{Name: EventCheckPassed, Description: "A destination's integrity check found nothing wrong.", Severity: events.SeverityInfo, Data: TestEvent{}, Ends: []string{EventCheckFailed}},
		{Name: EventCheckFailed, Description: "A destination's integrity check found something wrong.", Severity: events.SeverityError, Data: TestEvent{}},
		{Name: EventTestPassed, Description: "A restore test restored what it should have.", Severity: events.SeverityInfo, Data: TestEvent{}, Ends: []string{EventTestFailed}},
		{Name: EventTestFailed, Description: "A restore test couldn't restore what it should have.", Severity: events.SeverityError, Data: TestEvent{}},
		{Name: EventRestoreCompleted, Description: "A restore put its data back.", Severity: events.SeverityNotice, Data: RestoreEvent{}, Ends: []string{EventRestoreFailed}},
		{Name: EventRestoreFailed, Description: "A restore stopped before it put all its data back.", Severity: events.SeverityError, Data: RestoreEvent{}},
		{Name: EventReplicaSent, Description: "A copy went to a standby server.", Severity: events.SeverityInfo, Data: ReplicaEvent{}, Ends: []string{EventReplicaFailed}},
		{Name: EventReplicaFailed, Description: "A copy to a standby server failed.", Severity: events.SeverityError, Data: ReplicaEvent{}},
		{Name: EventArchiveReady, Description: "An account archive is made and can be downloaded.", Severity: events.SeverityInfo, Data: ArchiveEvent{}},
		{Name: EventArchiveFailed, Description: "An account archive couldn't be made.", Severity: events.SeverityError, Data: ArchiveEvent{}},
		{Name: EventKeyShown, Description: "Someone was shown a new backup key in the key ceremony.", Severity: events.SeverityNotice, Data: KeyEvent{}},
		{Name: EventKeyRotationDue, Description: "The backup key is older than the module's settings keep one, so a new one is suggested.", Severity: events.SeverityNotice, Data: KeyEvent{}},
		{Name: EventServerRestored, Description: "The server was restored from a backup: its panel is back, and its data is being put back.", Severity: events.SeverityWarning, Data: ServerRestoredEvent{}},
		{Name: EventServerBack, Description: "A server that was restored has its data back.", Severity: events.SeverityNotice, Data: ServerDataEvent{}, Ends: []string{EventServerRestored, EventServerUnfinished}},
		{Name: EventServerUnfinished, Description: "Some of a restored server's data couldn't be put back.", Severity: events.SeverityError, Data: ServerDataEvent{}, Ends: []string{EventServerRestored}},
	}
}

// publish publishes one of the module's events, logging what it couldn't.
func publish(ctx context.Context, svc *modules.Services, e events.Event, data any) {
	if svc == nil || svc.Events == nil {
		return
	}
	if data != nil {
		if raw, err := json.Marshal(data); err == nil {
			e.Data = raw
		}
	}
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing an event", "type", e.Type, "subject", e.Subject, "error", err)
	}
}
