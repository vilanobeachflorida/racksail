package backups

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// access is what the module's reconcilers reach destinations with: the
// request's view of the store and its secrets, and the panel's providers
// and capabilities.
func (m *Module) accessFor(req reconcile.Request) access {
	a := access{rd: req.Read, sec: req.Secrets}
	if svc := m.services(); svc != nil {
		a.hooks, a.caps = hooksRegistry(svc), svc.Capabilities
	}
	return a
}

// destinationReconciler installs restic the first time, makes the
// destination's repository with the backup key, and moves it to a new key
// when the key is replaced. Deleting a destination leaves its repository
// where it is, since its backups may be all that is left of something.
type destinationReconciler struct{ m *Module }

// Concurrency implements reconcile.Limiter: repositories are made one at a
// time, as restic is installed with the first.
func (r *destinationReconciler) Concurrency() int { return 1 }

func (r *destinationReconciler) Plan(ctx context.Context, obj *store.Object[DestinationSpec, DestinationStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	acc := r.m.accessFor(req)
	repo, key, err := acc.repo(ctx, obj, false)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps, err := r.m.installSteps(ctx, req.Read, req.Facts)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Status.Repository != "" && obj.Status.Key != "" && obj.Status.Key != key.Fingerprint {
		// The repository moves from the key it still opens with, which is
		// older than the previous one when the destination was away
		// through more than one ceremony.
		from, ok := key.replaced(obj.Status.Key)
		if !ok {
			from = key.Previous
		}
		if from != "" {
			old := repo
			old.Password = from
			steps = append(steps, ChangeKey.Titled("Move "+obj.Spec.Name+" to the new backup key", ChangeKeyInput{Repo: old, NewKey: key.Key}))
		}
	}
	steps = append(steps, InitRepository.Titled("Make the repository of "+obj.Spec.Name, InitInput{Repo: repo, Made: madeAt(obj, repo)}))
	return reconcile.Plan{Steps: steps}, nil
}

// madeAt is the repository a destination made where it says now, if it did.
// One in Racksail's own folder is made again once it is gone: that is no disk
// that may be out, and a server that was restored starts without it.
func madeAt(obj *store.Object[DestinationSpec, DestinationStatus], repo Repo) string {
	at := display(obj.Spec)
	if dir := repo.LocalDir(); dir != "" {
		at = dir
	}
	if obj.Status.Location != at || underAny(at, []string{serverData}) {
		return ""
	}
	return obj.Status.Repository
}

func (r *destinationReconciler) Apply(ctx context.Context, obj *store.Object[DestinationSpec, DestinationStatus], plan reconcile.Plan, ex reconcile.Executor) (DestinationStatus, error) {
	st := obj.Status
	now := r.m.clock()
	if obj.Deleted() {
		err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, now)
		if err == nil {
			err = r.m.records().DeleteFacts(ctx, obj.ID)
		}
		return st, err
	}
	f, err := currentFacts(ctx, r.m.records(), obj.ID, destinationFactsOf(st))
	if err != nil {
		return st, err
	}
	f.apply(&st)
	at, ready := display(obj.Spec), true
	if onPool(obj.Spec) {
		// The volume comes with the destination's change, after it, so
		// the repository is made once the volume is there.
		if at, ready, err = r.m.volumeReady(ctx, obj); err != nil {
			return st, err
		}
	}
	if st.Location != "" && st.Location != at {
		// The repository it had is where it was before.
		st.Repository = ""
	}
	st.Location = at
	if svc := r.m.services(); svc != nil && obj.Spec.Type == TypeLocal {
		p, look := poolsOn(ctx, svc, "", svc.Agent)
		if look != nil {
			return st, look
		}
		_, err = p.away(at)
	}
	if !ready && err == nil {
		msg := "Its repository is made once its volume on the storage pool is there."
		st.ObservedGeneration = obj.Generation
		st.Phase, st.Message, st.Code, st.Params = store.PhasePending, msg, "", nil
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: conditionWaitingVolume, Message: msg, ObservedGeneration: obj.Generation}, now)
		return st, nil
	}
	var results []agent.StepResult
	if err == nil {
		results, err = ex.Run(ctx, plan.Steps)
	}
	st.ObservedGeneration = obj.Generation
	if err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
		return st, err
	}
	opened := ""
	for _, res := range results {
		if res.Step.Op != InitRepository.Name() {
			continue
		}
		var out RepositoryResult
		if json.Unmarshal(res.Output, &out) == nil && out.ID != "" {
			st.Repository = out.ID
		}
		if in, ok := res.Step.Input.(InitInput); ok && in.Repo.Password != "" {
			opened = keyFingerprint(in.Repo.Password)
		}
	}
	if svc := r.m.services(); svc != nil {
		if key, err := currentKey(ctx, svc.Store, svc.Secrets); err == nil {
			// The repository opens with the key the plan had. A ceremony
			// that replaced the key after that leaves the destination on
			// the one before, which its next reconcile moves from.
			if opened == "" {
				opened = key.Fingerprint
			}
			st.Key = opened
			switch {
			case svc.Modules == nil:
			case opened != key.Fingerprint:
				svc.Modules.Enqueue(obj.ID, "the backup key changed")
			case !slices.Contains(key.Counted, obj.ID):
				// The key counts the destinations on it from their saved
				// statuses, and this one's is saved after this returns.
				// A key that looks before then has the destination
				// reconciled again, which asks it again.
				svc.Modules.Enqueue(key.ID, "a destination moved to the backup key")
			}
		}
	}
	st.Restic = resticRelease.Version
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, now)
	return st, nil
}

// conditionWaitingVolume is the reason of the Ready condition of a
// destination that waits for its volume on a storage pool.
const conditionWaitingVolume = "WaitingForVolume"

// volumeReady says where a destination's volume on a storage pool is, and
// whether it is there yet.
func (m *Module) volumeReady(ctx context.Context, obj *store.Object[DestinationSpec, DestinationStatus]) (string, bool, error) {
	svc := m.services()
	if svc == nil {
		return "", false, i18n.ErrUnavailable.New("what", "Backups")
	}
	dir, err := access{rd: svc.Store, sec: svc.Secrets, hooks: hooksRegistry(svc), caps: svc.Capabilities}.localDir(ctx, obj)
	if err != nil {
		return "", false, err
	}
	st, err := agent.StatPath.Call(ctx, svc.Agent, agent.PathInput{Path: dir}, agent.CallOptions{Owner: obj.ID})
	if err != nil {
		return dir, false, err
	}
	return dir, st.Exists && st.Info.IsDir(), nil
}

// PlanAction implements reconcile.ActionPlanner. The actions do their
// work in jobs of their own, which ApplyAction starts; the plan only says
// what they will do.
func (r *destinationReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Destination.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if obj.Status.Repository == "" {
		return reconcile.ActionPlan{}, i18n.ErrUnavailable.New("what", "The destination's repository")
	}
	target := "repository " + obj.Spec.Name
	var effects []system.Effect
	switch req.Action {
	case "check":
		effects = []system.Effect{{Type: system.EffectStorage, Action: "check", Target: target, Detail: "reads part of the data back and test-restores a sample"}}
	case "prune":
		effects = []system.Effect{{Type: system.EffectStorage, Action: "prune", Target: target, Detail: "forgets the backups no policy keeps", Destructive: true}}
	case "unlock":
		effects = []system.Effect{{Type: system.EffectStorage, Action: "unlock", Target: target}}
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: effects}}, nil
}

// ApplyAction implements reconcile.ActionApplier.
func (r *destinationReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Destination.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil {
		return nil, i18n.ErrUnavailable.New("what", "Backups")
	}
	switch req.Action {
	case "check":
		job, err := r.m.enqueueCheck(ctx, svc, obj, true, actorOf(ctx))
		if err != nil {
			return nil, err
		}
		return RunOutput{Job: job.ID}, nil
	case "prune":
		job, err := r.m.enqueuePrune(ctx, svc, obj, actorOf(ctx))
		if err != nil {
			return nil, err
		}
		return RunOutput{Job: job.ID}, nil
	case "unlock":
		repo, _, err := r.m.accessFor(req.Request).repo(ctx, obj, false)
		if err != nil {
			return nil, err
		}
		_, err = Unlock.Call(ctx, svc.Agent, RepoInput{Repo: repo}, agent.CallOptions{Owner: obj.ID})
		return nil, err
	}
	return nil, nil
}

// policyReconciler keeps a policy's status: whether its destinations are
// there, and when it next backs up. Backups themselves run as jobs.
type policyReconciler struct{ m *Module }

func (r *policyReconciler) Plan(ctx context.Context, obj *store.Object[PolicySpec, PolicyStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *policyReconciler) Apply(ctx context.Context, obj *store.Object[PolicySpec, PolicyStatus], plan reconcile.Plan, ex reconcile.Executor) (PolicyStatus, error) {
	st := obj.Status
	now := r.m.clock()
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, now)
	if err != nil {
		return st, err
	}
	if obj.Deleted() {
		return st, r.m.records().DeleteFacts(ctx, obj.ID)
	}
	f, err := currentFacts(ctx, r.m.records(), obj.ID, policyFactsOf(st))
	if err != nil {
		return st, err
	}
	f.apply(&st)
	if svc := r.m.services(); svc != nil {
		s := r.m.settingsOf(ctx)
		st.Next = map[string]time.Time{}
		for _, freq := range r.m.frequencies(ctx, svc, obj) {
			st.Next[freq] = nextDue(freq, string(obj.ID)+freq, f.Ran[freq], obj.CreatedAt, s)
		}
		if data, err := capabilities.Data.Get(svc.Capabilities); err == nil {
			if work, err := newResolver(svc, data).resolve(ctx, obj.Spec.Target); err == nil {
				st.Accounts = 0
				for _, w := range work {
					if w.Scope.Level == store.ScopeAccount {
						st.Accounts++
					}
				}
			}
		}
	}
	return st, nil
}

// PlanAction implements reconcile.ActionPlanner.
func (r *policyReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Policy.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	var effects []system.Effect
	for _, d := range obj.Spec.Destinations {
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "backup", Target: string(d), Detail: "what " + obj.Spec.Name + " takes"})
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: effects}}, nil
}

// ApplyAction implements reconcile.ActionApplier: backing up now starts a
// backup job at the policy's own frequency.
func (r *policyReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Policy.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil {
		return nil, i18n.ErrUnavailable.New("what", "Backups")
	}
	job, err := r.m.enqueueRun(ctx, svc, obj, obj.Spec.Frequency, true, actorOf(ctx))
	if err != nil {
		return nil, err
	}
	return RunOutput{Job: job.ID}, nil
}

// scheduleReconciler keeps a schedule's status, and deletes its snapshots
// with it.
type scheduleReconciler struct{ m *Module }

func (r *scheduleReconciler) Plan(ctx context.Context, obj *store.Object[ScheduleSpec, ScheduleStatus], req reconcile.Request) (reconcile.Plan, error) {
	if !obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	sets, err := r.m.scheduleLabels(ctx, obj.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	// Snapshots on the panel's own server go as the plan's steps, and
	// those on other servers of a cluster there, once the steps ran.
	var plan reconcile.Plan
	mounts := mountsByServer(scheduleMounts(sets))
	for _, server := range sortedServers(mounts) {
		for _, mt := range mounts[server] {
			if server == "" {
				plan.Steps = append(plan.Steps, agent.DeleteSubvolume.Titled("Delete the snapshot of "+mt.Source, agent.SubvolumeInput{Path: mt.Path}))
				continue
			}
			plan.Effects = append(plan.Effects, system.Effect{Type: system.EffectStorage, Action: "delete", Target: mt.Path, Detail: "the snapshot of " + mt.Source,
				Destructive: true, Server: string(server)})
		}
	}
	return plan, nil
}

// scheduleMounts are the snapshots of a schedule's labels.
func scheduleMounts(sets []labelSet) []agent.Snapshot {
	var out []agent.Snapshot
	for _, s := range sets {
		for _, p := range s.Points {
			out = append(out, p.Mounts...)
		}
	}
	return out
}

func (r *scheduleReconciler) Apply(ctx context.Context, obj *store.Object[ScheduleSpec, ScheduleStatus], plan reconcile.Plan, ex reconcile.Executor) (ScheduleStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock())
	if err != nil {
		return st, err
	}
	if obj.Deleted() {
		sets, err := r.m.scheduleLabels(ctx, obj.ID)
		if err != nil {
			return st, err
		}
		var ids []string
		for _, s := range sets {
			for _, p := range s.Points {
				ids = append(ids, p.ID)
			}
		}
		if svc := r.m.services(); svc != nil {
			mounts := mountsByServer(scheduleMounts(sets))
			removeEmpty(ctx, svc.Agent, snapshotDirs(mounts[""]), obj.ID)
			delete(mounts, "")
			var away []agent.Snapshot
			for _, list := range mounts {
				away = append(away, list...)
			}
			if err := r.m.dropMounts(ctx, svc, away, obj.ID); err != nil {
				return st, err
			}
		}
		if err := r.m.records().DeletePoints(ctx, ids); err != nil {
			return st, err
		}
		return st, r.m.records().DeleteFacts(ctx, obj.ID)
	}
	f, err := currentFacts(ctx, r.m.records(), obj.ID, scheduleFactsOf(st))
	if err != nil {
		return st, err
	}
	f.apply(&st)
	st.Next = nextEvery(string(obj.ID), obj.Spec.Every, due(f.Last, f.Tried), r.m.clock())
	return st, nil
}

// PlanAction implements reconcile.ActionPlanner.
func (r *scheduleReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Schedule.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{{Type: system.EffectStorage, Action: "snapshot", Target: obj.Spec.Name}}}}, nil
}

// ApplyAction implements reconcile.ActionApplier.
func (r *scheduleReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Schedule.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil {
		return nil, i18n.ErrUnavailable.New("what", "Backups")
	}
	job, err := r.m.enqueueSnapshot(ctx, svc, obj, true, actorOf(ctx))
	if err != nil {
		return nil, err
	}
	return RunOutput{Job: job.ID}, nil
}

// keyReconciler checks the backup key and has every destination move to
// it, which their own reconciles do; its status says how far they are.
type keyReconciler struct{ m *Module }

func (r *keyReconciler) Plan(ctx context.Context, obj *store.Object[KeySpec, KeyStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() || req.Secrets == nil {
		return reconcile.Plan{}, nil
	}
	key, err := req.Secrets.Get(ctx, secrets.Ref(obj.Spec.Key))
	if err != nil {
		return reconcile.Plan{}, err
	}
	if keyFingerprint(string(key)) != obj.Spec.Fingerprint {
		return reconcile.Plan{}, ErrKeyManaged.New()
	}
	if recipient, err := keyRecipient(string(key)); err != nil || recipient != obj.Spec.Recipient {
		return reconcile.Plan{}, ErrKeyManaged.New()
	}
	return reconcile.Plan{}, nil
}

func (r *keyReconciler) Apply(ctx context.Context, obj *store.Object[KeySpec, KeyStatus], plan reconcile.Plan, ex reconcile.Executor) (KeyStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock())
	if err != nil || obj.Deleted() {
		return st, err
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	dests, err := listAll(ctx, svc.Store, Destination.Name(), nil)
	if err != nil {
		return st, err
	}
	st.Destinations, st.Pending = nil, nil
	for _, res := range dests {
		d, err := Destination.Decode(res)
		if err != nil || d.Deleted() {
			continue
		}
		if d.Status.Key == obj.Spec.Fingerprint {
			st.Destinations = append(st.Destinations, d.ID)
			continue
		}
		st.Pending = append(st.Pending, d.ID)
		if svc.Modules != nil {
			svc.Modules.Enqueue(d.ID, "the backup key changed")
		}
	}
	return st, nil
}

// archiveReconciler makes an archive once, as a job of its own, and
// deletes its file with it.
type archiveReconciler struct{ m *Module }

func (r *archiveReconciler) Plan(ctx context.Context, obj *store.Object[ArchiveSpec, ArchiveStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{
			agent.RemovePath.Titled("Delete the archive", agent.RemovePathInput{Path: archiveFile(obj.ID)}),
			agent.RemovePath.Titled("Delete what was left of making it", agent.RemovePathInput{Path: archiveDir(obj.ID), Recursive: true}),
		}}, nil
	}
	if obj.Status.State != "" {
		return reconcile.Plan{}, nil
	}
	return reconcile.Plan{Effects: []system.Effect{{Type: system.EffectFile, Action: "write", Target: archiveFile(obj.ID), Detail: "the account's archive"}}}, nil
}

// Apply starts the archive's one job the first time, as restores do, and
// shows where the archive is from what the job recorded.
func (r *archiveReconciler) Apply(ctx context.Context, obj *store.Object[ArchiveSpec, ArchiveStatus], plan reconcile.Plan, ex reconcile.Executor) (ArchiveStatus, error) {
	st := obj.Status
	if obj.Deleted() {
		err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock())
		if err == nil {
			err = r.m.records().DeleteFacts(ctx, obj.ID)
		}
		return st, err
	}
	svc := r.m.services()
	if svc == nil || svc.Jobs == nil {
		return st, i18n.ErrUnavailable.New("what", "Backups")
	}
	rec := r.m.records()
	f, err := currentFacts(ctx, rec, obj.ID, archiveFactsOf(st))
	if err != nil {
		return st, err
	}
	switch {
	case f.State == "" && f.Job == "":
		job, err := svc.Jobs.Enqueue(ctx, jobArchive, archiveArgs{Archive: obj.ID}, jobs.Options{
			Title: "Make an archive of the account", Actor: actorOf(ctx), Scope: obj.Scope, Resource: obj.ID,
		})
		if err != nil {
			return st, err
		}
		if err := updateFacts(ctx, rec, obj.ID, func(f *archiveFacts) {
			if f.Job == "" {
				f.State, f.Job = StatePending, job.ID
			}
		}); err != nil {
			return st, err
		}
	case !ended(f.State):
		over, gone, err := jobOver(ctx, svc.Jobs, f.Job)
		if err != nil {
			return st, err
		}
		if over != nil {
			// The panel may have stopped before the queue could say it.
			r.m.archiveEnded(ctx, over)
		}
		if over != nil || gone {
			msg := "The archive's job ended before it started making it."
			if f.State == StateRunning {
				msg = "The archive's job ended without saying how it went."
			}
			if err := updateFacts(ctx, rec, obj.ID, func(f *archiveFacts) {
				if !ended(f.State) {
					f.State, f.Error = StateFailed, msg
				}
			}); err != nil {
				return st, err
			}
		}
	}
	if f, _, err = factsOf[archiveFacts](ctx, rec, obj.ID); err != nil {
		return st, err
	}
	f.apply(&st)
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock())
}

// replicationReconciler keeps a replication's status; copies run as jobs.
// Deleting a replication deletes the snapshots here the next copy would
// have been sent from, and its copies on the standby.
type replicationReconciler struct{ m *Module }

func (r *replicationReconciler) Plan(ctx context.Context, obj *store.Object[ReplicationSpec, ReplicationStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		f, _, err := factsOf[replicationFacts](ctx, r.m.records(), obj.ID)
		if err != nil {
			return reconcile.Plan{}, err
		}
		subvolumes := f.Subvolumes
		if len(subvolumes) == 0 {
			subvolumes = obj.Status.Subvolumes
		}
		var plan reconcile.Plan
		for _, s := range subvolumes {
			switch {
			case s.Copy == "":
			case s.Server == "":
				plan.Steps = append(plan.Steps, agent.DeleteSubvolume.Titled("Delete the snapshot of "+s.Source+" the next copy would have been sent from", agent.SubvolumeInput{Path: s.Copy}))
			default:
				// Those on other servers go there, once the steps ran.
				plan.Effects = append(plan.Effects, system.Effect{Type: system.EffectStorage, Action: "delete", Target: s.Copy,
					Detail: "the snapshot of " + s.Source + " the next copy would have been sent from", Destructive: true, Server: string(s.Server)})
			}
		}
		for _, dir := range f.allDirs() {
			plan.Effects = append(plan.Effects, system.Effect{Type: system.EffectStorage, Action: "delete", Target: string(obj.Spec.To) + ":" + dir,
				Detail: "the copies the standby keeps", Destructive: true})
		}
		return plan, nil
	}
	svc := r.m.services()
	if svc == nil {
		return reconcile.Plan{}, nil
	}
	servers, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return reconcile.Plan{}, ErrNoServers.New()
	}
	if _, err := standby(ctx, servers, req.Read, obj.Spec.To); err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{}, nil
}

func (r *replicationReconciler) Apply(ctx context.Context, obj *store.Object[ReplicationSpec, ReplicationStatus], plan reconcile.Plan, ex reconcile.Executor) (ReplicationStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock())
	if err != nil {
		return st, err
	}
	if obj.Deleted() {
		svc := r.m.services()
		if svc == nil {
			return st, i18n.ErrUnavailable.New("what", "Backups")
		}
		var dirs []string
		for _, step := range plan.Steps {
			if in, ok := step.Input.(agent.SubvolumeInput); ok && !slices.Contains(dirs, path.Dir(in.Path)) {
				dirs = append(dirs, path.Dir(in.Path))
			}
		}
		removeEmpty(ctx, svc.Agent, dirs, obj.ID)
		// The snapshots on other servers of the cluster go there.
		f, _, err := factsOf[replicationFacts](ctx, r.m.records(), obj.ID)
		if err != nil {
			return st, err
		}
		subvolumes := f.Subvolumes
		if len(subvolumes) == 0 {
			subvolumes = obj.Status.Subvolumes
		}
		var away []agent.Snapshot
		for _, s := range subvolumes {
			if s.Copy != "" && s.Server != "" {
				away = append(away, agent.Snapshot{Source: s.Source, Path: s.Copy, Server: string(s.Server)})
			}
		}
		if err := r.m.dropMounts(ctx, svc, away, obj.ID); err != nil {
			return st, err
		}
		// The standby's copies go last: until they have, deleting is
		// tried again, and the facts still say where they are.
		if err := r.m.dropReplicas(ctx, svc, obj); err != nil {
			return st, err
		}
		return st, r.m.records().DeleteFacts(ctx, obj.ID)
	}
	f, err := currentFacts(ctx, r.m.records(), obj.ID, replicationFactsOf(st))
	if err != nil {
		return st, err
	}
	f.apply(&st)
	st.Next = nextEvery(string(obj.ID), obj.Spec.Every, due(f.Last, f.Tried), r.m.clock())
	return st, nil
}

// PlanAction implements reconcile.ActionPlanner.
func (r *replicationReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Replication.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{{Type: system.EffectStorage, Action: "send", Target: string(obj.Spec.To), Detail: obj.Spec.Name}}}}, nil
}

// ApplyAction implements reconcile.ActionApplier.
func (r *replicationReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Replication.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil {
		return nil, i18n.ErrUnavailable.New("what", "Backups")
	}
	job, err := r.m.enqueueReplicate(ctx, svc, obj, actorOf(ctx))
	if err != nil {
		return nil, err
	}
	return RunOutput{Job: job.ID}, nil
}
