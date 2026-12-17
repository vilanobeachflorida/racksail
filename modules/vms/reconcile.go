package vms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// machineReconciler makes the machine match its machines: Incus installed
// the first time one needs it, the storage pool of its disks, its instance
// with the config and devices its spec says, its power, and the huge pages
// the server keeps for the machines that use them.
type machineReconciler struct{ m *Module }

// owner is a machine as capabilities name what they make for it.
func owner(obj *store.Object[MachineSpec, MachineStatus]) capabilities.Owner {
	return capabilities.Owner{ID: obj.ID, Kind: Machine.Name(), Scope: obj.Scope}
}

// installSteps install what a machine needs the first time it needs it:
// Incus, QEMU with its firmware for virtual machines, swtpm for a TPM and
// qemu-img for imports. They start Incus as well, which a server that runs
// from a USB stick has installed and off.
func (m *Module) installSteps(ctx context.Context, rd store.Reader, f system.MachineFacts, s MachineSpec) ([]agent.Step, error) {
	man := m.Manifest()
	steps, err := modules.InstallSteps(ctx, rd, man, "incus", modules.Install{})
	if err != nil {
		return nil, err
	}
	add := func(upstream string, pkgs ...string) error {
		more, err := modules.InstallSteps(ctx, rd, man, upstream, modules.Install{Packages: pkgs})
		steps = append(steps, more...)
		return err
	}
	if s.Type == TypeVM {
		// QEMU and its UEFI firmware are the server's architecture's.
		qemu, firmware := "qemu", "ovmf"
		if f.Arch == "arm64" {
			qemu, firmware = "qemu-arm", "aavmf"
		}
		if err := add(qemu); err != nil {
			return nil, err
		}
		if err := add(firmware); err != nil {
			return nil, err
		}
		if s.Firmware.TPM {
			if err := add("swtpm", "swtpm"); err != nil {
				return nil, err
			}
		}
	}
	return append(steps, agent.EnableUnits.Titled("Start Incus, and with the server again", agent.UnitsInput{Names: startUnits, IfPresent: true, Now: true})), nil
}

// planned is what planning a machine found: its instance, its pool and
// where the pool keeps its disks.
type planned struct {
	spec   system.InstanceSpec
	source string
	own    bool
}

// render works out a machine's instance from its spec and what it names:
// the bridges of its network cards, its media, the volume of its disks
// and the machine a clone copies.
func (r machineReconciler) render(ctx context.Context, obj *store.Object[MachineSpec, MachineStatus], rd store.Reader, f system.MachineFacts) (planned, error) {
	s := obj.Spec
	svc := r.m.services()
	p := planned{source: system.DefaultVirtPoolSource}
	pool := poolFor(s, s.Name)
	if s.StoragePool != "" {
		p.own = true
		vol, err := machineVolume(ctx, svc, rd, owner(obj), s.StoragePool)
		if err != nil {
			return p, err
		}
		p.source = vol
	}
	bridges := map[string]string{}
	if len(s.Networks) > 0 {
		alloc, err := capabilities.Bridges.Get(capsOf(svc))
		if err != nil {
			return p, ErrNoBridges.New("reason", reasonOf(err))
		}
		for _, n := range s.Networks {
			plan, err := alloc.Ensure(ctx, rd, bridgeRequest(owner(obj), n))
			if err != nil {
				return p, err
			}
			if err := keptApart(ctx, rd, owner(obj), plan.Bridge); err != nil {
				return p, err
			}
			bridges[n.Name] = plan.Bridge.Name
		}
	}
	var media []string
	for _, md := range s.Media {
		file, err := mediaFile(ctx, rd, md.ISO, obj.Scope)
		if err != nil {
			return p, err
		}
		media = append(media, file)
	}
	clone := ""
	if s.Source.Type == "clone" {
		from, err := Machine.Get(ctx, rd, s.Source.Machine)
		if err != nil {
			return p, ErrMachineMissing.Wrap(err, "machine", string(s.Source.Machine))
		}
		clone = instanceName(from.Scope, from.Spec.Name)
	}
	spec, err := renderInstance(renderInput{ID: obj.ID, Name: instanceName(obj.Scope, s.Name), Spec: s, Pool: pool, Bridges: bridges, Media: media, Clone: clone, Account: obj.Scope.Level != store.ScopeServer})
	if err != nil {
		return p, err
	}
	if svc != nil && svc.Hooks != nil {
		patched, err := patchInstance(ctx, svc, spec)
		if err != nil {
			return p, err
		}
		spec = patched
	}
	p.spec = spec
	return p, nil
}

// capsOf is the panel's capabilities, or none before the panel gave them.
func capsOf(svc *modules.Services) *capabilities.Registry {
	if svc == nil {
		return nil
	}
	return svc.Capabilities
}

// volumeRequest asks for the volume a machine's disks are on, on a pool of
// the storage module, without copy-on-write as disk images want.
func volumeRequest(o capabilities.Owner, pool store.ID) capabilities.VolumeRequest {
	return capabilities.VolumeRequest{Owner: o, Name: volumeName, Purpose: capabilities.VolumeVM, Pool: pool, NoCopyOnWrite: true, Mode: 0o711}
}

// machineVolume is where a machine's disks are on a pool of the storage
// module: known up front, as the volume the change set makes is planned.
func machineVolume(ctx context.Context, svc *modules.Services, rd store.Reader, o capabilities.Owner, pool store.ID) (string, error) {
	alloc, err := capabilities.Storage.Get(capsOf(svc))
	if err != nil {
		return "", ErrStorageNeeded.New("reason", reasonOf(err))
	}
	plan, err := alloc.Allocate(ctx, rd, volumeRequest(o, pool))
	if err != nil {
		return "", err
	}
	return plan.Volume.Path, nil
}

// volumeName is what a machine calls the volume its disks are on.
const volumeName = "disks"

// mediaFile is the file of an ISO image of the library a machine of scope
// puts in its CD drive: its Windows media with the drivers in it when it
// has them.
func mediaFile(ctx context.Context, rd store.Reader, id store.ID, scope store.Scope) (string, error) {
	iso, err := ISO.Get(ctx, rd, id)
	if err != nil || !isoVisible(iso.Scope, scope) {
		return "", ErrISOMissing.New("iso", string(id))
	}
	if iso.Status.Path == "" || iso.Status.Phase != store.PhaseReady && iso.Status.Phase != store.PhaseDegraded {
		return "", ErrISONotReady.New("iso", iso.Spec.Name)
	}
	if iso.Spec.Drivers != "" {
		if iso.Status.Prepared == "" {
			return "", ErrISONotReady.New("iso", iso.Spec.Name)
		}
		return iso.Status.Prepared, nil
	}
	return iso.Status.Path, nil
}

// isoVisible reports whether a machine of scope may use an ISO image of
// iso's: the server's library is everyone's, an account's its own.
func isoVisible(iso, scope store.Scope) bool {
	return iso.Level == store.ScopeServer || iso == scope
}

func (r machineReconciler) Plan(ctx context.Context, obj *store.Object[MachineSpec, MachineStatus], req reconcile.Request) (reconcile.Plan, error) {
	s := obj.Spec
	inst := instanceName(obj.Scope, s.Name)
	id := agent.InstanceName{Name: inst, Owner: string(obj.ID)}
	server := obj.Server
	others, err := listMachines(ctx, req.Read, &server)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Deleted() {
		steps := []agent.Step{agent.DeleteInstance.Titled("Remove "+s.Name+" with its disks", id)}
		if s.StoragePool != "" {
			steps = append(steps, agent.DeleteVirtPool.Titled("Remove the storage pool of "+s.Name+"'s disks", agent.VirtPoolName{Name: poolFor(s, s.Name)}))
		}
		if s.Hugepages {
			steps = append(steps, hugepagesStep(hugepagesMiB(obj.ID, MachineSpec{}, others)))
		}
		return reconcile.Plan{Steps: steps}, nil
	}
	if err := checkHardware(req.Facts, obj.ID, s, others); err != nil {
		return reconcile.Plan{}, err
	}
	steps, err := r.m.installSteps(ctx, req.Read, req.Facts, s)
	if err != nil {
		return reconcile.Plan{}, err
	}
	p, err := r.render(ctx, obj, req.Read, req.Facts)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if !p.own {
		steps = append(steps, agent.EnsureDir.Titled("Make the directory machines' disks are kept in", agent.EnsureDirInput{Path: p.source, Mode: 0o711, Parents: true}))
	}
	steps = append(steps, agent.EnsureVirtPool.Titled("Make the storage pool for "+s.Name+"'s disks", agent.PoolInput{Pool: system.VirtPool{Name: p.spec.Pool, Source: p.source}}))
	if need := hugepagesMiB(obj.ID, s, others); need > 0 || obj.Status.Hugepages {
		steps = append(steps, hugepagesStep(need))
	}
	fromBackup := s.Source.Type == "backup" && !obj.Status.Imported
	if fromBackup {
		// A backup that isn't there yet, such as one an archive's import
		// puts in place after making the machine, is waited for.
		steps = append(steps, agent.ImportInstance.Titled("Make "+s.Name+" from its backup", agent.ImportInput{
			InstanceName: id, Pool: p.spec.Pool, Path: s.Source.Backup, WaitForFile: true,
		}))
	}
	steps = append(steps, agent.EnsureInstance.Titled(instanceTitle(s), agent.InstanceInput{Spec: p.spec}))
	if s.Source.Type == "import" && !obj.Status.Imported {
		for i, d := range s.Source.Disks {
			disk := "root"
			if i > 0 && i < len(s.Disks) {
				disk = inst + "-" + s.Disks[i].Name
			}
			steps = append(steps, agent.WriteInstanceDisk.Titled(fmt.Sprintf("Write the imported disk image %s into %s", d.Path, s.Name), agent.DiskWriteInput{
				InstanceName: id, SHA256: d.SHA256,
				Disk: system.DiskWrite{Instance: inst, Disk: disk, Image: d.Path, Format: d.Format},
			}))
		}
	}
	state := agent.InstanceStateInput{InstanceName: id, State: string(s.State), TimeoutSeconds: 60, IfPresent: fromBackup}
	if obj.Status.AppliedState == string(s.State) {
		// Once the machine was put in its state, one the server stopped as
		// it restarted is Incus's to start: those that autostart start in
		// their order, after their delays, and the others stay stopped
		// until someone starts them. One that stopped by itself while the
		// server ran is started again.
		state.SeenRunning = obj.Status.LastRunning
	}
	steps = append(steps,
		agent.SetInstanceState.Titled(stateTitle(s), state),
		agent.InstanceStatus.Titled("Read "+s.Name+"'s state", agent.InstanceStatusInput{Name: inst}),
	)
	return reconcile.Plan{Steps: steps}, nil
}

func instanceTitle(s MachineSpec) string {
	if s.Type == TypeContainer {
		return "Make or update the system container " + s.Name
	}
	return "Make or update the virtual machine " + s.Name
}

func stateTitle(s MachineSpec) string {
	switch s.State {
	case StateStopped:
		return "Keep " + s.Name + " stopped"
	case StatePaused:
		return "Keep " + s.Name + " paused"
	}
	return "Keep " + s.Name + " running"
}

// hugepagesStep has the kernel keep as many huge pages as the machines on
// the server use.
func hugepagesStep(mib int64) agent.Step {
	pages := mib / 2
	return agent.SetSysctl.Titled(fmt.Sprintf("Keep %d MiB of huge pages for machines", mib), agent.SysctlInput{
		Name: "vms-hugepages", Values: map[string]string{"vm.nr_hugepages": strconv.FormatInt(pages, 10)},
	})
}

func (r machineReconciler) Apply(ctx context.Context, obj *store.Object[MachineSpec, MachineStatus], plan reconcile.Plan, ex reconcile.Executor) (MachineStatus, error) {
	st := obj.Status
	before := st.State
	results, err := ex.Run(ctx, plan.Steps)
	now := time.Now()
	st.ObservedGeneration = obj.Generation
	st.Instance, st.Pool = instanceName(obj.Scope, obj.Spec.Name), ""
	st.Hugepages = obj.Spec.Hugepages && !obj.Deleted()
	recovered, rebooted, waitingFor, waitingBackup := false, false, "", false
	// The machine has its disks once every import step ran: one that
	// failed runs again, with those before it.
	imports := 0
	for _, step := range plan.Steps {
		if step.Op == agent.WriteInstanceDisk.Name() || step.Op == agent.ImportInstance.Name() {
			imports++
		}
	}
	for _, res := range results {
		switch res.Step.Op {
		case agent.EnsureInstance.Name():
			var in agent.InstanceInput
			if stepInput(res.Step, &in) == nil {
				st.Pool = in.Spec.Pool
				st.Bridges = bridgesOf(in.Spec)
			}
		case agent.WriteInstanceDisk.Name(), agent.ImportInstance.Name():
			var out agent.ImportOutput
			if res.Step.Op == agent.ImportInstance.Name() && json.Unmarshal(res.Output, &out) == nil && out.Waiting {
				waitingBackup = true
				continue
			}
			if imports--; imports == 0 {
				st.Imported = true
			}
		case agent.SetInstanceState.Name():
			var out agent.StateOutput
			if json.Unmarshal(res.Output, &out) == nil {
				waitingFor = out.Waiting
				if out.Waiting == "" {
					st.AppliedState = string(obj.Spec.State)
				}
				rebooted = out.Rebooted
				if out.Changed && before == string(StateRunning) && obj.Spec.State == StateRunning {
					recovered = true
				}
			}
		case agent.InstanceStatus.Name():
			var out agent.InstanceStatusOutput
			if json.Unmarshal(res.Output, &out) == nil {
				observe(&st, out)
				if st.State == string(StateRunning) {
					st.LastRunning = now
				}
			}
		}
	}
	if obj.Spec.StoragePool != "" && !obj.Deleted() {
		if vol, verr := machineVolume(ctx, r.m.services(), r.reader(), owner(obj), obj.Spec.StoragePool); verr == nil {
			st.Volume = vol
		}
	}
	if err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
		return st, err
	}
	if waitingBackup {
		msg := "It is made once its backup, " + obj.Spec.Source.Backup + ", is there."
		st.Phase, st.Message, st.Code, st.Params = store.PhasePending, msg, "", nil
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: conditionWaitingBackup, Message: msg, ObservedGeneration: obj.Generation}, now)
		return st, nil
	}
	if waitingFor != "" {
		msg := "It starts once the bridge " + waitingFor + " of its network is there."
		st.Phase, st.Message, st.Code, st.Params = store.PhasePending, msg, "", nil
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: conditionWaiting, Message: msg, ObservedGeneration: obj.Generation}, now)
		return st, nil
	}
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	switch {
	case st.State == "error":
		st.Phase, st.Message = store.PhaseDegraded, "Incus reports the machine in an error state."
	case rebooted && st.State == string(StateStopped) && !obj.Spec.Autostart.Enabled:
		st.Message = "It stopped as the server restarted and doesn't start with the server; start it when you need it."
	case rebooted && st.State == string(StateStopped):
		st.Message = "It stopped as the server restarted. Incus starts it in its autostart order, and Racksail does if Incus hasn't within ten minutes of the restart."
	}
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, now)
	if recovered {
		r.m.publish(ctx, events.Event{
			Type: EventRecovered, Severity: events.SeverityWarning, Subject: obj.ID, Kind: Machine.Name(), Scope: obj.Scope,
			Message: obj.Spec.Name + " had stopped by itself, and was started again.",
		})
	}
	return st, nil
}

// reader is the store, for what Apply reads after the steps ran.
func (r machineReconciler) reader() store.Reader {
	if svc := r.m.services(); svc != nil {
		return svc.Store
	}
	return nil
}

// publish publishes an event, logging what couldn't be.
func (m *Module) publish(ctx context.Context, e events.Event) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing an event", "type", e.Type, "error", err)
	}
}

// bridgesOf lists the bridges of an instance's network cards, by card.
func bridgesOf(spec system.InstanceSpec) map[string]string {
	out := map[string]string{}
	for name, d := range spec.Devices {
		if d["type"] == "nic" {
			out[strings.TrimPrefix(name, "nic-")] = d["parent"]
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// observe fills a machine's status from what Incus reports.
func observe(st *MachineStatus, out agent.InstanceStatusOutput) {
	st.Problem = out.Problem
	if !out.Found {
		st.State, st.StartedAt, st.Addresses, st.Usage, st.Snapshots, st.Consoles, st.Guest = "missing", nil, nil, Usage{}, nil, nil, nil
		return
	}
	in := out.Instance
	st.State = map[string]string{system.StateRunning: "running", system.StateStopped: "stopped", system.StateFrozen: "paused", system.StateError: "error"}[in.State]
	if st.State == "" {
		st.State = strings.ToLower(in.State)
	}
	st.StartedAt = nil
	if in.State != system.StateStopped && !in.StartedAt.IsZero() {
		t := in.StartedAt
		st.StartedAt = &t
	}
	st.Addresses = nil
	for _, a := range in.Addresses {
		if a.Scope == "link" {
			continue
		}
		st.Addresses = append(st.Addresses, Address{NIC: a.NIC, Address: a.Address.String(), Prefix: a.Prefix})
	}
	st.Usage = Usage{CPUSeconds: in.Usage.CPUSeconds, MemoryBytes: in.Usage.MemoryBytes, DiskBytes: in.Usage.DiskBytes, Processes: in.Usage.Processes, RxBytes: in.Usage.RxBytes, TxBytes: in.Usage.TxBytes}
	st.Snapshots = nil
	for _, sn := range in.Snapshots {
		snap := Snapshot{Name: sn.Name, CreatedAt: sn.CreatedAt, Stateful: sn.Stateful, SizeBytes: sn.SizeBytes, Scheduled: strings.HasPrefix(sn.Name, scheduledPrefix)}
		if !sn.ExpiresAt.IsZero() {
			t := sn.ExpiresAt
			snap.ExpiresAt = &t
		}
		st.Snapshots = append(st.Snapshots, snap)
	}
	st.Consoles = nil
	for _, c := range in.Consoles {
		st.Consoles = append(st.Consoles, string(c))
	}
	st.Guest = nil
	if g := in.Guest; g != nil {
		st.Guest = &Guest{OS: g.OS, Version: g.Version, Hostname: g.Hostname}
	}
}

// stepInput reads a step's input into v, whether the step was planned here
// or read back from a change set.
func stepInput(s agent.Step, v any) error {
	raw, err := json.Marshal(s.Input)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// reasonOf is an error's message as a reason inside another message,
// without its full stop.
func reasonOf(err error) string {
	return strings.TrimSuffix(i18n.From(err).Message, ".")
}

// decodeInput reads an action's input into v.
func decodeInput(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return i18n.ErrBadRequest.Wrap(err, "reason", err.Error())
	}
	return nil
}

// PlanAction implements reconcile.ActionPlanner: power actions change what
// the machine should be doing as well as doing it, so the next reconcile
// keeps it that way.
func (r machineReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Machine.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	s := obj.Spec
	id := agent.InstanceName{Name: instanceName(obj.Scope, s.Name), Owner: string(obj.ID)}
	withState := func(state PowerState, steps ...agent.Step) (reconcile.ActionPlan, error) {
		next := s
		next.State = state
		raw, err := json.Marshal(next)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		return reconcile.ActionPlan{Spec: raw, Plan: reconcile.Plan{Steps: steps}}, nil
	}
	switch req.Action {
	case "start":
		return withState(StateRunning, agent.SetInstanceState.Titled("Start "+s.Name, agent.InstanceStateInput{InstanceName: id, State: string(StateRunning)}))
	case "stop":
		var in StopInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		return withState(StateStopped, agent.SetInstanceState.Titled("Stop "+s.Name, agent.InstanceStateInput{InstanceName: id, State: string(StateStopped), Force: in.Force, TimeoutSeconds: 60}))
	case "restart":
		var in StopInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		plan := reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{agent.RestartInstance.Titled("Restart "+s.Name, agent.RestartInput{InstanceName: id, Force: in.Force})}}}
		if s.State != StateRunning {
			return withState(StateRunning, plan.Plan.Steps...)
		}
		return plan, nil
	case "pause":
		return withState(StatePaused, agent.SetInstanceState.Titled("Pause "+s.Name, agent.InstanceStateInput{InstanceName: id, State: string(StatePaused)}))
	case "resume":
		return withState(StateRunning, agent.SetInstanceState.Titled("Resume "+s.Name, agent.InstanceStateInput{InstanceName: id, State: string(StateRunning)}))
	case "snapshot":
		var in SnapshotInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		name := in.Name
		if name == "" {
			name = nextSnapshotName(obj.Status.Snapshots)
		}
		if in.Stateful && !s.LiveMigration {
			return reconcile.ActionPlan{}, i18n.Invalid(i18n.Field("input.stateful", i18n.ErrBadValue, "reason", "a snapshot keeps the memory of a virtual machine with live migration on"))
		}
		snap := system.SnapshotRequest{Name: name, Stateful: in.Stateful}
		if in.KeepDays > 0 {
			snap.Expiry = strconv.Itoa(in.KeepDays) + "d"
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
			agent.CreateInstanceSnapshot.Titled("Take the snapshot "+name+" of "+s.Name, agent.InstanceSnapshotInput{InstanceName: id, Snapshot: snap}),
		}}}, nil
	case "restore", "delete_snapshot":
		var in SnapshotNameInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if !slices.ContainsFunc(obj.Status.Snapshots, func(sn Snapshot) bool { return sn.Name == in.Snapshot }) {
			return reconcile.ActionPlan{}, ErrSnapshotMissing.New("machine", s.Name, "snapshot", in.Snapshot)
		}
		name := agent.SnapshotName{InstanceName: id, Snapshot: in.Snapshot}
		if req.Action == "restore" {
			return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{agent.RestoreInstanceSnapshot.Titled("Restore "+s.Name+" to "+in.Snapshot, name)}}}, nil
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{agent.DeleteInstanceSnapshot.Titled("Delete the snapshot "+in.Snapshot+" of "+s.Name, name)}}}, nil
	case "migrate":
		var in MigrateInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		target, err := r.m.checkMigration(ctx, req.Read, obj, in)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{
			{Type: system.EffectService, Action: "move", Target: s.Name, Detail: "to " + target.Name},
		}}}, nil
	}
	return reconcile.ActionPlan{}, fmt.Errorf("vms: a machine has no action called %q", req.Action)
}

// nextSnapshotName names a snapshot taken without a name: snap1, snap2
// and so on, the first that isn't taken, so a preview and its apply name
// the same one.
func nextSnapshotName(taken []Snapshot) string {
	for i := 1; ; i++ {
		name := "snap" + strconv.Itoa(i)
		if !slices.ContainsFunc(taken, func(s Snapshot) bool { return s.Name == name }) {
			return name
		}
	}
}

// ApplyAction implements reconcile.ActionApplier: moving a machine to
// another server happens from the panel, which reaches both servers, and a
// snapshot taken says its name.
func (r machineReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "migrate" && req.Action != "snapshot" {
		return nil, nil
	}
	obj, err := Machine.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	if req.Action == "snapshot" {
		var in SnapshotInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		name := in.Name
		if name == "" {
			// The newest snapshot named as the action names them is the
			// one it took.
			var newest *Snapshot
			for i := range obj.Status.Snapshots {
				sn := &obj.Status.Snapshots[i]
				if !sn.Scheduled && strings.HasPrefix(sn.Name, "snap") && (newest == nil || !sn.CreatedAt.Before(newest.CreatedAt)) {
					newest = sn
				}
			}
			if newest != nil {
				name = newest.Name
			}
		}
		return SnapshotOutput{Snapshot: name}, nil
	}
	var in MigrateInput
	if err := decodeInput(req.Input, &in); err != nil {
		return nil, err
	}
	return r.m.migrate(ctx, req.Read, obj, in)
}

// isoReconciler keeps the ISO library: images downloaded and checked, or
// put together from their uploads, and Windows media with the drivers put
// into it.
type isoReconciler struct{ m *Module }

// uploadChunkBytes is the size of every piece of an upload but the last.
const uploadChunkBytes = 8 << 20

func (r isoReconciler) Plan(ctx context.Context, obj *store.Object[ISOSpec, ISOStatus], req reconcile.Request) (reconcile.Plan, error) {
	file, prepared := isoPath(obj.ID), preparedPath(obj.ID)
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{
			agent.RemovePath.Titled("Remove "+obj.Spec.Name+" from the library", agent.RemovePathInput{Path: file}),
			agent.RemovePath.Titled("Remove the Windows media with drivers made from "+obj.Spec.Name, agent.RemovePathInput{Path: prepared}),
		}}, nil
	}
	s := obj.Spec
	steps := []agent.Step{agent.EnsureDir.Titled("Make the ISO library's directory", agent.EnsureDirInput{Path: isosDir, Mode: 0o755, Parents: true})}
	switch s.Source.Type {
	case "url":
		c := s.Source.Checksum
		if c == nil {
			return reconcile.Plan{}, errors.New("vms: the image has no checksum")
		}
		sum := agent.Checksum{Algorithm: c.Algorithm, Value: c.Value, List: c.List}
		if c.List != "" {
			sum.Name = urlBase(s.Source.URL)
		}
		// An account's image comes only from the public internet; the
		// server's admins may use a mirror of their own network.
		steps = append(steps, agent.FetchMedia.Titled("Download "+s.Name+" and check it", agent.FetchMediaInput{
			URL: s.Source.URL, Path: file, Checksum: sum, Public: obj.Scope.Level != store.ScopeServer, Have: checked(obj.Status),
		}))
	case "upload":
		chunks := int((s.Source.SizeBytes + uploadChunkBytes - 1) / uploadChunkBytes)
		steps = append(steps, agent.AssembleUpload.Titled("Put "+s.Name+" together from its upload", agent.AssembleInput{
			Upload: s.Source.Upload, Chunks: chunks, SizeBytes: s.Source.SizeBytes, SHA256: s.Source.SHA256, Path: file, Have: checked(obj.Status),
		}))
	}
	if s.Drivers != "" {
		drivers, err := ISO.Get(ctx, req.Read, s.Drivers)
		if err != nil || !isoVisible(drivers.Scope, obj.Scope) {
			return reconcile.Plan{}, ErrISOMissing.New("iso", string(s.Drivers))
		}
		if drivers.Status.Path == "" {
			return reconcile.Plan{}, ErrISONotReady.New("iso", drivers.Spec.Name)
		}
		more, err := modules.InstallSteps(ctx, req.Read, r.m.Manifest(), "distrobuilder", modules.Install{})
		if err != nil {
			return reconcile.Plan{}, err
		}
		arch := "amd64"
		if req.Facts.Arch == "arm64" {
			arch = "ARM64"
		}
		steps = append(steps, more...)
		// Media made for another Windows version or other drivers is made
		// again; the repack keeps media that is there.
		if obj.Status.Prepared != "" && obj.Status.PreparedFrom != preparedFrom(s.WindowsVersion, arch, drivers.Status.Path) {
			steps = append(steps, agent.RemovePath.Titled("Remove the Windows media made with other drivers or for another version", agent.RemovePathInput{Path: prepared}))
		}
		steps = append(steps, agent.RepackWindowsMedia.Titled("Put the virtio drivers into "+s.Name, agent.RepackInput{
			Source: file, Drivers: drivers.Status.Path, Path: prepared, Version: s.WindowsVersion, Arch: arch,
		}))
	} else {
		steps = append(steps, agent.RemovePath.Titled("Remove Windows media with drivers no longer asked for", agent.RemovePathInput{Path: prepared}))
	}
	return reconcile.Plan{Steps: steps}, nil
}

// checked is an image as it was when it was last checked, which needn't be
// read or downloaded again while it is there unchanged.
func checked(st ISOStatus) *agent.MediaFile {
	if st.Path == "" || st.SHA256 == "" || st.ModTime.IsZero() {
		return nil
	}
	return &agent.MediaFile{SHA256: st.SHA256, SizeBytes: st.SizeBytes, ModTime: st.ModTime}
}

// preparedFrom says what Windows media with drivers is made from: the
// drivers image's path names it, since an image's source never changes.
func preparedFrom(version, arch, drivers string) string {
	return version + " " + arch + " " + drivers
}

// urlBase is the last element of a URL's path, which a list of checksums
// names the file by.
func urlBase(u string) string {
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	return u[strings.LastIndex(u, "/")+1:]
}

func (r isoReconciler) Apply(ctx context.Context, obj *store.Object[ISOSpec, ISOStatus], plan reconcile.Plan, ex reconcile.Executor) (ISOStatus, error) {
	st := obj.Status
	results, err := ex.Run(ctx, plan.Steps)
	now := time.Now()
	st.ObservedGeneration = obj.Generation
	for _, res := range results {
		switch res.Step.Op {
		case agent.FetchMedia.Name(), agent.AssembleUpload.Name():
			var out agent.MediaOutput
			if json.Unmarshal(res.Output, &out) == nil && out.SizeBytes > 0 {
				st.Path, st.SizeBytes, st.SHA256, st.ModTime = isoPath(obj.ID), out.SizeBytes, out.SHA256, out.ModTime
			}
		case agent.RepackWindowsMedia.Name():
			var in agent.RepackInput
			st.Prepared, st.PreparedFrom = preparedPath(obj.ID), ""
			if stepInput(res.Step, &in) == nil {
				st.PreparedFrom = preparedFrom(in.Version, in.Arch, in.Drivers)
			}
		case agent.RemovePath.Name():
			var in agent.RemovePathInput
			if stepInput(res.Step, &in) == nil && in.Path == preparedPath(obj.ID) {
				st.Prepared, st.PreparedFrom = "", ""
			}
		}
	}
	if err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
		return st, err
	}
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, now)
	return st, nil
}
