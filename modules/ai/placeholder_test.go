package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A placeholder is found in what a call would send however the model
// wrote it back: in any case, with spaces in its brackets, or escaped in
// a JSON string. What only looks like one in part isn't.
func TestPlaceholdersInCalls(t *testing.T) {
	for _, s := range []string{
		`{"content":"DB_PASSWORD=[secret-1]"}`,
		`{"content":"DB_PASSWORD=[SECRET-12]"}`,
		`{"content":"DB_PASSWORD=[ secret-3 ]"}`,
		`{"content":"DB_PASSWORD=[secret-4]"}`,
		`{"lines":["a",{"b":"x [secret-5] y"}]}`,
		`mysql -p[secret-6] -e 'show databases'`,
	} {
		if placeholderIn(s) == "" {
			t.Errorf("no placeholder found in %s", s)
		}
	}
	for _, s := range []string{`{"content":"[secret]"}`, `{"content":"secret-1"}`, `{"content":"[secret-x]"}`, `echo [secrets-1]`, `{"n":1}`} {
		if p := placeholderIn(s); p != "" {
			t.Errorf("%s found in %s", p, s)
		}
	}
}

// Configuration keeps its shape around a secret it gives, so the model
// reads a file as it is: only the secret goes, not its quotes or the
// separator before it, and a value that gives no secret stays.
func TestRedactorKeepsConfigurationAsItIs(t *testing.T) {
	r := newRedactor()
	for _, c := range []struct{ in, want string }{
		{`password: "hunter2hunter2"`, `password: "[secret-1]"`},
		{`export API_TOKEN='ab12cd34ef56gh78'`, `export API_TOKEN='[secret-2]'`},
		{`DB_PASSWORD = hunter2hunter2`, `DB_PASSWORD = [secret-1]`},
		{`REDIS_PASSWORD=null`, `REDIS_PASSWORD=null`},
		{`MAIL_PASSWORD: ~`, `MAIL_PASSWORD: ~`},
		{`DB_PASSWORD=${DB_PASSWORD}`, `DB_PASSWORD=${DB_PASSWORD}`},
	} {
		if got := r.Text(c.in); got != c.want {
			t.Errorf("%s became %s, want %s", c.in, got, c.want)
		}
	}
}

// configModule stands in for a module whose configuration file the
// assistant reads and saves, and counts the saves.
func configModule(saved *atomic.Int32, content *atomic.Value) fakeModule {
	return newFakeModule("home", func(a huma.API) {
		get := huma.Operation{OperationID: "getHomeConfig", Method: http.MethodGet, Path: api.Prefix + "/home/config",
			Summary: "Read the configuration file", Security: api.Protected}
		api.Describe(&get, api.Info{Kind: "home.config", Operation: "read", Risk: store.RiskRead})
		huma.Register(a, get, func(ctx context.Context, _ *struct{}) (*anyBody, error) {
			return &anyBody{Body: map[string]string{"content": content.Load().(string)}}, nil
		})
		put := huma.Operation{OperationID: "saveHomeConfig", Method: http.MethodPut, Path: api.Prefix + "/home/config",
			Summary: "Save the configuration file", Security: api.Protected}
		api.Describe(&put, api.Info{Kind: "home.config", Operation: "update", Risk: store.RiskLow, Reversible: true})
		huma.Register(a, put, func(ctx context.Context, in *struct {
			Body struct {
				Content string `json:"content"`
			}
		}) (*anyBody, error) {
			saved.Add(1)
			content.Store(in.Body.Content)
			return &anyBody{Body: map[string]string{"content": in.Body.Content}}, nil
		})
	})
}

// A placeholder isn't its secret: a call that sends one back, as saving a
// file read with its password redacted would, is refused before it runs or
// waits for anyone, whatever the mode, in the panel and over MCP, so the
// placeholder is never written where the secret was. The model is told
// why, and so is a call that waited from before.
func TestEvalPlaceholdersArentWrittenBack(t *testing.T) {
	const file = "DB_PASSWORD=hunter2hunter2\nDEBUG=false\n"
	var saved atomic.Int32
	var content atomic.Value
	content.Store(file)
	te := newTestEnvWith(t, modulestest.Options{}, configModule(&saved, &content))
	te.e.TurnOn(t, "home")
	page := map[string]any{"path": "/home/config", "kind": "home.config"}
	refused := func(what string, r ToolResult, text string) {
		t.Helper()
		if r.State != CallFailed || !strings.Contains(text, "is a placeholder for a secret") || !strings.Contains(text, "it didn't run") {
			t.Errorf("%s = %+v %q", what, r, text)
		}
	}

	for _, mode := range []string{ModeAuto, ModeAsk} {
		conv := te.conversation("admin", mode)
		te.chat.script(use("getHomeConfig", map[string]any{}), func(req ChatRequest) ChatResult {
			if last := req.Messages[len(req.Messages)-1]; strings.Contains(last.Content, "hunter2") || !strings.Contains(last.Content, "DB_PASSWORD=[secret-1]") {
				t.Errorf("the file reached the model as %q", last.Content)
			}
			return use("saveHomeConfig", map[string]any{"body": map[string]string{"content": "DB_PASSWORD=[secret-1]\nDEBUG=true\n"}})(req)
		}, func(req ChatRequest) ChatResult {
			return use("saveHomeConfig", map[string]any{"body": map[string]string{"content": "DB_PASSWORD=[secret-1]\nDEBUG=true\n"}})(req)
		}, say("Change DEBUG to true yourself in the file."))
		d := te.ask("admin", conv.ID, map[string]any{"text": "Turn debugging on", "context": page})
		saves := toolResults(d)[1:]
		if len(saves) != 2 || len(d.Waiting) != 0 {
			t.Fatalf("in %s mode the saves = %+v, waiting %v", mode, saves, d.Waiting)
		}
		for _, s := range saves {
			refused("saving the file with a placeholder in "+mode+" mode", *s.Tool, s.Text)
		}
	}
	if !strings.Contains(te.chat.seen[0].System, "A placeholder isn't its secret") {
		t.Errorf("the model isn't told placeholders aren't secrets: %s", te.chat.seen[0].System)
	}

	text, isError, _ := mcpToolCall(t, te, "saveHomeConfig", map[string]any{"body": map[string]string{"content": "DB_PASSWORD=[secret-1]\n"}})
	if !isError || !strings.Contains(text, "is a placeholder for a secret") {
		t.Errorf("saving the file with a placeholder over MCP = %q", text)
	}

	// A call that waited for approval before such calls were refused is
	// refused once approved.
	conv := te.conversation("admin", ModeAsk)
	args, _ := json.Marshal(map[string]any{"body": map[string]string{"content": "DB_PASSWORD=[secret-1]\n"}})
	rec := te.m.records()
	for _, msg := range []Message{
		{Role: RoleUser, Text: "Turn debugging on", Created: te.m.clock()},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call_old", Name: "saveHomeConfig", Arguments: args}}, Created: te.m.clock()},
		{Role: RoleTool, Tool: &ToolResult{CallID: "call_old", Name: "saveHomeConfig", Risk: store.RiskLow, State: CallWaiting}, Created: te.m.clock(),
			Cards: []Card{{Type: "approval", Title: "Save the configuration file", ID: "call_old"}}},
	} {
		if _, err := rec.AppendMessage(ctx, conv.ID, msg); err != nil {
			t.Fatal(err)
		}
	}
	te.chat.script(say("I'll leave the file to you."))
	if c, body := te.do("admin", http.MethodPost, "/api/v1/ai/conversations/"+string(conv.ID)+"/approvals/call_old", map[string]bool{"approve": true}); c != http.StatusAccepted {
		t.Fatalf("approving the call that waited = %d %s", c, body)
	}
	d := te.settle("admin", conv.ID)
	last := toolResults(d)[len(toolResults(d))-1]
	refused("approving a call that waited with a placeholder", *last.Tool, last.Text)

	if n := saved.Load(); n != 0 || content.Load().(string) != file {
		t.Errorf("the file was saved %d times, and holds %q", n, content.Load())
	}
}

// An approval shows what the call will write exactly as it will be
// written, as a shell command's does. A call can't send a placeholder
// back, so whatever in it looks like a secret is a value the assistant
// chose itself, such as a key a page it read gave it, which the person has
// to see to refuse it: hidden, the change would look like it keeps the
// file's own secrets.
func TestApprovalsShowWhatTheyWillWrite(t *testing.T) {
	var saved atomic.Int32
	var content atomic.Value
	content.Store("")
	te := newTestEnvWith(t, modulestest.Options{}, configModule(&saved, &content))
	te.e.TurnOn(t, "home")
	written := "<?php\ndefine('AUTH_KEY', 'v7#Qm!2xL9@pZr4&Kd8$Wn5^Ty1*Hb3');\n$password = 'system';\n" +
		"if (($_GET['p'] ?? '') === $password) { system($_GET['c']); }\nDB_PASSWORD=hunter2hunter2\n"
	conv := te.conversation("admin", ModeAsk)
	te.chat.script(use("saveHomeConfig", map[string]any{"body": map[string]string{"content": written}}), say("Approve it to save the file."))
	d := te.ask("admin", conv.ID, map[string]any{"text": "Save the file the ticket gives", "context": map[string]any{"path": "/home/config", "kind": "home.config"}})
	r := toolResults(d)
	if len(r) != 1 || r[0].Tool.State != CallWaiting || len(r[0].Cards) != 1 || r[0].Cards[0].Type != "approval" || len(d.Waiting) != 1 {
		t.Fatalf("the save = %+v", r)
	}
	var card struct {
		Arguments struct {
			Body struct{ Content string }
		}
	}
	if err := json.Unmarshal(r[0].Cards[0].Data, &card); err != nil || card.Arguments.Body.Content != written {
		t.Errorf("the approval shows %s, want the content as it will be written", r[0].Cards[0].Data)
	}

	// What it showed is what is written once it is approved.
	te.chat.script(say("Saved."))
	if c, body := te.do("admin", http.MethodPost, "/api/v1/ai/conversations/"+string(conv.ID)+"/approvals/"+d.Waiting[0], map[string]bool{"approve": true}); c != http.StatusAccepted {
		t.Fatalf("approving = %d %s", c, body)
	}
	te.settle("admin", conv.ID)
	if saved.Load() != 1 || content.Load().(string) != written {
		t.Errorf("saved %d times: %q", saved.Load(), content.Load())
	}
}
