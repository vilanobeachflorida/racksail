package monitoring

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's events beyond those of its kinds.
const (
	EventAlertFired      = "monitoring.alert.fired"
	EventAlertResolved   = "monitoring.alert.resolved"
	EventCheckDown       = "monitoring.check.down"
	EventCheckUp         = "monitoring.check.up"
	EventServiceDown     = "monitoring.service.down"
	EventServiceUp       = "monitoring.service.up"
	EventWarningRaised   = "monitoring.warning.raised"
	EventWarningCleared  = "monitoring.warning.cleared"
	EventUpdatesFound    = "monitoring.updates.found"
	EventVulnerability   = "monitoring.vulnerability.found"
	EventExportFailed    = "monitoring.export.failed"
	EventExportRecovered = "monitoring.export.recovered"
)

// AlertData is what monitoring.alert.fired and .resolved carry.
type AlertData struct {
	Rule      store.ID        `json:"rule" doc:"The alert rule"`
	Name      string          `json:"name" doc:"The rule's name"`
	Condition string          `json:"condition" doc:"The type of the rule's condition"`
	Severity  events.Severity `json:"severity" doc:"How urgent the rule says the alert is"`
	Value     *float64        `json:"value,omitempty" doc:"The value the condition was evaluated with"`
	Detail    string          `json:"detail,omitempty" doc:"What made it fire, in English"`
	Reason    *AlertReason    `json:"reason,omitempty" doc:"What made it fire, for screens to put in their own words"`
	Since     time.Time       `json:"since" doc:"When it started firing"`
	Note      string          `json:"note,omitempty" doc:"What the rule says to do"`
}

// CheckData is what monitoring.check.down and .up carry.
type CheckData struct {
	Name   string `json:"name" doc:"The check's name"`
	Type   string `json:"type" doc:"The type of check"`
	Target string `json:"target" doc:"What it checks"`
	Error  string `json:"error,omitempty" doc:"Why it failed"`
	// Since is when it went down, for .up: how long it was down.
	Since time.Time `json:"since" doc:"When it went into the state it left, for monitoring.check.up"`
}

// ServiceData is what monitoring.service.down and .up carry.
type ServiceData struct {
	Service string `json:"service" doc:"The service, as the services view names it"`
	Module  string `json:"module" doc:"The module that runs it"`
	Check   string `json:"check" doc:"The health check that failed or passed again"`
	Error   string `json:"error,omitempty" doc:"Why it failed"`
}

// UpdatesData is what monitoring.updates.found carries.
type UpdatesData struct {
	Security int      `json:"security" doc:"How many security updates are waiting"`
	Total    int      `json:"total" doc:"How many updates are waiting in all"`
	New      []string `json:"new" doc:"The packages whose security updates are new since the last check"`
}

// VulnerabilityData is what monitoring.vulnerability.found carries.
type VulnerabilityData struct {
	ID       string `json:"id" doc:"The vulnerability's ID at osv.dev, such as GHSA-xxxx or CVE-2026-1234"`
	Runtime  string `json:"runtime" doc:"The runtime it is in, such as php 8.4"`
	Version  string `json:"version" doc:"The runtime's version"`
	Summary  string `json:"summary,omitempty" doc:"What it is"`
	Severity string `json:"severity,omitempty" doc:"How severe osv.dev says it is"`
	Fixed    string `json:"fixed,omitempty" doc:"The first version that fixes it"`
}

// ExportData is what monitoring.export.failed and .recovered carry.
type ExportData struct {
	Endpoint string `json:"endpoint" doc:"The collector's address"`
	Error    string `json:"error,omitempty" doc:"Why sending failed"`
}

// Besides their subject, the events of services say which module's
// service and which of its health checks they are about, as a module's own
// services have no subject and a service may have several checks, and
// those of early warnings say which warning, as one subject may have
// several.
var (
	serviceAbout = []string{"module", "service", "check"}
	warningAbout = []string{"id"}
)

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventAlertFired, Description: "An alert rule's condition held, and its alert fired.", Severity: events.SeverityWarning, Data: AlertData{}},
		{Name: EventAlertResolved, Description: "An alert that fired stopped firing.", Severity: events.SeverityInfo, Data: AlertData{}, Ends: []string{EventAlertFired}},
		{Name: EventCheckDown, Description: "A check failed as many times in a row as it allows.", Severity: events.SeverityError, Data: CheckData{}},
		{Name: EventCheckUp, Description: "A check that was down passed again.", Severity: events.SeverityInfo, Data: CheckData{}, Ends: []string{EventCheckDown}},
		{Name: EventServiceDown, Description: "A health check of a service a module runs failed twice in a row.", Severity: events.SeverityError, Data: ServiceData{}, About: serviceAbout},
		{Name: EventServiceUp, Description: "A service that was down passed its health check again.", Severity: events.SeverityInfo, Data: ServiceData{}, About: serviceAbout, Ends: []string{EventServiceDown}},
		{Name: EventWarningRaised, Description: "An early warning: a disk filling up, memory creeping up, a restart loop, a spike of errors, an attack on sign-ins, a sudden rise of outgoing mail or errors the kernel reported that can mean failing hardware.", Severity: events.SeverityWarning, Data: Warning{}, About: warningAbout},
		{Name: EventWarningCleared, Description: "What an early warning was about stopped, or someone dismissed it.", Severity: events.SeverityInfo, Data: Warning{}, About: warningAbout, Ends: []string{EventWarningRaised}},
		{Name: EventUpdatesFound, Description: "Debian's security updates are waiting to be installed that weren't before.", Severity: events.SeverityNotice, Data: UpdatesData{}},
		{Name: EventVulnerability, Description: "osv.dev knows a vulnerability in a runtime sites use that wasn't known before.", Severity: events.SeverityNotice, Data: VulnerabilityData{}},
		{Name: EventExportFailed, Description: "Metrics couldn't be sent to the OpenTelemetry collector.", Severity: events.SeverityWarning, Data: ExportData{}},
		{Name: EventExportRecovered, Description: "Metrics reach the OpenTelemetry collector again.", Severity: events.SeverityInfo, Data: ExportData{}, Ends: []string{EventExportFailed}},
	}
}
