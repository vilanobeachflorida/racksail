package security

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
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
