package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/help"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What models of each size tend to do, scripted, and what the assistant
// makes of it. Small models call tools that don't exist, cut their
// arguments short and go round in circles; medium ones find the tools they
// need by words (TestEvalFindsToolsByWords); large ones call several tools
// at once. The live suite asks real models of each size.

// lastSent is the latest message the model was sent.
func lastSent(req ChatRequest) ChatMessage {
	return req.Messages[len(req.Messages)-1]
}

func TestEvalSmallModels(t *testing.T) {
	t.Run("a tool that isn't offered", func(t *testing.T) {
		te := newTestEnv(t)
		conv := te.conversation("admin", ModeAsk)
		te.chat.script(use("deleteEverything", map[string]any{}), func(req ChatRequest) ChatResult {
			if last := lastSent(req); last.Role != RoleTool || !strings.Contains(last.Content, "there is no tool called deleteEverything") {
				t.Errorf("the model was told %+v", last)
			}
			return say("I can't do that here.")(req)
		})
		d := te.ask("admin", conv.ID, map[string]any{"text": "Delete everything", "context": accountsPage})
		if r := toolResults(d); len(r) != 1 || r[0].Tool.State != CallFailed || r[0].Tool.Risk != "read" {
			t.Errorf("tool results = %+v", r)
		}
		if lastText(d) != "I can't do that here." || d.Running {
			t.Errorf("the answer = %q, running %v", lastText(d), d.Running)
		}
	})

	t.Run("arguments cut short", func(t *testing.T) {
		te := newTestEnv(t)
		conv := te.conversation("admin", ModeAsk)
		cut := func(ChatRequest) ChatResult {
			return ChatResult{ToolCalls: []ToolCall{{ID: "call_cut", Name: "listCoreAccounts", Arguments: json.RawMessage(`{"limit": `)}}}
		}
		te.chat.script(cut, func(req ChatRequest) ChatResult {
			// The history goes back with arguments every provider takes, and
			// the result says what was wrong with them.
			for _, m := range req.Messages {
				for _, c := range m.ToolCalls {
					if !json.Valid(c.Arguments) {
						t.Errorf("the call went back with %s", c.Arguments)
					}
				}
			}
			if last := lastSent(req); !strings.Contains(last.Content, "aren't a JSON object") || !strings.Contains(last.Content, `{"limit": `) {
				t.Errorf("the model was told %+v", last)
			}
			return use("listCoreAccounts", map[string]any{})(req)
		}, say("One account."))
		d := te.ask("admin", conv.ID, map[string]any{"text": "How many accounts?", "context": accountsPage})
		r := toolResults(d)
		if len(r) != 2 || r[0].Tool.State != CallFailed || r[1].Tool.State != CallDone {
			t.Fatalf("tool results = %+v", r)
		}
		if lastText(d) != "One account." {
			t.Errorf("the answer = %q", lastText(d))
		}
		if c, body := te.do("admin", http.MethodGet, "/api/v1/ai/conversations/"+string(conv.ID), nil); c != http.StatusOK {
			t.Errorf("reading the conversation = %d %s", c, body)
		}
	})

	t.Run("a small context", func(t *testing.T) {
		te := newTestEnv(t)
		spec := testModel(te.e)
		model := store.NewID(Model.Info().Prefix)
		te.e.MustApply(t, changeset.Request{Title: "Answer with a local model", Changes: []changeset.Change{
			{Op: changeset.OpCreate, Kind: Model.Name(), ID: model, Scope: store.ServerScope(), Spec: mustRaw(spec)},
			{Op: changeset.OpCreate, Kind: Local.Name(), Scope: store.ServerScope(), Spec: mustRaw(LocalSpec{Model: model})},
		}})
		te.settings(map[string]any{"defaultModel": "local"})
		conv := te.conversation("admin", ModeAsk)
		// A long conversation came before, with what its tools returned.
		rows := wrapData("tool listCoreAccounts answered 200", strings.Repeat("an account and its limits\n", 400))
		for i := range 8 {
			call := ToolCall{ID: "call_" + itoa(i), Name: "listCoreAccounts", Arguments: json.RawMessage(`{}`)}
			for _, m := range []Message{
				{Role: RoleUser, Text: "How many accounts are there?"},
				{Role: RoleAssistant, ToolCalls: []ToolCall{call}},
				{Role: RoleTool, Text: rows, Tool: &ToolResult{CallID: call.ID, Name: call.Name, Risk: "read", State: CallDone}},
				{Role: RoleAssistant, Text: "There is one."},
			} {
				m.Created = te.m.clock()
				if _, err := te.m.records().AppendMessage(ctx, conv.ID, m); err != nil {
					t.Fatal(err)
				}
			}
		}
		// The test model keeps 4096 tokens: a quarter for the answer.
		fits := func(req ChatRequest) {
			n := tokens(len(req.System)) + historyTokens(req.Messages)
			for _, s := range req.Tools {
				n += specTokens(s)
			}
			if n > 3072 || req.MaxTokens != 1024 {
				t.Errorf("the request takes %d tokens and its answer %d, of 4096", n, req.MaxTokens)
			}
			if !strings.Contains(lastSent(req).Content, "Test account") && lastSent(req).Role == RoleTool {
				t.Errorf("the latest result was cut away: %q", lastSent(req).Content)
			}
		}
		te.chat.script(func(req ChatRequest) ChatResult {
			fits(req)
			if len(req.Tools) == 0 || req.Tools[0].Name != toolFindTools {
				t.Errorf("the tools offered = %v", toolNames(req.Tools))
			}
			return use("listCoreAccounts", map[string]any{})(req)
		}, func(req ChatRequest) ChatResult {
			fits(req)
			return say("Still one.")(req)
		})
		d := te.ask("admin", conv.ID, map[string]any{"text": "And now?", "context": accountsPage})
		if lastText(d) != "Still one." || te.chat.models[0].Context != 4096 {
			t.Errorf("the answer = %q, from %+v", lastText(d), te.chat.models[0])
		}
	})

	t.Run("round in circles", func(t *testing.T) {
		te := newTestEnv(t)
		te.settings(map[string]any{"maxToolRounds": 3})
		conv := te.conversation("admin", ModeAsk)
		again := use("listCoreAccounts", map[string]any{})
		te.chat.script(again, again, again, again)
		d := te.ask("admin", conv.ID, map[string]any{"text": "How many accounts?", "context": accountsPage})
		if r := toolResults(d); len(r) != 3 {
			t.Errorf("%d tool results, not 3", len(r))
		}
		if !strings.HasPrefix(lastText(d), "I stopped after 3 rounds of tools") || d.Running {
			t.Errorf("the answer = %q, running %v", lastText(d), d.Running)
		}
		// The panel wrote it, so it says so in a code clients word in their
		// reader's language.
		if last := d.Messages[len(d.Messages)-1]; last.Code != MessageToolRounds || last.Params["rounds"] != "3" {
			t.Errorf("the panel's message = %q %v", last.Code, last.Params)
		}
		if n := len(te.chat.seen); n != 3 {
			t.Errorf("the model was asked %d times, not 3", n)
		}
	})
}

func TestEvalLargeModels(t *testing.T) {
	t.Run("several tools at once", func(t *testing.T) {
		// The first search builds the documentation's index, which the race
		// detector slows to seconds; it's built before the answer's time
		// starts.
		if _, err := help.Docs().Search(context.Background(), "accounts", 1); err != nil {
			t.Fatal(err)
		}
		te := newTestEnv(t)
		conv := te.conversation("admin", ModeAsk)
		both := func(ChatRequest) ChatResult {
			return ChatResult{ToolCalls: []ToolCall{
				{ID: "call_a", Name: "listCoreAccounts", Arguments: json.RawMessage(`{}`)},
				{ID: "call_b", Name: toolSearchDocs, Arguments: json.RawMessage(`{"query":"accounts"}`)},
			}}
		}
		te.chat.script(both, func(req ChatRequest) ChatResult {
			var answered []string
			for _, m := range req.Messages {
				if m.Role == RoleTool {
					answered = append(answered, m.ToolCallID)
				}
			}
			if strings.Join(answered, ",") != "call_a,call_b" {
				t.Errorf("the model got the results of %v", answered)
			}
			return say("One account; the documentation explains them.")(req)
		})
		d := te.ask("admin", conv.ID, map[string]any{"text": "What are accounts, and how many do I have?", "context": accountsPage})
		r := toolResults(d)
		if len(r) != 2 || r[0].Tool.Name != "listCoreAccounts" || r[1].Tool.Name != toolSearchDocs ||
			r[0].Tool.State != CallDone || r[1].Tool.State != CallDone {
			t.Errorf("tool results = %+v", r)
		}
	})
}
