package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Jobs of the storage module.
const (
	JobBurnIn  = "storage.burn_in"
	JobReplace = "storage.replace"
	JobRemove  = "storage.remove"
)

// pollEvery is how often the jobs look at what they follow.
var pollEvery = 15 * time.Second

// handledJobs keeps the queues the module's jobs are handled on, so turning
// the module off and on again doesn't register them twice.
type handledJobs struct {
	sync.Mutex
	queues map[jobs.Queue]bool
}

// handleJobs registers the module's jobs on the panel's queue.
func (m *Module) handleJobs(svc *modules.Services) error {
	if svc == nil || svc.Jobs == nil {
		return nil
	}
	handled := &m.handled
	handled.Lock()
	defer handled.Unlock()
	if handled.queues[svc.Jobs] {
		return nil
	}
	if handled.queues == nil {
		handled.queues = map[jobs.Queue]bool{}
	}
	types := []jobs.Type{
		// A burn-in takes days, and a restart of the panel picks it up
		// where the disk is: each stage looks at the disk before it acts.
		{Name: JobBurnIn, Timeout: 21 * 24 * time.Hour, Resume: true, Run: m.runBurnIn},
		{Name: JobReplace, Timeout: 14 * 24 * time.Hour, Resume: true, Run: m.runReplace},
		// Moving a disk's data onto the others takes as long as reading it.
		{Name: JobRemove, Timeout: 14 * 24 * time.Hour, Resume: true, Run: m.runRemove},
	}
	for _, t := range types {
		if err := svc.Jobs.Handle(t); err != nil {
			return err
		}
	}
	handled.queues[svc.Jobs] = true
	return nil
}

// smartCounters are what a burn-in compares before and after.
type smartCounters struct {
	Reallocated int64 `json:"reallocated"`
	Pending     int64 `json:"pending"`
}

// burnInArgs are a burn-in job's.
type burnInArgs struct {
	Disk   store.ID      `json:"disk"`
	Name   string        `json:"name"`
	Serial string        `json:"serial"`
	Before smartCounters `json:"before"`
}

// BurnInResult is what a burn-in job ends with.
type BurnInResult struct {
	Passed bool `json:"passed" doc:"Whether the disk passed"`
	BurnInEvent
}

func (m *Module) startBurnInJob(ctx context.Context, obj *store.Object[DiskSpec, DiskStatus], name string, passes int) (store.ID, error) {
	svc := m.services()
	if svc == nil {
		return "", errors.New("storage: the module isn't started")
	}
	args := burnInArgs{Disk: obj.ID, Name: name, Serial: obj.Spec.Serial}
	if rep, err := agent.DiskHealth.Call(ctx, svc.Agent, agent.DiskInput{Name: name}, agent.CallOptions{Owner: obj.ID}); err == nil {
		args.Before = smartCounters{Reallocated: rep.ReallocatedSectors, Pending: rep.PendingSectors}
	}
	actor, _ := auth.ActorFrom(ctx)
	title := "Burn in the disk " + obj.Spec.Serial
	if obj.Spec.Label != "" {
		title = "Burn in " + obj.Spec.Label + " (" + obj.Spec.Serial + ")"
	}
	job, err := svc.Jobs.Enqueue(ctx, JobBurnIn, args, jobs.Options{Title: title, Actor: actor, Resource: obj.ID})
	if err != nil {
		return "", err
	}
	return job.ID, nil
}

// wait sleeps until the next look, or the job ends.
func wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(pollEvery):
		return nil
	}
}

// runBurnIn follows a burn-in: the surface test the action started, then
// a long self-test, then the verdict.
func (m *Module) runBurnIn(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args burnInArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("storage: the module isn't started")
	}
	opts := agent.CallOptions{Owner: args.Disk}
	in := agent.DiskInput{Name: args.Name}
	// The surface test: badblocks writes and reads back every pattern.
	var surface system.BurnInState
	for {
		st, err := agent.BurnInStatus.Call(ctx, svc.Agent, in, opts)
		if err != nil {
			return nil, err
		}
		surface = st
		r.Progress(int64(st.Percent*10), 2000, fmt.Sprintf("Writing and reading back pattern %d of pass %d", st.Pattern, st.Pass))
		if st.Done() || st.State == "idle" {
			break
		}
		if err := wait(ctx); err != nil {
			return nil, err
		}
	}
	res := BurnInResult{BurnInEvent: BurnInEvent{Serial: args.Serial, BadBlocks: surface.BadBlocks}}
	m.enqueue(args.Disk, "burn-in surface test ended")
	switch {
	case surface.State == "stopped" || surface.State == "idle":
		r.Log(slog.LevelWarn, "the surface test was stopped before it finished")
		return nil, ErrBurnInStopped.New()
	case surface.State == "failed":
		res.Reason = fmt.Sprintf("%d blocks didn't read back as written", surface.BadBlocks)
		return m.burnInVerdict(ctx, args, res, r)
	}
	r.Log(slog.LevelInfo, "the surface test passed; starting the long self-test")
	// The long self-test reads the whole surface once more, as the disk
	// itself sees it.
	report, err := agent.DiskHealth.Call(ctx, svc.Agent, in, opts)
	if err != nil {
		return nil, err
	}
	if report.SelfTest == nil || report.SelfTest.Status != "running" {
		if _, err := agent.StartDiskSelfTest.Call(ctx, svc.Agent, agent.SelfTestInput{Name: args.Name, Long: true}, opts); err != nil {
			return nil, err
		}
	}
	for {
		if err := wait(ctx); err != nil {
			return nil, err
		}
		report, err = agent.DiskHealth.Call(ctx, svc.Agent, in, opts)
		if err != nil {
			return nil, err
		}
		if t := report.SelfTest; t != nil && t.Status == "running" {
			r.Progress(1000+int64(100-t.RemainingPercent)*10, 2000, "Running the long self-test")
			continue
		}
		break
	}
	if t := report.SelfTest; t != nil {
		res.SelfTest = t.Status
	}
	res.NewReallocated = max(0, report.ReallocatedSectors-args.Before.Reallocated)
	res.NewPending = max(0, report.PendingSectors-args.Before.Pending)
	switch {
	case res.SelfTest != "passed":
		res.Reason = "the long self-test didn't pass"
	case res.NewReallocated > 0 || res.NewPending > 0:
		res.Reason = "the disk took sectors out of use while it was tested"
	case !report.Healthy:
		res.Reason = "SMART says the disk is failing"
	}
	r.Progress(2000, 2000, "Done")
	return m.burnInVerdict(ctx, args, res, r)
}

// burnInVerdict publishes how a burn-in ended.
func (m *Module) burnInVerdict(ctx context.Context, args burnInArgs, res BurnInResult, r jobs.Reporter) (any, error) {
	res.Passed = res.Reason == ""
	svc := m.services()
	m.enqueue(args.Disk, "burn-in ended")
	data, _ := json.Marshal(res.BurnInEvent)
	ev := events.Event{Subject: args.Disk, Kind: Disk.Name(), Scope: store.ServerScope(), Data: data}
	if res.Passed {
		ev.Type, ev.Severity, ev.Message = EventBurnInPassed, events.SeverityInfo, "The disk "+args.Serial+" passed its burn-in test."
		r.Log(slog.LevelInfo, "the disk passed")
	} else {
		ev.Type, ev.Severity, ev.Message = EventBurnInFailed, events.SeverityError, "The disk "+args.Serial+" failed its burn-in test: "+res.Reason+"."
		r.Log(slog.LevelError, "the disk failed", "reason", res.Reason)
	}
	if svc != nil && svc.Events != nil {
		if err := svc.Events.Publish(ctx, ev); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// replaceArgs are a replacement job's.
type replaceArgs struct {
	Pool   store.ID `json:"pool"`
	Serial string   `json:"serial"`
	With   string   `json:"with"`
	// Task is how a Btrfs pool takes the old disk out once the new one is
	// in, started again when it stopped before the disk was out.
	Task *agent.PoolTaskInput `json:"task,omitempty"`
}

func (m *Module) startReplaceJob(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus], args replaceArgs) (store.ID, error) {
	svc := m.services()
	if svc == nil {
		return "", errors.New("storage: the module isn't started")
	}
	actor, _ := auth.ActorFrom(ctx)
	job, err := svc.Jobs.Enqueue(ctx, JobReplace, args, jobs.Options{
		Title: "Rebuild the pool " + obj.Spec.Name + " onto " + args.With, Actor: actor, Resource: obj.ID,
	})
	if err != nil {
		return "", err
	}
	return job.ID, nil
}

// removeArgs are a removal job's.
type removeArgs struct {
	Pool   store.ID `json:"pool"`
	Serial string   `json:"serial"`
	// Task is how the pool takes the disk out, started again when it
	// stopped before the disk was out.
	Task agent.PoolTaskInput `json:"task"`
}

func (m *Module) startRemoveJob(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus], args removeArgs) (store.ID, error) {
	svc := m.services()
	if svc == nil {
		return "", errors.New("storage: the module isn't started")
	}
	actor, _ := auth.ActorFrom(ctx)
	job, err := svc.Jobs.Enqueue(ctx, JobRemove, args, jobs.Options{
		Title: "Take the disk " + args.Serial + " out of the pool " + obj.Spec.Name, Actor: actor, Resource: obj.ID,
	})
	if err != nil {
		return "", err
	}
	return job.ID, nil
}

// runRemove follows a disk out of a Btrfs pool: its data onto the pool's
// other disks, and once Btrfs has let it go, the disk out of the pool's
// settings, which kept it until then.
func (m *Module) runRemove(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args removeArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("storage: the module isn't started")
	}
	fail := func(err error) (any, error) {
		m.publishRemoval(ctx, args, job.ID, err)
		return nil, err
	}
	var look removalLook
	for {
		obj, err := Pool.Get(ctx, svc.Store, args.Pool)
		if err != nil {
			return fail(err)
		}
		if !slices.ContainsFunc(obj.Spec.Disks, func(d PoolDisk) bool { return d.Serial == args.Serial }) {
			// Taken out of the settings already, as by a job that ran
			// before the panel restarted.
			if err := m.closeLeft(ctx, svc, obj, args.Serial); err != nil {
				return fail(err)
			}
			m.publishRemoval(ctx, args, job.ID, nil)
			return RemovalEvent{Pool: obj.Spec.Name, Serial: args.Serial, Job: job.ID}, nil
		}
		state, ms, err := m.readPool(ctx, svc, obj)
		if err != nil {
			return fail(err)
		}
		done, progress, message, err := m.removalStep(ctx, svc, obj, ms, args.Serial, args.Task, state, &look)
		if err != nil {
			return fail(err)
		}
		r.Progress(int64(progress*10), 1000, message)
		if done {
			if err := m.leave(ctx, svc, obj.ID, args.Serial); err != nil {
				return fail(err)
			}
			if err := m.closeLeft(ctx, svc, obj, args.Serial); err != nil {
				return fail(err)
			}
			r.Log(slog.LevelInfo, "the disk is out of the pool", "serial", args.Serial)
			m.publishRemoval(ctx, args, job.ID, nil)
			return RemovalEvent{Pool: obj.Spec.Name, Serial: args.Serial, Job: job.ID}, nil
		}
		if err := wait(ctx); err != nil {
			return nil, err
		}
	}
}

// maxRemovalStarts bounds how often a job starts a removal again that
// stopped before the disk was out.
const maxRemovalStarts = 3

// removalLook is what a removal's job keeps between its looks.
type removalLook struct {
	restarts int
	// failed says the last look found the removal's service failed, which
	// the next look confirms before the job gives up: a service started
	// again may not have left the state an earlier run left it in yet.
	failed bool
}

// removalStep looks once at a Btrfs pool's removal of a disk: whether the
// disk is out, how far it got, and starts the removal again when it
// stopped without finishing or failing, as when the server restarted.
func (m *Module) removalStep(ctx context.Context, svc *modules.Services, obj *store.Object[PoolSpec, PoolStatus], ms []member, serial string, task agent.PoolTaskInput, state agent.PoolState, look *removalLook) (bool, float64, string, error) {
	moving := "Moving the data off the disk " + serial + " onto the pool's other disks"
	var unit system.UnitState
	if i := slices.IndexFunc(state.Units, func(u system.UnitState) bool { return u.Name == system.PoolTaskUnit(obj.Spec.Name, "remove", "") }); i >= 0 {
		unit = state.Units[i]
	}
	running := unit.Active() || unit.ActiveState == "activating"
	ours := state.Removing == task.Device
	failed := ours && unit.Failed()
	defer func() { look.failed = failed }()
	switch {
	case running && ours:
		return false, 50, moving, nil
	case running:
		return false, 5, "Waiting for another disk to come out of the pool first", nil
	case state.Btrfs == nil:
		return false, 0, "Waiting for the pool to be mounted", nil
	}
	// A disk Btrfs let go is out, even when converting what the pool wrote
	// without it failed afterwards, which the pool's status then says.
	if out, err := btrfsLetGo(ms, serial, task.Device, state); err != nil || out {
		return out, 100, "The disk is out of the pool", err
	}
	switch {
	case failed && look.failed:
		return false, 0, "", ErrRunFailed.New("run", "Taking the disk "+serial+" out of the pool "+obj.Spec.Name)
	case failed:
		return false, 50, moving, nil
	}
	if look.restarts >= maxRemovalStarts {
		return false, 0, "", ErrRunFailed.New("run", "Taking the disk "+serial+" out of the pool "+obj.Spec.Name)
	}
	look.restarts++
	if _, err := agent.StartPoolTask.Call(ctx, svc.Agent, task, agent.CallOptions{Owner: obj.ID}); err != nil {
		return false, 0, "", err
	}
	return false, 10, moving, nil
}

// btrfsLetGo reports whether a Btrfs pool's filesystem let a disk go: a
// disk that is there is no longer among its devices, and of the disks
// that are gone the filesystem misses fewer than the pool lists, which
// still lists this one.
func btrfsLetGo(ms []member, serial, device string, state agent.PoolState) (bool, error) {
	b := state.Btrfs
	if device != "missing" {
		i := slices.IndexFunc(state.Members, func(m agent.MemberState) bool { return m.Device == device })
		if i < 0 || !state.Members[i].Present {
			return false, fmt.Errorf("the disk %s left the server before the pool let it go", serial)
		}
		return !slices.Contains(b.Devices, state.Members[i].Kernel), nil
	}
	gone := 0
	for _, m := range ms {
		switch {
		case m.Serial == serial && m.Device != "":
			// The disk came back: it is out once the filesystem doesn't have
			// it among its devices.
			return btrfsLetGo(ms, serial, m.Device, state)
		case m.Role == RoleData && m.Device == "":
			gone++
		}
	}
	if b.MissingDevices == 0 {
		return b.MissingBytes == 0, nil
	}
	return b.MissingDevices < gone, nil
}

// leave takes a disk out of a pool's settings once the pool let it go, as
// a change of the storage module's own, so it is in the pool's history.
func (m *Module) leave(ctx context.Context, svc *modules.Services, pool store.ID, serial string) error {
	if svc.Pipeline == nil {
		return errors.New("storage: there is no change pipeline")
	}
	for attempt := 0; ; attempt++ {
		obj, err := Pool.Get(ctx, svc.Store, pool)
		if err != nil {
			return err
		}
		spec := obj.Spec
		spec.Disks = slices.DeleteFunc(slices.Clone(spec.Disks), func(d PoolDisk) bool { return d.Serial == serial })
		if len(spec.Disks) == len(obj.Spec.Disks) {
			return nil
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		_, err = svc.Pipeline.Submit(ctx, changeset.Request{
			Actor: auth.System("storage"), Title: "Take the disk " + serial + " out of the settings of " + spec.Name,
			Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Pool.Name(), ID: pool, Spec: raw, Revision: obj.Revision}},
		})
		// Someone changed the pool meanwhile: take the disk out of what
		// they made of it.
		if err != nil && i18n.ErrConflict.Is(err) && attempt < 3 {
			continue
		}
		return err
	}
}

// closeLeft closes the container of a disk that left a Btrfs or ZFS pool
// whose disks are encrypted, once the pool let it go: the pool's reconcile
// no longer knows of it. What is in it stays, encrypted.
func (m *Module) closeLeft(ctx context.Context, svc *modules.Services, pool *store.Object[PoolSpec, PoolStatus], serial string) error {
	if !joinsLater(pool.Spec) {
		return nil
	}
	name := cryptName(pool.Spec.Name, serial)
	if _, err := agent.CloseEncryptedDisk.Call(ctx, svc.Agent, agent.CryptNameInput{Name: name}, agent.CallOptions{Owner: pool.ID}); err != nil {
		return fmt.Errorf("the disk %s is out of the pool %s, but its encrypted volume %s stays open: %w", serial, pool.Spec.Name, name, err)
	}
	return nil
}

// publishRemoval publishes how a disk's removal from a pool ended.
func (m *Module) publishRemoval(ctx context.Context, args removeArgs, job store.ID, failure error) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	name := string(args.Pool)
	if obj, err := Pool.Get(ctx, svc.Store, args.Pool); err == nil {
		name = obj.Spec.Name
	}
	ev := RemovalEvent{Pool: name, Serial: args.Serial, Job: job}
	e := events.Event{Subject: args.Pool, Kind: Pool.Name(), Scope: store.ServerScope(), Job: job}
	if failure != nil {
		ev.Reason = failure.Error()
		e.Type, e.Severity, e.Message = EventDiskRemovalFailed, events.SeverityError, "Taking the disk "+args.Serial+" out of the pool "+name+" failed: "+ev.Reason
	} else {
		e.Type, e.Severity, e.Message = EventDiskRemoved, events.SeverityInfo, "The disk "+args.Serial+" is out of the pool "+name+"."
	}
	e.Data, _ = json.Marshal(ev)
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing a disk's removal", "pool", args.Pool, "error", err)
	}
}

// readPool reads a pool's state now, as its reconciler would, with its
// disks as the server has them.
func (m *Module) readPool(ctx context.Context, svc *modules.Services, obj *store.Object[PoolSpec, PoolStatus]) (agent.PoolState, []member, error) {
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return agent.PoolState{}, nil, err
	}
	ms, err := members(obj, facts)
	if err != nil {
		return agent.PoolState{}, nil, err
	}
	state, err := agent.ReadPool.Call(ctx, svc.Agent, readPoolInput(obj, ms), agent.CallOptions{Owner: obj.ID})
	return state, ms, err
}

// runReplace follows a pool's rebuild onto a new disk until its redundancy
// is whole again; for a parity pool it runs the rebuild itself, once the
// pool's reconcile has the new disk mounted.
func (m *Module) runReplace(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args replaceArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("storage: the module isn't started")
	}
	fail := func(err error) (any, error) {
		m.publishRebuild(ctx, args, job.ID, err)
		return nil, err
	}
	started := false
	var look removalLook
	for {
		obj, err := Pool.Get(ctx, svc.Store, args.Pool)
		if err != nil {
			return fail(err)
		}
		i := slices.IndexFunc(obj.Spec.Disks, func(d PoolDisk) bool { return d.Serial == args.With })
		if i < 0 {
			return fail(fmt.Errorf("the pool %s no longer has the disk %s", obj.Spec.Name, args.With))
		}
		disk := obj.Spec.Disks[i]
		var done bool
		var progress float64
		var message string
		switch {
		case obj.Spec.Type == TypeBtrfs && !slices.ContainsFunc(obj.Spec.Disks, func(d PoolDisk) bool { return d.Serial == args.Serial }):
			// Out of the settings already, as by a job that ran before the
			// panel restarted.
			done = true
		case obj.Spec.Type == TypeBtrfs && args.Task != nil:
			state, ms, err := m.readPool(ctx, svc, obj)
			if err != nil {
				return fail(err)
			}
			if done, progress, message, err = m.removalStep(ctx, svc, obj, ms, args.Serial, *args.Task, state, &look); err != nil {
				return fail(err)
			}
			if done {
				if err := m.leave(ctx, svc, obj.ID, args.Serial); err != nil {
					return fail(err)
				}
			}
		default:
			state, _, err := m.readPool(ctx, svc, obj)
			if err != nil {
				return fail(err)
			}
			if done, progress, message, err = m.rebuildStep(ctx, svc, obj, disk, state, &started); err != nil {
				return fail(err)
			}
			// A ZFS pool whose disks are encrypted keeps the old disk in its
			// settings until the resilver let it go.
			if done && obj.Spec.Type == TypeZFS {
				if err := m.leave(ctx, svc, obj.ID, args.Serial); err != nil {
					return fail(err)
				}
			}
		}
		r.Progress(int64(progress*10), 1000, message)
		if done {
			if obj.Spec.Type == TypeBtrfs || obj.Spec.Type == TypeZFS {
				if err := m.closeLeft(ctx, svc, obj, args.Serial); err != nil {
					return fail(err)
				}
			}
			m.enqueue(args.Pool, "rebuilt")
			m.publishRebuild(ctx, args, job.ID, nil)
			return RebuildEvent{Pool: obj.Spec.Name, Serial: args.Serial, With: args.With, Job: job.ID}, nil
		}
		if err := wait(ctx); err != nil {
			return nil, err
		}
	}
}

// rebuildStep looks at a rebuild once: whether it is done, how far it got,
// and for a parity pool starts the rebuild and the sync after it.
func (m *Module) rebuildStep(ctx context.Context, svc *modules.Services, obj *store.Object[PoolSpec, PoolStatus], disk PoolDisk, state agent.PoolState, started *bool) (bool, float64, string, error) {
	s := obj.Spec
	unit := func(name string) (system.UnitState, bool) {
		i := slices.IndexFunc(state.Units, func(u system.UnitState) bool { return u.Name == name })
		if i < 0 {
			return system.UnitState{}, false
		}
		return state.Units[i], true
	}
	switch s.Type {
	case TypeMD:
		if a := state.Array; a != nil {
			switch a.SyncAction {
			case "recover", "resync", "reshape":
				return false, a.SyncPercent, "Rebuilding the array onto the new disk", nil
			}
			return !a.Degraded, 100, "The array is whole again", nil
		}
		return false, 0, "Waiting for the array", nil
	case TypeZFS:
		if z := state.Zpool; z != nil {
			if z.Scan.Function == "resilver" && z.Scan.State == "scanning" {
				return false, z.Scan.Percent, "Resilvering onto the new disk", nil
			}
			return z.State == "ONLINE", 100, "The pool is whole again", nil
		}
		return false, 0, "Waiting for the pool", nil
	case TypeBtrfs:
		// A replacement planned before its job carried how Btrfs takes the
		// old disk out only follows its service.
		if u, ok := unit(system.PoolTaskUnit(s.Name, "remove", "")); ok && (u.Active() || u.ActiveState == "activating") {
			return false, 50, "Moving the data off the old disk", nil
		} else if ok && u.Failed() {
			return false, 0, "", ErrRunFailed.New("run", "Moving the data off the old disk")
		}
		return true, 100, "The data is off the old disk", nil
	}
	// A parity pool: the reconcile formats and mounts the new disk, then
	// a data disk's files are rebuilt from parity, and parity is synced.
	mount := poolMount(memberMountName(s.Name, disk.Slot))
	if !slices.ContainsFunc(state.MemberUsage, func(u system.FSUsage) bool { return u.Mount == mount }) {
		m.enqueue(obj.ID, "new disk")
		return false, 5, "Formatting and mounting the new disk", nil
	}
	if disk.Role == RoleData {
		fix := system.PoolTaskUnit(s.Name, "fix", disk.Slot)
		u, ok := unit(fix)
		switch {
		case !*started && (!ok || !u.Active()):
			if _, err := agent.StartPoolTask.Call(ctx, svc.Agent, agent.PoolTaskInput{Pool: s.Name, Task: "fix", Disk: disk.Slot}, agent.CallOptions{Owner: obj.ID}); err != nil {
				return false, 0, "", err
			}
			*started = true
			return false, 10, "Rebuilding the disk's files from parity", nil
		case ok && (u.Active() || u.ActiveState == "activating"):
			*started = true
			return false, 40, "Rebuilding the disk's files from parity", nil
		case ok && u.Failed():
			return false, 0, "", ErrRunFailed.New("run", "Rebuilding the disk's files from parity")
		}
	}
	sync := system.SnapraidUnitName(s.Name, "sync", "service")
	u, ok := unit(sync)
	switch {
	case ok && (u.Active() || u.ActiveState == "activating"):
		return false, 80, "Bringing the parity up to date", nil
	case ok && u.Failed():
		return false, 0, "", ErrRunFailed.New("run", "The parity sync")
	case state.Parity != nil && state.Parity.Synced:
		return true, 100, "The pool is whole again", nil
	}
	if _, err := agent.StartPoolRun.Call(ctx, svc.Agent, agent.PoolRunInput{Pool: s.Name, Run: "sync", Parity: true}, agent.CallOptions{Owner: obj.ID}); err != nil {
		return false, 0, "", err
	}
	return false, 70, "Bringing the parity up to date", nil
}

func (m *Module) publishRebuild(ctx context.Context, args replaceArgs, job store.ID, failure error) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	name := string(args.Pool)
	if obj, err := Pool.Get(ctx, svc.Store, args.Pool); err == nil {
		name = obj.Spec.Name
	}
	ev := RebuildEvent{Pool: name, Serial: args.Serial, With: args.With, Job: job}
	e := events.Event{Subject: args.Pool, Kind: Pool.Name(), Scope: store.ServerScope(), Job: job}
	if failure != nil {
		ev.Reason = failure.Error()
		e.Type, e.Severity, e.Message = EventPoolRebuildFailed, events.SeverityError, "Rebuilding the pool "+name+" onto "+args.With+" failed: "+ev.Reason
	} else {
		e.Type, e.Severity, e.Message = EventPoolRebuilt, events.SeverityInfo, "The pool "+name+" is rebuilt onto "+args.With+"."
	}
	e.Data, _ = json.Marshal(ev)
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing a rebuild", "pool", args.Pool, "error", err)
	}
}
