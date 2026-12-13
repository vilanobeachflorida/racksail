package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// extra is a contribution that adds a line to a note.
type extra struct {
	line      string
	withdrawn *[]string
}

func (e extra) Key() string { return "extra:" + e.line }

func (e extra) Withdraw(_ context.Context, failure error) {
	*e.withdrawn = append(*e.withdrawn, e.line+": "+failure.Error())
}

// extrasReconciler writes a note with the lines of its extras, those its
// plan doesn't leave out.
type extrasReconciler struct {
	extras []extra
}

func (x extrasReconciler) Plan(ctx context.Context, obj *store.Object[noteSpec, noteStatus], req Request) (Plan, error) {
	text := obj.Spec.Text
	for _, e := range x.extras {
		if LeftOut(ctx, e.Key()) {
			continue
		}
		text += "\n" + e.line
		Contribute(ctx, e)
	}
	return Plan{Steps: []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: "/srv/racksail/notes", Mode: 0o755}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: notePath(obj.ID), Content: []byte(text), Mode: 0o644}),
	}, Checks: []HealthCheck{{Name: "note", Type: CheckUnit, Target: "note.service"}}}, nil
}

func (extrasReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	st := obj.Status
	return st, ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
}

// noteChecker fails while the note holds a line with "bad" in it, or
// always when down.
type noteChecker struct {
	m    *sim.Machine
	id   *store.ID
	down bool
}

func (c *noteChecker) Check(ctx context.Context, _ store.ID, hc HealthCheck) error {
	data, _ := c.m.Backend().Files.ReadFile(ctx, notePath(*c.id), 0)
	if c.down || strings.Contains(string(data), "bad") {
		return ErrCheckFailed.New("check", hc.Name, "reason", "the note reads wrong")
	}
	return nil
}

// A plan whose checks fail with what others added to it is planned again
// without it, each contribution on its own first: the first plan whose
// checks pass is kept, and what it left out is withdrawn. When the checks
// fail without any contribution too, the reconcile fails and nothing is.
func TestContributionsThatBreakAResourceAreWithdrawn(t *testing.T) {
	ctx := context.Background()
	reg := store.NewKindRegistry()
	if err := reg.Register(noteKind); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	m := sim.New(sim.Options{})
	var withdrawn []string
	x := extrasReconciler{extras: []extra{{line: "fine", withdrawn: &withdrawn}, {line: "bad", withdrawn: &withdrawn}, {line: "also fine", withdrawn: &withdrawn}}}
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, x)); err != nil {
		t.Fatal(err)
	}
	var id store.ID
	checker := &noteChecker{m: m, id: &id}
	r := &Runner{Store: s, Agent: agent.NewLocal(m.Backend(), nil), Registry: recs, Checker: checker}
	id = createNote(t, s, "text")
	read := func() string {
		data, _ := m.Backend().Files.ReadFile(ctx, notePath(id), 0)
		return string(data)
	}

	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatalf("a note whose checks pass without the bad line: %v", err)
	}
	if got := read(); got != "text\nfine\nalso fine" {
		t.Errorf("the note = %q", got)
	}
	if len(withdrawn) != 1 || withdrawn[0] != "bad: The note health check didn't pass: the note reads wrong." {
		t.Errorf("withdrawn = %q", withdrawn)
	}
	if got, _ := noteKind.Get(ctx, s, id); got.Status.Phase != store.PhaseReady || !got.Status.IsTrue("Ready") {
		t.Errorf("status = %+v", got.Status)
	}

	// Checks that fail whatever the plan holds fail the reconcile, and
	// what others added stays theirs.
	withdrawn = nil
	checker.down = true
	if err := r.Reconcile(ctx, id, nil); !errors.Is(err, ErrCheckFailed) {
		t.Errorf("checks that never pass: %v", err)
	}
	if len(withdrawn) != 0 {
		t.Errorf("withdrawn = %q", withdrawn)
	}
	if got, _ := noteKind.Get(ctx, s, id); got.Status.Phase != store.PhaseFailed {
		t.Errorf("status = %+v", got.Status)
	}

	// Outside a reconcile nothing is recorded or left out.
	Contribute(ctx, extra{line: "loose", withdrawn: &withdrawn})
	if LeftOut(ctx, "extra:bad") {
		t.Error("a context outside a reconcile leaves contributions out")
	}
}

// refusingAgent fails writing a note that holds a line with "bad" in it,
// as a service that won't reload with a configuration patched wrong does,
// every write when broken, and every call when out of reach.
type refusingAgent struct {
	agent.Client
	broken, unreachable bool
}

func (a *refusingAgent) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if a.unreachable {
		return nil, agent.ErrUnreachable.New("reason", "the connection was refused")
	}
	var in agent.WriteFileInput
	if op == agent.WriteFile.Name() && !opts.Check && json.Unmarshal(input, &in) == nil && (a.broken || strings.Contains(string(in.Content), "bad")) {
		return nil, agent.ErrFailed.New("op", op, "reason", "the service refused its configuration")
	}
	return a.Client.Call(ctx, op, input, opts)
}

// A plan that fails to apply with what others added to it is planned again
// without it, as one whose checks fail is, and what the first plan that
// applies and passes its checks left out is withdrawn. A plan that fails
// to apply whatever it holds, or because the agent is out of reach, which
// says nothing about the plan, fails the reconcile and withdraws nothing.
func TestContributionsThatKeepAPlanFromApplyingAreWithdrawn(t *testing.T) {
	ctx := context.Background()
	reg := store.NewKindRegistry()
	if err := reg.Register(noteKind); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	m := sim.New(sim.Options{})
	var withdrawn []string
	x := extrasReconciler{extras: []extra{{line: "fine", withdrawn: &withdrawn}, {line: "bad", withdrawn: &withdrawn}, {line: "also fine", withdrawn: &withdrawn}}}
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, x)); err != nil {
		t.Fatal(err)
	}
	var id store.ID
	ag := &refusingAgent{Client: agent.NewLocal(m.Backend(), nil)}
	r := &Runner{Store: s, Agent: ag, Registry: recs, Checker: &noteChecker{m: m, id: &id}}
	id = createNote(t, s, "text")

	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatalf("a note that applies without the bad line: %v", err)
	}
	if data, _ := m.Backend().Files.ReadFile(ctx, notePath(id), 0); string(data) != "text\nfine\nalso fine" {
		t.Errorf("the note = %q", data)
	}
	if len(withdrawn) != 1 || !strings.HasPrefix(withdrawn[0], "bad: ") || !strings.Contains(withdrawn[0], "the service refused its configuration") {
		t.Errorf("withdrawn = %q", withdrawn)
	}
	if got, _ := noteKind.Get(ctx, s, id); got.Status.Phase != store.PhaseReady {
		t.Errorf("status = %+v", got.Status)
	}

	for _, c := range []struct {
		name string
		set  func()
		want *i18n.Def
	}{
		{"applying fails whatever the plan holds", func() { ag.broken = true }, agent.ErrFailed},
		{"the agent is out of reach", func() { ag.broken, ag.unreachable = false, true }, agent.ErrUnreachable},
	} {
		withdrawn = nil
		c.set()
		if err := r.Reconcile(ctx, id, nil); !c.want.Is(err) {
			t.Errorf("%s: %v", c.name, err)
		}
		if len(withdrawn) != 0 {
			t.Errorf("%s, withdrawn = %q", c.name, withdrawn)
		}
		if got, _ := noteKind.Get(ctx, s, id); got.Status.Phase != store.PhaseFailed {
			t.Errorf("%s, status = %+v", c.name, got.Status)
		}
	}
}
