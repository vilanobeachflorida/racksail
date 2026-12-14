package security

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// clamRun notes, as the change applies, whether the plan's ClamAV step
// restarts the scanner, and whether a scan could start using the scanner
// while the steps run.
type clamRun struct {
	m       *Module
	ran     bool
	restart bool
	held    bool
}

func (c *clamRun) Run(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error) {
	for _, s := range steps {
		if s.Op != WriteClamConfig.Name() {
			continue
		}
		var in ClamConfigInput
		raw, _ := json.Marshal(s.Input)
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		c.ran, c.restart = true, in.RestartScanner
	}
	if c.m.clamLock.TryRLock() {
		c.m.clamLock.RUnlock()
	} else {
		c.held = true
	}
	return nil, nil
}

// Whether a change of settings restarts ClamAV's scanner is decided as it
// applies, not when it was planned: a scan that started using the scanner
// since keeps it, which then reads the settings when it next starts, and
// while the change may restart it no scan starts using it.
func TestScannerRestartIsDecidedAsTheChangeApplies(t *testing.T) {
	m := New()
	r := &scanReconciler{m: m}
	obj := &store.Object[ScanSpec, ScanStatus]{ID: store.NewID("scan"), Spec: ScanSpec{Name: "nightly", WebShells: true, Malware: true}}
	for _, raw := range []bool{false, true} {
		step := WriteClamConfig.Step(ClamConfigInput{MaxFileMB: 100, SignatureChecks: 12, RestartScanner: true})
		if raw {
			// A plan read back from its JSON is decided the same way.
			b, _ := json.Marshal(step.Input)
			step.Input = json.RawMessage(b)
		}
		plan := reconcile.Plan{Steps: []agent.Step{step, agent.EnableUnits.Step(agent.UnitsInput{Names: []string{freshclamUnit}, Now: true, IfPresent: true})}}

		idle := &clamRun{m: m}
		if _, err := r.Apply(ctx, obj, plan, idle); err != nil {
			t.Fatal(err)
		}
		if !idle.ran || !idle.restart || !idle.held {
			t.Errorf("with no scan using the scanner: ran %v, restarted %v, held it %v", idle.ran, idle.restart, idle.held)
		}

		m.useClam(true)
		busy := &clamRun{m: m}
		_, err := r.Apply(ctx, obj, plan, busy)
		m.useClam(false)
		if err != nil {
			t.Fatal(err)
		}
		if !busy.ran || busy.restart {
			t.Errorf("with a scan that started since the plan: ran %v, restarted %v", busy.ran, busy.restart)
		}
		var planned ClamConfigInput
		b, _ := json.Marshal(plan.Steps[0].Input)
		if json.Unmarshal(b, &planned) != nil || !planned.RestartScanner {
			t.Errorf("deciding changed the plan itself: %s", b)
		}
		if !m.clamLock.TryLock() {
			t.Fatal("the change kept the scanner's lock")
		}
		m.clamLock.Unlock()
	}

	// A step that may not restart the scanner, as on the first set-up,
	// holds nothing.
	plan := reconcile.Plan{Steps: []agent.Step{WriteClamConfig.Step(ClamConfigInput{MaxFileMB: 100, SignatureChecks: 12})}}
	first := &clamRun{m: m}
	if _, err := r.Apply(ctx, obj, plan, first); err != nil {
		t.Fatal(err)
	}
	if first.restart || first.held {
		t.Errorf("a step that doesn't restart the scanner: restarted %v, held it %v", first.restart, first.held)
	}
}

// The reconcile that sets up integrity monitoring stores its status after
// the first baseline may have been recorded: the baseline and the last
// check stay as the jobs recorded them, with when the files are checked
// next, and the reconcile's own fields are stored. Otherwise what the
// reconcile worked out is.
func TestIntegrityStatusKeepsWhatChecksRecorded(t *testing.T) {
	var merger reconcile.StatusMerger
	for _, rec := range New().Reconcilers() {
		if rec.Kind() != Integrity.Name() {
			continue
		}
		mg, merges := rec.(reconcile.StatusMerger)
		_, plans := rec.(reconcile.ActionPlanner)
		_, applies := rec.(reconcile.ActionApplier)
		if !merges || !plans || !applies {
			t.Fatalf("integrity monitoring's reconciler merges %v, plans actions %v, applies them %v", merges, plans, applies)
		}
		merger = mg
	}
	if merger == nil {
		t.Fatal("no reconciler for integrity monitoring")
	}
	obj := Integrity.New(store.ServerScope(), IntegritySpec{Paths: []string{"/etc"}, Schedule: ScheduleDaily})
	obj.Generation = 1
	obj.Status.Phase = store.PhaseApplying
	// What the reconcile returned, from the status before the baseline.
	applied := obj.Status
	applied.Phase, applied.ObservedGeneration = store.PhaseReady, 1
	next := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	applied.Next = &next
	merge := func() IntegrityStatus {
		t.Helper()
		stored, err := Integrity.Encode(obj)
		if err != nil {
			t.Fatal(err)
		}
		raw, again, err := merger.MergeStatus(ctx, stored, modulestest.JSON(t, applied))
		if err != nil {
			t.Fatal(err)
		}
		if again {
			t.Error("the merge asked for another reconcile")
		}
		var got IntegrityStatus
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Nothing was recorded meanwhile.
	if got := merge(); got.Phase != store.PhaseReady || got.ObservedGeneration != 1 || got.Next == nil || !got.Next.Equal(next) || got.Baseline != nil {
		t.Errorf("with nothing recorded since: %+v", got)
	}

	// The first baseline was recorded meanwhile.
	taken := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	written := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	obj.Status.Baseline = &BaselineSummary{Taken: taken, Files: 12}
	obj.Status.Next = &written
	got := merge()
	if got.Baseline == nil || !got.Baseline.Taken.Equal(taken) || got.Baseline.Files != 12 {
		t.Errorf("the baseline recorded meanwhile was lost: %+v", got)
	}
	if got.Next == nil || !got.Next.Equal(written) {
		t.Errorf("when the files are checked next: %v, want %v", got.Next, written)
	}
	if got.Phase != store.PhaseReady || got.ObservedGeneration != 1 {
		t.Errorf("the reconcile's own fields weren't stored: %+v", got.Status)
	}

	// So was a check, after the baseline.
	obj.Status.Last = &CheckSummary{At: taken.Add(time.Hour), Files: 12, Changed: 1, Digest: "d1"}
	if got := merge(); got.Last == nil || got.Last.Changed != 1 || got.Baseline == nil || got.Phase != store.PhaseReady {
		t.Errorf("the check recorded meanwhile was lost: %+v", got)
	}
}

// The reconcile of a change of a scan stores its status after a run may
// have ended: the run's summary stays, with when the scan runs next and
// its open findings as the run counted them, and so does what the
// scheduler wrote meanwhile, while the reconcile's own fields are stored.
// Otherwise what the reconcile worked out is.
func TestScanStatusKeepsWhatRunsRecorded(t *testing.T) {
	var merger reconcile.StatusMerger
	for _, rec := range New().Reconcilers() {
		if rec.Kind() != Scan.Name() {
			continue
		}
		mg, merges := rec.(reconcile.StatusMerger)
		_, plans := rec.(reconcile.ActionPlanner)
		_, applies := rec.(reconcile.ActionApplier)
		if !merges || !plans || !applies {
			t.Fatalf("the scans' reconciler merges %v, plans actions %v, applies them %v", merges, plans, applies)
		}
		merger = mg
	}
	if merger == nil {
		t.Fatal("no reconciler for scans")
	}
	obj := Scan.New(store.ServerScope(), ScanSpec{Name: "nightly", WebShells: true, Malware: true, Schedule: ScheduleDaily, Hour: 3})
	obj.Generation = 2
	obj.Status.Phase, obj.Status.ClamAV = store.PhaseApplying, "1.4.1"
	// What the reconcile returned, from the status before the run.
	applied := obj.Status
	applied.Phase, applied.ObservedGeneration, applied.ClamAVReady, applied.Open = store.PhaseReady, 2, true, 1
	next := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	applied.Next = &next
	merge := func() ScanStatus {
		t.Helper()
		stored, err := Scan.Encode(obj)
		if err != nil {
			t.Fatal(err)
		}
		raw, again, err := merger.MergeStatus(ctx, stored, modulestest.JSON(t, applied))
		if err != nil {
			t.Fatal(err)
		}
		if again {
			t.Error("the merge asked for another reconcile")
		}
		var got ScanStatus
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Nothing was recorded meanwhile.
	if got := merge(); got.Phase != store.PhaseReady || got.ObservedGeneration != 2 || !got.ClamAVReady || got.Open != 1 ||
		got.Next == nil || !got.Next.Equal(next) || got.Last != nil || got.ClamAV != "1.4.1" {
		t.Errorf("with nothing recorded since: %+v", got)
	}

	// A run ended meanwhile, and the scheduler wrote a new version of
	// ClamAV and that the scan waits for Files.
	started := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	written := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	obj.Status.Last = &RunSummary{Run: "secrun_1", Started: started, Finished: started.Add(time.Minute), Outcome: "found", Found: 3}
	obj.Status.Next, obj.Status.Open = &written, 3
	obj.Status.ClamAV, obj.Status.Waiting = "1.4.2", waitingFiles
	got := merge()
	if got.Last == nil || got.Last.Run != "secrun_1" || got.Open != 3 || got.Next == nil || !got.Next.Equal(written) {
		t.Errorf("the run that ended meanwhile was lost: %+v", got)
	}
	if got.ClamAV != "1.4.2" || got.Waiting != waitingFiles {
		t.Errorf("what the scheduler wrote meanwhile was lost: %+v", got)
	}
	if got.Phase != store.PhaseReady || got.ObservedGeneration != 2 || !got.ClamAVReady {
		t.Errorf("the reconcile's own fields weren't stored: %+v", got)
	}

	// A scan that no longer looks for malware keeps no version of ClamAV.
	obj.Spec.Malware = false
	applied.ClamAVReady, applied.ClamAV = false, ""
	if got := merge(); got.ClamAV != "" || got.ClamAVReady || got.Last == nil {
		t.Errorf("with the malware checks turned off: %+v", got)
	}
}
