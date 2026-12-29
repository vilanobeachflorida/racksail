package automations

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Events the module publishes beyond its kind's own.
const (
	EventRunStarted        = "automations.run.started"
	EventRunSucceeded      = "automations.run.succeeded"
	EventRunFailed         = "automations.run.failed"
	EventRunCanceled       = "automations.run.canceled"
	EventRunSkipped        = "automations.run.skipped"
	EventApprovalRequested = "automations.approval.requested"
	EventApprovalExpired   = "automations.approval.expired"
)

// RunEvent says what became of a run.
type RunEvent struct {
	Run      store.ID `json:"run" doc:"The run"`
	Workflow string   `json:"workflow" doc:"The workflow's name"`
	Trigger  string   `json:"trigger" doc:"What started it: schedule, event, webhook or manual"`
	State    string   `json:"state" doc:"Where the run is"`
	DryRun   bool     `json:"dryRun,omitempty" doc:"Whether it is a dry run"`
	Step     string   `json:"step,omitempty" doc:"The step it is at, or failed at"`
	Message  string   `json:"message,omitempty" doc:"What went wrong"`
	Duration string   `json:"duration,omitempty" doc:"How long it took"`
}

// ApprovalEvent says a run waits for a decision, or waited too long. It
// leaves out what the step asks, which may carry the run's inputs and
// variables: anyone who reads events would read it, while the run itself
// shows it only to those who may read the workflow's runs.
type ApprovalEvent struct {
	Run       store.ID   `json:"run" doc:"The run"`
	Workflow  string     `json:"workflow" doc:"The workflow's name"`
	Step      string     `json:"step" doc:"The approval step"`
	Approvers []store.ID `json:"approvers,omitempty" doc:"Who may decide; anyone with the approve permission when empty"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventRunStarted, Description: "A workflow's run started.", Severity: events.SeverityInfo, Data: RunEvent{}},
		{Name: EventRunSucceeded, Description: "A workflow's run went through every step.", Severity: events.SeverityInfo, Data: RunEvent{}},
		{Name: EventRunFailed, Description: "A workflow's run failed, timed out or was rejected.", Severity: events.SeverityError, Data: RunEvent{}},
		{Name: EventRunCanceled, Description: "Someone canceled a workflow's run.", Severity: events.SeverityNotice, Data: RunEvent{}},
		{Name: EventRunSkipped, Description: "A run didn't start: the workflow's concurrency limit or a hook held it back, or it was too late to stop the server.", Severity: events.SeverityNotice, Data: RunEvent{}},
		{Name: EventApprovalRequested, Description: "A workflow's run waits for someone to approve or reject it.", Severity: events.SeverityNotice, Data: ApprovalEvent{}},
		{Name: EventApprovalExpired, Description: "Nobody decided on a run waiting for approval in time, so it failed.", Severity: events.SeverityWarning, Data: ApprovalEvent{}},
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
