package ai

import (
	"context"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// meterTokens is the hosting meter of the assistant's tokens, which plans
// give accounts a monthly budget of.
const meterTokens = "ai.tokens"

// monitor is what monitoring watches of the assistant: the local model
// service while it has a model, and the tokens used this month.
type monitor struct{ m *Module }

func (mo *monitor) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	local, err := singleLocal(ctx, rd)
	if err != nil || local == nil || local.Deleted() || local.Spec.Model == "" {
		return nil, err
	}
	return []capabilities.MonitoringTarget{{
		Name: "Local model service", Resource: local.ID, Kind: Local.Name(), Scope: store.ServerScope(),
		Units:     llamaUnits,
		Checks:    []reconcile.HealthCheck{{Name: "The local model service listens", Type: reconcile.CheckUnit, Target: llamaUnits[0]}},
		DependsOn: []store.ID{local.Spec.Model},
	}}, nil
}

func (mo *monitor) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	rows, err := mo.m.records().Usage(ctx, monthStart(mo.m.clock()), nil)
	if err != nil {
		return nil, err
	}
	var in, out float64
	for _, r := range rows {
		in += float64(r.Input)
		out += float64(r.Output)
	}
	return []capabilities.MetricSample{
		{Name: "racksail_ai_tokens_month", Help: "Tokens the assistant read and wrote this month.", Labels: map[string]string{"direction": "input"}, Value: in},
		{Name: "racksail_ai_tokens_month", Help: "Tokens the assistant read and wrote this month.", Labels: map[string]string{"direction": "output"}, Value: out},
		{Name: "racksail_ai_answers_running", Help: "Answers the assistant is writing now.", Value: float64(mo.m.chat.running())},
	}, nil
}

// usageReporter measures the tokens each account's people used this
// month, which hosting plans limit.
type usageReporter struct{ m *Module }

func (u *usageReporter) Meters() []capabilities.UsageMeter {
	return []capabilities.UsageMeter{{
		Name: meterTokens, Title: "Assistant budget", Unit: capabilities.UsageCount,
		Description: "Tokens the account's assistant used this month.",
	}}
}

func (u *usageReporter) Usage(ctx context.Context, rd store.Reader, account store.ID) ([]capabilities.UsageMeasurement, error) {
	now := u.m.clock()
	n, err := u.m.records().Tokens(ctx, account, monthStart(now))
	if err != nil {
		return nil, err
	}
	return []capabilities.UsageMeasurement{{Meter: meterTokens, Value: n, At: now}}, nil
}

// HealthChecks implements modules.HealthProvider: the local model service
// listens while it has a model. Providers run elsewhere, and an assistant
// without a model yet is a state its settings, status and screens show,
// not a failure, so neither fails the panel's health.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "local", Check: func(ctx context.Context, svc *modules.Services) error {
			local, err := singleLocal(ctx, svc.Store)
			if err != nil || local == nil || local.Spec.Model == "" || svc.Agent == nil {
				return err
			}
			st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: llamaUnits[0]}, agent.CallOptions{})
			if err != nil {
				return err
			}
			if !st.Active() {
				return fmt.Errorf("the local model service doesn't listen: %s is %s", llamaUnits[0], st.ActiveState)
			}
			return nil
		}},
	}
}

// localDown reports whether the local model service can't answer: it was
// set up, but its socket doesn't listen, or what the socket starts, the
// proxy or llama.cpp, failed, as when a library llama.cpp needs is missing.
// One that sleeps until it is asked isn't down, nor one that is being set
// up, nor one whose units the agent can't say anything of.
func localDown(ctx context.Context, svc *modules.Services) bool {
	if svc.Agent == nil {
		return false
	}
	local, err := singleLocal(ctx, svc.Store)
	if err != nil || local == nil || local.Deleted() || local.Spec.Model == "" || local.Status.Socket == "" {
		return false
	}
	list, err := agent.ListUnits.Call(ctx, svc.Agent, agent.ListUnitsInput{Patterns: llamaUnits}, agent.CallOptions{})
	if err != nil {
		return false
	}
	listens := false
	for _, u := range list.Units {
		if u.Failed() {
			return true
		}
		listens = listens || (u.Name == llamaUnits[0] && u.Active())
	}
	return !listens
}

// hasModel reports whether a provider is on or a local model is set up,
// which the assistant's status says.
func (m *Module) hasModel(ctx context.Context, rd store.Reader) (bool, error) {
	provs, _, err := Provider.List(ctx, rd, store.Query{Kind: Provider.Name(), Limit: 100})
	if err != nil {
		return false, err
	}
	for _, p := range provs {
		if !p.Spec.Disabled && !p.Deleted() {
			return true, nil
		}
	}
	local, err := singleLocal(ctx, rd)
	return err == nil && local != nil && local.Spec.Model != "", err
}
