package shares

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Upstream software, by its id in the manifest.
const (
	upstreamSamba  = "samba"
	upstreamNFS    = "nfs-kernel-server"
	upstreamApache = "apache2"
)

// capture keeps what the steps of a reconcile answered, so Apply can tell
// what the read-only ones found.
type capture struct {
	reconcile.Executor
	results []agent.StepResult
}

func (c *capture) Run(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error) {
	res, err := c.Executor.Run(ctx, steps)
	c.results = res
	return res, err
}

// output decodes what the last step of an operation answered.
func output[T any](results []agent.StepResult, op string, out *T) bool {
	for i := len(results) - 1; i >= 0; i-- {
		if results[i].Step.Op == op && len(results[i].Output) > 0 {
			return json.Unmarshal(results[i].Output, out) == nil
		}
	}
	return false
}

// password resolves a share user's password from its reference.
func password(ctx context.Context, sec secrets.Reader, ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	if sec == nil {
		return "", fmt.Errorf("the password can't be read here")
	}
	value, err := sec.Get(ctx, secrets.Ref(ref))
	if err != nil {
		return "", err
	}
	return string(value), nil
}

// sambaConfig renders smb.conf for the world with what system.samba.global
// and system.samba.share hooks patch into it, and the preview's effects
// labelled with each hook whose patch it carries.
func (m *Module) sambaConfig(ctx context.Context, w world) ([]byte, []system.Effect, error) {
	conf := w.samba()
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return renderSamba(conf), nil, nil
	}
	var effects []system.Effect
	res, err := svc.Hooks.PatchConfig(ctx, "samba", "global", map[string]any{"settings": map[string]any{}})
	if err != nil {
		return nil, nil, err
	}
	if conf.Global.Extra, err = checkSambaPatch(sambaGlobalPatches, res.Config); err != nil {
		return nil, nil, err
	}
	effects = append(effects, res.Effects(sambaConfFile)...)
	for i := range conf.Shares {
		res, err := svc.Hooks.PatchConfig(ctx, "samba", "share", map[string]any{"share": conf.Shares[i].Name, "settings": map[string]any{}})
		if err != nil {
			return nil, nil, err
		}
		if conf.Shares[i].Extra, err = checkSambaPatch(sambaSharePatches, res.Config); err != nil {
			return nil, nil, err
		}
		effects = append(effects, res.Effects(sambaConfFile)...)
	}
	return renderSamba(conf), effects, nil
}

// serviceSteps keep Samba, the NFS server and the WebDAV server as the
// world needs them: installed the first time a share is reached over
// them, configured for every share, and stopped once none is.
func (m *Module) serviceSteps(ctx context.Context, req reconcile.Request, w world) ([]agent.Step, []system.Effect, []reconcile.HealthCheck, error) {
	var steps []agent.Step
	var effects []system.Effect
	var checks []reconcile.HealthCheck
	man := m.Manifest()
	if w.uses(smb) {
		install, err := modules.InstallSteps(ctx, req.Read, man, upstreamSamba, modules.Install{})
		if err != nil {
			return nil, nil, nil, err
		}
		conf, patched, err := m.sambaConfig(ctx, w)
		if err != nil {
			return nil, nil, nil, err
		}
		effects = append(effects, patched...)
		accounts, err := sambaAccounts(ctx, req.Secrets, w)
		if err != nil {
			return nil, nil, nil, err
		}
		attempts, minutes := w.Settings.lockout()
		steps = append(steps, install...)
		steps = append(steps,
			StopServices.Titled("Keep NetBIOS off", UnitsInput{Units: []string{nmbdUnit}}),
			sharesGroupStep(),
			EnsureSambaUsers.Titled("Make the share users' Samba accounts", SambaUsersInput{Users: accounts}),
			ApplySamba.Titled("Write Samba's configuration", SambaConfigInput{Config: conf}),
			ApplySambaLockout.Titled("Lock out share users who give too many wrong passwords", SambaLockoutInput{Attempts: attempts, Minutes: minutes}),
			agent.EnableUnits.Step(agent.UnitsInput{Names: []string{smbdUnit}}),
			agent.StartUnit.Titled("Start Samba", agent.UnitInput{Name: smbdUnit}),
		)
		checks = append(checks, reconcile.HealthCheck{Name: "Samba runs", Type: reconcile.CheckUnit, Target: smbdUnit})
	} else {
		steps = append(steps, StopServices.Titled("Stop Samba, which no share uses", UnitsInput{Units: []string{smbdUnit, nmbdUnit}}))
	}
	announce, announceChecks, err := m.announceSteps(ctx, req, w)
	if err != nil {
		return nil, nil, nil, err
	}
	steps = append(steps, announce...)
	checks = append(checks, announceChecks...)
	if w.uses(nfs) {
		install, err := modules.InstallSteps(ctx, req.Read, man, upstreamNFS, modules.Install{})
		if err != nil {
			return nil, nil, nil, err
		}
		steps = append(steps, ConfigureNFS.Titled("Keep the NFS server to version 4", agent.Empty{}))
		steps = append(steps, install...)
		steps = append(steps,
			sharesGroupStep(),
			agent.EnableUnits.Step(agent.UnitsInput{Names: []string{nfsUnit}}),
			agent.StartUnit.Titled("Start the NFS server", agent.UnitInput{Name: nfsUnit}),
		)
		checks = append(checks, reconcile.HealthCheck{Name: "The NFS server runs", Type: reconcile.CheckUnit, Target: nfsUnit})
	} else {
		steps = append(steps, StopServices.Titled("Stop the NFS server, which no share uses", UnitsInput{Units: []string{nfsUnit}}))
	}
	if w.uses(webdav) {
		install, err := modules.InstallSteps(ctx, req.Read, man, upstreamApache, modules.Install{})
		if err != nil {
			return nil, nil, nil, err
		}
		units, err := webdavUnitFiles(req.Facts.Racksail())
		if err != nil {
			return nil, nil, nil, err
		}
		signIns, err := webdavSignIns(ctx, req.Secrets, w)
		if err != nil {
			return nil, nil, nil, err
		}
		steps = append(steps, install...)
		steps = append(steps,
			StopServices.Titled("Keep the Apache Debian starts stopped", UnitsInput{Units: []string{apacheUnit, apacheCleanUnit}}),
			sharesGroupStep(),
			agent.EnsureUser.Titled("Make the WebDAV server's user", agent.EnsureUserInput{
				Name: webdavUser, System: true, Locked: true, Home: "/nonexistent", Groups: []string{sharesGroup},
				Comment: "Racksail WebDAV",
			}),
			ApplyWebDAV.Titled("Write the WebDAV server's configuration", WebDAVConfigInput{Config: renderWebDAV(w.webdav())}),
			EnsureWebDAVUsers.Titled("Make the share users' WebDAV sign-ins", WebDAVUsersInput{Users: signIns}),
			ApplyWebDAVGroups.Titled("Write the WebDAV server's groups", WebDAVGroupsInput{Groups: w.webdavGroups()}),
		)
		for _, name := range webdavUnits {
			steps = append(steps, agent.EnsureUnit.Step(agent.EnsureUnitInput{Name: name, Content: units[name]}))
		}
		socket := webdavUnits[0]
		steps = append(steps,
			agent.EnableUnits.Step(agent.UnitsInput{Names: []string{socket}}),
			agent.StartUnit.Titled("Listen for WebDAV clients", agent.UnitInput{Name: socket}),
		)
		checks = append(checks, reconcile.HealthCheck{Name: "WebDAV listens", Type: reconcile.CheckUnit, Target: socket})
	} else {
		for _, name := range webdavUnits {
			steps = append(steps, agent.RemoveUnit.Step(agent.UnitInput{Name: name}))
		}
		steps = append(steps,
			RemoveWebDAV.Titled("Remove the WebDAV server's configuration", RemoveWebDAVInput{}),
			agent.DeleteUser.Step(agent.DeleteUserInput{Name: webdavUser}),
		)
	}
	return steps, effects, checks, nil
}

// announceSteps keep the server announced to the computers around it
// while a share is reached over SMB: to Macs by Avahi, with the shares
// Time Machine backs up to, and to Windows by wsdd, each unless the
// settings turn it off. What announces nothing is stopped, but an Avahi
// the module didn't install, that announces something else, or that
// another module uses keeps running without the shares' service.
func (m *Module) announceSteps(ctx context.Context, req reconcile.Request, w world) ([]agent.Step, []reconcile.HealthCheck, error) {
	var steps []agent.Step
	var checks []reconcile.HealthCheck
	man := m.Manifest()
	if w.uses(smb) && w.Settings.announceMacs() {
		install, err := modules.InstallSteps(ctx, req.Read, man, upstreamAvahi, modules.Install{})
		if err != nil {
			return nil, nil, err
		}
		steps = append(steps, ClaimAvahi.Titled("Note whether Racksail installs Avahi", agent.Empty{}))
		steps = append(steps, install...)
		steps = append(steps,
			ApplyBonjour.Titled("Announce the shares to Macs", BonjourInput{TimeMachine: w.bonjourShares()}),
			agent.EnableUnits.Step(agent.UnitsInput{Names: []string{avahiUnit}}),
			agent.StartUnit.Titled("Start Avahi", agent.UnitInput{Name: avahiUnit}),
		)
		checks = append(checks, reconcile.HealthCheck{Name: "Avahi runs", Type: reconcile.CheckUnit, Target: avahiUnit})
	} else {
		steps = append(steps, RemoveBonjour.Titled("Stop announcing the shares to Macs", agent.Empty{}))
		used, err := m.usedElsewhere(ctx, req.Read, avahiUnit)
		if err != nil {
			return nil, nil, err
		}
		if !used {
			steps = append(steps, ReleaseAvahi.Titled("Stop Avahi, which announces nothing now", agent.Empty{}))
		}
	}
	if w.uses(smb) && w.Settings.announceWindows() {
		install, err := modules.InstallSteps(ctx, req.Read, man, upstreamWSDD, modules.Install{})
		if err != nil {
			return nil, nil, err
		}
		steps = append(steps, install...)
		steps = append(steps,
			StopServices.Titled("Keep the wsdd Debian starts stopped", UnitsInput{Units: []string{debianWSDDUnit}}),
			agent.EnsureUser.Titled("Make wsdd's user", agent.EnsureUserInput{
				Name: wsddUser, System: true, Locked: true, Home: "/nonexistent", Comment: "Racksail WS-Discovery",
			}),
			ApplyWSDD.Titled("Announce the server to Windows", WSDDInput{Workgroup: w.Settings.Workgroup}),
			agent.EnableUnits.Step(agent.UnitsInput{Names: []string{wsddUnit}}),
			agent.StartUnit.Titled("Start wsdd", agent.UnitInput{Name: wsddUnit}),
		)
		checks = append(checks, reconcile.HealthCheck{Name: "wsdd runs", Type: reconcile.CheckUnit, Target: wsddUnit})
	} else {
		steps = append(steps,
			agent.RemoveUnit.Titled("Stop announcing the server to Windows", agent.UnitInput{Name: wsddUnit}),
			agent.DeleteUser.Step(agent.DeleteUserInput{Name: wsddUser}),
		)
	}
	return steps, checks, nil
}

// sambaAccounts are every share user's Samba account, for the users who
// have none yet when Samba is first installed, turned off for those who
// may not sign in.
func sambaAccounts(ctx context.Context, sec secrets.Reader, w world) ([]SambaUserInput, error) {
	var out []SambaUserInput
	for id, u := range w.Users {
		pw, err := password(ctx, sec, u.Password)
		if err != nil || checkPassword(pw) != nil {
			// The user's own plan reports what is wrong with its password.
			continue
		}
		out = append(out, SambaUserInput{User: unixUser(u.Name), Password: pw, Disabled: !w.signsIn(id)})
	}
	slices.SortFunc(out, func(a, b SambaUserInput) int { return strings.Compare(a.User, b.User) })
	return out, nil
}

// webdavSignIns are every share user's WebDAV sign-in, for the users who
// have none yet when Apache is first installed.
func webdavSignIns(ctx context.Context, sec secrets.Reader, w world) ([]WebDAVUserInput, error) {
	var out []WebDAVUserInput
	for id, u := range w.Users {
		pw, err := password(ctx, sec, u.Password)
		if err != nil || checkPassword(pw) != nil {
			continue
		}
		out = append(out, WebDAVUserInput{User: u.Name, Password: pw, Disabled: !w.signsIn(id)})
	}
	slices.SortFunc(out, func(a, b WebDAVUserInput) int { return strings.Compare(a.User, b.User) })
	return out, nil
}

// checkPassword holds a share user's password to what both servers take:
// at least 8 characters, at most the 72 bytes bcrypt reads for the WebDAV
// server, and one line without control characters, which Samba's
// password programs read up to the line's end.
func checkPassword(pw string) error {
	if utf8.RuneCountInString(pw) < 8 || len(pw) > 72 || !utf8.ValidString(pw) ||
		strings.ContainsFunc(pw, unicode.IsControl) {
		return i18n.Invalid(i18n.Field("spec.password", ErrBadPassword))
	}
	return nil
}

type shareReconciler struct{ m *Module }

// Concurrency keeps the shares' plans, which each write smb.conf and the
// WebDAV server's configuration for every share, from running at once.
func (r *shareReconciler) Concurrency() int { return 1 }

func (r *shareReconciler) Plan(ctx context.Context, obj *store.Object[ShareSpec, ShareStatus], req reconcile.Request) (reconcile.Plan, error) {
	storage, err := r.m.storage()
	if err != nil {
		return reconcile.Plan{}, err
	}
	w, err := loadWorld(ctx, req.Read, storage, r.m.suspensions())
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps, effects, checks, err := r.m.serviceSteps(ctx, req, w)
	if err != nil {
		return reconcile.Plan{}, err
	}
	ref := ShareRef{Share: string(obj.ID)}
	if obj.Deleted() {
		var own []agent.Step
		if obj.Status.Path != "" {
			own = append(own, RemoveSnapshots.Titled("Remove the share's snapshots", SharePathInput{Path: obj.Status.Path}))
		}
		own = append(own, RemoveExport.Step(ref))
		// The share's snapshots go before the storage module removes its
		// volume, which the same change set does.
		return reconcile.Plan{Steps: append(own, steps...), Effects: effects}, nil
	}
	self, _ := w.share(obj.ID)
	if self.Spec.Protocols.NFS && self.Path != "" && len(self.Spec.NFS.Clients) > 0 {
		e := self.export()
		steps = append(steps, ApplyExport.Titled("Export the share over NFS", ExportInput{
			Share: e.ID, Path: e.Path, ReadOnly: e.ReadOnly, Clients: e.Clients,
		}))
	} else {
		steps = append(steps, RemoveExport.Step(ref))
	}
	if self.Path != "" {
		steps = append(steps, InspectShare.Step(InspectInput{Path: self.Path, Dataset: self.Dataset}))
	}
	return reconcile.Plan{Steps: steps, Effects: effects, Checks: checks}, nil
}

func (r *shareReconciler) Apply(ctx context.Context, obj *store.Object[ShareSpec, ShareStatus], plan reconcile.Plan, ex reconcile.Executor) (ShareStatus, error) {
	st := obj.Status
	c := &capture{Executor: ex}
	now := time.Now()
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, c, &st.Status, now)
	// Share users turned away while the plan ran may have their sign-ins
	// back; their own reconcile takes them away again.
	r.m.recheckSignIns(ctx, plan)
	if err != nil || obj.Deleted() {
		return st, err
	}
	r.m.describeShare(ctx, obj, &st)
	var export ExportResult
	st.NFSGroupID = 0
	if output(c.results, ApplyExport.Name(), &export) {
		st.NFSGroupID = export.GroupID
	}
	var info ShareInfo
	if output(c.results, InspectShare.Name(), &info) {
		st.Snapshots = snapshotInfos(info.Snapshots)
		st.RecycleFiles, st.RecycleBytes = info.RecycleFiles, info.RecycleBytes
		st.SMB, st.NFS = "", ""
		if obj.Spec.Protocols.SMB {
			st.SMB = `\\` + info.Hostname + `\` + obj.Spec.Name
		}
		if obj.Spec.Protocols.NFS && st.Path != "" {
			st.NFS = info.Hostname + ":" + st.Path
		}
		if !info.Exists {
			waiting(&st.Status, obj.Generation, now)
		}
	} else {
		waiting(&st.Status, obj.Generation, now)
	}
	return st, nil
}

// waiting marks a share whose volume the storage module hasn't made yet:
// its settings are in place, and it is served once the volume is there.
func waiting(st *store.Status, generation int64, now time.Time) {
	msg := "The share waits for its volume, which the storage module makes."
	st.Phase, st.Message, st.Code, st.Params = store.PhasePending, msg, "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "VolumeMissing", Message: msg, ObservedGeneration: generation}, now)
}

// snapshotInfos lists snapshots newest first, with when each was taken.
func snapshotInfos(names []string) []SnapshotInfo {
	out := make([]SnapshotInfo, 0, len(names))
	for _, n := range names {
		if t, ok := snapshotTime(n); ok {
			out = append(out, SnapshotInfo{Name: n, Taken: t})
		}
	}
	slices.SortFunc(out, func(a, b SnapshotInfo) int { return b.Taken.Compare(a.Taken) })
	return out
}

// describeShare fills in where a share's data is, what it takes and where
// WebDAV clients reach it, from what the storage module and the edge say.
func (m *Module) describeShare(ctx context.Context, obj *store.Object[ShareSpec, ShareStatus], st *ShareStatus) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	if storage, err := m.storage(); err == nil && storage != nil {
		if v, has, err := shareVolume(ctx, svc.Store, storage, obj.ID); err == nil && has {
			st.Volume, st.Pool, st.Path, st.UsedBytes = v.ID, v.Pool, v.Path, v.UsedBytes
			st.SnapshotsBy, st.Dataset = v.Snapshots, v.Dataset
		}
	}
	st.WebDAV = ""
	if obj.Spec.Protocols.WebDAV {
		if base := m.webdavBase(ctx, svc.Store); base != "" {
			st.WebDAV = shareAddresses(obj.Spec, "", "", base).WebDAV
		}
	}
	if held, err := m.accountHeld(ctx, svc.Store, obj.Scope); err == nil {
		st.Suspended = held
	}
}

// webdavBase is where the edge serves WebDAV, empty while it doesn't.
func (m *Module) webdavBase(ctx context.Context, rd store.Reader) string {
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Capabilities == nil {
		return ""
	}
	owner, ok := svc.Modules.Resource(moduleID)
	if !ok {
		return ""
	}
	edge, err := capabilities.Edge.Get(svc.Capabilities)
	if err != nil {
		return ""
	}
	pubs, err := edge.Publications(ctx, rd, owner)
	if err != nil {
		return ""
	}
	for _, p := range pubs {
		if p.Name == webdavPublication && p.Host != "" {
			return "https://" + p.Host + "/"
		}
	}
	return ""
}

// PlanAction implements reconcile.ActionPlanner.
func (r *shareReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Share.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	storage, err := r.m.storage()
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	path := obj.Status.Path
	if storage != nil {
		if p, err := volumePath(ctx, req.Read, storage, obj.ID); err == nil && p != "" {
			path = p
		}
	}
	if path == "" {
		return reconcile.ActionPlan{}, ErrNoVolume.New("share", obj.Spec.Name)
	}
	switch req.Action {
	case actionSnapshot:
		steps, _, err := snapshotSteps(ctx, req.Read, storage, obj, time.Now())
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps}}, nil
	case actionEmptyRecycle:
		var in EmptyRecycleInput
		if len(req.Input) > 0 {
			if err := json.Unmarshal(req.Input, &in); err != nil {
				return reconcile.ActionPlan{}, err
			}
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
			PurgeRecycleBin.Titled("Empty the recycle bin of "+obj.Spec.Name, PurgeRecycleInput{Dir: path, OlderThanDays: in.OlderThanDays}),
		}}}, nil
	case actionDeleteSnapshots:
		var in DeleteSnapshotsInput
		if len(req.Input) > 0 {
			if err := json.Unmarshal(req.Input, &in); err != nil {
				return reconcile.ActionPlan{}, err
			}
		}
		steps, err := deleteSnapshotSteps(ctx, req.Read, storage, obj, in.Names)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps}}, nil
	}
	return reconcile.ActionPlan{}, fmt.Errorf("shares have no action %q", req.Action)
}

// ApplyAction implements reconcile.ActionApplier: a snapshot's output is
// the newest snapshot, which the share's reconcile after the action found.
func (r *shareReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != actionSnapshot {
		return nil, nil
	}
	obj, err := Share.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	if len(obj.Status.Snapshots) == 0 {
		return nil, nil
	}
	return SnapshotOutput{Name: obj.Status.Snapshots[0].Name}, nil
}

// MergeStatus implements reconcile.StatusMerger. A share's reconcile owns
// most of its status, but the housekeeping records when it last took a
// scheduled snapshot, emptied the recycle bin and measured the share, why
// the snapshot failed and that the share takes most of its quota, which
// can be while the share is reconciled: what it recorded stays. The
// reconcile may have looked at the share before a snapshot or a clean the
// housekeeping recorded then, so the share is reconciled again, to say
// what it holds now.
func (r *shareReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	if stored.Deleted() {
		return applied, false, nil
	}
	var st ShareStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := Share.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	kept := cur.Status
	again := !st.SnapshotTriedAt.Equal(kept.SnapshotTriedAt) || !st.RecycleCleanedAt.Equal(kept.RecycleCleanedAt)
	st.SnapshotError, st.SnapshotTriedAt, st.RecycleCleanedAt = kept.SnapshotError, kept.SnapshotTriedAt, kept.RecycleCleanedAt
	st.MeasuredAt, st.QuotaWarned = kept.MeasuredAt, kept.QuotaWarned
	out, err := json.Marshal(st)
	return out, again, err
}

// mergingShares is the shares' reconciler as the runner sees it, with its
// actions and its limit, whose status is merged into the one stored (see
// MergeStatus).
type mergingShares struct {
	reconcile.Reconciler
	r *shareReconciler
}

func (w mergingShares) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return w.r.PlanAction(ctx, req)
}

func (w mergingShares) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	return w.r.ApplyAction(ctx, req)
}

func (w mergingShares) Concurrency() int { return w.r.Concurrency() }

func (w mergingShares) MergeStatus(ctx context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	return w.r.MergeStatus(ctx, stored, applied)
}

type userReconciler struct{ m *Module }

// Concurrency keeps the share users' plans, which each write the username
// map and the WebDAV server's sign-ins, from running at once.
func (r *userReconciler) Concurrency() int { return 1 }

func (r *userReconciler) Plan(ctx context.Context, obj *store.Object[UserSpec, UserStatus], req reconcile.Request) (reconcile.Plan, error) {
	w, err := loadWorld(ctx, req.Read, nil, r.m.suspensions())
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Deleted() {
		return reconcile.Plan{Steps: append(userDeleteSteps(obj.Spec), signInSteps(w)...)}, nil
	}
	pw, err := password(ctx, req.Secrets, obj.Spec.Password)
	if err != nil {
		return reconcile.Plan{}, fmt.Errorf("the password of %s: %w", obj.Spec.Name, err)
	}
	// A new password is checked before anything is made, so one Samba or
	// the WebDAV server can't take is refused in the preview.
	if obj.Spec.Password != obj.Status.PasswordApplied {
		if err := checkPassword(pw); err != nil {
			return reconcile.Plan{}, err
		}
	}
	steps := userSteps(obj.Spec, userAccount{
		Groups: w.Groups, Password: pw, SetPassword: obj.Status.PasswordApplied != obj.Spec.Password, Held: w.HeldUsers[obj.ID],
	})
	steps = append(steps, signInSteps(w)...)
	steps = append(steps, agent.LookupUser.Step(agent.NameInput{Name: unixUser(obj.Spec.Name)}))
	return reconcile.Plan{Steps: steps}, nil
}

func (r *userReconciler) Apply(ctx context.Context, obj *store.Object[UserSpec, UserStatus], plan reconcile.Plan, ex reconcile.Executor) (UserStatus, error) {
	st := obj.Status
	c := &capture{Executor: ex}
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, c, &st.Status, time.Now())
	if err != nil {
		return st, err
	}
	// The groups the user joined, left or went with count their members
	// again.
	r.m.recountGroups(ctx)
	if obj.Deleted() {
		return st, nil
	}
	st.UnixUser, st.PasswordApplied = unixUser(obj.Spec.Name), obj.Spec.Password
	var found agent.UserLookup
	if output(c.results, agent.LookupUser.Name(), &found) && found.Exists {
		st.UID = found.User.UID
	}
	// The server says whether a lockout keeps the user out of WebDAV.
	var signIn WebDAVUserResult
	if output(c.results, EnsureWebDAVUser.Name(), &signIn) {
		st.LockedUntil = signIn.LockedUntil
	}
	if held, ok := heldBy(plan, obj.Spec); ok {
		st.Suspended = held
	} else if svc := r.m.services(); svc != nil && svc.Store != nil {
		if held, err := r.m.accountHeld(ctx, svc.Store, obj.Scope); err == nil {
			st.Suspended = held
		}
	}
	return st, nil
}

// PlanAction implements reconcile.ActionPlanner: unlocking lets a share
// user locked out after too many wrong passwords sign in again at once.
// The reconcile after it turns them off again where they are or their
// account is held back.
func (r *userReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := User.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if req.Action != actionUnlock {
		return reconcile.ActionPlan{}, fmt.Errorf("share users have no action %q", req.Action)
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: unlockSteps(obj.Spec)}}, nil
}

// recountGroups has the share groups whose count of members is out of date
// count them again, as after a user joined or left one, or went.
func (m *Module) recountGroups(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Modules == nil {
		return
	}
	members := map[store.ID]int{}
	if err := each(ctx, svc.Store, User, func(u *store.Object[UserSpec, UserStatus]) error {
		for _, g := range u.Spec.Groups {
			members[g]++
		}
		return nil
	}); err != nil {
		return
	}
	_ = each(ctx, svc.Store, Group, func(g *store.Object[GroupSpec, GroupStatus]) error {
		if g.Status.Members != members[g.ID] {
			svc.Modules.Enqueue(g.ID, "its members changed")
		}
		return nil
	})
}

type groupReconciler struct{ m *Module }

func (r *groupReconciler) Plan(ctx context.Context, obj *store.Object[GroupSpec, GroupStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{Steps: groupDeleteSteps(obj.Spec)}, nil
	}
	return reconcile.Plan{Steps: groupSteps(obj.Spec)}, nil
}

func (r *groupReconciler) Apply(ctx context.Context, obj *store.Object[GroupSpec, GroupStatus], plan reconcile.Plan, ex reconcile.Executor) (GroupStatus, error) {
	st := obj.Status
	c := &capture{Executor: ex}
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, c, &st.Status, time.Now())
	if err != nil || obj.Deleted() {
		return st, err
	}
	st.UnixGroup = unixGroup(obj.Spec.Name)
	var info GroupInfo
	if output(c.results, LookupGroup.Name(), &info) && info.Exists {
		st.GID = info.GID
	}
	if svc := r.m.services(); svc != nil && svc.Store != nil {
		members := 0
		_ = each(ctx, svc.Store, User, func(u *store.Object[UserSpec, UserStatus]) error {
			if slices.Contains(u.Spec.Groups, obj.ID) {
				members++
			}
			return nil
		})
		st.Members = members
	}
	return st, nil
}
