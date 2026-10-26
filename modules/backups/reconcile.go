package backups

import (
	"context"
	"encoding/json"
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
	if obj.Status.Repository != "" && obj.Status.Key != "" && obj.Status.Key != key.Fingerprint && key.Previous != "" {
		old := repo
		old.Password = key.Previous
		steps = append(steps, ChangeKey.Titled("Move "+obj.Spec.Name+" to the new backup key", ChangeKeyInput{Repo: old, NewKey: key.Key}))
	}
	steps = append(steps, InitRepository.Titled("Make the repository of "+obj.Spec.Name, RepoInput{Repo: repo}))
	return reconcile.Plan{Steps: steps}, nil
}

func (r *destinationReconciler) Apply(ctx context.Context, obj *store.Object[DestinationSpec, DestinationStatus], plan reconcile.Plan, ex reconcile.Executor) (DestinationStatus, error) {
	st := obj.Status
	now := r.m.clock()
	if obj.Deleted() {
		err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, now)
		return st, err
	}
	results, err := ex.Run(ctx, plan.Steps)
	st.ObservedGeneration = obj.Generation
	st.Location = display(obj.Spec)
	if err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code = store.PhaseFailed, e.Message, e.Code
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, ObservedGeneration: obj.Generation}, now)
		return st, err
	}
	for _, res := range results {
		if res.Step.Op != InitRepository.Name() {
			continue
		}
		var out RepositoryResult
		if json.Unmarshal(res.Output, &out) == nil && out.ID != "" {
			st.Repository = out.ID
		}
	}
	if svc := r.m.services(); svc != nil {
		if key, err := currentKey(ctx, svc.Store, svc.Secrets); err == nil {
			moved := st.Key != key.Fingerprint
			st.Key = key.Fingerprint
			if moved && svc.Modules != nil {
				svc.Modules.Enqueue(key.ID, "a destination moved to the backup key")
			}
		}
	}
	st.Restic = ResticVersion
	st.Phase, st.Message, st.Code = store.PhaseReady, "", ""
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, now)
	return st, nil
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
	if err != nil || obj.Deleted() {
		return st, err
	}
	if svc := r.m.services(); svc != nil {
		s := r.m.settingsOf(ctx)
		st.Next = map[string]time.Time{}
		for _, f := range r.m.frequencies(ctx, svc, obj) {
			st.Next[f] = nextDue(f, string(obj.ID)+f, st.Ran[f], obj.CreatedAt, s)
		}
		if data, err := capabilities.Data.Get(svc.Capabilities); err == nil {
			if work, err := (resolver{rd: svc.Store, kinds: svc.Kinds, data: data}).resolve(ctx, obj.Spec.Target); err == nil {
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
	var steps []agent.Step
	var seen []string
	for _, s := range sets {
		for _, p := range s.Points {
			for _, mt := range p.Mounts {
				if !slices.Contains(seen, mt.Path) {
					seen = append(seen, mt.Path)
					steps = append(steps, agent.DeleteSubvolume.Titled("Delete the snapshot of "+mt.Source, agent.SubvolumeInput{Path: mt.Path}))
				}
			}
		}
	}
	return reconcile.Plan{Steps: steps}, nil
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
		return st, r.m.records().DeletePoints(ctx, ids)
	}
	st.Next = nextEvery(string(obj.ID), obj.Spec.Every, st.Last, r.m.clock())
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

func (r *archiveReconciler) Apply(ctx context.Context, obj *store.Object[ArchiveSpec, ArchiveStatus], plan reconcile.Plan, ex reconcile.Executor) (ArchiveStatus, error) {
	st := obj.Status
	if obj.Deleted() || st.State != "" {
		return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock())
	}
	svc := r.m.services()
	if svc == nil || svc.Jobs == nil {
		return st, i18n.ErrUnavailable.New("what", "Backups")
	}
	job, err := svc.Jobs.Enqueue(ctx, jobArchive, archiveArgs{Archive: obj.ID}, jobs.Options{
		Title: "Make an archive of the account", Actor: actorOf(ctx), Scope: obj.Scope, Resource: obj.ID,
	})
	if err != nil {
		return st, err
	}
	st.State, st.Job = StatePending, job.ID
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock())
}

// replicationReconciler keeps a replication's status; copies run as jobs.
type replicationReconciler struct{ m *Module }

func (r *replicationReconciler) Plan(ctx context.Context, obj *store.Object[ReplicationSpec, ReplicationStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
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
	if err == nil && !obj.Deleted() {
		st.Next = nextEvery(string(obj.ID), obj.Spec.Every, st.Last, r.m.clock())
	}
	return st, err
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
