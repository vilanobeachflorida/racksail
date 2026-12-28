package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

type noteSpec struct {
	Text string `json:"text"`
}

type noteStatus struct {
	store.Status
	Path string `json:"path,omitempty"`
}

var noteKind = store.Define[noteSpec, noteStatus](store.KindInfo{
	Name: "test.note", Prefix: "note", Scope: store.ScopeServer, Title: "Note", Plural: "notes",
	Description: "A file with some text, for testing reconcilers.",
})

// noteReconciler writes a note to a file. Its plans carry checks, when a
// test sets them.
type noteReconciler struct {
	checks []HealthCheck
}

func notePath(id store.ID) string { return "/srv/racksail/notes/" + string(id) + ".txt" }

func (n noteReconciler) Plan(ctx context.Context, obj *store.Object[noteSpec, noteStatus], req Request) (Plan, error) {
	if obj.Deleted() {
		return Plan{Steps: []agent.Step{agent.RemovePath.Step(agent.RemovePathInput{Path: notePath(obj.ID)})}}, nil
	}
	return Plan{Steps: []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: "/srv/racksail/notes", Mode: 0o755}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: notePath(obj.ID), Content: []byte(obj.Spec.Text), Mode: 0o644}),
	}, Checks: n.checks}, nil
}

func (noteReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	st := obj.Status
	err := ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err == nil {
		st.Path = notePath(obj.ID)
	}
	return st, err
}

func setup(t *testing.T, checks ...HealthCheck) (*Runner, *sim.Machine, *store.Memory) {
	t.Helper()
	reg := store.NewKindRegistry()
	if err := reg.Register(noteKind); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	m := sim.New(sim.Options{})
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, noteReconciler{checks: checks})); err != nil {
		t.Fatal(err)
	}
	if err := recs.Register(Typed(noteKind, noteReconciler{})); err == nil {
		t.Error("a second reconciler for a kind must be refused")
	}
	return &Runner{Store: s, Agent: agent.NewLocal(m.Backend(), nil), Registry: recs}, m, s
}

func TestReconcileLifecycle(t *testing.T) {
	ctx := context.Background()
	r, m, s := setup(t)
	obj, _ := noteKind.Encode(noteKind.New(store.ServerScope(), noteSpec{Text: "hello"}))
	if err := s.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, obj) }); err != nil {
		t.Fatal(err)
	}
	var steps []string
	if err := r.Reconcile(ctx, obj.ID, func(_ store.ID, _ int, s agent.Step) { steps = append(steps, s.Op) }); err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || steps[1] != "WriteFile" {
		t.Errorf("steps = %v", steps)
	}
	got, _ := noteKind.Get(ctx, s, obj.ID)
	if got.Status.Phase != store.PhaseReady || got.Status.ObservedGeneration != 1 || !got.Status.IsTrue("Ready") || got.Status.Path == "" {
		t.Errorf("status = %+v", got.Status)
	}
	data, _ := m.Backend().Files.ReadFile(ctx, notePath(obj.ID), 0)
	if string(data) != "hello" {
		t.Errorf("file = %q", data)
	}

	// Reconciling again changes nothing on the machine.
	m.ResetCalls()
	if err := r.Reconcile(ctx, obj.ID, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Calls() {
		if c.Op == "write" {
			t.Errorf("a second reconcile wrote %s", c.Target)
		}
	}

	if err := s.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Delete(ctx, obj.ID, 0) }); err != nil {
		t.Fatal(err)
	}
	if err := r.ReconcileAll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, obj.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the deleted note should be purged: %v", err)
	}
	if _, err := m.Backend().Files.Stat(ctx, notePath(obj.ID)); !errors.Is(err, system.ErrNotFound) {
		t.Error("the note's file should be gone")
	}
}

func TestReconcileFailureIsRecorded(t *testing.T) {
	ctx := context.Background()
	r, m, s := setup(t)
	obj, _ := noteKind.Encode(noteKind.New(store.ServerScope(), noteSpec{Text: "x"}))
	if err := s.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, obj) }); err != nil {
		t.Fatal(err)
	}
	m.FailNext("files.write", notePath(obj.ID), errors.New("disk full"))
	if err := r.Reconcile(ctx, obj.ID, nil); err == nil {
		t.Fatal("the reconcile should fail")
	}
	got, _ := s.Get(ctx, obj.ID)
	var st noteStatus
	if err := json.Unmarshal(got.Status, &st); err != nil {
		t.Fatal(err)
	}
	if st.Phase != store.PhaseFailed || st.IsTrue("Ready") || st.Message == "" {
		t.Errorf("status after failure = %+v", st)
	}
}

type otherSpec struct{}

func TestNoReconciler(t *testing.T) {
	ctx := context.Background()
	reg := store.NewKindRegistry()
	other := store.Define[otherSpec, store.Status](store.KindInfo{Name: "test.other", Prefix: "other", Scope: store.ScopeServer, Title: "Other", Plural: "others", Description: "No reconciler."})
	if err := reg.Register(other); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	r := &Runner{Store: s, Registry: NewRegistry()}
	obj, _ := other.Encode(other.New(store.ServerScope(), otherSpec{}))
	if err := s.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, obj) }); err != nil {
		t.Fatal(err)
	}
	if err := r.Reconcile(ctx, obj.ID, nil); !errors.Is(err, ErrNoReconciler) {
		t.Errorf("err = %v", err)
	}
}

func createNote(t *testing.T, s *store.Memory, text string) store.ID {
	t.Helper()
	ctx := context.Background()
	obj, _ := noteKind.Encode(noteKind.New(store.ServerScope(), noteSpec{Text: text}))
	if err := s.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, obj) }); err != nil {
		t.Fatal(err)
	}
	return obj.ID
}

func TestPlanChecksVerifyTheResult(t *testing.T) {
	ctx := context.Background()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/", http.StatusMovedPermanently)
		}
	}))
	defer web.Close()
	passing := []HealthCheck{
		{Name: "page", Type: CheckHTTP, Target: web.URL},
		{Name: "redirect", Type: CheckHTTP, Target: web.URL + "/old", Expect: "301"},
		{Name: "port", Type: CheckTCP, Target: web.Listener.Addr().String()},
		{Name: "ssh", Type: CheckUnit, Target: "ssh.service"},
	}
	r, _, s := setup(t, passing...)
	id := createNote(t, s, "checked")
	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatalf("checks that pass: %v", err)
	}
	if got, _ := noteKind.Get(ctx, s, id); got.Status.Phase != store.PhaseReady {
		t.Errorf("status = %+v", got.Status)
	}

	// A port nothing listens on.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().String()
	ln.Close()
	r, _, s = setup(t, HealthCheck{Name: "worker", Type: CheckTCP, Target: closed, Timeout: 50 * time.Millisecond})
	r.Checker = AgentChecker{Agent: r.Agent, Interval: 10 * time.Millisecond}
	r.Log = slog.New(slog.DiscardHandler)
	id = createNote(t, s, "unchecked")
	err := r.Reconcile(ctx, id, nil)
	if !errors.Is(err, ErrCheckFailed) {
		t.Fatalf("a check that never passes fails the reconcile: %v", err)
	}
	got, _ := noteKind.Get(ctx, s, id)
	if got.Status.Phase != store.PhaseFailed || got.Status.IsTrue("Ready") || got.Status.Path == "" {
		t.Errorf("the status says the check failed and keeps the kind's fields: %+v", got.Status)
	}
	if c, ok := got.Status.Condition("Ready"); !ok || c.Reason != "VerifyFailed" || c.Code != ErrCheckFailed.Code {
		t.Errorf("Ready condition = %+v", c)
	}
}

func TestCheckTypes(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	checker := AgentChecker{Agent: agent.NewLocal(m.Backend(), nil), Interval: 5 * time.Millisecond}
	quick := func(c HealthCheck) HealthCheck { c.Timeout = 30 * time.Millisecond; return c }
	tls := httptest.NewUnstartedServer(http.NotFoundHandler())
	// The untrusted check makes the server log failed handshakes.
	tls.Config.ErrorLog = log.New(io.Discard, "", 0)
	tls.StartTLS()
	defer tls.Close()
	for _, tc := range []struct {
		check HealthCheck
		pass  bool
	}{
		{HealthCheck{Name: "running", Type: CheckUnit, Target: "ssh.service"}, true},
		{HealthCheck{Name: "stopped", Type: CheckUnit, Target: "ssh.service", Expect: "inactive"}, false},
		{HealthCheck{Name: "missing page", Type: CheckHTTP, Target: tls.URL}, false},
		{HealthCheck{Name: "untrusted", Type: CheckTLS, Target: tls.Listener.Addr().String()}, false},
		{HealthCheck{Name: "localhost", Type: CheckDNS, Target: "localhost", Expect: "127.0.0.1"}, true},
		{HealthCheck{Name: "nonsense", Type: "ping", Target: "example.test"}, false},
	} {
		err := checker.Check(ctx, "", quick(tc.check))
		if (err == nil) != tc.pass {
			t.Errorf("%s: %v", tc.check.Name, err)
		}
		if err != nil && !errors.Is(err, ErrCheckFailed) {
			t.Errorf("%s: failures carry a code: %v", tc.check.Name, err)
		}
	}
	var coded *i18n.Error
	err := checker.Check(ctx, "", quick(HealthCheck{Name: "stopped", Type: CheckUnit, Target: "ssh.service", Expect: "inactive"}))
	if !errors.As(err, &coded) || coded.Params["reason"] != "ssh.service is active, not inactive" {
		t.Errorf("the reason says what was seen: %v", err)
	}
}

// slowReconciler counts how many reconciles of one resource run at once.
type slowReconciler struct {
	running, most *atomic.Int32
}

func (s slowReconciler) Plan(ctx context.Context, obj *store.Object[noteSpec, noteStatus], req Request) (Plan, error) {
	return Plan{}, nil
}

func (s slowReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	n := s.running.Add(1)
	defer s.running.Add(-1)
	for {
		most := s.most.Load()
		if n <= most || s.most.CompareAndSwap(most, n) {
			break
		}
	}
	time.Sleep(20 * time.Millisecond)
	st := obj.Status
	return st, ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
}

func TestReconcilesOfOneResourceDontOverlap(t *testing.T) {
	ctx := context.Background()
	reg := store.NewKindRegistry()
	if err := reg.Register(noteKind); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	var running, most atomic.Int32
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, slowReconciler{running: &running, most: &most})); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: s, Agent: agent.NewLocal(sim.New(sim.Options{}).Backend(), nil), Registry: recs}
	id := createNote(t, s, "busy")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.Reconcile(ctx, id, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Errorf("%d reconciles of the same resource ran at once", most.Load())
	}
	if len(r.locks.locks) != 0 {
		t.Errorf("locks are released: %v", r.locks.locks)
	}
}

// Whoever wants a resource left alone waits for the reconcile of it that
// runs, and for no other's.
func TestIdleWaitsForTheRunningReconcile(t *testing.T) {
	ctx := context.Background()
	r, s, _, entered, release := holdSetup(t)
	id, other := createNote(t, s, "busy"), createNote(t, s, "quiet")
	reconciled := make(chan error, 1)
	go func() { reconciled <- r.Reconcile(ctx, id, nil) }()
	<-entered
	if err := r.Idle(ctx, other); err != nil {
		t.Errorf("waiting for a resource nothing reconciles: %v", err)
	}
	brief, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := r.Idle(brief, id); err == nil {
		t.Error("the resource is idle while it is reconciled")
	}
	idle := make(chan error, 1)
	go func() { idle <- r.Idle(ctx, id) }()
	close(release)
	if err := <-idle; err != nil {
		t.Error(err)
	}
	select {
	case err := <-reconciled:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the reconcile doesn't end")
	}
	if len(r.locks.locks) != 0 {
		t.Errorf("locks are released: %v", r.locks.locks)
	}
}

// run starts the runner's queue for the rest of the test.
func run(t *testing.T, r *Runner, interval time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx, interval)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestResyncPutsBackWhatDrifted(t *testing.T) {
	r, m, s := setup(t)
	bus := events.NewMemory(100)
	r.Events = bus
	drifts := bus.Subscribe(events.Filter{Types: []string{"test.note.drifted"}}, 4)
	defer drifts.Close()
	id := createNote(t, s, "drifted")
	run(t, r, 100*time.Millisecond)
	path := notePath(id)
	ctx := context.Background()
	// The first pass runs at once and writes the note nobody reconciled yet.
	waitFor(t, "wrote the note", func() bool {
		data, err := m.Backend().Files.ReadFile(ctx, path, 0)
		return err == nil && string(data) == "drifted"
	})
	waitFor(t, "marked the note ready", func() bool {
		got, err := noteKind.Get(ctx, s, id)
		return err == nil && got.Status.Phase == store.PhaseReady
	})
	// A pass while the note was being written queues it again as
	// unfinished, and that reconcile puts back what is missing without
	// calling it drift, so the machine changes once the queue is done.
	waitFor(t, "finished what the passes queued", func() bool { st := r.Stats(); return st.Queued == 0 && st.Running == 0 })
	select {
	case e := <-drifts.C:
		t.Fatalf("writing a note for the first time isn't drift: %+v", e)
	default:
	}
	// Later passes put back what changed on the machine, and say so.
	if err := m.Backend().Files.Remove(ctx, path); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "put the note back", func() bool {
		_, err := m.Backend().Files.Stat(ctx, path)
		return err == nil
	})
	select {
	case e := <-drifts.C:
		var d events.Drift
		if err := json.Unmarshal(e.Data, &d); err != nil || !d.Corrected || d.Source != "resync" || len(d.Changes) == 0 || e.Subject != id || e.Severity != events.SeverityWarning {
			t.Errorf("drift event = %+v, %+v", e, d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no drift event")
	}
	waitFor(t, "recorded the correction", func() bool {
		got, _ := noteKind.Get(ctx, s, id)
		c, ok := got.Status.Condition(ConditionDrifted)
		return ok && c.Status == store.ConditionFalse && c.Reason == "Corrected" && strings.Contains(c.Message, path)
	})
	// The pass that put it back is counted once it has queued everything.
	waitFor(t, "counted the passes", func() bool { return r.Stats().Resyncs >= 2 })
}

// A look asked for comes when it is due, and does what the resync does: what
// it puts back had drifted.
func TestLookAgain(t *testing.T) {
	r, m, s := setup(t)
	ctx := context.Background()
	id := createNote(t, s, "original")
	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	run(t, r, time.Hour)
	waitFor(t, "finished the first pass", func() bool { st := r.Stats(); return st.Resyncs == 1 && st.Queued == 0 && st.Running == 0 })
	if err := m.Backend().Files.WriteFile(ctx, notePath(id), []byte("edited"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	r.LookAgain(id, time.Hour)
	if st := r.Stats(); st.Queued != 1 || st.Waiting != 1 {
		t.Errorf("an hour before the look, the queue shows %+v", st)
	}
	r.LookAgain(id, 10*time.Millisecond)
	waitFor(t, "put the file back", func() bool {
		data, _ := m.Backend().Files.ReadFile(ctx, notePath(id), 0)
		return string(data) == "original"
	})
	waitFor(t, "took it for drift", func() bool {
		got, _ := noteKind.Get(ctx, s, id)
		c, ok := got.Status.Condition(ConditionDrifted)
		return ok && c.Reason == "Corrected"
	})
	if st := r.Stats(); st.Queued != 0 {
		t.Errorf("after the look, the queue shows %+v", st)
	}
}

func TestReportedDrift(t *testing.T) {
	r, m, s := setup(t)
	bus := events.NewMemory(100)
	r.Events = bus
	drifts := bus.Subscribe(events.Filter{Types: []string{"*.drifted"}}, 4)
	defer drifts.Close()
	ctx := context.Background()
	id := createNote(t, s, "original")
	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	// Someone edits the file by hand; the agent notices before the queue
	// runs, and the report stands until the queue puts the file back.
	if err := m.Backend().Files.WriteFile(ctx, notePath(id), []byte("edited"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := r.ReportDrift(ctx, DriftReport{Resource: id, Changes: []string{notePath(id) + " was edited"}}); err != nil {
		t.Fatal(err)
	}
	got, _ := noteKind.Get(ctx, s, id)
	if !got.Status.IsTrue(ConditionDrifted) || got.Status.Phase != store.PhaseReady {
		t.Errorf("status after the report = %+v", got.Status)
	}
	if e := <-drifts.C; e.Subject != id || !strings.Contains(e.Message, "was edited") {
		t.Errorf("event = %+v", e)
	}
	run(t, r, time.Hour)
	r.Enqueue(id, "drift")
	waitFor(t, "put the file back", func() bool {
		data, _ := m.Backend().Files.ReadFile(ctx, notePath(id), 0)
		return string(data) == "original"
	})
	waitFor(t, "cleared the condition", func() bool {
		got, _ := noteKind.Get(ctx, s, id)
		c, ok := got.Status.Condition(ConditionDrifted)
		return ok && c.Status == store.ConditionFalse
	})
	if err := r.ReportDrift(ctx, DriftReport{Resource: store.NewID("note")}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a report about a resource that doesn't exist: %v", err)
	}
}

// A reconcile asked for because something the resource depends on changed
// makes the changes it was asked for, and a change set's job carries out
// its own: neither is drift, so the resource is marked with no Drifted
// condition and no <kind>.drifted is published.
func TestWhatADependencyAsksForIsNoDrift(t *testing.T) {
	r, m, s := setup(t)
	bus := events.NewMemory(100)
	r.Events = bus
	drifts := bus.Subscribe(events.Filter{Types: []string{"*.drifted"}}, 4)
	defer drifts.Close()
	ctx := context.Background()
	id := createNote(t, s, "original")
	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	// The note's plan writes the file again once it's gone, as a plan
	// changes what changed among what the resource depends on.
	files := m.Backend().Files
	gone := func() {
		t.Helper()
		if err := files.Remove(ctx, notePath(id)); err != nil {
			t.Fatal(err)
		}
	}
	back := func() bool {
		_, err := files.Stat(ctx, notePath(id))
		return err == nil
	}
	gone()
	if err := r.Reconcile(ctx, id, nil); err != nil || !back() {
		t.Fatalf("a change set's reconcile = %v, note there: %v", err, back())
	}
	run(t, r, time.Hour)
	waitFor(t, "finished the first pass", func() bool {
		st := r.Stats()
		return st.Resyncs >= 1 && st.Reconciles >= 3 && st.Queued == 0 && st.Running == 0
	})
	gone()
	r.Enqueue(id, "the active modules changed")
	waitFor(t, "wrote the note again", back)
	waitFor(t, "finished the reconcile", func() bool { st := r.Stats(); return st.Reconciles >= 4 && st.Running == 0 })
	select {
	case e := <-drifts.C:
		t.Errorf("drift was reported: %+v", e)
	default:
	}
	got, err := noteKind.Get(ctx, s, id)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := got.Status.Condition(ConditionDrifted); ok || r.Stats().Drift != 0 {
		t.Errorf("the note is marked as drifted: %+v, %d", c, r.Stats().Drift)
	}
	// Reconciled as the resync does, the same change is drift.
	gone()
	if err := r.Resync(ctx, id); err != nil || !back() {
		t.Fatalf("resyncing = %v, note there: %v", err, back())
	}
	select {
	case e := <-drifts.C:
		if e.Subject != id {
			t.Errorf("drift = %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Error("resyncing reported no drift")
	}
}

// A new version of Racksail may set the same things up differently, which
// is no drift. What changes after its first pass is again.
func TestWhatAnUpdateChangesIsNoDrift(t *testing.T) {
	r, m, s := setup(t)
	ctx := context.Background()
	id := createNote(t, s, "original")
	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	files := m.Backend().Files
	gone := func() {
		t.Helper()
		if err := files.Remove(ctx, notePath(id)); err != nil {
			t.Fatal(err)
		}
	}
	gone()
	var through atomic.Int64
	r.Updated = func() { through.Add(1) }
	run(t, r, 100*time.Millisecond)
	waitFor(t, "wrote the note again", func() bool {
		_, err := files.Stat(ctx, notePath(id))
		return err == nil
	})
	waitFor(t, "went through everything twice", func() bool { st := r.Stats(); return st.Resyncs >= 2 && st.Running == 0 })
	if got := r.Stats().Drift; got != 0 || through.Load() != 1 {
		t.Errorf("drift was found %d times after an update, which was noted %d times", got, through.Load())
	}
	gone()
	waitFor(t, "found drift", func() bool { return r.Stats().Drift == 1 })
	if through.Load() != 1 {
		t.Errorf("the update was noted %d times", through.Load())
	}
}

// A resource the resync or a drift report queued looks for drift, unless
// something else asked for it too, before or after: its reconcile then
// makes the changes that was asked for.
func TestOnlyResyncsAndDriftReportsLookForDrift(t *testing.T) {
	var q workQueue
	q.setRunning(true)
	now := time.Now()
	resync, reported, joined, first := store.NewID("note"), store.NewID("note"), store.NewID("note"), store.NewID("note")
	q.push(resync, now, reasonResync)
	q.push(reported, now, reasonDrift)
	q.push(reported, now, reasonResync)
	q.push(joined, now, reasonResync)
	q.push(joined, now, "the active modules changed")
	q.push(first, now, "the active modules changed")
	q.push(first, now, reasonResync)
	want := map[store.ID]bool{resync: true, reported: true, joined: false, first: false}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for range want {
		it := q.next(ctx, time.Now)
		if it == nil {
			t.Fatal("the queue ran dry")
		}
		if it.drift != want[it.id] {
			t.Errorf("%s looks for drift: %v", it.id, it.drift)
		}
	}
}

// followingNotes writes notes and, whenever a note's new text is written,
// names the notes that follow it.
type followingNotes struct {
	noteReconciler
	followers map[store.ID][]store.ID
}

func (f followingNotes) Notify(_ context.Context, before *store.Resource, applied json.RawMessage) []Dependent {
	var was, now noteStatus
	if len(before.Status) > 0 {
		if err := json.Unmarshal(before.Status, &was); err != nil {
			return nil
		}
	}
	if err := json.Unmarshal(applied, &now); err != nil || now.ObservedGeneration == was.ObservedGeneration {
		return nil
	}
	var out []Dependent
	for _, id := range f.followers[before.ID] {
		out = append(out, Dependent{ID: id, Reason: "the note it follows has new text"})
	}
	return out
}

// The resources a reconciler names once it stored a status their plans
// read are queued as asked for, even those the resync queued already, so
// what they change isn't taken for drift. A reconcile that stores what
// was there queues nobody.
func TestDependentsFollowTheStatusTheyRead(t *testing.T) {
	ctx := context.Background()
	r, _, s := setup(t)
	followed, follower := createNote(t, s, "followed"), createNote(t, s, "follower")
	r.Registry = NewRegistry()
	if err := r.Registry.Register(Typed(noteKind, followingNotes{followers: map[store.ID][]store.ID{followed: {follower}}})); err != nil {
		t.Fatal(err)
	}
	r.queue.setRunning(true)
	next := func() *queued {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		return r.queue.next(ctx, time.Now)
	}
	if err := r.Reconcile(ctx, follower, nil); err != nil {
		t.Fatal(err)
	}
	if queued, _, _, _ := r.queue.counts(time.Now()); queued != 0 {
		t.Fatalf("a note nobody follows queued %d", queued)
	}

	r.queue.push(follower, time.Now(), reasonResync)
	if err := r.Reconcile(ctx, followed, nil); err != nil {
		t.Fatal(err)
	}
	if it := next(); it == nil || it.id != follower || it.drift {
		t.Fatalf("once the followed note was written, the queue has %+v", it)
	}
	if err := r.Reconcile(ctx, followed, nil); err != nil {
		t.Fatal(err)
	}
	if queued, _, _, _ := r.queue.counts(time.Now()); queued != 0 {
		t.Errorf("a reconcile that stored the same status queued %d", queued)
	}

	res, err := s.Get(ctx, followed)
	if err != nil {
		t.Fatal(err)
	}
	res.Spec = json.RawMessage(`{"text":"followed again"}`)
	if err := s.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Update(ctx, res) }); err != nil {
		t.Fatal(err)
	}
	if err := r.Reconcile(ctx, followed, nil); err != nil {
		t.Fatal(err)
	}
	if it := next(); it == nil || it.id != follower || it.drift || it.reason != "the note it follows has new text" {
		t.Errorf("once the followed note had new text, the queue has %+v", it)
	}
}

// flakyReconciler fails until failures runs out.
type flakyReconciler struct {
	failures *atomic.Int32
	calls    *atomic.Int32
}

func (f flakyReconciler) Plan(ctx context.Context, obj *store.Object[noteSpec, noteStatus], req Request) (Plan, error) {
	return Plan{}, nil
}

func (f flakyReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	f.calls.Add(1)
	st := obj.Status
	if f.failures.Add(-1) >= 0 {
		err := i18n.ErrUnavailable.New("what", "The mirror")
		st.Phase, st.Message = store.PhaseFailed, err.Message
		return st, err
	}
	return st, ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
}

func TestFailedReconcilesAreRetried(t *testing.T) {
	ctx := context.Background()
	reg := store.NewKindRegistry()
	if err := reg.Register(noteKind); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	var failures, calls atomic.Int32
	failures.Store(2)
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, flakyReconciler{failures: &failures, calls: &calls})); err != nil {
		t.Fatal(err)
	}
	bus := events.NewMemory(100)
	failed := bus.Subscribe(events.Filter{Types: []string{"test.note.failed"}}, 4)
	defer failed.Close()
	// The first look at everything can queue what isn't set up yet twice, so
	// what the test counts comes after it.
	add := func(r *Runner, name string) store.ID {
		run(t, r, time.Hour)
		waitFor(t, "looked at everything", func() bool { return r.Stats().Resyncs == 1 })
		id := createNote(t, s, name)
		r.Enqueue(id, "it is new")
		return id
	}
	r := &Runner{Store: s, Registry: recs, Events: bus, Backoff: 10 * time.Millisecond, Log: slog.New(slog.DiscardHandler)}
	id := add(r, "flaky")
	waitFor(t, "succeeded after its retries", func() bool {
		got, _ := noteKind.Get(ctx, s, id)
		return got.Status.Phase == store.PhaseReady && r.Failures(id) == 0
	})
	if calls.Load() != 3 {
		t.Errorf("calls = %d", calls.Load())
	}
	// Only the first failure in a row is news.
	if e := <-failed.C; e.Subject != id || e.Severity != events.SeverityError {
		t.Errorf("failure event = %+v", e)
	}
	select {
	case e := <-failed.C:
		t.Errorf("a second failure event: %+v", e)
	default:
	}

	// After MaxRetries failures in a row the queue stops retrying on its
	// own.
	failures.Store(100)
	calls.Store(0)
	r2 := &Runner{Store: s, Registry: recs, Backoff: time.Millisecond, MaxRetries: 2, Log: slog.New(slog.DiscardHandler)}
	other := add(r2, "hopeless")
	waitFor(t, "gave up", func() bool { return r2.Failures(other) == 3 })
	time.Sleep(50 * time.Millisecond)
	if r2.Failures(other) != 3 {
		t.Errorf("failures = %d, want the first try and two retries", r2.Failures(other))
	}
}

// gateReconciler counts how many reconciles of its kind run at once.
type gateReconciler struct {
	running, most *atomic.Int32
	limit         int
}

func (g gateReconciler) Plan(ctx context.Context, obj *store.Object[noteSpec, noteStatus], req Request) (Plan, error) {
	return Plan{}, nil
}

func (g gateReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	n := g.running.Add(1)
	defer g.running.Add(-1)
	for {
		most := g.most.Load()
		if n <= most || g.most.CompareAndSwap(most, n) {
			break
		}
	}
	time.Sleep(15 * time.Millisecond)
	st := obj.Status
	return st, ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
}

func (g gateReconciler) Concurrency() int { return g.limit }

func TestConcurrencyLimits(t *testing.T) {
	for _, tc := range []struct {
		name          string
		limit, global int
		want          int32
	}{
		{"the kind's own limit", 1, 8, 1},
		{"the runner's default per kind", 0, 8, 2},
		{"the limit across kinds", 5, 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			reg := store.NewKindRegistry()
			if err := reg.Register(noteKind); err != nil {
				t.Fatal(err)
			}
			s := store.NewMemory(reg)
			var running, most atomic.Int32
			recs := NewRegistry()
			if err := recs.Register(Typed(noteKind, gateReconciler{running: &running, most: &most, limit: tc.limit})); err != nil {
				t.Fatal(err)
			}
			r := &Runner{Store: s, Registry: recs, Workers: tc.global}
			var ids []store.ID
			for i := range 8 {
				ids = append(ids, createNote(t, s, fmt.Sprint(i)))
			}
			var wg sync.WaitGroup
			for _, id := range ids {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := r.Reconcile(ctx, id, nil); err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			if most.Load() != tc.want {
				t.Errorf("%d ran at once, want %d", most.Load(), tc.want)
			}
		})
	}
}

func TestStatusShowsWorkInProgress(t *testing.T) {
	r, _, s := setup(t)
	ctx := context.Background()
	id := createNote(t, s, "x")
	w := s.Watch(store.WatchFilter{IDs: []store.ID{id}}, 16)
	defer w.Close()
	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	var phases []store.Phase
	for len(phases) < 2 {
		select {
		case c := <-w.C:
			phases = append(phases, c.Phase)
		case <-time.After(time.Second):
			t.Fatalf("phases = %v", phases)
		}
	}
	if phases[0] != store.PhaseApplying || phases[1] != store.PhaseReady {
		t.Errorf("phases = %v", phases)
	}
	// Reconciling a resource that is ready changes nothing about it.
	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-w.C:
		if c.Phase != store.PhaseReady {
			t.Errorf("a resync of a ready resource reported %v", c.Phase)
		}
	case <-time.After(100 * time.Millisecond):
	}
}

// orderReconciler writes notes like noteReconciler and records the order it
// reconciles them in.
type orderReconciler struct {
	noteReconciler
	mu   *sync.Mutex
	seen *[]store.ID
}

func (o orderReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	o.mu.Lock()
	*o.seen = append(*o.seen, obj.ID)
	o.mu.Unlock()
	return o.noteReconciler.Apply(ctx, obj, plan, ex)
}

func TestRunCarriesOutUnfinishedChangesFirst(t *testing.T) {
	ctx := context.Background()
	reg := store.NewKindRegistry()
	if err := reg.Register(noteKind); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	m := sim.New(sim.Options{})
	var mu sync.Mutex
	var seen []store.ID
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, orderReconciler{mu: &mu, seen: &seen})); err != nil {
		t.Fatal(err)
	}
	// One worker, so the order the queue takes resources in is the order
	// they are reconciled in.
	r := &Runner{Store: s, Agent: agent.NewLocal(m.Backend(), nil), Registry: recs, Workers: 1}
	// The notes that are in place were created first, so going by creation
	// alone would leave the waiting one for last.
	var done []store.ID
	for i := range 3 {
		id := createNote(t, s, fmt.Sprint("done ", i))
		if err := r.Reconcile(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		done = append(done, id)
	}
	waiting := createNote(t, s, "waiting")
	mu.Lock()
	seen = nil
	mu.Unlock()
	run(t, r, time.Hour)
	waitFor(t, "reconciled every note", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) >= 4
	})
	mu.Lock()
	// The resync pass that follows may take the waiting note once more.
	order := slices.Clone(seen[:4])
	mu.Unlock()
	if order[0] != waiting || !slices.Equal(order[1:], done) {
		t.Errorf("reconciled %v, want the waiting note %s first, then %v", order, waiting, done)
	}
	if data, _ := m.Backend().Files.ReadFile(ctx, notePath(waiting), 0); string(data) != "waiting" {
		t.Errorf("the waiting note = %q", data)
	}
}

// turnReconciler gives notes the turn their text names.
type turnReconciler struct {
	noteReconciler
	mu    *sync.Mutex
	order *[]string
}

func (r turnReconciler) Turn(res *store.Resource) Turn {
	obj, err := noteKind.Decode(res)
	if err != nil {
		return TurnRest
	}
	switch strings.Fields(obj.Spec.Text)[0] {
	case "pool":
		return TurnPools
	case "union":
		return TurnUnions
	case "module":
		return TurnModules
	}
	return TurnRest
}

func (r turnReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	r.mu.Lock()
	*r.order = append(*r.order, strings.Fields(obj.Spec.Text)[0])
	r.mu.Unlock()
	return r.noteReconciler.Apply(ctx, obj, plan, ex)
}

// A server that starts without anything the panel set up gets it all back
// in turns, and none of that is drift.
func TestSetUpInTurns(t *testing.T) {
	ctx := context.Background()
	r, _, s := setup(t)
	for _, text := range []string{"site 1", "module 1", "union 1", "site 2", "pool 1", "module 2", "pool 2"} {
		if err := r.Reconcile(ctx, createNote(t, s, text), nil); err != nil {
			t.Fatal(err)
		}
	}
	// The server starts anew: the notes are ready, and their files gone.
	m := sim.New(sim.Options{})
	var mu sync.Mutex
	var order []string
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, turnReconciler{mu: &mu, order: &order})); err != nil {
		t.Fatal(err)
	}
	bus := events.NewMemory(100)
	published := bus.Subscribe(events.Filter{Types: []string{"test.note.*"}}, 20)
	defer published.Close()
	rebuilt := make(chan struct{})
	note := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, what)
	}
	r = &Runner{
		Store: s, Agent: agent.NewLocal(m.Backend(), nil), Registry: recs, Events: bus,
		Rebuilding: func(context.Context) { note("lists") },
		Rebuilt:    func() { note("all"); close(rebuilt) },
	}
	r.SetUp(ctx, TurnPools)
	r.SetUp(ctx, TurnUnions)
	mu.Lock()
	if got := strings.Join(order, " "); got != "pool pool union" {
		t.Errorf("before the rest came %s", got)
	}
	mu.Unlock()
	run(t, r, time.Hour)
	select {
	case <-rebuilt:
	case <-time.After(10 * time.Second):
		t.Fatal("not everything was set up again")
	}
	waitFor(t, "the first resync", func() bool { return r.Stats().Resyncs == 1 && r.Stats().Queued+r.Stats().Running == 0 })
	mu.Lock()
	if got := strings.Join(order[:9], " "); got != "pool pool union lists module module site site all" {
		t.Errorf("the server was set up in the order %s", got)
	}
	mu.Unlock()
	select {
	case e := <-published.C:
		t.Errorf("setting everything up published %s: %s", e.Type, e.Message)
	default:
	}
}

// needyReconciler has a note that needs a server fail until that was carried
// out, which takes until the note was tried and tried again, and one without a
// chance always fail.
type needyReconciler struct {
	noteReconciler
	tries     *atomic.Int32
	tried, up chan struct{}
	once      *sync.Once
}

func (r needyReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	st, err := obj.Status, i18n.ErrUnavailable.New("what", obj.Spec.Text)
	switch obj.Spec.Text {
	case "server":
		<-r.tried
		defer r.once.Do(func() { close(r.up) })
	case "database":
		select {
		case <-r.up:
		default:
			if r.tries.Add(1) == 2 {
				close(r.tried)
			}
			st.Phase, st.Message = store.PhaseFailed, err.Message
			return st, err
		}
	case "hopeless":
		st.Phase, st.Message = store.PhaseFailed, err.Message
		return st, err
	}
	return r.noteReconciler.Apply(ctx, obj, plan, ex)
}

// On a server that starts without anything, what comes before something it
// needs fails until that is there. Only what fails after everything had its
// turn is reported.
func TestSetUpBeforeWhatItNeeds(t *testing.T) {
	ctx := context.Background()
	r, _, s := setup(t)
	database, server, hopeless := createNote(t, s, "database"), createNote(t, s, "server"), createNote(t, s, "hopeless")
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, needyReconciler{tries: new(atomic.Int32), tried: make(chan struct{}), up: make(chan struct{}), once: new(sync.Once)})); err != nil {
		t.Fatal(err)
	}
	bus := events.NewMemory(100)
	published := bus.Subscribe(events.Filter{Types: []string{"test.note.*"}}, 20)
	defer published.Close()
	r.Registry, r.Events, r.Backoff = recs, bus, time.Millisecond
	r.Rebuilt = func() {
		if r.Failures(hopeless) == 0 {
			t.Error("not everything was tried")
		}
		select {
		case e := <-published.C:
			t.Errorf("while everything was set up came %s of %s: %s", e.Type, e.Subject, e.Message)
		default:
		}
	}
	run(t, r, time.Hour)
	waitFor(t, "the database", func() bool {
		o, err := noteKind.Get(ctx, s, database)
		return err == nil && o.Status.Phase == store.PhaseReady
	})
	waitFor(t, "the first resync", func() bool {
		st := r.Stats()
		return st.Resyncs == 1 && st.Queued+st.Running == 0
	})
	if n := r.Failures(database) + r.Failures(server); n != 0 {
		t.Errorf("%d failures of what is there now", n)
	}
	if e := <-published.C; e.Type != "test.note.failed" || e.Subject != hopeless {
		t.Errorf("published %s of %s: %s", e.Type, e.Subject, e.Message)
	}
	select {
	case e := <-published.C:
		t.Errorf("published %s of %s too: %s", e.Type, e.Subject, e.Message)
	default:
	}
}

// lateReconciler has a note fail twice. The second time it only does once the
// server was set up, which another note keeps from ending before.
type lateReconciler struct {
	noteReconciler
	tries       *atomic.Int32
	again, over chan struct{}
}

func (r lateReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	if obj.Spec.Text == "last" {
		<-r.again
		return r.noteReconciler.Apply(ctx, obj, plan, ex)
	}
	n := r.tries.Add(1)
	if n == 2 {
		close(r.again)
		<-r.over
	}
	if n <= 2 {
		st, err := obj.Status, i18n.ErrUnavailable.New("what", obj.Spec.Text)
		st.Phase, st.Message = store.PhaseFailed, err.Message
		return st, err
	}
	return r.noteReconciler.Apply(ctx, obj, plan, ex)
}

// A try that began while the server was set up can fail when that is over.
// It isn't reported either: what follows tries it once more.
func TestATryOutlastsTheSetUp(t *testing.T) {
	ctx := context.Background()
	r, _, s := setup(t)
	late := createNote(t, s, "late")
	createNote(t, s, "last")
	over := make(chan struct{})
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, lateReconciler{tries: new(atomic.Int32), again: make(chan struct{}), over: over})); err != nil {
		t.Fatal(err)
	}
	bus := events.NewMemory(100)
	published := bus.Subscribe(events.Filter{Types: []string{"test.note.*"}}, 20)
	defer published.Close()
	r.Registry, r.Events, r.Backoff, r.Rebuilt = recs, bus, time.Millisecond, func() { close(over) }
	run(t, r, time.Hour)
	waitFor(t, "ready", func() bool {
		o, err := noteKind.Get(ctx, s, late)
		return err == nil && o.Status.Phase == store.PhaseReady && r.Failures(late) == 0
	})
	select {
	case e := <-published.C:
		t.Errorf("published %s of %s: %s", e.Type, e.Subject, e.Message)
	default:
	}
}

// A server whose settings are back while nothing has a place yet gets its
// pools, and what someone changes by hand.
func TestOnlyPools(t *testing.T) {
	ctx := context.Background()
	r, _, s := setup(t)
	var mu sync.Mutex
	var order []string
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, turnReconciler{mu: &mu, order: &order})); err != nil {
		t.Fatal(err)
	}
	r.Registry, r.OnlyPools = recs, true
	var site store.ID
	for _, text := range []string{"site 1", "module 1", "union 1", "pool 1"} {
		if id := createNote(t, s, text); text == "site 1" {
			site = id
		}
	}
	r.SetUp(ctx, TurnPools)
	r.SetUp(ctx, TurnUnions)
	// One that takes long isn't done twice at once.
	pools := make(chan struct{})
	r.Rebuilding = func(context.Context) { <-pools }
	run(t, r, time.Hour)
	time.Sleep(50 * time.Millisecond)
	if n := r.Stats().Resyncs; n != 0 {
		t.Errorf("%d resyncs before the pools were ready", n)
	}
	close(pools)
	waitFor(t, "the first resync", func() bool { return r.Stats().Resyncs == 1 && r.Stats().Queued+r.Stats().Running == 0 })
	done := func(want ...string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if got := slices.Compact(slices.Sorted(slices.Values(order))); !slices.Equal(got, want) {
			t.Errorf("carried out %v, not %v", got, want)
		}
	}
	done("pool", "union")
	if err := r.Reconcile(ctx, site, nil); err != nil {
		t.Fatal(err)
	}
	done("pool", "site", "union")
}

// A reconcile stopped part way, as when its job is canceled, says so in the
// status rather than leaving the resource looking busy.
func TestStoppedReconcilesSaySo(t *testing.T) {
	r, m, s := setup(t)
	id := createNote(t, s, "slow")
	ctx, cancel := context.WithCancelCause(context.Background())
	m.ResetCalls()
	err := r.Reconcile(ctx, id, func(_ store.ID, step int, _ agent.Step) {
		if step == 1 {
			cancel(i18n.ErrCanceled.New())
		}
	})
	if !errors.Is(err, i18n.ErrCanceled) {
		t.Errorf("a canceled reconcile = %v", err)
	}
	got, _ := noteKind.Get(context.Background(), s, id)
	if got.Status.Phase != store.PhaseFailed || got.Status.Code != i18n.ErrCanceled.Code || got.Status.IsTrue(ConditionReady) {
		t.Errorf("status after it stopped = %+v", got.Status)
	}
	st := r.Stats()
	if st.Reconciles != 1 || st.Failures != 1 || st.Running != 0 {
		t.Errorf("stats = %+v", st)
	}
	// The next reconcile finishes the job.
	if err := r.Reconcile(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := noteKind.Get(context.Background(), s, id); got.Status.Phase != store.PhaseReady {
		t.Errorf("status after another reconcile = %+v", got.Status)
	}
}

func TestQueueHealthAndStats(t *testing.T) {
	r, _, s := setup(t)
	if err := r.Check(context.Background()); err == nil {
		t.Error("a queue that isn't running isn't healthy")
	}
	createNote(t, s, "one")
	run(t, r, time.Hour)
	waitFor(t, "started the queue", func() bool { return r.Check(context.Background()) == nil })
	// The first pass is counted once it has queued the note, which it takes
	// as unfinished and may take again with every resource.
	waitFor(t, "finished the first pass", func() bool { return r.Stats().Resyncs == 1 })
	waitFor(t, "reconciled the note", func() bool { st := r.Stats(); return st.Reconciles >= 1 && st.Running == 0 && st.Queued == 0 })
	if st := r.Stats(); st.Failures != 0 || st.Retrying != 0 || st.Resyncs != 1 {
		t.Errorf("stats = %+v", st)
	}
}

// The queue counts a resource it took up as running from the moment it did,
// while it waits its turn too, and until the retry its failure called for is
// queued, so it never looks idle with a resource in hand.
func TestQueueCountsWhatItTookUp(t *testing.T) {
	r, m, s := setup(t)
	r.Backoff, r.Log = time.Hour, slog.New(slog.DiscardHandler)
	turn := make(chan struct{})
	r.Registry.AddGate(func(ctx context.Context, read store.Reader, res *store.Resource) error {
		if obj, err := noteKind.Decode(res); err == nil && obj.Spec.Text == "held" {
			select {
			case <-turn:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	run(t, r, time.Hour)
	waitFor(t, "finished the first pass", func() bool { st := r.Stats(); return st.Resyncs == 1 && st.Queued == 0 && st.Running == 0 })

	r.Enqueue(createNote(t, s, "held"), "test")
	waitFor(t, "took up the note", func() bool { return r.Stats().Queued == 0 })
	if st := r.Stats(); st.Running != 1 {
		t.Errorf("while the note waits its turn, the queue shows %+v", st)
	}
	close(turn)
	waitFor(t, "reconciled the note", func() bool { return r.Stats().Running == 0 })
	if st := r.Stats(); st.Reconciles != 1 || st.Queued != 0 {
		t.Errorf("once the note is done with, the queue shows %+v", st)
	}

	failing := createNote(t, s, "failing")
	m.FailNext("files.write", notePath(failing), errors.New("disk full"))
	r.Enqueue(failing, "test")
	waitFor(t, "tried the note", func() bool { st := r.Stats(); return st.Failures == 1 && st.Running == 0 })
	if st := r.Stats(); st.Queued != 1 || st.Waiting != 1 || st.Retrying != 1 {
		t.Errorf("once the failed note is done with, the queue shows %+v", st)
	}
}

// holdReconciler holds a reconcile until the test lets it go.
type holdReconciler struct {
	entered chan<- struct{}
	release <-chan struct{}
	calls   *atomic.Int32
	fail    *atomic.Bool
}

func (h holdReconciler) Plan(ctx context.Context, obj *store.Object[noteSpec, noteStatus], req Request) (Plan, error) {
	return Plan{}, nil
}

func (h holdReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	h.calls.Add(1)
	select {
	case h.entered <- struct{}{}:
	default:
	}
	<-h.release
	st := obj.Status
	if h.fail.Load() {
		return st, errors.New("the reconcile failed")
	}
	return st, ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
}

func holdSetup(t *testing.T) (*Runner, *store.Memory, holdReconciler, chan struct{}, chan struct{}) {
	t.Helper()
	reg := store.NewKindRegistry()
	if err := reg.Register(noteKind); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	h := holdReconciler{entered: entered, release: release, calls: &atomic.Int32{}, fail: &atomic.Bool{}}
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, h)); err != nil {
		t.Fatal(err)
	}
	return &Runner{Store: s, Registry: recs, Backoff: 5 * time.Millisecond, Log: slog.New(slog.DiscardHandler)}, s, h, entered, release
}

// A reconcile waiting for another one of the same resource stops waiting
// when its context ends, as when its job is canceled, without touching the
// resource.
func TestWaitingForAResourceEndsWithItsContext(t *testing.T) {
	ctx := context.Background()
	r, s, _, entered, release := holdSetup(t)
	id := createNote(t, s, "held")
	first := make(chan error, 1)
	go func() { first <- r.Reconcile(ctx, id, nil) }()
	<-entered
	waiting, cancel := context.WithCancelCause(ctx)
	time.AfterFunc(20*time.Millisecond, func() { cancel(i18n.ErrCanceled.New()) })
	start := time.Now()
	if err := r.Reconcile(waiting, id, nil); !errors.Is(err, i18n.ErrCanceled) {
		t.Errorf("a canceled wait = %v", err)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Errorf("the wait went on for %s after it was canceled", waited)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if got, _ := noteKind.Get(ctx, s, id); got.Status.Phase != store.PhaseReady {
		t.Errorf("status = %+v", got.Status)
	}
	if len(r.locks.locks) != 0 {
		t.Errorf("locks are released: %v", r.locks.locks)
	}
}

// When a change set's job fails to reconcile a resource, the queue doesn't
// retry it: the change set reports the failure, and the resource waits for
// its next change, a drift report or the resync.
func TestJobReconcilesAreNotRetried(t *testing.T) {
	ctx := context.Background()
	r, s, h, _, release := holdSetup(t)
	close(release)
	// The note is there before the queue starts: its first pass lists what
	// is stored then, and the next is an hour away.
	id := createNote(t, s, "fails")
	run(t, r, time.Hour)
	// The queue's first pass reconciles it once.
	waitFor(t, "reconciled the note", func() bool { st := r.Stats(); return st.Reconciles >= 1 && st.Running == 0 && st.Queued == 0 })
	h.fail.Store(true)
	before := h.calls.Load()
	if err := r.Reconcile(ctx, id, nil); err == nil {
		t.Fatal("the reconcile should fail")
	}
	time.Sleep(60 * time.Millisecond)
	if calls := h.calls.Load() - before; calls != 1 || r.Failures(id) != 0 {
		t.Errorf("after a job's reconcile failed: %d more reconciles, %d failures counted", calls, r.Failures(id))
	}
	// One the queue started is retried.
	r.Enqueue(id, "test")
	waitFor(t, "retried the failing note", func() bool { return h.calls.Load()-before >= 3 })
	h.fail.Store(false)
	waitFor(t, "put it right", func() bool { return r.Failures(id) == 0 })
}

// jobNoteReconciler writes notes like noteReconciler while something else,
// as a job would, writes the note's path into its status during a
// reconcile, and merges what it returns into the status stored by then:
// the path is the job's, the rest the reconcile's.
type jobNoteReconciler struct {
	noteReconciler
	store     store.Store
	failPlan  bool
	duringRun string
}

func (j jobNoteReconciler) write(ctx context.Context, obj *store.Object[noteSpec, noteStatus]) error {
	cur, err := noteKind.Get(ctx, j.store, obj.ID)
	if err != nil {
		return err
	}
	st := cur.Status
	st.Path = j.duringRun
	return store.SetStatus(ctx, j.store, obj.ID, st)
}

func (j jobNoteReconciler) Plan(ctx context.Context, obj *store.Object[noteSpec, noteStatus], req Request) (Plan, error) {
	if j.failPlan {
		if err := j.write(ctx, obj); err != nil {
			return Plan{}, err
		}
		return Plan{}, errors.New("the plan failed")
	}
	return j.noteReconciler.Plan(ctx, obj, req)
}

func (j jobNoteReconciler) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	if err := j.write(ctx, obj); err != nil {
		return noteStatus{}, err
	}
	return j.noteReconciler.Apply(ctx, obj, plan, ex)
}

type mergingNotes struct {
	Reconciler
}

func (mergingNotes) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got noteStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := noteKind.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	again := cur.Status.Path != got.Path
	cur.Status.Status = got.Status
	out, err := json.Marshal(cur.Status)
	return out, again, err
}

// What others write into a resource's status while it is reconciled stays
// when the reconciler merges: the status Apply returned and what the
// runner says of the reconcile go through the status stored by then, and
// a merge that says Apply worked from what has changed since has the
// resource reconciled again.
func TestMergedStatusKeepsWhatOthersWrote(t *testing.T) {
	ctx := context.Background()
	reg := store.NewKindRegistry()
	if err := reg.Register(noteKind); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	m := sim.New(sim.Options{})
	rec := &jobNoteReconciler{store: s, duringRun: "/written/by/a/job"}
	recs := NewRegistry()
	if err := recs.Register(mergingNotes{Typed(noteKind, rec)}); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: s, Agent: agent.NewLocal(m.Backend(), nil), Registry: recs, Log: slog.New(slog.DiscardHandler)}
	r.queue.setRunning(true)
	id := createNote(t, s, "hello")
	if err := r.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	obj, err := noteKind.Get(ctx, s, id)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.Path != "/written/by/a/job" || obj.Status.Phase != store.PhaseReady || obj.Status.ObservedGeneration != obj.Generation {
		t.Errorf("status = %+v", obj.Status)
	}
	if queued, _, _, _ := r.queue.counts(time.Now()); queued != 1 {
		t.Errorf("%d resources were queued again", queued)
	}

	// A failure is recorded in the status as it is by then too.
	rec.failPlan, rec.duringRun = true, "/written/while/planning"
	if err := r.Reconcile(ctx, id, nil); err == nil {
		t.Fatal("the plan's failure was lost")
	}
	obj, err = noteKind.Get(ctx, s, id)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.Path != "/written/while/planning" || obj.Status.Phase != store.PhaseFailed {
		t.Errorf("status after a failure = %+v", obj.Status)
	}
}

// A gate holds a resource back while what it waits for hasn't caught up:
// a change set's job that reaches it fails with why, and the queue leaves
// it as it is, saying why in its status, without retrying it, until it is
// asked to reconcile it once it may. A gate that can't tell fails the
// reconcile, which the queue retries.
func TestGatesHoldResourcesBack(t *testing.T) {
	ctx := context.Background()
	r, m, s := setup(t)
	r.Backoff, r.Log = 10*time.Millisecond, slog.New(slog.DiscardHandler)
	waiting := i18n.Define("test.waiting", http.StatusConflict, "This waits for {what}.")
	var open, unreadable atomic.Bool
	r.Registry.AddGate(func(ctx context.Context, read store.Reader, res *store.Resource) error {
		obj, err := noteKind.Decode(res)
		switch {
		case err != nil:
			return err
		case unreadable.Load() && obj.Spec.Text == "unreadable":
			return errors.New("the gate couldn't read what it waits for")
		case !open.Load() && strings.HasPrefix(obj.Spec.Text, "wait"):
			return waiting.New("what", "the other note")
		}
		return nil
	})
	written := func(id store.ID) bool {
		_, err := m.Backend().Files.Stat(ctx, notePath(id))
		return err == nil
	}

	held := createNote(t, s, "wait for it")
	if err := r.Reconcile(ctx, held, nil); !waiting.Is(err) {
		t.Errorf("a job reaching a resource held back = %v", err)
	}
	got, _ := noteKind.Get(ctx, s, held)
	if got.Status.Phase != store.PhasePending || got.Status.Code != waiting.Code || got.Status.Message != "This waits for the other note." || written(held) {
		t.Errorf("held back = %+v, written %v", got.Status, written(held))
	}

	// One that failed keeps saying how.
	failed := createNote(t, s, "x")
	m.FailNext("files.write", notePath(failed), errors.New("disk full"))
	if err := r.Reconcile(ctx, failed, nil); err == nil {
		t.Fatal("the reconcile should fail")
	}
	before, _ := noteKind.Get(ctx, s, failed)
	if err := s.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error {
		res, err := tx.Get(ctx, failed)
		if err != nil {
			return err
		}
		res.Spec = json.RawMessage(`{"text":"wait, it failed"}`)
		return tx.Update(ctx, res)
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.Reconcile(ctx, failed, nil); !waiting.Is(err) {
		t.Errorf("a failed resource held back = %v", err)
	}
	if after, _ := noteKind.Get(ctx, s, failed); after.Status.Phase != store.PhaseFailed || after.Status.Message != before.Status.Message {
		t.Errorf("a failed resource held back = %+v, was %+v", after.Status, before.Status)
	}

	unreadable.Store(true)
	cant := createNote(t, s, "unreadable")
	run(t, r, time.Hour)
	waitFor(t, "retried what the gate couldn't tell about", func() bool { return r.Failures(cant) >= 2 })
	waitFor(t, "went over every note", func() bool { return r.Stats().Reconciles > 0 })
	time.Sleep(50 * time.Millisecond)
	if r.Failures(held) != 0 || written(held) {
		t.Errorf("the queue retried or wrote what's held back: %d failures, written %v", r.Failures(held), written(held))
	}
	if got, _ := noteKind.Get(ctx, s, held); got.Status.Phase != store.PhasePending {
		t.Errorf("held back by the queue = %+v", got.Status)
	}

	open.Store(true)
	unreadable.Store(false)
	r.Enqueue(held, "test")
	waitFor(t, "wrote the note once it could", func() bool {
		got, _ := noteKind.Get(ctx, s, held)
		return got.Status.Phase == store.PhaseReady && written(held)
	})
	waitFor(t, "the gate could tell", func() bool { return r.Failures(cant) == 0 })
}

// removingNotes writes notes, as noteReconciler does, and holds each
// removal until the test lets it go.
type removingNotes struct {
	noteReconciler
	removing chan<- struct{}
	removed  <-chan struct{}
}

func (n removingNotes) Apply(ctx context.Context, obj *store.Object[noteSpec, noteStatus], plan Plan, ex Executor) (noteStatus, error) {
	if obj.Deleted() {
		n.removing <- struct{}{}
		<-n.removed
	}
	return n.noteReconciler.Apply(ctx, obj, plan, ex)
}

// A resource whose delete is undone while it is being removed isn't
// purged when the removal ends: it is reconciled again, which sets up what
// the removal took away.
func TestResourcesThatComeBackWhileRemovedStay(t *testing.T) {
	ctx := context.Background()
	reg := store.NewKindRegistry()
	if err := reg.Register(noteKind); err != nil {
		t.Fatal(err)
	}
	s := store.NewMemory(reg)
	m := sim.New(sim.Options{})
	removing, removed := make(chan struct{}), make(chan struct{})
	recs := NewRegistry()
	if err := recs.Register(Typed(noteKind, removingNotes{removing: removing, removed: removed})); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: s, Agent: agent.NewLocal(m.Backend(), nil), Registry: recs, Log: slog.New(slog.DiscardHandler)}
	id := createNote(t, s, "hello")
	run(t, r, time.Hour)
	waitFor(t, "wrote the note", func() bool {
		got, _ := noteKind.Get(ctx, s, id)
		st := r.Stats()
		return got.Status.Phase == store.PhaseReady && st.Running == 0 && st.Queued == 0
	})

	deletedBy := store.NewID(store.PrefixChangeSet)
	if err := s.Write(ctx, store.WriteMeta{ChangeSet: deletedBy}, func(tx store.Tx) error { return tx.Delete(ctx, id, 0) }); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.Reconcile(ctx, id, nil) }()
	<-removing
	back, _ := noteKind.Encode(noteKind.New(store.ServerScope(), noteSpec{Text: "hello again"}))
	back.ID = id
	if err := s.Write(ctx, store.WriteMeta{ChangeSet: store.NewID(store.PrefixChangeSet), UndoOf: deletedBy}, func(tx store.Tx) error {
		return tx.Create(ctx, back)
	}); err != nil {
		t.Fatal(err)
	}
	close(removed)
	if err := <-done; err != nil {
		t.Fatalf("the removal: %v", err)
	}
	if got, err := s.Get(ctx, id); err != nil || got.Deleted() {
		t.Fatalf("the note that came back = %+v, %v", got, err)
	}
	waitFor(t, "set the note up again", func() bool {
		data, err := m.Backend().Files.ReadFile(ctx, notePath(id), 0)
		got, _ := noteKind.Get(ctx, s, id)
		return err == nil && string(data) == "hello again" && got.Status.Phase == store.PhaseReady && got.Status.ObservedGeneration == got.Generation
	})
}
