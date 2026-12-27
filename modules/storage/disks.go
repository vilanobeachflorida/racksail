package storage

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sort"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

type diskReconciler struct{ m *Module }

// spinsDown reports whether hd-idle spins a disk down: one in the server
// that spins and asks for it.
func spinsDown(d *store.Object[DiskSpec, DiskStatus]) bool {
	return d.Spec.SpinDownMinutes > 0 && d.Status.Present && d.Status.Rotational
}

// spinDownStep is the step that has hd-idle spin down every watched disk
// that asks for it, rendered from all of them, since one service serves
// them all.
func (r *diskReconciler) spinDownSteps(ctx context.Context, rd store.Reader, facts system.MachineFacts, leaving store.ID) ([]agent.Step, error) {
	disks, err := listAll(ctx, rd, Disk, store.Query{})
	if err != nil {
		return nil, err
	}
	var list []system.SpinDownDisk
	for _, d := range disks {
		if d.ID == leaving || d.Spec.SpinDownMinutes <= 0 {
			continue
		}
		f, err := findFact(facts, d.Spec.Serial)
		if ErrDisksUnread.Is(err) {
			return nil, err
		}
		// A disk that isn't here, or can't be told from another, spins on.
		if err == nil && f.ByID != "" && f.Rotational {
			list = append(list, system.SpinDownDisk{Device: f.ByID, IdleMinutes: d.Spec.SpinDownMinutes})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Device < list[j].Device })
	var steps []agent.Step
	if len(list) > 0 {
		if list, err = r.m.patchSpinDown(ctx, list); err != nil {
			return nil, err
		}
		install, err := r.m.install(ctx, rd, "hd-idle")
		if err != nil {
			return nil, err
		}
		steps = append(steps, install...)
	}
	return append(steps, agent.ConfigureSpinDown.Titled("Set which disks spin down when idle", agent.SpinDownInput{Disks: list})), nil
}

func (r *diskReconciler) Plan(ctx context.Context, obj *store.Object[DiskSpec, DiskStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		steps, err := r.spinDownSteps(ctx, req.Read, req.Facts, obj.ID)
		if err != nil {
			return reconcile.Plan{}, err
		}
		others, err := listAll(ctx, req.Read, Disk, store.Query{})
		if err != nil {
			return reconcile.Plan{}, err
		}
		if !slices.ContainsFunc(others, func(d *store.Object[DiskSpec, DiskStatus]) bool { return d.ID != obj.ID }) {
			steps = append(steps, agent.ConfigureDiskMonitoring.Titled("Stop watching the disks", agent.DiskMonitoringInput{Off: true}))
		}
		return reconcile.Plan{Steps: steps}, nil
	}
	set, err := settings(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps, err := r.m.install(ctx, req.Read, "smartmontools")
	if err != nil {
		return reconcile.Plan{}, err
	}
	if set.Monitoring {
		cfg := set.smartd()
		if err := r.m.patchSmartd(ctx, &cfg); err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps, agent.ConfigureDiskMonitoring.Titled("Watch the disks with smartd", agent.DiskMonitoringInput{Config: cfg}))
	} else {
		steps = append(steps, agent.ConfigureDiskMonitoring.Titled("Stop smartd's watch", agent.DiskMonitoringInput{Off: true}))
	}
	spin, err := r.spinDownSteps(ctx, req.Read, req.Facts, "")
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps, spin...)
	steps = append(steps, agent.ListDisks.Titled("List the disks", agent.Empty{}))
	if f, err := findFact(req.Facts, obj.Spec.Serial); err == nil {
		steps = append(steps,
			agent.ReadDiskState.Titled("Read the health of "+f.Name, agent.DiskInput{Name: f.Name}),
			agent.BurnInStatus.Titled("Read the burn-in of "+f.Name, agent.DiskInput{Name: f.Name}))
	}
	return reconcile.Plan{Steps: steps}, nil
}

func (r *diskReconciler) Apply(ctx context.Context, obj *store.Object[DiskSpec, DiskStatus], plan reconcile.Plan, ex reconcile.Executor) (DiskStatus, error) {
	st := obj.Status
	before := st.Health
	results, runErr := ex.Run(ctx, plan.Steps)
	now := time.Now().UTC()
	if obj.Deleted() {
		return st, runErr
	}
	if list, ok := output[agent.DiskList](results, agent.ListDisks.Name()); ok {
		i := slices.IndexFunc(list.Disks, func(d system.Disk) bool { return d.Serial == obj.Spec.Serial })
		st.Present = i >= 0
		if i >= 0 {
			d := list.Disks[i]
			st.Name, st.ByID, st.Model, st.SizeBytes, st.Rotational, st.Transport = d.Name, d.ByID, d.Model, d.SizeBytes, d.Rotational, d.Transport
		}
	}
	if state, ok := output[agent.DiskState](results, agent.ReadDiskState.Name()); ok {
		st.Power = state.Power
		if rep := state.SMART; rep != nil {
			st.CheckedAt = now
			st.TemperatureC, st.PowerOnHours = rep.TemperatureC, rep.PowerOnHours
			st.ReallocatedSectors, st.PendingSectors = rep.ReallocatedSectors, rep.PendingSectors
			st.PercentageUsed, st.MediaErrors = rep.PercentageUsed, rep.MediaErrors
			st.SelfTest, st.Attributes = rep.SelfTest, rep.Attributes
			st.Health, st.Problems = diskHealth(*rep, obj.Spec, r.thresholds(ctx))
		}
	}
	if b, ok := output[system.BurnInState](results, agent.BurnInStatus.Name()); ok && b.State != "idle" {
		st.BurnIn = &b
		if b.State == "failed" && !slices.Contains(st.Problems, "burn_in_failed") {
			st.Problems = append(st.Problems, "burn_in_failed")
			st.Health = HealthFailing
		}
	}
	if !st.Present {
		st.Health, st.Problems = HealthUnknown, []string{"missing"}
	} else if st.Health == "" {
		st.Health = HealthUnknown
	}
	if svc := r.m.services(); svc != nil {
		if p, err := poolOfDisk(ctx, svc.Store, obj.Spec.Serial); err == nil && p != nil {
			st.Pool = p.ID
		} else if err == nil {
			st.Pool = ""
		}
	}
	outcome(&st.Status, obj.Generation, runErr, now)
	if runErr == nil && (st.Health == HealthFailing || st.Health == HealthWarning || !st.Present) {
		st.Phase, st.Message = store.PhaseDegraded, problemsMessage(st)
	}
	if before != st.Health || cameBack(obj.Status, st) {
		r.m.diskHealthChanged(ctx, obj, before, st)
	}
	return st, runErr
}

// cameBack says whether a disk that was gone from the server, after it
// had been seen there, is back.
func cameBack(was, now DiskStatus) bool { return !was.Present && was.Name != "" && now.Present }

// thresholds are the temperatures that are a warning and critical.
func (r *diskReconciler) thresholds(ctx context.Context) SettingsSpec {
	if svc := r.m.services(); svc != nil {
		if s, err := settings(ctx, svc.Store); err == nil {
			return s
		}
	}
	return defaultSettingsSpec
}

// outcome sets a status's phase and Ready condition from how its steps
// went, as reconcile.ApplySteps does, for reconcilers that read what their
// steps answered.
func outcome(status *store.Status, generation int64, err error, now time.Time) {
	status.ObservedGeneration = generation
	if err != nil {
		e := i18n.From(err)
		status.Phase, status.Message, status.Code, status.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		status.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
		return
	}
	status.Phase, status.Message, status.Code, status.Params = store.PhaseReady, "", "", nil
	status.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: generation}, now)
}

// nvmeWarmerC is how much warmer than the settings say an NVMe drive may get.
// At work it is at 50 to 70 °C, where a hard disk would be in trouble, and it
// slows itself down before the heat harms it.
const nvmeWarmerC = 20

// temperatureLimits are the temperatures at which a disk needs attention and
// at which it is failing: what is set for the disk itself, or else what the
// settings say of every disk.
func temperatureLimits(protocol string, spec DiskSpec, set SettingsSpec) (warn, crit int) {
	set = withSettingDefaults(set)
	warmer := 0
	if protocol == "NVMe" {
		warmer = nvmeWarmerC
	}
	return cmp.Or(spec.TemperatureWarnC, set.TemperatureWarnC+warmer), cmp.Or(spec.TemperatureCritC, set.TemperatureCritC+warmer)
}

// diskHealth judges a disk by its SMART report.
func diskHealth(rep system.SMARTReport, spec DiskSpec, set SettingsSpec) (string, []string) {
	var failing, warning []string
	if !rep.Supported {
		return HealthUnknown, []string{"no_smart"}
	}
	if !rep.Healthy {
		failing = append(failing, "smart_failed")
	}
	if rep.SelfTest != nil && rep.SelfTest.Status == "failed" {
		failing = append(failing, "self_test_failed")
	}
	switch {
	case rep.ReallocatedSectors > 100:
		failing = append(failing, "reallocated_sectors")
	case rep.ReallocatedSectors > 0:
		warning = append(warning, "reallocated_sectors")
	}
	if rep.PendingSectors > 0 {
		warning = append(warning, "pending_sectors")
	}
	if rep.CriticalWarning != 0 {
		failing = append(failing, "nvme_critical_warning")
	}
	if rep.MediaErrors > 0 {
		warning = append(warning, "media_errors")
	}
	if rep.PercentageUsed >= 90 {
		warning = append(warning, "worn")
	}
	if slices.ContainsFunc(rep.Attributes, func(a system.SMARTAttribute) bool { return a.Failing }) {
		failing = append(failing, "attribute_failing")
	}
	switch warn, crit := temperatureLimits(rep.Protocol, spec, set); {
	case rep.TemperatureC >= crit:
		failing = append(failing, "temperature_critical")
	case rep.TemperatureC >= warn:
		warning = append(warning, "temperature")
	}
	// An attribute that was past its threshold only in the past is a
	// warning if it is a pre-failure one, as the disk once looked about to
	// fail, and comes after what is wrong now. An old-age one, such as the
	// airflow temperature a disk once reached on a hot day, isn't a problem
	// by itself.
	if slices.ContainsFunc(rep.Attributes, func(a system.SMARTAttribute) bool { return a.FailedInPast && a.PreFailure }) {
		warning = append(warning, "attribute_failed_in_past")
	}
	switch {
	case len(failing) > 0:
		return HealthFailing, append(failing, warning...)
	case len(warning) > 0:
		return HealthWarning, warning
	}
	return HealthHealthy, nil
}

// problemMessages say what a disk's problems are, in English.
var problemMessages = map[string]string{
	"missing":                  "The disk isn't in the server.",
	"no_smart":                 "The disk doesn't report its health.",
	"smart_failed":             "The disk says it is failing.",
	"self_test_failed":         "The disk's latest self-test failed.",
	"reallocated_sectors":      "The disk moved sectors that failed.",
	"pending_sectors":          "The disk has sectors it couldn't read.",
	"nvme_critical_warning":    "The disk reports a critical warning.",
	"media_errors":             "The disk had errors reading or writing.",
	"worn":                     "The disk is nearly worn out.",
	"attribute_failing":        "A health attribute of the disk is past its limit now.",
	"attribute_failed_in_past": "A health attribute of the disk that warns of failure reached its limit in the past.",
	"temperature_critical":     "The disk is too hot.",
	"temperature":              "The disk runs hot.",
	"burn_in_failed":           "The disk failed its burn-in test.",
}

func problemsMessage(st DiskStatus) string {
	if len(st.Problems) == 0 {
		return ""
	}
	if msg, ok := problemMessages[st.Problems[0]]; ok {
		return msg
	}
	return "The disk needs attention."
}

// diskHealthChanged publishes what changed of a disk's health.
func (m *Module) diskHealthChanged(ctx context.Context, obj *store.Object[DiskSpec, DiskStatus], before string, st DiskStatus) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	data, _ := json.Marshal(DiskHealthEvent{Serial: obj.Spec.Serial, Label: obj.Spec.Label, Model: st.Model, Health: st.Health, Was: before, Problems: st.Problems, TemperatureC: st.TemperatureC})
	ev := events.Event{Subject: obj.ID, Kind: Disk.Name(), Scope: store.ServerScope(), Data: data}
	name := obj.Spec.Serial
	if obj.Spec.Label != "" {
		name = obj.Spec.Label + " (" + obj.Spec.Serial + ")"
	}
	switch {
	case !st.Present && before != "" && before != HealthUnknown:
		ev.Type, ev.Severity, ev.Message = EventDiskMissing, events.SeverityError, "The disk "+name+" is gone from the server."
	case st.Health == HealthFailing:
		ev.Type, ev.Severity, ev.Message = EventDiskFailing, events.SeverityCritical, "The disk "+name+" is failing: "+problemsMessage(st)
	case st.Health == HealthWarning:
		ev.Type, ev.Severity, ev.Message = EventDiskWarning, events.SeverityWarning, "The disk "+name+" needs attention: "+problemsMessage(st)
	case cameBack(obj.Status, st):
		ev.Type, ev.Severity, ev.Message = EventDiskBack, events.SeverityNotice, "The disk "+name+" is back in the server."
	case st.Health == HealthHealthy && (before == HealthWarning || before == HealthFailing):
		ev.Type, ev.Severity, ev.Message = EventDiskHealthy, events.SeverityInfo, "The disk "+name+" is healthy again."
	default:
		return
	}
	if err := svc.Events.Publish(ctx, ev); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing a disk's health", "disk", obj.ID, "error", err)
	}
}

// PlanAction implements reconcile.ActionPlanner.
func (r *diskReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Disk.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	fact, err := findFact(req.Facts, obj.Spec.Serial)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	smart, err := r.m.install(ctx, req.Read, "smartmontools")
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	var steps []agent.Step
	switch req.Action {
	case "refresh":
		steps = append(smart, agent.DiskHealth.Titled("Read the health of "+fact.Name, agent.DiskInput{Name: fact.Name}))
	case "self_test":
		var in SelfTestInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		steps = append(smart, agent.StartDiskSelfTest.Titled("Start a self-test of "+fact.Name, agent.SelfTestInput{Name: fact.Name, Long: in.Long}))
	case "spin_down":
		if !fact.Rotational {
			return reconcile.ActionPlan{}, ErrNotForType.New("type", "solid-state", "reason", "the disk doesn't spin")
		}
		idle, err := r.m.install(ctx, req.Read, "hd-idle")
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		steps = append(append(smart, idle...), agent.SpinDownDisk.Titled("Spin "+fact.Name+" down", agent.DiskInput{Name: fact.Name}))
	case "burn_in":
		var in BurnInInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if in.Confirm != obj.Spec.Serial {
			return reconcile.ActionPlan{}, ErrConfirm.New("expected", obj.Spec.Serial)
		}
		if p, err := poolOfDisk(ctx, req.Read, obj.Spec.Serial); err != nil {
			return reconcile.ActionPlan{}, err
		} else if p != nil {
			return reconcile.ActionPlan{}, ErrDiskInPool.New("serial", obj.Spec.Serial, "pool", p.Spec.Name)
		}
		steps = append(smart, agent.StartBurnIn.Titled("Start the burn-in of "+fact.Name, agent.BurnInInput{Name: fact.Name, Passes: max(1, in.Passes)}))
	case "stop_burn_in":
		steps = []agent.Step{agent.StopBurnIn.Titled("Stop the burn-in of "+fact.Name, agent.DiskInput{Name: fact.Name})}
	case "wipe":
		var in ConfirmInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if in.Confirm != obj.Spec.Serial {
			return reconcile.ActionPlan{}, ErrConfirm.New("expected", obj.Spec.Serial)
		}
		if p, err := poolOfDisk(ctx, req.Read, obj.Spec.Serial); err != nil {
			return reconcile.ActionPlan{}, err
		} else if p != nil {
			return reconcile.ActionPlan{}, ErrDiskInPool.New("serial", obj.Spec.Serial, "pool", p.Spec.Name)
		}
		steps = []agent.Step{
			agent.ClearArrayMember.Titled("Clear "+fact.Name+"'s RAID superblock", agent.DeviceInput{Device: fact.ByID}),
			agent.WipeDevice.Titled("Wipe "+fact.Name, agent.DeviceInput{Device: fact.ByID}),
		}
	default:
		return reconcile.ActionPlan{}, ErrNotForType.New("type", "disk", "reason", "there is no action "+req.Action)
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps}}, nil
}

// ApplyAction implements reconcile.ActionApplier: what an action changed
// shows in the disk's status at once, and a burn-in gets its job.
func (r *diskReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	r.m.enqueue(req.Resource.ID, req.Action)
	if req.Action != "burn_in" {
		return nil, nil
	}
	var in BurnInInput
	if err := decodeInput(req.Input, &in); err != nil {
		return nil, err
	}
	obj, err := Disk.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	fact, err := findFact(req.Facts, obj.Spec.Serial)
	if err != nil {
		return nil, err
	}
	job, err := r.m.startBurnInJob(ctx, obj, fact.Name, max(1, in.Passes))
	if err != nil {
		return nil, err
	}
	return BurnInOutput{Job: job}, nil
}

// decodeInput reads an action's input, which the pipeline checked against
// its schema.
func decodeInput(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, v)
}
