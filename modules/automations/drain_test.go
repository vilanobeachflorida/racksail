package automations

import (
	"context"
	"fmt"
	"strings"
)

// drain runs passes until no run can go on, so tests see a run through
// without waiting for ticks.
func (m *Module) drain(ctx context.Context) {
	for range 50 {
		svc := m.services()
		if svc == nil {
			return
		}
		due, err := m.records().Due(ctx, m.clock())
		if err != nil || len(due) == 0 {
			return
		}
		before := fingerprint(due)
		m.tick(ctx)
		after, err := m.records().Due(ctx, m.clock())
		if err != nil || fingerprint(after) == before {
			return
		}
	}
}

// fingerprint says where each run is, so drain sees when a pass moved
// none of them.
func fingerprint(runs []*Run) string {
	var b strings.Builder
	for _, r := range runs {
		fmt.Fprintf(&b, "%s:%s:%d:%d;", r.ID, r.State, r.Step, len(r.Steps[min(r.Step, len(r.Steps)-1)].Logs))
	}
	return b.String()
}
