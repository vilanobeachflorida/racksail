package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// allowShell turns the shell tool on and has root on the server allow it,
// as the agent's marker file does.
func allowShell(t *testing.T, te *testEnv) {
	t.Helper()
	te.settings(map[string]any{"shellTool": true})
	_ = te.e.Machine.Backend().Files.Mkdir(ctx, system.AgentStateDir, 0o700, system.Owner{})
	if err := te.e.Machine.Backend().Files.WriteFile(ctx, shellMarker, nil, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
}

// atOnce sends requests to a conversation's call all at once, as several
// tabs could, and returns the status each got.
func atOnce(te *testEnv, path string, bodies []any) []int {
	codes := make([]int, len(bodies))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i], _ = te.do("admin", http.MethodPost, path, body)
		}()
	}
	close(start)
	wg.Wait()
	return codes
}

// waitFor waits for what is started elsewhere, such as a command, failing
// the test once it is clear it won't happen.
func waitFor(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never happened", what)
	}
}

// until holds what runs, such as a command, until the test lets it end,
// or for a few seconds at most, so a test whose requests all wait for it
// fails rather than waiting forever.
func until(release <-chan struct{}) {
	select {
	case <-release:
	case <-time.After(5 * time.Second):
	}
}

// One approval runs a command once: approvals of the same call that come
// together, as from two tabs, run it once, as root. While it runs the call
// waits no more, so no tab is offered it, and approving or refusing it
// again is refused as the conversation being busy; once it has run there
// is nothing left to decide.
func TestApprovalsRunACommandOnce(t *testing.T) {
	te := newTestEnv(t)
	allowShell(t, te)
	var runs atomic.Int32
	started, finish := make(chan struct{}), make(chan struct{})
	te.e.Machine.SetProgram("/bin/sh", func(_ context.Context, _ *sim.Machine, _ system.Command) (system.Output, error) {
		if runs.Add(1) == 1 {
			close(started)
		}
		until(finish)
		return system.Output{Stdout: []byte("restarted\n")}, nil
	})
	conv := te.conversation("admin", ModeAsk)
	te.chat.script(use(toolShell, map[string]string{"command": "systemctl restart nginx", "reason": "nginx stopped answering"}))
	d := te.ask("admin", conv.ID, map[string]any{"text": "Restart nginx"})
	if len(d.Waiting) != 1 {
		t.Fatalf("waiting = %v", d.Waiting)
	}
	call, path := d.Waiting[0], "/api/v1/ai/conversations/"+string(conv.ID)
	te.chat.script(say("nginx is back."))

	codes := atOnce(te, path+"/shell/"+call, make([]any, 8))
	waitFor(t, started, "the command running")
	slices.Sort(codes)
	if codes[0] != http.StatusAccepted || codes[1] != http.StatusConflict || codes[len(codes)-1] != http.StatusConflict {
		t.Errorf("approving at once = %v, want one accepted and the rest busy", codes)
	}
	c, body := te.do("admin", http.MethodGet, path, nil)
	var running ConversationDetail
	if err := json.Unmarshal(body, &running); c != http.StatusOK || err != nil || !running.Running || slices.Contains(running.Waiting, call) {
		t.Errorf("while the command runs = %d %s", c, body)
	}
	if c, body := te.do("admin", http.MethodPost, path+"/approvals/"+call, map[string]bool{"approve": false}); c != http.StatusConflict || code(t, body) != "ai.busy" {
		t.Errorf("refusing it from another tab while it runs = %d %s", c, body)
	}

	close(finish)
	d = te.settle("admin", conv.ID)
	if n := runs.Load(); n != 1 {
		t.Errorf("the command ran %d times", n)
	}
	var results []string
	for _, r := range toolResults(d) {
		if r.Tool.CallID == call {
			results = append(results, r.Tool.State)
		}
	}
	if !slices.Equal(results, []string{CallWaiting, CallDone}) || lastText(d) != "nginx is back." || len(d.Waiting) != 0 {
		t.Errorf("the call's results = %v, then %q, waiting %v", results, lastText(d), d.Waiting)
	}
	for _, again := range []struct {
		path string
		body any
	}{{path + "/shell/" + call, nil}, {path + "/approvals/" + call, map[string]bool{"approve": false}}} {
		if c, body := te.do("admin", http.MethodPost, again.path, again.body); c != http.StatusNotFound || code(t, body) != "ai.approval_not_found" {
			t.Errorf("deciding it once it ran = %d %s", c, body)
		}
	}
	if n := runs.Load(); n != 1 {
		t.Errorf("the command ran %d times", n)
	}
}

// The same holds for a call of the API's: of approvals and refusals that
// come together, one decides, and the call runs at most once. The others
// are refused while it is decided, or find nothing to decide once it is,
// which a refusal is at once.
func TestOneDecisionPerCall(t *testing.T) {
	var made atomic.Int32
	release := make(chan struct{})
	home := newFakeModule("home", func(a huma.API) {
		op := huma.Operation{OperationID: "restartHomeMeshNode", Method: http.MethodPost, Path: api.Prefix + "/home/mesh-nodes/{id}/restart",
			Summary: "Restart a mesh node", Security: api.Protected}
		api.Describe(&op, api.Info{Kind: "home.mesh_node", Operation: "restart", Risk: store.RiskLow, Reversible: true})
		huma.Register(a, op, func(ctx context.Context, in *idParam) (*anyBody, error) {
			made.Add(1)
			until(release)
			return &anyBody{Body: map[string]any{"restarted": in.ID}}, nil
		})
	})
	te := newTestEnvWith(t, modulestest.Options{}, home)
	te.e.TurnOn(t, "home")
	conv := te.conversation("admin", ModeAsk)
	te.chat.script(use("restartHomeMeshNode", map[string]any{"id": "meshn_1"}), say("Approve it to restart the node."))
	d := te.ask("admin", conv.ID, map[string]any{"text": "Restart the node", "context": map[string]any{"path": "/home/mesh-nodes", "kind": "home.mesh_node"}})
	if len(d.Waiting) != 1 {
		t.Fatalf("waiting = %v, results %+v", d.Waiting, toolResults(d))
	}
	call, path := d.Waiting[0], "/api/v1/ai/conversations/"+string(conv.ID)
	te.chat.script(say("Done."))

	bodies := make([]any, 8)
	for i := range bodies {
		bodies[i] = map[string]bool{"approve": i%2 == 0}
	}
	codes := atOnce(te, path+"/approvals/"+call, bodies)
	won := -1
	for i, c := range codes {
		switch {
		case c == http.StatusAccepted && won < 0:
			won = i
		case c != http.StatusConflict && c != http.StatusNotFound:
			t.Errorf("deciding at once = %v, want one accepted and the rest refused", codes)
		}
	}
	if won < 0 {
		t.Fatalf("deciding at once = %v", codes)
	}
	close(release)
	d = te.settle("admin", conv.ID)
	var results []string
	for _, r := range toolResults(d) {
		if r.Tool.CallID == call {
			results = append(results, r.Tool.State)
		}
	}
	want, ran := CallDenied, int32(0)
	if won%2 == 0 {
		want, ran = CallDone, 1
	}
	if !slices.Equal(results, []string{CallWaiting, want}) || made.Load() != ran || len(d.Waiting) != 0 {
		t.Errorf("after deciding = %v, made %d, waiting %v", results, made.Load(), d.Waiting)
	}
}
