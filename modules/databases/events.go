package databases

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// Events the module publishes beyond its kinds' own.
const (
	EventPasswordRotated = "databases.user.password_rotated"
	EventQuotaWarning    = "databases.database.quota_warning"
	EventQuotaCleared    = "databases.database.quota_cleared"
	EventWriteLocked     = "databases.database.write_locked"
	EventWriteUnlocked   = "databases.database.write_unlocked"
	EventSlowQueries     = "databases.server.slow_queries_found"
	EventAdminerOpened   = "databases.database.adminer_opened"
)

// PasswordRotated says whose password changed.
type PasswordRotated struct {
	Username string `json:"username" doc:"The user's name on its server"`
	// Owner is the resource the user was made for, such as a site, whose
	// configuration holds the password.
	Owner string `json:"owner,omitempty" doc:"The resource the user was made for, whose configuration holds the password"`
}

// QuotaData says how a database stands against its quota.
type QuotaData struct {
	Database   string `json:"database" doc:"The database's name"`
	SizeBytes  int64  `json:"sizeBytes" doc:"How much it takes, in bytes"`
	QuotaBytes int64  `json:"quotaBytes" doc:"Its quota, in bytes"`
	Percent    int    `json:"percent" doc:"How much of its quota it takes, in percent"`
}

// SlowQueriesFound says a server ran kinds of query slowly that it didn't
// before.
type SlowQueriesFound struct {
	Server      string `json:"server" doc:"The server's name"`
	New         int    `json:"new" doc:"How many kinds of query ran slowly for the first time"`
	Suggestions int    `json:"suggestions" doc:"How many indexes are suggested for them"`
}

// AdminerOpened says who opened a database in Adminer, as whom.
type AdminerOpened struct {
	Database string `json:"database" doc:"The database's name"`
	Username string `json:"username" doc:"The database user Adminer signed in as"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventPasswordRotated, Description: "A database user's password changed.", Severity: events.SeverityInfo, Data: PasswordRotated{}},
		{Name: EventQuotaWarning, Description: "A database is close to its quota.", Severity: events.SeverityWarning, Data: QuotaData{}},
		{Name: EventQuotaCleared, Description: "A database that was close to its quota takes less of it again.", Severity: events.SeverityNotice, Data: QuotaData{}, Ends: []string{EventQuotaWarning}},
		{Name: EventWriteLocked, Description: "A database went over its quota, and writes to it were locked.", Severity: events.SeverityError, Data: QuotaData{}},
		{Name: EventWriteUnlocked, Description: "A database is under its quota again, and writes to it are unlocked.", Severity: events.SeverityNotice, Data: QuotaData{}, Ends: []string{EventWriteLocked}},
		{Name: EventSlowQueries, Description: "A database server ran kinds of query slowly for the first time.", Severity: events.SeverityNotice, Data: SlowQueriesFound{}},
		{Name: EventAdminerOpened, Description: "Someone opened a database in Adminer.", Severity: events.SeverityInfo, Data: AdminerOpened{}},
	}
}

// publish publishes one of the module's events, logging what it couldn't.
func publish(ctx context.Context, svc *modules.Services, e events.Event, data any) {
	if svc == nil || svc.Events == nil {
		return
	}
	if data != nil {
		raw, err := json.Marshal(data)
		if err == nil {
			e.Data = raw
		}
	}
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing an event", "type", e.Type, "subject", e.Subject, "error", err)
	}
}
