package setupapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Event types of the setup wizard. What its steps set up publishes the
// events of its own kinds; these say what became of the wizard itself.
var (
	WizardFinished = events.Type{
		Name: "core.setup.finished", Severity: events.SeverityNotice,
		Description: "An admin finished or closed the setup wizard, so the panel stops offering it.",
		Data:        SetupEvent{},
	}
	WizardReopened = events.Type{
		Name: "core.setup.reopened", Severity: events.SeverityInfo,
		Description: "The setup wizard was offered again.",
		Data:        SetupEvent{},
	}
	StepSkipped = events.Type{
		Name: "core.setup.step_skipped", Severity: events.SeverityInfo,
		Description: "An admin skipped a step of the setup wizard, leaving what it sets up, such as backups or where alerts go, as it was.",
		Data:        SetupEvent{},
	}
)

// EventTypes lists the wizard's event types.
var EventTypes = []events.Type{WizardFinished, WizardReopened, StepSkipped}

func init() {
	for _, t := range EventTypes {
		events.RegisterType(t)
	}
}

// SetupEvent is the data of the wizard's events: the step skipped, and
// what became of each step.
type SetupEvent struct {
	Step    string   `json:"step,omitempty" doc:"The step skipped"`
	Done    []string `json:"done,omitempty" doc:"The wizard's steps done"`
	Skipped []string `json:"skipped,omitempty" doc:"The wizard's steps skipped"`
	Todo    []string `json:"todo,omitempty" doc:"The wizard's steps neither done nor skipped"`
}

// stateWords say a step's state in a summary.
var stateWords = map[string]string{StateDone: "done", StateSkipped: "skipped", StateTodo: "to do"}

// summarize says in English what a change to the progress does.
func summarize(c SetupProgressChange) string {
	var out string
	switch {
	case c.Finished != nil && *c.Finished:
		out = "Finished the setup wizard"
	case c.Finished != nil:
		out = "Offered the setup wizard again"
	default:
		out = "Marked the setup wizard's steps"
	}
	marks := make([]string, 0, len(c.Steps))
	for _, s := range c.Steps {
		marks = append(marks, s.ID+" "+stateWords[s.State])
	}
	if len(marks) > 0 {
		out += ": " + strings.Join(marks, ", ")
	}
	return out
}

// outcome lists what became of each step.
func outcome(p SetupProgress) SetupEvent {
	var e SetupEvent
	for _, s := range p.Steps {
		switch s.State {
		case StateDone:
			e.Done = append(e.Done, s.ID)
		case StateSkipped:
			e.Skipped = append(e.Skipped, s.ID)
		default:
			e.Todo = append(e.Todo, s.ID)
		}
	}
	return e
}

// record keeps a saved change in the audit log, and publishes what became
// of the wizard: finished, offered again, or a step skipped. The progress
// is saved by then, so what can't be recorded is logged rather than
// failing the request.
func (e *extension) record(ctx context.Context, c SetupProgressChange, before, after SetupProgress) {
	if len(c.Steps) == 0 && c.Finished == nil {
		return
	}
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if e.svc.Audit != nil {
		details, _ := json.Marshal(c)
		err := e.svc.Audit.Record(ctx, events.AuditRecord{
			Actor: *actor, Action: string(PermManage), Scope: store.ServerScope(), Outcome: events.OutcomeSuccess,
			Summary: summarize(c), Details: details, RequestID: events.RequestID(ctx),
		})
		if err != nil {
			e.warn("recording in the audit log", "action", string(PermManage), "error", err)
		}
	}
	steps := outcome(after)
	for _, s := range after.Steps {
		i := stepIndex(before, s.ID)
		if s.State == StateSkipped && (i < 0 || before.Steps[i].State != StateSkipped) {
			data := steps
			data.Step = s.ID
			e.publish(ctx, actor, StepSkipped, fmt.Sprintf("The %s step of the setup wizard was skipped.", s.ID), data)
		}
	}
	switch {
	case after.Finished && !before.Finished:
		e.publish(ctx, actor, WizardFinished, fmt.Sprintf("The setup wizard was finished, with %d of its %d steps done.", len(steps.Done), len(after.Steps)), steps)
	case before.Finished && !after.Finished:
		e.publish(ctx, actor, WizardReopened, "The setup wizard is offered again.", steps)
	}
}

func stepIndex(p SetupProgress, id string) int {
	for i, s := range p.Steps {
		if s.ID == id {
			return i
		}
	}
	return -1
}

func (e *extension) publish(ctx context.Context, actor *auth.Actor, t events.Type, message string, data SetupEvent) {
	if e.svc.Events == nil {
		return
	}
	raw, _ := json.Marshal(data)
	ev := events.Event{Type: t.Name, Severity: t.Severity, Scope: store.ServerScope(), Actor: actor, Message: message, Data: raw}
	if err := e.svc.Events.Publish(ctx, ev); err != nil {
		e.warn("publishing an event", "type", t.Name, "error", err)
	}
}

func (e *extension) warn(msg string, args ...any) {
	if e.svc.Log != nil {
		e.svc.Log.Warn(msg, args...)
	}
}
