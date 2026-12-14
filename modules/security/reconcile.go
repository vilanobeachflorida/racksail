package security

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// actorOf names who acts in ctx, for records and jobs.
func actorOf(ctx context.Context) string {
	if a, ok := auth.ActorFrom(ctx); ok && a != nil {
		return a.String()
	}
	return ""
}

// malwareElsewhere reports whether a scan other than id looks for
// malware, so ClamAV stays while one does.
func malwareElsewhere(ctx context.Context, rd store.Reader, id store.ID) (bool, error) {
	found := false
	err := eachScan(ctx, rd, func(o *store.Object[ScanSpec, ScanStatus]) bool {
		found = o.ID != id && o.Spec.Malware
		return !found
	})
	return found, err
}

// clamSteps sets ClamAV up for malware scans: installed on first use,
// configured from the module's settings, with the signature updater
// running and the scanner left to start when a scan needs it rather
// than at boot. stopScanner also stops the scanner, which its package
// starts when it is installed; once ClamAV is set up, a scan may be using
// it, and the scheduler stops it when it is idle instead. The services
// that run read new settings at once: the updater is restarted when its
// settings changed, and the scanner too when restartScanner says it may
// be, which holdScanner decides as the change applies; otherwise it reads
// them when it next starts.
func clamSteps(ctx context.Context, rd store.Reader, s settings, stopScanner, restartScanner bool) ([]agent.Step, error) {
	man, err := modules.ParseManifest(manifest)
	if err != nil {
		return nil, err
	}
	steps, err := modules.InstallSteps(ctx, rd, man, "clamav", modules.Install{})
	if err != nil {
		return nil, err
	}
	return append(steps,
		WriteClamConfig.Titled("Configure ClamAV's scanner and signature updates", clamConfig(s, restartScanner && !stopScanner)),
		agent.DisableUnits.Titled("Start ClamAV's scanner only when a scan needs it", agent.UnitsInput{Names: []string{clamdUnit}, Now: stopScanner, IfPresent: true}),
		agent.EnableUnits.Titled("Keep ClamAV's signatures current", agent.UnitsInput{Names: []string{freshclamUnit}, Now: true, IfPresent: true}),
	), nil
}

// clamOffSteps stops ClamAV once no scan looks for malware; its packages
// stay until the module is removed.
func clamOffSteps() []agent.Step {
	return []agent.Step{
		agent.DisableUnits.Titled("Stop ClamAV's signature updates", agent.UnitsInput{Names: []string{freshclamUnit}, Now: true, IfPresent: true}),
		agent.DisableUnits.Titled("Stop ClamAV's scanner", agent.UnitsInput{Names: []string{clamdUnit}, Now: true, IfPresent: true}),
	}
}

// scanReconciler sets up what a scan needs and keeps its status.
type scanReconciler struct{ m *Module }

func (r *scanReconciler) Plan(ctx context.Context, obj *store.Object[ScanSpec, ScanStatus], req reconcile.Request) (reconcile.Plan, error) {
	others, err := malwareElsewhere(ctx, req.Read, obj.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Deleted() || !obj.Spec.Malware {
		if others {
			return reconcile.Plan{}, nil
		}
		if installed, err := clamInstalled(ctx, req.Read); err != nil || !installed {
			return reconcile.Plan{}, err
		}
		return reconcile.Plan{Steps: clamOffSteps()}, nil
	}
	ready, err := clamSetUp(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps, err := clamSteps(ctx, req.Read, settingsFrom(ctx, req.Read), !ready, true)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{
		Steps:   steps,
		Effects: []system.Effect{{Type: system.EffectProcess, Action: "run", Target: clamdUnit, Detail: "about 1 GB of memory while a scan runs"}},
		Checks:  []reconcile.HealthCheck{{Name: "freshclam", Type: reconcile.CheckUnit, Target: freshclamUnit}},
	}, nil
}

// holdScanner decides, as a change applies rather than when it was
// planned, whether its step that configures ClamAV may restart the
// scanner: only while no scan uses it, and then holding clamLock alone
// until release is called, so no scan starts using it as it restarts. A
// scan that started since the change was planned keeps it running: the
// step leaves it be, and it reads its settings when it next starts.
func (m *Module) holdScanner(steps []agent.Step) (out []agent.Step, release func()) {
	i := slices.IndexFunc(steps, func(s agent.Step) bool { return s.Op == WriteClamConfig.Name() })
	if i < 0 {
		return steps, func() {}
	}
	var in ClamConfigInput
	raw, err := json.Marshal(steps[i].Input)
	if err != nil || json.Unmarshal(raw, &in) != nil || !in.RestartScanner {
		return steps, func() {}
	}
	if m.clamLock.TryLock() {
		return steps, m.clamLock.Unlock
	}
	in.RestartScanner = false
	out = slices.Clone(steps)
	out[i].Input = in
	return out, func() {}
}

// clamSetUp reports whether a scan's status says ClamAV was set up for
// it, which the plan reads rather than what runs in the panel now.
func clamSetUp(ctx context.Context, rd store.Reader) (bool, error) {
	ready := false
	err := eachScan(ctx, rd, func(o *store.Object[ScanSpec, ScanStatus]) bool {
		ready = o.Spec.Malware && o.Status.ClamAVReady
		return !ready
	})
	return ready, err
}

// clamInstalled reports whether the module's status says ClamAV was
// installed, so turning malware scanning off on a server that never had
// it plans nothing.
func clamInstalled(ctx context.Context, rd store.Reader) (bool, error) {
	if rd == nil {
		return false, nil
	}
	objs, _, err := modules.Kind.List(ctx, rd, store.Query{Index: map[string]string{"module": "security"}, Limit: 1})
	if err != nil || len(objs) == 0 {
		return false, err
	}
	for _, sw := range objs[0].Status.Software {
		if sw.ID == "clamav" && sw.Installed {
			return true, nil
		}
	}
	for _, id := range objs[0].Spec.OptIn {
		if id == "clamav" {
			return true, nil
		}
	}
	return false, nil
}

func (r *scanReconciler) Apply(ctx context.Context, obj *store.Object[ScanSpec, ScanStatus], plan reconcile.Plan, ex reconcile.Executor) (ScanStatus, error) {
	st := obj.Status
	var release func()
	plan.Steps, release = r.m.holdScanner(plan.Steps)
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	release()
	if err != nil {
		return st, err
	}
	if obj.Deleted() {
		return st, r.m.forgetScan(ctx, obj.ID)
	}
	st.Next = nil
	var last time.Time
	if st.Last != nil {
		last = st.Last.Started
	}
	if next := obj.Spec.Schedule.due(last, obj.Spec.Hour, r.m.clock()); !next.IsZero() {
		st.Next = &next
	}
	st.Open = r.m.openFindings(ctx, obj.ID)
	st.ClamAVReady = obj.Spec.Malware
	if !obj.Spec.Malware {
		st.ClamAV = ""
	} else {
		// The scanner may run now, as its package starts it; the scheduler
		// stops it once it is idle.
		r.m.mu.Lock()
		if r.m.lastScan.IsZero() {
			r.m.lastScan = r.m.now()
		}
		r.m.mu.Unlock()
	}
	return st, nil
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has and whether ClamAV was set up for the scan; a
// run records how it went, and the scheduler the scanner's version and
// why the scan waits, which can be while a reconcile runs. What they
// recorded meanwhile stays, and when a run ended meanwhile, so do when
// the scan runs next and its open findings as the run counted them.
func (r *scanReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got ScanStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := Scan.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st := cur.Status
	st.Status, st.ClamAVReady = got.Status, got.ClamAVReady
	if !cur.Spec.Malware {
		// A scan that doesn't look for malware has no scanner version.
		st.ClamAV = ""
	}
	before, err := json.Marshal(got.Last)
	if err != nil {
		return nil, false, err
	}
	now, err := json.Marshal(cur.Status.Last)
	if err != nil {
		return nil, false, err
	}
	if bytes.Equal(before, now) {
		st.Next, st.Open = got.Next, got.Open
	}
	out, err := json.Marshal(st)
	return out, false, err
}

// PlanAction implements reconcile.ActionPlanner: scanning now changes
// nothing on the server by itself; the scan runs as a job.
func (r *scanReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Scan.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{{
		Type: system.EffectService, Action: "scan", Target: obj.Spec.Name, Detail: "reads the files the scan covers",
	}}}}, nil
}

// ApplyAction implements reconcile.ActionApplier: it starts the scan.
func (r *scanReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Scan.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil || svc.Jobs == nil {
		return nil, i18n.ErrUnavailable.New("what", "Security scanning")
	}
	job, err := r.m.enqueueScan(ctx, obj, scanArgs{Trigger: "manual", Actor: actorOf(ctx)})
	if err != nil {
		return nil, err
	}
	return RunOutput{Job: job}, nil
}

// integrityReconciler keeps integrity monitoring's status; recording a
// baseline and checking against it run as jobs.
type integrityReconciler struct{ m *Module }

func (r *integrityReconciler) Plan(ctx context.Context, obj *store.Object[IntegritySpec, IntegrityStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	return reconcile.Plan{
		Steps:   []agent.Step{EnsureIntegrityKey.Titled("Make the key system files are hashed with", agent.Empty{})},
		Effects: []system.Effect{{Type: system.EffectService, Action: "watch", Target: "system files", Detail: joinPaths(obj.Spec.Paths)}},
	}, nil
}

func joinPaths(ps []string) string {
	out := ""
	for i, p := range ps {
		if i > 0 {
			out += ", "
		}
		out += p
	}
	return out
}

func (r *integrityReconciler) Apply(ctx context.Context, obj *store.Object[IntegritySpec, IntegrityStatus], plan reconcile.Plan, ex reconcile.Executor) (IntegrityStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err != nil {
		return st, err
	}
	if obj.Deleted() {
		r.m.forgetIntegrity(ctx, obj.ID)
		return st, nil
	}
	st.Next = nil
	var last time.Time
	if st.Last != nil {
		last = st.Last.At
	}
	if next := obj.Spec.Schedule.due(last, obj.Spec.Hour, r.m.clock()); !next.IsZero() {
		st.Next = &next
	}
	return st, nil
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has; the jobs record the baseline and how the last
// check went, which can be while a reconcile runs, as the first baseline
// is recorded as soon as the files are watched. What they recorded
// meanwhile stays, with when the files are checked next as they worked it
// out from it.
func (r *integrityReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got IntegrityStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := Integrity.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	before, err := checkFields(got)
	if err != nil {
		return nil, false, err
	}
	now, err := checkFields(cur.Status)
	if err != nil {
		return nil, false, err
	}
	if bytes.Equal(before, now) {
		return applied, false, nil
	}
	st := cur.Status
	st.Status = got.Status
	out, err := json.Marshal(st)
	return out, false, err
}

// checkFields are what integrity monitoring's jobs record: the baseline
// and how the last check went.
func checkFields(st IntegrityStatus) ([]byte, error) {
	st.Status, st.Next = store.Status{}, nil
	return json.Marshal(st)
}

// merging is the reconciler of a kind with actions as the runner sees it,
// whose status is merged into the one stored, as its typed reconciler r
// merges it.
type merging struct {
	reconcile.Reconciler
	r interface {
		reconcile.ActionPlanner
		reconcile.ActionApplier
		reconcile.StatusMerger
	}
}

func (w merging) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return w.r.PlanAction(ctx, req)
}

func (w merging) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	return w.r.ApplyAction(ctx, req)
}

func (w merging) MergeStatus(ctx context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	return w.r.MergeStatus(ctx, stored, applied)
}

// PlanAction implements reconcile.ActionPlanner.
func (r *integrityReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Integrity.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	action := "check"
	if req.Action == "accept" {
		action = "record a new baseline of"
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{{
		Type: system.EffectService, Action: action, Target: "system files", Detail: joinPaths(obj.Spec.Paths),
	}}}}, nil
}

// ApplyAction implements reconcile.ActionApplier: checking now and
// accepting the changes each start a job.
func (r *integrityReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Integrity.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	args := integrityArgs{Integrity: obj.ID, Actor: actorOf(ctx)}
	if req.Action == "accept" {
		var in AcceptInput
		if len(req.Input) > 0 {
			if err := json.Unmarshal(req.Input, &in); err != nil {
				return nil, err
			}
		}
		args.Baseline, args.Note = true, in.Note
	}
	job, err := r.m.enqueueIntegrity(ctx, obj.Scope, args)
	if err != nil {
		return nil, err
	}
	return RunOutput{Job: job}, nil
}
