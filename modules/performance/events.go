package performance

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Events the module publishes beyond its kinds' own, such as
// performance.comparison.rolled_back, which the comparison's action
// publishes.
const (
	EventSuggestionFound   = "performance.suggestion.found"
	EventComparisonDecided = "performance.comparison.decided"
	EventAutoTuned         = "performance.profile.auto_tuned"
)

// SuggestionFound says a rule found something that matters for a site or
// a database server.
type SuggestionFound struct {
	Suggestion string `json:"suggestion" doc:"The suggestion's ID"`
	Rule       string `json:"rule" doc:"The rule that found it"`
	Title      string `json:"title" doc:"What it suggests, in English"`
	Severity   string `json:"severity" doc:"How much it matters"`
}

// ComparisonDecided says how a change measured once its window ended.
type ComparisonDecided struct {
	Target  store.ID `json:"target" doc:"The site or database server that was changed"`
	Title   string   `json:"title" doc:"What changed"`
	Verdict string   `json:"verdict" enum:"better,unchanged,worse,inconclusive" doc:"How the change compares with before"`
	// Waiting says a change that made things worse waits for a person.
	Waiting bool `json:"waiting,omitempty" doc:"Whether the change made things worse and waits for you to keep it or roll it back"`
}

// AutoTuned says auto-tune applied a suggestion.
type AutoTuned struct {
	Rule      string   `json:"rule" doc:"The rule whose suggestion was applied"`
	Title     string   `json:"title" doc:"What was changed"`
	ChangeSet store.ID `json:"changeSet" doc:"The change set that applied it, which can be undone"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventSuggestionFound, Description: "A rule found something that matters for a site or a database server, and suggests what to change.", Severity: events.SeverityNotice, Data: SuggestionFound{}},
		{Name: EventComparisonDecided, Description: "A change to a site or a database server was measured for its window and compared with before.", Severity: events.SeverityInfo, Data: ComparisonDecided{}},
		{Name: EventAutoTuned, Description: "Auto-tune applied a suggestion to a site or a database server on its own.", Severity: events.SeverityNotice, Data: AutoTuned{}},
	}
}

// publish publishes one of the module's events, logging what it couldn't.
func (m *Module) publish(ctx context.Context, e events.Event, data any) {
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
		m.log().Warn("publishing an event", "type", e.Type, "subject", e.Subject, "error", err)
	}
}
