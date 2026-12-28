package migration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// reconciler keeps a migration's place on the server: the user copies run
// as, its staging directory, the software its copies need the first time
// they run, and the previews of the sites it imported. Its actions start
// the jobs that read, copy, import and switch.
type reconciler struct{ m *Module }

// userSteps make the user everything that reaches a source runs as.
func userSteps() []agent.Step {
	return []agent.Step{
		agent.EnsureUser.Titled("Add the user migrations reach other servers as", agent.EnsureUserInput{
			Name: remote.User, System: true, Home: "/nonexistent", Locked: true, Comment: "Racksail migrations",
		}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: remote.StagingRoot, Mode: 0o711, Parents: true}),
	}
}

// removeUserSteps take the user and the staging root away with the last
// migration.
func removeUserSteps() []agent.Step {
	return []agent.Step{
		agent.RemovePath.Titled("Delete the migrations' staging directory", agent.RemovePathInput{Path: remote.StagingRoot, Recursive: true}),
		agent.DeleteUser.Titled("Remove the user migrations reached other servers as", agent.DeleteUserInput{Name: remote.User}),
		agent.DeleteGroup.Step(agent.NameInput{Name: remote.User}),
	}
}

func (r *reconciler) install(ctx context.Context, rd store.Reader, upstream string) ([]agent.Step, error) {
	return modules.InstallSteps(ctx, rd, r.m.Manifest(), upstream, modules.Install{})
}

func (r *reconciler) Plan(ctx context.Context, obj *store.Object[MigrationSpec, MigrationStatus], req reconcile.Request) (reconcile.Plan, error) {
	staging := remote.StagingDir(obj.ID)
	if obj.Deleted() {
		steps := []agent.Step{agent.RemovePath.Titled("Delete the migration's copies", agent.RemovePathInput{Path: staging, Recursive: true})}
		others := 0
		if err := eachMigration(ctx, req.Read, func(o *store.Object[MigrationSpec, MigrationStatus]) {
			if o.ID != obj.ID && !o.Deleted() {
				others++
			}
		}); err != nil {
			return reconcile.Plan{}, err
		}
		if others == 0 {
			steps = append(steps, removeUserSteps()...)
		}
		return reconcile.Plan{Steps: steps}, nil
	}
	steps := userSteps()
	// A finished migration's copies are gone for good.
	if obj.Status.Stage != StageFinished {
		steps = append(steps, agent.EnsureDir.Titled("Make the migration's staging directory", agent.EnsureDirInput{
			Path: staging, Mode: 0o700, Owner: system.Owner{User: remote.User},
		}))
	}
	// Reading the source needs some of it from the first scan.
	for _, sw := range scanSoftware(obj.Spec) {
		more, err := r.install(ctx, req.Read, sw)
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(more, steps...)
	}
	return reconcile.Plan{Steps: steps}, nil
}

// scanSoftware is what reaching a source takes: sshpass to sign in with a
// password, and curl to fetch the archive it is read from, with openssl to
// read the key of a server whose certificate is pinned.
func scanSoftware(spec MigrationSpec) []string {
	var out []string
	if ssh := spec.Settings.SSH; ssh != nil && ssh.Password != "" && ssh.Key == "" {
		out = append(out, "sshpass")
	}
	b, ok := source.Lookup(spec.Source)
	if ok && b.ReachOf(spec.Settings) == source.ReachDownload {
		out = append(out, "curl")
		if d := spec.Settings.Download; d != nil && d.CertSHA256 != "" {
			out = append(out, "openssl")
		}
	}
	if ok {
		out = appendSourceSoftware(out, b, spec.Settings)
	}
	return out
}

// appendSourceSoftware adds what a source says it takes beyond its reach,
// such as copies over SSH of what its API makes, to out, among the copies'
// software only.
func appendSourceSoftware(out []string, b source.Source, s source.Settings) []string {
	if b.Software == nil {
		return out
	}
	for _, sw := range b.Software(s) {
		if slices.Contains(copySoftware, sw) && !slices.Contains(out, sw) {
			out = append(out, sw)
		}
	}
	return out
}

func (r *reconciler) Apply(ctx context.Context, obj *store.Object[MigrationSpec, MigrationStatus], plan reconcile.Plan, ex reconcile.Executor) (MigrationStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now()); err != nil {
		return st, err
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	if obj.Deleted() {
		if svc.Edge != nil {
			if err := svc.Edge.DeleteRoutes(ctx, obj.ID); err != nil {
				return st, err
			}
		}
		r.m.forgetSecrets(ctx, obj.ID)
		r.m.startWaiting(st.Imports)
		return st, nil
	}
	// Imports applied from their previews whose hook didn't run become
	// imports now, and the passwords people typed join those kept. Both
	// are tried again at the next reconcile, and until then the import
	// waits and the passwords are read where they were typed.
	if err := r.m.catchUpPending(ctx, obj); err != nil {
		r.m.log().Warn("recording the migration's applied imports", "migration", obj.ID, "err", err)
	}
	if err := r.m.mergeMailPasswords(ctx, obj); err != nil {
		r.m.log().Warn("keeping the migration's mailbox passwords", "migration", obj.ID, "err", err)
	}
	// Jobs write the status as they go, so the plan and the previews are
	// worked out from what they wrote since the reconcile started, and
	// what they write from here on stays when the status is stored (see
	// MergeStatus).
	fresh, err := Migration.Get(ctx, svc.Store, obj.ID)
	if err == nil {
		status := st.Status
		st = fresh.Status
		st.Status = status
	}
	cur := *obj
	cur.Status = st
	p, err := computePlan(ctx, svc.Store, svc.Capabilities, &cur)
	if err != nil {
		return st, err
	}
	st.Plan = p
	st.Previews, err = r.m.publishPreviews(ctx, &cur)
	if err != nil {
		st.Phase, st.Message = store.PhaseDegraded, "The previews of the imported sites couldn't be published: "+err.Error()
	}
	return st, nil
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has, the plan and the previews; jobs write the rest
// as they go, so what they wrote while the reconcile ran stays. When they
// wrote any of it, the plan and the previews came from what was there
// before, and the migration is reconciled again.
func (r *reconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got MigrationStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := Migration.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st := cur.Status
	before, err := jobFields(got)
	if err != nil {
		return nil, false, err
	}
	now, err := jobFields(st)
	if err != nil {
		return nil, false, err
	}
	st.Status, st.Plan, st.Previews = got.Status, got.Plan, got.Previews
	out, err := json.Marshal(st)
	return out, !bytes.Equal(before, now), err
}

// jobFields is what jobs write of a status: all of it but what a
// reconcile writes.
func jobFields(st MigrationStatus) ([]byte, error) {
	st.Status, st.Plan, st.Previews = store.Status{}, nil, nil
	return json.Marshal(st)
}

// merging is the migration's reconciler with its actions as the runner
// sees it, whose status is merged into the one stored (see MergeStatus).
type merging struct {
	reconcile.Reconciler
	r *reconciler
}

func (m merging) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return m.r.PlanAction(ctx, req)
}

func (m merging) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	return m.r.ApplyAction(ctx, req)
}

func (m merging) MergeStatus(ctx context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	return m.r.MergeStatus(ctx, stored, applied)
}

// PlanAction checks that the migration can take the action now, and plans
// the software the copies need the first time.
func (r *reconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Migration.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if job, busy := r.m.busy(ctx, obj); busy {
		return reconcile.ActionPlan{}, ErrBusy.New("job", string(job))
	}
	st := obj.Status
	stage := st.Stage
	if stage == "" {
		stage = StageNew
	}
	refuse := func(reason string) (reconcile.ActionPlan, error) {
		return reconcile.ActionPlan{}, ErrStage.New("action", req.Action, "reason", reason)
	}
	if stage == StageFinished {
		return refuse("it has finished")
	}
	imported := stage.atLeast(StageImported)
	var steps []agent.Step
	var effects []system.Effect
	switch req.Action {
	case ActionScan:
		if imported {
			return refuse("its accounts are imported; roll it back to scan again")
		}
	case ActionSync:
		switch {
		case st.Inventory == nil:
			return refuse("scan the source first")
		case st.Plan != nil && st.Plan.Blocked:
			return reconcile.ActionPlan{}, ErrBlocked.New("reason", firstBlocking(st.Plan))
		}
		// The copies' own work is a job's, which the preview can't see.
		for _, it := range choose(obj.Spec, st.Inventory).server {
			if it.Pool == nil {
				continue
			}
			if _, here := st.Mounts[it.Pool.Name]; !here {
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "mount", Target: "the old server's pool " + it.Pool.Name, Detail: "read-only"})
			}
		}
		for _, sw := range syncSoftware(obj.Spec, st) {
			more, err := r.install(ctx, req.Read, sw)
			if err != nil {
				return reconcile.ActionPlan{}, err
			}
			steps = append(steps, more...)
		}
	case ActionPrepareCutover, ActionCutover, ActionCatchUp:
		if !imported {
			return refuse("import its accounts first")
		}
		if stage == StageRolledBack {
			return refuse("it was rolled back")
		}
		if req.Action != ActionPrepareCutover {
			for _, sw := range syncSoftware(obj.Spec, st) {
				more, err := r.install(ctx, req.Read, sw)
				if err != nil {
					return reconcile.ActionPlan{}, err
				}
				steps = append(steps, more...)
			}
		}
	case ActionRollback:
		if !hasImports(st) && (st.Cutover == nil || len(st.Cutover.SourceZones) == 0) {
			return refuse("nothing was imported or changed")
		}
		for _, rec := range st.Imports {
			if rec.State != "rolled_back" {
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "remove", Target: "what the import of " + countWords(len(rec.Accounts), len(rec.ServerItems)) + " made", Destructive: true})
			}
		}
	case ActionFinish:
	default:
		return reconcile.ActionPlan{}, fmt.Errorf("a migration has no action %q", req.Action)
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps, Effects: effects}}, nil
}

// syncSoftware is what copies from a source need: rsync always, sshpass
// to sign in with a password, mbsync for mail from an IMAP server, with
// openssl to read the certificate the server shows, curl for what a
// source's HTTPS server serves, and whatever else the transfers the last
// scan found need (MigrationStatus.Software), since a source may answer
// with a download or an IMAP copy however it is reached.
func syncSoftware(spec MigrationSpec, st MigrationStatus) []string {
	out := []string{"rsync"}
	for _, sw := range st.Software {
		if slices.Contains(copySoftware, sw) {
			out = append(out, sw)
		}
	}
	if ssh := spec.Settings.SSH; ssh != nil && ssh.Password != "" && ssh.Key == "" {
		out = append(out, "sshpass")
	}
	if spec.Settings.Mail != nil && spec.Settings.Mail.Host != "" {
		out = append(out, "isync", "openssl")
	}
	b, ok := source.Lookup(spec.Source)
	if !ok {
		// An add-on's importer may name an IMAP server, a password of its
		// own or a download in its transfers.
		out = append(out, "sshpass", "isync", "openssl", "curl")
		slices.Sort(out)
		return slices.Compact(out)
	}
	switch b.ReachOf(spec.Settings) {
	case source.ReachDownload:
		out = append(out, "curl")
		if d := spec.Settings.Download; d != nil && d.CertSHA256 != "" {
			out = append(out, "openssl")
		}
	case source.ReachAPI:
		// What an API serves comes down through downloads.
		out = append(out, "curl")
		if a := spec.Settings.API; a != nil && a.CertSHA256 != "" {
			out = append(out, "openssl")
		}
	}
	out = appendSourceSoftware(out, b, spec.Settings)
	slices.Sort(out)
	return slices.Compact(out)
}

// copySoftware is the software of the module's manifest that copies use.
var copySoftware = []string{"rsync", "sshpass", "isync", "openssl", "curl"}

func hasImports(st MigrationStatus) bool {
	for _, rec := range st.Imports {
		if rec.State != "rolled_back" {
			return true
		}
	}
	return false
}

func firstBlocking(p *Plan) string {
	for _, w := range p.Warnings {
		if w.Severity == SeverityBlocking {
			return w.Message
		}
	}
	return "the plan has problems"
}

// ApplyAction starts the job that does the action's work.
func (r *reconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	actor, _ := auth.ActorFrom(ctx)
	job, err := r.m.startJob(ctx, req.Resource.ID, req.Action, req.Input, actor)
	if err != nil {
		return nil, err
	}
	return JobOutput{Job: job}, nil
}

// busy reports the job working on a migration, when one is.
func (m *Module) busy(ctx context.Context, obj *store.Object[MigrationSpec, MigrationStatus]) (store.ID, bool) {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return "", false
	}
	// A load that started while another job was at work isn't the
	// migration's job, and keeps it busy all the same.
	ids := []store.ID{obj.Status.Job}
	for _, rec := range obj.Status.Imports {
		if rec.State == "loading" {
			ids = append(ids, rec.Job)
		}
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if j, err := svc.Jobs.Get(ctx, id); err == nil && (j.State == jobs.StateQueued || j.State == jobs.StateRunning) {
			return id, true
		}
	}
	return "", false
}

// PlanTransition implements modules.TransitionPlanner: removing the
// module takes the migrations' user and staging directory with it.
func (m *Module) PlanTransition(_ context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	if !req.Remove {
		return reconcile.Plan{}, nil
	}
	return reconcile.Plan{Steps: removeUserSteps()}, nil
}

// setStatus changes a migration's status as a job sees it now.
func (m *Module) setStatus(ctx context.Context, id store.ID, change func(*MigrationStatus)) error {
	svc := m.services()
	return svc.Store.Write(context.WithoutCancel(ctx), store.WriteMeta{Actor: "system:migration"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		obj, err := Migration.Decode(r)
		if err != nil {
			return err
		}
		change(&obj.Status)
		data, err := json.Marshal(obj.Status)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, data)
	})
}
