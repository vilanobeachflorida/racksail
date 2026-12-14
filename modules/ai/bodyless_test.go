package ai

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// brokenMonitoring stands in for the monitoring module with an operation
// whose handler panics.
type brokenMonitoring struct{ modules.Module }

func (brokenMonitoring) RegisterAPI(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "readMonitoringBroken", Method: http.MethodGet, Path: api.Prefix + "/monitoring/broken",
		Summary: "Read a broken report", Description: "Panics, as a handler with a mistake would.", Tags: []string{"Monitoring"}, Security: api.Protected,
	}
	api.Describe(&op, api.Info{Permission: "core.module.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*struct{}, error) {
		panic("a mistake in a handler")
	})
}

// A handler that panics, or anything else that does while an answer is
// written, fails the call or the answer; the panel goes on.
func TestPanicsFailTheAnswerNotThePanel(t *testing.T) {
	te := newTestEnvWith(t, modulestest.Options{}, brokenMonitoring{modulestest.StandIn("monitoring")})
	te.e.TurnOn(t, "monitoring")
	conv := te.conversation("admin", ModeAsk)
	te.chat.script(use(toolFindTools, map[string]string{"query": "broken report"}), func(req ChatRequest) ChatResult {
		return use("readMonitoringBroken", map[string]any{})(req)
	}, say("The report is broken."))
	d := te.ask("admin", conv.ID, map[string]any{"text": "Read the broken report"})
	r := toolResults(d)
	if len(r) != 2 || r[1].Tool.State != CallFailed || !strings.Contains(r[1].Tool.Error, "unexpected error") {
		t.Fatalf("tool results = %+v", r)
	}
	if lastText(d) != "The report is broken." {
		t.Errorf("the answer ended with %q", lastText(d))
	}

	conv = te.conversation("admin", ModeAsk)
	te.chat.script(func(ChatRequest) ChatResult { panic("a mistake while answering") })
	code, body := te.do("admin", http.MethodPost, "/api/v1/ai/conversations/"+string(conv.ID)+"/messages", map[string]any{"text": "Hello"})
	if code != http.StatusAccepted {
		t.Fatalf("asking = %d %s", code, body)
	}
	te.settle("admin", conv.ID)
	events, _, _ := te.m.chat.streamOf(conv.ID).after(0)
	last := events[len(events)-1]
	if last.Type != "state" || last.State != "failed" || last.Error == nil || last.Error.Code != "core.internal" {
		t.Errorf("the stream ended with %+v", last)
	}
	// The assistant answers the next message as before.
	te.chat.script(say("Hello again."))
	if d := te.ask("admin", conv.ID, map[string]any{"text": "Hello?"}); lastText(d) != "Hello again." {
		t.Errorf("the next answer = %q", lastText(d))
	}
}

// A panic while the assistant carries on after the person decided on a
// call, approving or refusing it, fails the answer as one while writing it
// does, and the panel goes on. A command whose run panics is kept as
// failed, in the conversation and the audit log, so it doesn't wait to be
// approved, and run, again.
func TestPanicsAfterADecisionFailTheAnswer(t *testing.T) {
	te := newTestEnv(t)
	allowShell(t, te)
	var runs atomic.Int32
	te.e.Machine.SetProgram("/bin/sh", func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		runs.Add(1)
		if cmd.Args[1] == "panic" {
			panic("a mistake while a command runs")
		}
		return system.Output{Stdout: []byte("up 3 days\n")}, nil
	})
	conv := te.conversation("admin", ModeAsk)
	path := "/api/v1/ai/conversations/" + string(conv.ID)
	propose := func(command string) string {
		t.Helper()
		te.chat.script(use(toolShell, map[string]string{"command": command, "reason": "to check the server"}))
		d := te.ask("admin", conv.ID, map[string]any{"text": "Check the server"})
		if len(d.Waiting) != 1 {
			t.Fatalf("waiting = %v", d.Waiting)
		}
		return d.Waiting[0]
	}
	decided := func(what, call string, want string) ConversationDetail {
		t.Helper()
		d := te.settle("admin", conv.ID)
		sent, _, _ := te.m.chat.streamOf(conv.ID).after(0)
		if last := sent[len(sent)-1]; last.Type != "state" || last.State != "failed" || last.Error == nil || last.Error.Code != "core.internal" {
			t.Errorf("%s: the stream ended with %+v", what, last)
		}
		var states []string
		for _, r := range toolResults(d) {
			if r.Tool.CallID == call {
				states = append(states, r.Tool.State)
			}
		}
		if !slices.Equal(states, []string{CallWaiting, want}) || len(d.Waiting) != 0 || d.Running {
			t.Errorf("%s: the call's results = %v, waiting %v, running %v", what, states, d.Waiting, d.Running)
		}
		return d
	}
	carryingOnPanics := func(ChatRequest) ChatResult { panic("a mistake while carrying on") }

	call := propose("uptime")
	te.chat.script(carryingOnPanics)
	if c, body := te.do("admin", http.MethodPost, path+"/approvals/"+call, map[string]bool{"approve": false}); c != http.StatusAccepted {
		t.Fatalf("refusing = %d %s", c, body)
	}
	decided("carrying on after a refusal", call, CallDenied)

	call = propose("uptime")
	te.chat.script(carryingOnPanics)
	if c, body := te.do("admin", http.MethodPost, path+"/shell/"+call, nil); c != http.StatusAccepted {
		t.Fatalf("approving = %d %s", c, body)
	}
	decided("carrying on after an approval", call, CallDone)
	if n := runs.Load(); n != 1 {
		t.Errorf("the command ran %d times", n)
	}

	call = propose("panic")
	if c, body := te.do("admin", http.MethodPost, path+"/shell/"+call, nil); c != http.StatusAccepted {
		t.Fatalf("approving the command that panics = %d %s", c, body)
	}
	d := decided("running a command that panics", call, CallFailed)
	if r := toolResults(d); !strings.Contains(r[len(r)-1].Tool.Error, "unexpected error") {
		t.Errorf("the command that panicked = %+v", r[len(r)-1])
	}
	if c, body := te.do("admin", http.MethodPost, path+"/shell/"+call, nil); c != http.StatusNotFound || code(t, body) != "ai.approval_not_found" {
		t.Errorf("approving the command that panicked again = %d %s", c, body)
	}
	if n := runs.Load(); n != 2 {
		t.Errorf("the commands ran %d times", n)
	}
	recs, _, err := te.e.Events.QueryAudit(ctx, events.Query{Types: []string{string(PermShell)}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Outcome != events.OutcomeFailed || !strings.Contains(recs[0].Summary, "panic") {
		t.Errorf("audit records = %+v", recs)
	}

	// The assistant answers the next message as before.
	te.chat.script(say("Hello again."))
	if d := te.ask("admin", conv.ID, map[string]any{"text": "Hello?"}); lastText(d) != "Hello again." {
		t.Errorf("the next answer = %q", lastText(d))
	}
}

// Many actions take no body, and a model leaves out a body a call needs as
// easily. Either way the call is answered as the same request over HTTP
// would be, in every mode and over MCP, rather than read a body that isn't
// there.
func TestToolCallsWithoutABody(t *testing.T) {
	te := newTestEnv(t)
	web, ok := te.e.Manager.Resource("web")
	if !ok {
		t.Fatal("the web module has no resource")
	}
	find := func(tool string) func(req ChatRequest) ChatResult {
		return func(req ChatRequest) ChatResult {
			if !slices.Contains(toolNames(req.Tools), tool) {
				t.Errorf("%s wasn't found: %v", tool, toolNames(req.Tools))
			}
			return use(tool, map[string]any{"id": string(web)})(req)
		}
	}

	// Asked, the action is previewed before anyone approves it.
	conv := te.conversation("admin", ModeAsk)
	te.chat.script(use(toolFindTools, map[string]string{"query": "turn on a module"}), find("turnOnCoreModule"), say("Review the change set."))
	d := te.ask("admin", conv.ID, map[string]any{"text": "Turn web hosting on"})
	r := toolResults(d)
	if len(r) != 2 || r[1].Tool.State != CallPreviewed || r[1].Tool.Status != http.StatusOK {
		t.Fatalf("tool results = %+v", r)
	}
	if lastText(d) != "Review the change set." {
		t.Errorf("the answer ended with %q", lastText(d))
	}

	// A create that needs a body says it has none.
	conv = te.conversation("admin", ModeAsk)
	te.chat.script(use(toolFindTools, map[string]string{"query": "create an account"}), func(req ChatRequest) ChatResult {
		return use("createCoreAccount", map[string]any{})(req)
	}, say("It needs settings."))
	d = te.ask("admin", conv.ID, map[string]any{"text": "Open an account"})
	r = toolResults(d)
	if len(r) != 2 || r[1].Tool.State != CallFailed || r[1].Tool.Status != http.StatusBadRequest || !strings.Contains(r[1].Text, "no body") {
		t.Fatalf("tool results = %+v", r)
	}

	// Over MCP the preview comes back as well.
	text, isErr, _ := mcpToolCall(t, te, "turnOnCoreModule", map[string]any{"id": string(web), "dryRun": true})
	if isErr || !strings.Contains(text, "answered 200") {
		t.Errorf("over MCP = %v %s", isErr, text)
	}
}
