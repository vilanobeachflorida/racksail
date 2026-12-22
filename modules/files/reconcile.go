package files

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// slugOf returns the slug of the account a resource belongs to.
func slugOf(ctx context.Context, rd store.Reader, scope store.Scope) (string, error) {
	if scope.Level != store.ScopeAccount {
		return "", fmt.Errorf("%s isn't an account's: %w", scope, system.ErrInvalid)
	}
	acct, err := account.Kind.Get(ctx, rd, scope.ID)
	if err != nil {
		return "", err
	}
	return acct.Spec.Slug, nil
}

// suspended reports whether the hosting module holds an account back.
// Without it, no account is.
func (m *Module) suspended(ctx context.Context, rd store.Reader, acct store.ID) bool {
	s, err := capabilities.Suspensions.Get(m.caps())
	if err != nil {
		return false
	}
	_, held, err := s.Suspension(ctx, rd, acct)
	return err == nil && held
}

// keyLines returns the public keys of a list.
func keyLines(keys []SSHKey) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.PublicKey)
	}
	return out
}

type sftpReconciler struct{ m *Module }

func (r *sftpReconciler) Plan(ctx context.Context, obj *store.Object[SFTPUserSpec, SFTPUserStatus], req reconcile.Request) (reconcile.Plan, error) {
	slug, err := slugOf(ctx, req.Read, obj.Scope)
	if obj.Deleted() && store.ErrNotFound.Is(err) {
		return reconcile.Plan{}, nil
	}
	if err != nil {
		return reconcile.Plan{}, err
	}
	login := loginOf(slug, obj.Spec.Name)
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{RemoveLogin.Titled("Remove the SFTP user "+login, RemoveLoginInput{Account: slug, Login: login})}}, nil
	}
	dir, err := cleanDir(obj.Spec.Directory)
	if err != nil {
		return reconcile.Plan{}, i18n.Invalid(i18n.Field("spec.directory", i18n.ErrBadValue, "reason", err.Error()))
	}
	in := LoginInput{
		Account: slug, Login: login, Kind: LoginSFTP, Directory: dir, ReadOnly: obj.Spec.ReadOnly,
		Keys:   keyLines(obj.Spec.SSHKeys),
		Locked: obj.Spec.Disabled || r.m.suspended(ctx, req.Read, obj.Scope.ID),
	}
	if obj.Spec.Password != "" && req.Secrets != nil {
		pw, err := req.Secrets.Get(ctx, secrets.Ref(obj.Spec.Password))
		if err != nil {
			return reconcile.Plan{}, fmt.Errorf("the password of %s: %w", login, err)
		}
		in.Password = string(pw)
	}
	if in.Tunables, err = r.m.tunables(ctx, in); err != nil {
		return reconcile.Plan{}, err
	}
	var steps []agent.Step
	if dir != "" {
		steps = append(steps, MakeDir.Titled("Make the folder "+dir, MakeDirInput{PathInput: PathInput{accountInput: accountInput{Account: slug}, Path: dir}, Parents: true}))
	}
	steps = append(steps, EnsureLogin.Titled("Set up the SFTP user "+login, in))
	return reconcile.Plan{Steps: steps, Checks: []reconcile.HealthCheck{{Name: "ssh", Type: reconcile.CheckUnit, Target: sshUnit}}}, nil
}

func (r *sftpReconciler) Apply(ctx context.Context, obj *store.Object[SFTPUserSpec, SFTPUserStatus], plan reconcile.Plan, ex reconcile.Executor) (SFTPUserStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err != nil || obj.Deleted() {
		return st, err
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	slug, serr := slugOf(ctx, svc.Store, obj.Scope)
	if serr != nil {
		return st, nil
	}
	dir, _ := cleanDir(obj.Spec.Directory)
	st.Login, st.Folder, st.Shown = loginOf(slug, obj.Spec.Name), system.AccountDir(slug), system.SFTPMountName(slug, dir)
	if dir != "" {
		st.Folder = system.AccountDir(slug) + "/" + dir
	}
	held := obj.Spec.Disabled || r.m.suspended(ctx, svc.Store, obj.Scope.ID)
	switch {
	case held || (obj.Spec.Password == "" && len(obj.Spec.SSHKeys) == 0):
		st.SignIn = "none"
	case obj.Spec.Password != "" && len(obj.Spec.SSHKeys) > 0:
		st.SignIn = "both"
	case obj.Spec.Password != "":
		st.SignIn = "password"
	default:
		st.SignIn = "keys"
	}
	return st, nil
}

// PlanAction implements reconcile.ActionPlanner: disconnect ends the user's
// open sessions.
func (r *sftpReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := SFTPUser.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	slug, err := slugOf(ctx, req.Read, obj.Scope)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	login := loginOf(slug, obj.Spec.Name)
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
		EndSessions.Titled("End the sessions of "+login, EndSessionsInput{Account: slug, Logins: []string{login}}),
	}}}, nil
}

type shellReconciler struct{ m *Module }

func (r *shellReconciler) Plan(ctx context.Context, obj *store.Object[ShellSpec, ShellStatus], req reconcile.Request) (reconcile.Plan, error) {
	slug, err := slugOf(ctx, req.Read, obj.Scope)
	if obj.Deleted() && store.ErrNotFound.Is(err) {
		return reconcile.Plan{}, nil
	}
	if err != nil {
		return reconcile.Plan{}, err
	}
	login := loginOf(slug, shellLoginName)
	socketUnit, serviceUnit := shellSocketUnit(slug), shellServiceUnit(slug)
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{
			RemoveLogin.Titled("Remove the shell login "+login, RemoveLoginInput{Account: slug, Login: login}),
			agent.DisableUnits.Titled("Stop the shell host of "+slug, agent.UnitsInput{Names: []string{socketUnit}, IfPresent: true, Now: true}),
			agent.RemoveUnit.Step(agent.UnitInput{Name: socketUnit}),
			agent.RemoveUnit.Step(agent.UnitInput{Name: serviceUnit}),
			agent.RemovePath.Step(agent.RemovePathInput{Path: system.ShellConfigDir(slug), Recursive: true}),
		}}, nil
	}
	binary := req.Facts.Racksail()
	if !slices.Contains(system.RacksailBinaries, binary) {
		return reconcile.Plan{}, fmt.Errorf("shells send mail with the racksail executable, not %q: %w", binary, system.ErrInvalid)
	}
	socket, service, err := renderShellUnits(slug, binary)
	if err != nil {
		return reconcile.Plan{}, err
	}
	owner := system.Owner{Group: slug}
	steps := []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: system.ShellConfigDir(slug), Mode: 0o750, Owner: owner, Parents: true}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: system.ShellBinDir(slug), Mode: 0o750, Owner: owner}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: system.ShellPHPDir(slug), Mode: 0o750, Owner: owner}),
		agent.WriteFile.Titled("Write the sendmail of "+slug+"'s shells", agent.WriteFileInput{Path: shellSendmail(slug), Content: renderShellSendmail(binary), Mode: 0o750, Owner: owner}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: shellPHPINI(slug), Content: renderShellPHPINI(binary), Mode: 0o640, Owner: owner}),
		agent.EnsureUnit.Titled("Write the shell host of "+slug, agent.EnsureUnitInput{Name: serviceUnit, Content: service}),
		agent.EnsureUnit.Titled("Write the shell host's socket", agent.EnsureUnitInput{Name: socketUnit, Content: socket}),
		agent.EnableUnits.Titled("Listen for the shell of "+slug, agent.UnitsInput{Names: []string{socketUnit}, Now: true}),
	}
	if obj.Spec.SSH {
		keys, _ := r.m.shellKeys(ctx, req.Read, obj)
		in := LoginInput{Account: slug, Login: login, Kind: LoginShell, Keys: keys, Locked: r.m.suspended(ctx, req.Read, obj.Scope.ID)}
		if in.Tunables, err = r.m.tunables(ctx, in); err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps, EnsureLogin.Titled("Set up the shell login "+login, in))
	} else {
		steps = append(steps, RemoveLogin.Titled("Remove the shell login "+login, RemoveLoginInput{Account: slug, Login: login}))
	}
	return reconcile.Plan{Steps: steps, Checks: []reconcile.HealthCheck{{Name: "shell", Type: reconcile.CheckUnit, Target: socketUnit}}}, nil
}

// shellKeys gathers the keys that sign in to an account's shell: those of
// the people listed who may, and the further keys. It returns the people
// left out.
func (m *Module) shellKeys(ctx context.Context, rd store.Reader, obj *store.Object[ShellSpec, ShellStatus]) ([]string, []store.ID) {
	keys := keyLines(obj.Spec.Keys)
	var left []store.ID
	svc := m.services()
	for _, id := range obj.Spec.People {
		u, err := identity.UserKind.Get(ctx, rd, id)
		if err != nil || u.Deleted() || u.Spec.Disabled || !m.maySignIn(ctx, svc, u, obj.Scope) {
			left = append(left, id)
			continue
		}
		for _, k := range u.Spec.SSHKeys {
			if _, err := keyFingerprint(k.PublicKey); err == nil && !slices.Contains(keys, k.PublicKey) {
				keys = append(keys, k.PublicKey)
			}
		}
	}
	return keys, left
}

// maySignIn reports whether a person's grants let them sign in to an
// account's shell with their keys.
func (m *Module) maySignIn(ctx context.Context, svc *modules.Services, u *store.Object[identity.UserSpec, identity.UserStatus], scope store.Scope) bool {
	if svc == nil || svc.Authorizer == nil {
		return false
	}
	actor := &auth.Actor{Type: auth.ActorUser, ID: u.ID, Name: u.Spec.Username, Grants: u.Spec.Grants}
	return svc.Authorizer.Authorize(ctx, actor, PermSignIn, auth.Target{Scope: scope}) == nil
}

func (r *shellReconciler) Apply(ctx context.Context, obj *store.Object[ShellSpec, ShellStatus], plan reconcile.Plan, ex reconcile.Executor) (ShellStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err != nil || obj.Deleted() {
		return st, err
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	st.Login, st.Keys, st.LeftOut = "", 0, nil
	if obj.Spec.SSH {
		if slug, err := slugOf(ctx, svc.Store, obj.Scope); err == nil {
			st.Login = loginOf(slug, shellLoginName)
		}
		keys, left := r.m.shellKeys(ctx, svc.Store, obj)
		st.Keys, st.LeftOut = len(keys), left
	}
	return st, nil
}

// PlanAction implements reconcile.ActionPlanner: disconnect ends the open
// SSH sessions of the account's shell.
func (r *shellReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Shell.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	slug, err := slugOf(ctx, req.Read, obj.Scope)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	login := loginOf(slug, shellLoginName)
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
		EndSessions.Titled("End the SSH sessions of "+login, EndSessionsInput{Account: slug, Logins: []string{login}}),
	}}}, nil
}
