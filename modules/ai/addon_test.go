package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// addonModels answers provide.ai calls as an add-on's provider would,
// through the Caller the add-on runtime opens to.
type addonModels struct {
	mu       sync.Mutex
	settings []map[string]string
	requests []hooks.AIChatRequest
	// answers are given in order, the last again once they run out.
	answers []hooks.AIChatAnswer
	err     error
}

type addonCaller struct {
	a        *addonModels
	settings map[string]string
}

func (c addonCaller) Call(_ context.Context, method string, in, out any) error {
	c.a.mu.Lock()
	defer c.a.mu.Unlock()
	if method != hooks.MethodAIChat {
		return errors.New("no such method: " + method)
	}
	c.a.settings = append(c.a.settings, c.settings)
	c.a.requests = append(c.a.requests, in.(hooks.AIChatRequest))
	if c.a.err != nil {
		return c.a.err
	}
	answer := c.a.answers[min(len(c.a.requests), len(c.a.answers))-1]
	raw, _ := json.Marshal(answer)
	return json.Unmarshal(raw, out)
}

func (te *testEnv) installAddonModels(name string) *addonModels {
	te.t.Helper()
	a := &addonModels{}
	if err := te.e.Hooks.Registry.Register(hooks.Registration{
		Point: hooks.ProvideAI, Kind: hooks.Provide, Owner: "addon:" + name,
		Provider: &hooks.Provider{Name: name, Title: "Acme models", Description: "Models from Acme's own API.", Open: func(_ context.Context, settings json.RawMessage) (any, error) {
			var s map[string]string
			if err := json.Unmarshal(settings, &s); err != nil {
				return nil, err
			}
			return addonCaller{a: a, settings: s}, nil
		}},
	}); err != nil {
		te.t.Fatal(err)
	}
	return a
}

// An add-on's provider is listed beside the APIs the assistant speaks,
// and the assistant asks it through the hook registry with its settings
// and API key, the tools it offers and the conversation so far.
func TestAddonProvider(t *testing.T) {
	te := newTestEnv(t)
	acme := te.installAddonModels("acme")
	acme.answers = []hooks.AIChatAnswer{{
		Text:      "Let me find the tools for that.",
		ToolCalls: []hooks.AIToolCall{{ID: "call_1", Name: toolFindTools, Arguments: json.RawMessage(`{"query":"accounts"}`)}},
		Usage:     hooks.AIUsage{Input: 900, Output: 12},
	}, {
		Text: "You have one account.", Usage: hooks.AIUsage{Input: 1000, Output: 6},
	}}

	c, body := te.do("admin", http.MethodGet, "/api/v1/ai/provider-types", nil)
	var types struct{ Types []ProviderType }
	if err := json.Unmarshal(body, &types); c != http.StatusOK || err != nil {
		t.Fatalf("provider types = %d %s", c, body)
	}
	if len(types.Types) != 4 || types.Types[0].Type != TypeOpenAI || types.Types[3] != (ProviderType{Type: TypeAddon, Addon: "acme", Title: "Acme models", Description: "Models from Acme's own API.", Owner: "acme"}) {
		t.Errorf("provider types = %+v", types.Types)
	}
	if c, _ := te.do("owner", http.MethodGet, "/api/v1/ai/provider-types", nil); c != http.StatusForbidden {
		t.Errorf("an account's owner listed provider types: %d", c)
	}

	te.e.MustApply(t, changeset.Request{Title: "Connect Acme", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Provider.Name(), Scope: store.ServerScope(),
		Spec:    modulestest.JSON(t, ProviderSpec{Name: "acme", Type: TypeAddon, Addon: "acme", Settings: map[string]string{"region": "eu"}, Models: []string{"large-2"}}),
		Secrets: map[string]string{"apiKey": "acme-key"},
	}}})
	provs, _, err := Provider.List(ctx, te.e.Store, store.Query{Kind: Provider.Name()})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range provs {
		if p.Spec.Name == "acme" && (p.Status.Phase != store.PhaseReady || p.Status.Endpoint != "" || p.Status.Message != "Offers 1 model through the add-on's provider acme.") {
			t.Errorf("the add-on's provider = %+v", p.Status)
		}
	}

	te.m.mu.Lock()
	te.m.chatters = nil
	te.m.mu.Unlock()
	conv := te.conversation("admin", ModeAsk)
	d := te.ask("admin", conv.ID, map[string]any{"text": "Is the shop up?", "model": "acme/large-2"})
	if len(acme.requests) == 0 {
		t.Fatalf("the add-on wasn't asked: %+v", d.Messages)
	}
	req, settings := acme.requests[0], acme.settings[0]
	if settings["region"] != "eu" || settings["apiKey"] != "acme-key" {
		t.Errorf("the add-on's settings = %v", settings)
	}
	if req.Model != "large-2" || req.System == "" || req.MaxTokens <= 0 || req.Messages[len(req.Messages)-1].Content == "" {
		t.Errorf("the request = %+v", req)
	}
	if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "Is the shop up?") {
		t.Errorf("the question = %q", req.Messages[len(req.Messages)-1].Content)
	}
	offered := map[string]bool{}
	for _, tool := range req.Tools {
		offered[tool.Name] = len(tool.Schema) > 0
	}
	if !offered[toolFindTools] || !offered[toolSearchDocs] {
		t.Errorf("the tools offered = %+v", req.Tools)
	}
	// The call ran, and its result went back to the add-on in the next
	// round.
	if len(acme.requests) != 2 {
		t.Fatalf("the tool's result never went back: %d rounds", len(acme.requests))
	}
	second := acme.requests[1]
	var answered bool
	for _, msg := range second.Messages {
		if msg.Role == "tool" && msg.ToolCallID == "call_1" {
			answered = true
		}
	}
	if !answered {
		t.Errorf("the second round = %+v", second.Messages)
	}
	if lastText(d) != "You have one account." {
		t.Errorf("the answer = %q", lastText(d))
	}
	var used Usage
	for _, msg := range d.Messages {
		if msg.Role == RoleAssistant && msg.Usage != nil {
			used.Input += msg.Usage.Input
			used.Output += msg.Usage.Output
		}
	}
	if used != (Usage{Input: 1900, Output: 18}) {
		t.Errorf("the tokens counted = %+v", used)
	}

	// What the add-on fails with is the provider's error.
	acme.mu.Lock()
	acme.err = &i18n.Error{Code: "addons.provider_failed", Status: http.StatusTooManyRequests, Message: "The Acme quota is spent."}
	acme.mu.Unlock()
	te.ask("admin", conv.ID, map[string]any{"text": "Again?", "model": "acme/large-2"})
	if se := lastFailure(te, conv.ID); se == nil || se.Code != "ai.provider_failed" || !strings.Contains(se.Message, "The Acme quota is spent.") {
		t.Errorf("the add-on's failure = %+v", se)
	}

	// Once the add-on is gone, its provider says so and can't be asked.
	te.e.Hooks.Registry.Unregister("addon:acme")
	te.ask("admin", conv.ID, map[string]any{"text": "Still there?", "model": "acme/large-2"})
	if se := lastFailure(te, conv.ID); se == nil || se.Code != "ai.addon_provider" {
		t.Errorf("asking a removed add-on = %+v", se)
	}
}

// lastFailure is why the latest answer in a conversation failed.
func lastFailure(te *testEnv, conv store.ID) *StreamError {
	evs, _, _ := te.m.chat.streamOf(conv).after(0)
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Type == "state" && evs[i].State == "failed" {
			return evs[i].Error
		}
	}
	return nil
}

// An add-on's provider names its add-on and has no address, and only it
// takes settings, whose names the add-on can read.
func TestAddonProviderValidation(t *testing.T) {
	good := ProviderSpec{Name: "acme", Type: TypeAddon, Addon: "acme", Models: []string{"large-2"}, Settings: map[string]string{"region": "eu"}}
	if err := validateProvider(good); err != nil {
		t.Fatalf("a good provider was refused: %v", err)
	}
	for name, change := range map[string]func(s *ProviderSpec){
		"no add-on":        func(s *ProviderSpec) { s.Addon = "" },
		"an address":       func(s *ProviderSpec) { s.BaseURL = "https://acme.example.com" },
		"the key's name":   func(s *ProviderSpec) { s.Settings = map[string]string{"apiKey": "x"} },
		"a bad name":       func(s *ProviderSpec) { s.Settings = map[string]string{"a b": "x"} },
		"two lines":        func(s *ProviderSpec) { s.Settings = map[string]string{"region": "eu\nus"} },
		"a long value":     func(s *ProviderSpec) { s.Settings = map[string]string{"region": strings.Repeat("x", maxSetting+1)} },
		"settings for one": func(s *ProviderSpec) { s.Type = TypeOpenAI },
		"another type":     func(s *ProviderSpec) { s.Type = "acme" },
	} {
		s := good
		s.Settings = map[string]string{"region": "eu"}
		change(&s)
		if err := validateProvider(s); err == nil {
			t.Errorf("%s: %+v was taken", name, s)
		}
	}
	openai := ProviderSpec{Name: "openai", Type: TypeOpenAI, Addon: "acme", Models: []string{"gpt-4o"}}
	if err := validateProvider(openai); !ErrAddonOnly.Is(err) {
		t.Errorf("an OpenAI provider with an add-on = %v", err)
	}
}

// A provider whose add-on isn't installed is kept, degraded, saying so.
func TestAddonProviderWithoutAddon(t *testing.T) {
	te := newTestEnv(t)
	if _, err := te.e.Submit(t, changeset.Request{Title: "Connect Acme", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Provider.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ProviderSpec{Name: "acme", Type: TypeAddon, Addon: "acme", Models: []string{"large-2"}}),
	}}}); err != nil {
		t.Fatal(err)
	}
	te.e.Settle(t)
	provs, _, err := Provider.List(ctx, te.e.Store, store.Query{Kind: Provider.Name()})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range provs {
		if p.Spec.Name == "acme" {
			found = true
			if p.Status.Phase != store.PhaseDegraded || p.Status.Code != "ai.addon_provider" || !strings.Contains(p.Status.Message, "No add-on provides models as acme") {
				t.Errorf("a provider without its add-on = %+v", p.Status)
			}
		}
	}
	if !found {
		t.Error("the provider wasn't kept")
	}
}
