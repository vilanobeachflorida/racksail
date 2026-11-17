package automations

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// stuckAfter is how long a run may be due without the engine moving it
// on before the health check says so.
const stuckAfter = 10 * time.Minute

// HealthChecks implements modules.HealthProvider: the engine looks at runs
// often, and none that is due waits for it for long.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{{
		Name: "engine",
		Check: func(ctx context.Context, svc *modules.Services) error {
			now := m.clock()
			m.mu.Lock()
			last, running := m.lastTick, m.stop != nil
			m.mu.Unlock()
			if running && !last.IsZero() && now.Sub(last) > stuckAfter {
				return fmt.Errorf("the engine last looked at runs %s ago", now.Sub(last).Round(time.Second))
			}
			due, err := m.records().Due(ctx, now.Add(-stuckAfter))
			if err != nil {
				return err
			}
			var stuck []string
			for _, r := range due {
				since := r.Queued
				if r.State == RunWaiting {
					since = r.Wake
				}
				if r.State != RunQueued && now.Sub(since) > stuckAfter {
					stuck = append(stuck, r.WorkflowName+" ("+string(r.ID)+")")
				}
			}
			if len(stuck) > 0 {
				sort.Strings(stuck)
				return fmt.Errorf("runs due for over ten minutes that haven't moved on: %s", strings.Join(stuck, ", "))
			}
			return nil
		},
	}}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Workflow.Name(), Description: "A workflow runs steps when its triggers fire: a schedule (cron fields, @daily or @every 15m), events " +
			"(types such as web.site.unreachable, with a filter expression over event), a signed webhook, or by hand. Steps are action (a change " +
			"through the change pipeline: create, update, delete or a kind's action), read (resources the workflow may read), condition, wait, " +
			"approval, notify and recipe. Text may hold {{ expressions }} in CEL over inputs, vars, steps.<id>.result, trigger and event; set " +
			"stores a step's result in variables. Runs act as the workflow: identity.permissions names what they may change, which can't go " +
			"beyond what the person saving it may do. Notify steps, approvers and onFailure reach only people who may see the workflow: an " +
			"account's workflow emails only its own people, a reseller's tells people rather than addresses, and notification channels are " +
			"for the server's own workflows. To write one from plain words, draft the spec, show it, then create it with dryRun first " +
			"so the person sees the change set, and offer a dry run of the workflow before its first real run.",
			Examples: []string{"Every night at 3, update WordPress on the staging site, check it, then push it to production after I approve",
				"Tell me on the ops channel when a site goes down", "Restore last night's backup of the shop database into a scratch database every month and check it",
				"Pause the nightly updates workflow"}},
		{Kind: Workflow.Name(), Action: "run", Description: "Starts a run now with inputs; dryRun goes through every step without changing anything, " +
			"previewing each change, passing waits and approvals at once and notifying nobody. listAutomationsRuns and getAutomationsRun show runs with their logs.",
			Examples: []string{"Run the nightly updates now", "Do a dry run of the certificate watch", "Why did last night's run fail?"}},
		{Kind: Workflow.Name(), Action: "approve", Description: "Lets a run waiting at an approval step go on; only the approvers it names may, when it names any.",
			Examples: []string{"Approve the pending production push"}},
		{Kind: Workflow.Name(), Action: "reject", Description: "Ends a run waiting at an approval step as rejected.",
			Examples: []string{"Reject the pending production push"}},
		{Kind: Workflow.Name(), Action: "cancel", Description: "Stops a queued, running or waiting run before its next step.",
			Examples: []string{"Cancel the run that is waiting"}},
		{Kind: Workflow.Name(), Description: "A webhook trigger has no address until makeAutomationsWebhookAddress makes one, as a change to preview: " +
			"the signed address is a credential, shown once to the person who made it and never kept where others read it. Making a new one stops " +
			"the old address, as when it leaked.",
			Examples: []string{"The webhook address leaked, give it a new one", "Make an address for the deploy webhook"}},
		{Description: "Workflows are moved between panels as YAML: exportAutomationsWorkflow writes one, importAutomationsWorkflow brings one in " +
			"as a change set to preview. The marketplace's automation templates install ready-made workflows.",
			Examples: []string{"Export the nightly updates workflow as YAML", "Which automation templates are there?"}},
	}
}

// monitor gives the monitoring module the module's metrics. Workflows run
// inside the panel, so there are no targets to watch.
type monitor struct{ m *Module }

func (*monitor) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	return []capabilities.MonitoringTarget{}, nil
}

// Collect returns how many workflows there are, on and paused, the runs
// going on by state, and how the last day's runs ended.
func (mon *monitor) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := mon.m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	return mon.m.collect(ctx, svc)
}

func (m *Module) collect(ctx context.Context, svc *modules.Services) ([]capabilities.MetricSample, error) {
	workflows, err := allWorkflows(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	on, paused := 0, 0
	for _, wf := range workflows {
		if wf.Spec.Disabled {
			paused++
		} else {
			on++
		}
	}
	out := []capabilities.MetricSample{
		{Name: "racksail_automations_workflows", Help: "How many workflows there are, by whether they are paused.", Labels: map[string]string{"state": "active"}, Value: float64(on)},
		{Name: "racksail_automations_workflows", Help: "How many workflows there are, by whether they are paused.", Labels: map[string]string{"state": "paused"}, Value: float64(paused)},
	}
	open, err := m.records().Open(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{RunQueued: 0, RunRunning: 0, RunWaiting: 0}
	approvals := 0
	for _, r := range open {
		counts[r.State]++
		if r.Waiting != nil && r.Waiting.Reason == "approval" {
			approvals++
		}
	}
	for _, state := range []string{RunQueued, RunRunning, RunWaiting} {
		out = append(out, capabilities.MetricSample{Name: "racksail_automations_runs_open", Help: "How many runs are going on, by state.",
			Labels: map[string]string{"state": state}, Value: float64(counts[state])})
	}
	out = append(out, capabilities.MetricSample{Name: "racksail_automations_approvals_waiting", Help: "How many runs wait for someone to approve them.", Value: float64(approvals)})
	ended := map[string]int{RunSucceeded: 0, RunFailed: 0, RunCanceled: 0, RunRejected: 0, RunSkipped: 0}
	since := m.clock().Add(-24 * time.Hour)
	cursor := ""
	for range 20 {
		runs, next, err := m.records().Runs(ctx, runQuery{Limit: 200, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		stop := false
		for _, r := range runs {
			if r.Queued.Before(since) {
				stop = true
				break
			}
			if finished(r.State) {
				ended[r.State]++
			}
		}
		if stop || next == "" {
			break
		}
		cursor = next
	}
	for _, state := range []string{RunSucceeded, RunFailed, RunCanceled, RunRejected, RunSkipped} {
		out = append(out, capabilities.MetricSample{Name: "racksail_automations_runs_last_day", Help: "How the runs of the last day ended, by state.",
			Labels: map[string]string{"state": state}, Value: float64(ended[state])})
	}
	return out, nil
}
