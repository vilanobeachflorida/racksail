package ai

import (
	"context"
	"errors"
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

// HealthChecks implements modules.HealthProvider: the assistant has a
// model to answer with, and the local model service listens while it has
// a model.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "models", Check: func(ctx context.Context, svc *modules.Services) error {
			has, err := m.hasModel(ctx, svc.Store)
			if err != nil {
				return err
			}
			if !has {
				return errors.New("no provider or local model is set up, so the assistant can't answer")
			}
			return nil
		}},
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

// hasModel reports whether a provider is on or a local model is set up.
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

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Provider.Name(), Description: "An API the assistant asks: type openai for any OpenAI-compatible API (OpenAI, OpenRouter, Mistral, Groq, " +
			"Ollama, LM Studio, vLLM) with its baseUrl, anthropic or gemini, and the models it offers. The API key goes in the change's secrets, never in the spec.",
			Examples: []string{"Connect OpenRouter with the model meta-llama/llama-3.3-70b-instruct", "Add the Ollama running on this server"}},
		{Kind: Model.Name(), Description: "A local model file from the catalog, downloaded in the background and verified. The local model service " +
			"answers with the one ai.local names.", Examples: []string{"Download the small Qwen model", "Which local model answers fastest here?"}},
		{Kind: Model.Name(), Action: "speed_test", Description: "Measures how many tokens a second a downloaded model reads and writes on this server.",
			Examples: []string{"Test how fast the local model is"}},
		{Kind: Local.Name(), Description: "The local model service: which downloaded model it answers with, and its memory and CPU caps. It starts " +
			"when asked something, stops when idle and runs at the lowest priority.", Examples: []string{"Switch the local model to Llama 3.2 3B", "Cap the local model at 6 GB of memory"}},
		{Kind: Access.Name(), Description: "What one account's people may do with the assistant: the providers they may use, local models only, " +
			"and a monthly token budget beside their hosting plan's.", Examples: []string{"Let the account acme use only local models", "Give acme a budget of 2 million tokens a month"}},
	}
}
