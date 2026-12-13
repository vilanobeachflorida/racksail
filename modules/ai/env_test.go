package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var ctx = context.Background()

// scripted is the provider of the evaluation suite: each round of an
// answer is a function of what the model was sent.
type scripted struct {
	mu     sync.Mutex
	rounds []func(req ChatRequest) ChatResult
	seen   []ChatRequest
	models []resolvedModel
}

func (s *scripted) script(rounds ...func(req ChatRequest) ChatResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rounds = append(s.rounds, rounds...)
}

func (s *scripted) Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResult, error) {
	s.mu.Lock()
	s.seen = append(s.seen, req)
	var round func(ChatRequest) ChatResult
	if len(s.rounds) > 0 {
		round, s.rounds = s.rounds[0], s.rounds[1:]
	}
	s.mu.Unlock()
	res := ChatResult{Text: "Done."}
	if round != nil {
		res = round(req)
	}
	if onText != nil && res.Text != "" {
		for _, word := range strings.SplitAfter(res.Text, " ") {
			onText(word)
		}
	}
	if err := ctx.Err(); err != nil {
		return ChatResult{}, err
	}
	return res, nil
}

// say answers with text alone.
func say(text string) func(ChatRequest) ChatResult {
	return func(ChatRequest) ChatResult { return ChatResult{Text: text, Usage: Usage{Input: 100, Output: 20}} }
}

// use calls one tool.
func use(name string, args any) func(ChatRequest) ChatResult {
	return func(ChatRequest) ChatResult {
		raw, _ := json.Marshal(args)
		return ChatResult{ToolCalls: []ToolCall{{ID: callID(len(name)), Name: name, Arguments: raw}}, Usage: Usage{Input: 100, Output: 10}}
	}
}

// standIns are the modules the assistant uses, hosting with its plans.
func standIns(plans *capabilitiestest.Plans) []modules.Module {
	return []modules.Module{
		modulestest.StandIn("hosting", capabilities.Plans.Provide(plans)),
		modulestest.StandIn("web"), modulestest.StandIn("mail"), modulestest.StandIn("dns"),
		modulestest.StandIn("databases"), modulestest.StandIn("monitoring"),
		modulestest.StandIn("marketplace"),
	}
}

// testAuth signs requests in by the X-Test-Actor header.
type testAuth struct{ actors map[string]*auth.Actor }

func (a testAuth) Authenticate(ctx context.Context, r *http.Request) (*auth.Actor, error) {
	actor, ok := a.actors[r.Header.Get("X-Test-Actor")]
	if !ok {
		return nil, nil
	}
	return actor.Clone(), nil
}

// testEnv is a panel with the assistant on, a provider, an account, its
// owner and the server's admin, and the scripted provider.
type testEnv struct {
	t       *testing.T
	e       *modulestest.Env
	m       *Module
	h       http.Handler
	plans   *capabilitiestest.Plans
	chat    *scripted
	account store.ID
	// actors are who requests sign in as, by their X-Test-Actor name.
	actors map[string]*auth.Actor
	// patience is how long an answer may take; a real model's take
	// minutes where the scripted provider's take milliseconds.
	patience time.Duration
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWith(t, modulestest.Options{})
}

// newTestEnvWith is newTestEnv with the panel's options, such as kinds
// that stand in for other modules', and modules that take the place of
// the stand-ins with their IDs.
func newTestEnvWith(t *testing.T, opts modulestest.Options, fakes ...modules.Module) *testEnv {
	t.Helper()
	plans := capabilitiestest.NewPlans()
	m := New()
	mods := []modules.Module{}
	for _, s := range standIns(plans) {
		replaced := false
		for _, f := range fakes {
			replaced = replaced || f.Manifest().ID == s.Manifest().ID
		}
		if !replaced {
			mods = append(mods, s)
		}
	}
	for _, f := range fakes {
		if !slices.ContainsFunc(mods, func(x modules.Module) bool { return x.Manifest().ID == f.Manifest().ID }) {
			mods = append(mods, f)
		}
	}
	e := modulestest.New(t, opts, append(mods, m)...)
	e.TurnOn(t, "hosting")
	e.TurnOn(t, "ai")
	acct := e.Account(t).ID
	te := &testEnv{t: t, e: e, m: m, plans: plans, chat: &scripted{}, account: acct}
	actors := map[string]*auth.Actor{
		"admin": {Type: auth.ActorUser, ID: "usr_admin", Name: "Ada", SessionID: "ses_admin", Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}},
		"owner": {Type: auth.ActorUser, ID: "usr_owner", Name: "Olu", SessionID: "ses_owner", Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(acct)}}},
		"token": {Type: auth.ActorToken, ID: "tok_1", Name: "laptop", User: "usr_admin", UserName: "Ada", Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}},
	}
	te.actors = actors
	te.h = api.New(api.Options{Auth: testAuth{actors}, Modules: e.Registry, Services: e.Services, Log: slog.New(slog.DiscardHandler)}).Handler()
	m.mu.Lock()
	m.chatters = func(ctx context.Context, r resolvedModel) (Chatter, error) {
		te.chat.mu.Lock()
		te.chat.models = append(te.chat.models, r)
		te.chat.mu.Unlock()
		return te.chat, nil
	}
	m.mu.Unlock()
	e.MustApply(t, changeset.Request{Title: "Connect OpenAI", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Provider.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ProviderSpec{Name: "openai", Type: TypeOpenAI, Models: []string{"gpt-4o-mini", "gpt-4o"}}),
	}}})
	return te
}

// settings changes the module's settings.
func (te *testEnv) settings(values map[string]any) {
	te.t.Helper()
	id, ok := te.e.Manager.Resource("ai")
	if !ok {
		te.t.Fatal("the module has no resource")
	}
	mod, err := modules.Kind.Get(ctx, te.e.Store, id)
	if err != nil {
		te.t.Fatal(err)
	}
	spec := mod.Spec
	if spec.Settings == nil {
		spec.Settings = map[string]any{}
	}
	for k, v := range values {
		spec.Settings[k] = v
	}
	te.e.MustApply(te.t, changeset.Request{Title: "Assistant settings", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(te.t, spec),
	}}})
}

func (te *testEnv) do(actor, method, path string, body any) (int, []byte) {
	te.t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("X-Test-Actor", actor)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	te.h.ServeHTTP(rec, req)
	out, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, out
}

func (te *testEnv) conversation(actor, mode string) Conversation {
	te.t.Helper()
	code, body := te.do(actor, http.MethodPost, "/api/v1/ai/conversations", map[string]any{"mode": mode})
	var d ConversationDetail
	if err := json.Unmarshal(body, &d); code != http.StatusCreated || err != nil {
		te.t.Fatalf("starting a conversation = %d %s", code, body)
	}
	return d.Conversation
}

// ask sends a message and waits for the answer.
func (te *testEnv) ask(actor string, conv store.ID, msg map[string]any) ConversationDetail {
	te.t.Helper()
	code, body := te.do(actor, http.MethodPost, "/api/v1/ai/conversations/"+string(conv)+"/messages", msg)
	if code != http.StatusAccepted {
		te.t.Fatalf("asking = %d %s", code, body)
	}
	return te.settle(actor, conv)
}

// settle waits for the answer being written and returns the conversation.
func (te *testEnv) settle(actor string, conv store.ID) ConversationDetail {
	te.t.Helper()
	patience := te.patience
	if patience == 0 {
		patience = 10 * time.Second
	}
	deadline := time.Now().Add(patience)
	for te.m.chat.busy(conv) {
		if time.Now().After(deadline) {
			te.t.Fatal("the answer never ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
	code, body := te.do(actor, http.MethodGet, "/api/v1/ai/conversations/"+string(conv), nil)
	var d ConversationDetail
	if err := json.Unmarshal(body, &d); code != http.StatusOK || err != nil {
		te.t.Fatalf("reading the conversation = %d %s", code, body)
	}
	return d
}

// toolResults are a conversation's tool messages.
func toolResults(d ConversationDetail) []Message {
	var out []Message
	for _, m := range d.Messages {
		if m.Role == RoleTool {
			out = append(out, m)
		}
	}
	return out
}

func lastText(d ConversationDetail) string {
	for i := len(d.Messages) - 1; i >= 0; i-- {
		if d.Messages[i].Role == RoleAssistant && d.Messages[i].Text != "" {
			return d.Messages[i].Text
		}
	}
	return ""
}

func code(t *testing.T, body []byte) string {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &p)
	return p.Code
}

var accountsPage = map[string]any{"path": "/accounts", "kind": "core.account"}
