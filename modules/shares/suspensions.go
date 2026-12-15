package shares

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The hosting module holds an account back, suspended or terminated, by
// freezing its processes and putting a page in front of its sites. SMB and
// WebDAV reach the account's shares some other way, so the module turns
// the account's people away itself, as hosting.suspensions asks of what
// isn't reached through the edge: while the account is held, its shares
// are unavailable over SMB, the WebDAV server and the announcements to
// Macs leave them out, Samba ends the connections open to them, and its
// share users can't sign in. The module follows the hosting module's
// events to reconcile the account's shares and share users as soon as it
// is held back or let go, and looks every minute for any it missed.
// Without the hosting module no account is held back.

// suspensionEvents are the hosting module's events of an account held back
// or let go.
var suspensionEvents = []string{
	"hosting.customer.suspended", "hosting.customer.terminated",
	"hosting.customer.unsuspended", "hosting.customer.reinstated",
}

// suspensions is hosting.suspensions, or nil while nothing provides it.
func (m *Module) suspensions() capabilities.AccountSuspensions {
	svc := m.services()
	if svc == nil || svc.Capabilities == nil {
		return nil
	}
	s, err := capabilities.Suspensions.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	return s
}

// accountHeld reports whether the account a resource belongs to is held
// back; never for the server's own.
func (m *Module) accountHeld(ctx context.Context, rd store.Reader, scope store.Scope) (bool, error) {
	s := m.suspensions()
	if s == nil || scope.Level != store.ScopeAccount {
		return false, nil
	}
	_, held, err := s.Suspension(ctx, rd, scope.ID)
	return held, err
}

// heldBy reports whether a share user's plan turned them away because
// their account is held back, which their status says, rather than what
// the hosting module says once the plan has run: an account held back or
// let go meanwhile is for the next reconcile, which its event or the
// module's look every minute asks for. A plan read back from a change set
// has its inputs as JSON. ok is false for a user turned off anyway, whose
// plan doesn't tell.
func heldBy(plan reconcile.Plan, u UserSpec) (held, ok bool) {
	if u.Disabled {
		return false, false
	}
	for _, s := range plan.Steps {
		if s.Op != EnsureSambaUser.Name() {
			continue
		}
		var in SambaUserInput
		if !stepInput(s, &in) {
			return false, false
		}
		return in.Disabled, true
	}
	return false, false
}

// stepInput reads a step's input into v, also from a plan read back from a
// change set, which has its inputs as JSON.
func stepInput(s agent.Step, v any) bool {
	raw, err := json.Marshal(s.Input)
	return err == nil && json.Unmarshal(raw, v) == nil
}

// recheckSignIns has the share users reconciled again whom a share's plan
// let in, but who may no longer sign in. The plan makes the Samba accounts
// and WebDAV sign-ins of share users who have none, as the plan saw them:
// one made before an account was held back, or before a user was turned
// off, can run after the user's own reconcile took theirs away, and the
// user's status already says what that reconcile did, so nothing else
// would look at them again.
func (m *Module) recheckSignIns(ctx context.Context, plan reconcile.Plan) {
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return
	}
	webdav, samba := map[string]bool{}, map[string]bool{}
	for _, s := range plan.Steps {
		switch s.Op {
		case EnsureWebDAVUsers.Name():
			var in WebDAVUsersInput
			if stepInput(s, &in) {
				for _, u := range in.Users {
					webdav[u.User] = webdav[u.User] || !u.Disabled
				}
			}
		case EnsureSambaUsers.Name():
			var in SambaUsersInput
			if stepInput(s, &in) {
				for _, u := range in.Users {
					samba[u.User] = samba[u.User] || !u.Disabled
				}
			}
		}
	}
	if len(webdav) == 0 && len(samba) == 0 {
		return
	}
	w, err := loadWorld(ctx, svc.Store, nil, m.suspensions())
	if err != nil {
		if svc.Log != nil {
			svc.Log.Warn("checking the share users a plan let in", "error", err)
		}
		return
	}
	for id, u := range w.Users {
		if (webdav[u.Name] || samba[unixUser(u.Name)]) && !w.signsIn(id) {
			svc.Modules.Enqueue(id, "a share's plan let the user in after they were turned away")
		}
	}
}

// followSuspensions reconciles an account's shares and share users when
// the hosting module holds the account back or lets it go, until ctx ends.
func (m *Module) followSuspensions(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	sub := svc.Events.Subscribe(events.Filter{Types: suspensionEvents}, 64)
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-sub.C:
			if !ok {
				return
			}
			if e.Scope.Level != store.ScopeAccount {
				continue
			}
			if err := m.reconcileAccount(ctx, svc, e.Scope.ID, e.Type); err != nil && ctx.Err() == nil && svc.Log != nil {
				svc.Log.Warn("following an account's suspension", "account", e.Scope.ID, "error", err)
			}
		}
	}
}

// reconcileAccount has an account's shares and share users reconciled.
func (m *Module) reconcileAccount(ctx context.Context, svc *modules.Services, acct store.ID, why string) error {
	if svc.Modules == nil || svc.Store == nil {
		return nil
	}
	scope := store.AccountScope(acct)
	if err := each(ctx, svc.Store, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		if o.Scope == scope {
			svc.Modules.Enqueue(o.ID, why)
		}
		return nil
	}); err != nil {
		return err
	}
	return each(ctx, svc.Store, User, func(o *store.Object[UserSpec, UserStatus]) error {
		if o.Scope == scope {
			svc.Modules.Enqueue(o.ID, why)
		}
		return nil
	})
}

// checkHeld has the shares and share users reconciled whose status says
// other than the hosting module of their account, as after an event the
// module missed while it wasn't running.
func (m *Module) checkHeld(ctx context.Context, svc *modules.Services) error {
	if svc.Modules == nil || m.suspensions() == nil && !anySuspended(ctx, svc.Store) {
		return nil
	}
	known := map[store.ID]bool{}
	held := func(scope store.Scope) (bool, error) {
		if scope.Level != store.ScopeAccount {
			return false, nil
		}
		if h, ok := known[scope.ID]; ok {
			return h, nil
		}
		h, err := m.accountHeld(ctx, svc.Store, scope)
		known[scope.ID] = h
		return h, err
	}
	const why = "its account's suspension changed"
	if err := each(ctx, svc.Store, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		h, err := held(o.Scope)
		if err == nil && h != o.Status.Suspended {
			svc.Modules.Enqueue(o.ID, why)
		}
		return err
	}); err != nil {
		return err
	}
	return each(ctx, svc.Store, User, func(o *store.Object[UserSpec, UserStatus]) error {
		h, err := held(o.Scope)
		if err == nil && h != o.Status.Suspended {
			svc.Modules.Enqueue(o.ID, why)
		}
		return err
	})
}

// anySuspended reports whether a share or a share user is still marked
// as an account's held back, which must be let go once the hosting module
// is off.
func anySuspended(ctx context.Context, rd store.Reader) bool {
	found := false
	_ = each(ctx, rd, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		found = found || o.Status.Suspended
		return nil
	})
	_ = each(ctx, rd, User, func(o *store.Object[UserSpec, UserStatus]) error {
		found = found || o.Status.Suspended
		return nil
	})
	return found
}
