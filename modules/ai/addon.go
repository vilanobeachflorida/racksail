package ai

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// addonKeySetting is the setting an add-on's provider gets its API key
// as, from the secret the provider keeps.
const addonKeySetting = "apiKey"

// openAddon connects the add-on provider a model is of: through the hook
// registry, with the provider's settings and its API key among them.
func (m *Module) openAddon(ctx context.Context, r resolvedModel, key string) (Chatter, error) {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return nil, ErrAddonProvider.New("addon", r.Addon)
	}
	reg, ok := svc.Hooks.Registry.Provider(hooks.ProvideAI, r.Addon)
	if !ok {
		return nil, ErrAddonProvider.New("addon", r.Addon)
	}
	settings := maps.Clone(r.Settings)
	if settings == nil {
		settings = map[string]string{}
	}
	if key != "" {
		settings[addonKeySetting] = key
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	v, err := reg.Provider.Open(ctx, raw)
	if err != nil {
		return nil, err
	}
	var p hooks.AIProvider
	switch t := v.(type) {
	case hooks.AIProvider:
		p = t
	case auth.Caller:
		p = hooks.RemoteAIProvider(t)
	default:
		return nil, ErrAddonProvider.New("addon", r.Addon)
	}
	return &addonChatter{name: r.Provider, p: p}, nil
}

// addonProvides reports whether an add-on provides models as name.
func (m *Module) addonProvides(name string) bool {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return false
	}
	_, ok := svc.Hooks.Registry.Provider(hooks.ProvideAI, name)
	return ok
}

// addonChatter asks an add-on's provider. The add-on answers a round
// whole, so its text comes at once rather than as it is written.
type addonChatter struct {
	name string
	p    hooks.AIProvider
}

func (a *addonChatter) Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResult, error) {
	in := hooks.AIChatRequest{Model: req.Model, System: req.System, MaxTokens: req.MaxTokens}
	if in.MaxTokens <= 0 {
		in.MaxTokens = defaultMaxTokens
	}
	for _, msg := range req.Messages {
		out := hooks.AIMessage{Role: msg.Role, Content: msg.Content, ToolCallID: msg.ToolCallID, Name: msg.Name}
		for _, c := range msg.ToolCalls {
			out.ToolCalls = append(out.ToolCalls, hooks.AIToolCall{ID: c.ID, Name: c.Name, Arguments: argumentsOrEmpty(c.Arguments)})
		}
		in.Messages = append(in.Messages, out)
	}
	for _, t := range req.Tools {
		in.Tools = append(in.Tools, hooks.AITool{Name: t.Name, Description: t.Description, Schema: t.Schema})
	}
	ans, err := a.p.Chat(ctx, in)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return ChatResult{}, err
		}
		return ChatResult{}, &ProviderError{Provider: a.name, Status: http.StatusBadGateway, Message: i18n.From(err).Message}
	}
	res := ChatResult{Text: ans.Text, Usage: Usage{Input: ans.Usage.Input, Output: ans.Usage.Output}, Stop: ans.Stop}
	for _, c := range ans.ToolCalls {
		res.ToolCalls = append(res.ToolCalls, ToolCall{ID: c.ID, Name: c.Name, Arguments: c.Arguments})
	}
	if res.Text != "" && onText != nil {
		onText(res.Text)
	}
	return res, nil
}

// ProviderType is a kind of provider the assistant can ask: an API it
// speaks itself, or a provider an add-on adds.
type ProviderType struct {
	Type        string `json:"type" enum:"openai,anthropic,gemini,addon" doc:"The provider's type, as a provider's settings give it"`
	Addon       string `json:"addon,omitempty" doc:"For an add-on's provider, its name, which a provider's settings give as addon"`
	Title       string `json:"title" doc:"What it is called"`
	Description string `json:"description,omitempty" doc:"What it is"`
	// Owner is the add-on whose provider it is.
	Owner string `json:"owner,omitempty" doc:"The add-on that adds it"`
}

type providerTypesOutput struct {
	Body struct {
		Types []ProviderType `json:"types" doc:"The APIs the assistant speaks, then the providers add-ons add"`
	}
}

// builtinTypes are the APIs the assistant speaks itself.
var builtinTypes = []ProviderType{
	{Type: TypeOpenAI, Title: "OpenAI-compatible", Description: "OpenAI, and any API that speaks its chat completions: OpenRouter, Mistral, Groq, Ollama, LM Studio and vLLM among them."},
	{Type: TypeAnthropic, Title: "Anthropic", Description: "Anthropic's Messages API."},
	{Type: TypeGemini, Title: "Google Gemini", Description: "Google's Gemini API."},
}

// registerProviderTypes adds listing the kinds of providers, the add-ons'
// beside the built-in ones.
func (m *Module) registerProviderTypes(a huma.API, svc *modules.Services, base string) {
	read := auth.KindPermission(Provider.Name(), "read")
	op := huma.Operation{OperationID: "listAiProviderTypes", Method: http.MethodGet, Path: base + "/provider-types", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "List the kinds of model providers",
		Description: "Lists the APIs the assistant speaks itself, OpenAI-compatible, Anthropic and Google Gemini, then the model providers installed add-ons add, " +
			"which a provider of the addon type names by their name."}
	api.Describe(&op, api.Info{Kind: Provider.Name(), Operation: "types", Permission: string(read), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*providerTypesOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, read, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		out := &providerTypesOutput{}
		out.Body.Types = slices.Clone(builtinTypes)
		var added []ProviderType
		if svc.Hooks != nil && svc.Hooks.Registry != nil {
			for _, reg := range svc.Hooks.Registry.Providers(hooks.ProvideAI) {
				added = append(added, ProviderType{Type: TypeAddon, Addon: reg.Provider.Name, Title: reg.Provider.Title,
					Description: reg.Provider.Description, Owner: strings.TrimPrefix(reg.Owner, "addon:")})
			}
		}
		slices.SortStableFunc(added, func(x, y ProviderType) int { return strings.Compare(x.Title, y.Title) })
		out.Body.Types = append(out.Body.Types, added...)
		return out, nil
	})
}
