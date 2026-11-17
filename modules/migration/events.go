package migration

import (
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Events of migrations besides those of their kind and actions, which say
// when an action's job finished.
const (
	EventScanCompleted     = KindMigration + ".scan_completed"
	EventCopyCompleted     = KindMigration + ".copy_completed"
	EventImportCompleted   = KindMigration + ".import_completed"
	EventCutoverCompleted  = KindMigration + ".cutover_completed"
	EventCatchUpCompleted  = KindMigration + ".catch_up_completed"
	EventFinishCompleted   = KindMigration + ".finish_completed"
	EventRollbackCompleted = KindMigration + ".rollback_completed"
	EventJobFailed         = KindMigration + ".job_failed"
)

// ScanData is what a scan found.
type ScanData struct {
	Accounts int `json:"accounts" doc:"How many accounts the source has"`
	Warnings int `json:"warnings" doc:"How many things won't come over as they are"`
}

// SyncData is what a copy did.
type SyncData struct {
	Copies int   `json:"copies" doc:"How many pieces of data were copied"`
	Failed int   `json:"failed,omitempty" doc:"How many of them failed"`
	Bytes  int64 `json:"bytes" doc:"What the copies take, in bytes"`
}

// ImportData is what an import put in place.
type ImportData struct {
	ChangeSet store.ID `json:"changeSet" doc:"The change set that made the accounts"`
	Accounts  int      `json:"accounts" doc:"How many accounts it made"`
	Steps     int      `json:"steps" doc:"How many steps put their data in place"`
}

// CutoverData is what a switch changed.
type CutoverData struct {
	Domains     []string `json:"domains" doc:"The domains that now point at this server"`
	SourceZones []string `json:"sourceZones,omitempty" doc:"The zones changed on the old server"`
	Manual      int      `json:"manual,omitempty" doc:"How many records have to be changed by hand elsewhere"`
}

// CatchUpData is what a mail catch-up brought.
type CatchUpData struct {
	Mailboxes int   `json:"mailboxes" doc:"How many mailboxes were copied again"`
	Messages  int64 `json:"messages" doc:"How many new messages came over"`
}

// JobFailedData is a migration's job that failed.
type JobFailedData struct {
	Job   store.ID `json:"job" doc:"The job"`
	Work  string   `json:"work" doc:"What it did"`
	Error string   `json:"error" doc:"Why it failed"`
}

func eventTypes() []events.Type {
	return []events.Type{
		{Name: EventScanCompleted, Description: "A migration read its source.", Severity: events.SeverityInfo, Data: ScanData{}},
		{Name: EventCopyCompleted, Description: "A migration copied its source's data.", Severity: events.SeverityInfo, Data: SyncData{}},
		{Name: EventImportCompleted, Description: "A migration imported accounts and put their data in place.", Severity: events.SeverityInfo, Data: ImportData{}},
		{Name: EventCutoverCompleted, Description: "A migration pointed its domains at this server.", Severity: events.SeverityNotice, Data: CutoverData{}},
		{Name: EventCatchUpCompleted, Description: "A migration brought the mail that arrived on the old server since.", Severity: events.SeverityInfo, Data: CatchUpData{}},
		{Name: EventFinishCompleted, Description: "A migration finished: its previews and copies are gone.", Severity: events.SeverityInfo},
		{Name: EventRollbackCompleted, Description: "A migration was rolled back: what it imported is gone.", Severity: events.SeverityNotice},
		{Name: EventJobFailed, Description: "A migration's job failed.", Severity: events.SeverityError, Data: JobFailedData{}},
	}
}
