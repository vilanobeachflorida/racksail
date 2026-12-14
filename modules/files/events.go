package files

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's events beyond those of its kinds.
const (
	EventTerminalOpened = "files.terminal.opened"
	EventTerminalClosed = "files.terminal.closed"
	EventUploaded       = "files.upload.finished"
	EventWritten        = "files.file.written"
	EventTrashed        = "files.file.trashed"
	EventRestored       = "files.file.restored"
	EventTrashEmptied   = "files.trash.emptied"
	EventSessionsEnded  = "files.sessions.ended"
)

// TerminalEvent is what the terminal events say.
type TerminalEvent struct {
	Session string   `json:"session" doc:"The terminal's session in the log"`
	Kind    string   `json:"kind" enum:"root,account" doc:"root for the server's sign-in prompt, account for an account's shell"`
	Account store.ID `json:"account,omitempty" doc:"The account whose shell it is"`
	Reason  string   `json:"reason,omitempty" doc:"Why it closed"`
	Seconds int64    `json:"seconds,omitempty" doc:"How long it was open, in seconds"`
}

// FileEvent is what the file events say.
type FileEvent struct {
	Account store.ID `json:"account" doc:"The account the files belong to"`
	Paths   []string `json:"paths,omitempty" doc:"The paths within the account's files; a folder stands for everything in it"`
	Bytes   int64    `json:"bytes,omitempty" doc:"How many bytes"`
}

// SessionsEvent is what files.sessions.ended says.
type SessionsEvent struct {
	Account store.ID `json:"account" doc:"The account"`
	Ended   int      `json:"ended" doc:"How many SSH and SFTP sessions ended"`
	Reason  string   `json:"reason" doc:"Why they ended, such as suspended"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventTerminalOpened, Description: "Someone opened a terminal in the panel: a shell in an account's sandbox, or the server's sign-in prompt.", Severity: events.SeverityInfo, Data: TerminalEvent{}},
		{Name: EventTerminalClosed, Description: "A terminal opened in the panel closed.", Severity: events.SeverityInfo, Data: TerminalEvent{}},
		{Name: EventUploaded, Description: "A file was uploaded to an account's files.", Severity: events.SeverityInfo, Data: FileEvent{}},
		{Name: EventWritten, Description: "The file manager put files in an account's files: it saved, extracted, compressed, copied, moved or renamed them.", Severity: events.SeverityInfo, Data: FileEvent{}},
		{Name: EventTrashed, Description: "Files of an account were put in its trash.", Severity: events.SeverityInfo, Data: FileEvent{}},
		{Name: EventRestored, Description: "Files of an account came back out of its trash.", Severity: events.SeverityInfo, Data: FileEvent{}},
		{Name: EventTrashEmptied, Description: "Files in an account's trash were deleted for good.", Severity: events.SeverityNotice, Data: FileEvent{}},
		{Name: EventSessionsEnded, Description: "An account's open SSH and SFTP sessions were ended, as when it was suspended.", Severity: events.SeverityNotice, Data: SessionsEvent{}},
	}
}

// wrote publishes that the file manager put files in an account's files,
// which scans of new files follow, as they do uploads.
func (m *Module) wrote(ctx context.Context, f fileOp, message string, paths []string) {
	if len(paths) == 0 {
		return
	}
	m.publish(ctx, events.Event{Type: EventWritten, Severity: events.SeverityInfo, Scope: store.AccountScope(f.acct.ID), Actor: f.actor,
		Message: message}, FileEvent{Account: f.acct.ID, Paths: paths})
}

// publish publishes one of the module's events, logging what it couldn't.
// The file manager publishes each change it makes to an account's files,
// which are added up again for the account's next upload then; an upload
// put in place counts by its size instead (see Module.land).
func (m *Module) publish(ctx context.Context, e events.Event, data any) {
	if fe, ok := data.(FileEvent); ok && e.Type != EventUploaded {
		m.forgetMeasure(fe.Account)
	}
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	if data != nil {
		if raw, err := json.Marshal(data); err == nil {
			e.Data = raw
		}
	}
	if err := svc.Events.Publish(ctx, e); err != nil {
		m.log().Warn("publishing an event", "type", e.Type, "error", err)
	}
}
