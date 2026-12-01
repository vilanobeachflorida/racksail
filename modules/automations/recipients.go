package automations

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Whom a workflow may tell. A notification says what the workflow's author
// chose and links to the run, so it reaches only those who may see the
// workflow: people who may read it, and the addresses of such people. The
// server's own workflows may also use its notification channels, which
// are the server's, and any address, as its admins could send from the
// panel anyway. Recipients are checked when a workflow is saved and again
// before each message, as people's grants change.

// mayTell says why a workflow may not send to a recipient, or nil.
func mayTell(ctx context.Context, svc *modules.Services, rd store.Reader, wf store.Meta, r Recipient) error {
	read := auth.KindPermission(Workflow.Name(), "read")
	switch {
	case r.Channel != "":
		if wf.Scope.Level != store.ScopeServer {
			return errors.New("notification channels are the server's; a workflow of an account or a reseller tells people")
		}
		res, err := rd.Get(ctx, r.Channel)
		if err != nil || res.Deleted() || res.Kind != notify.ChannelKind.Name() {
			return fmt.Errorf("there's no notification channel %s", r.Channel)
		}
		return nil
	case r.Person != "":
		return personMay(ctx, svc, r.Person, read, wf, "may not see this workflow, so isn't told of its runs")
	case r.Email != "":
		return addressMay(ctx, svc, r.Email, wf)
	}
	return errors.New("give one of channel, person or email")
}

// personMay says why a user may not use perm on a workflow, going by their
// grants as they are now, or nil; refused says what they may not do.
func personMay(ctx context.Context, svc *modules.Services, user store.ID, perm auth.Permission, wf store.Meta, refused string) error {
	if svc.Identity == nil || svc.Authorizer == nil {
		return errors.New("the panel can't say who may see the workflow")
	}
	u, err := svc.Identity.User(ctx, user)
	if err != nil || u.Disabled {
		return fmt.Errorf("there's no user %s who can be told", user)
	}
	if authorizeUser(ctx, svc, u, perm, wf) != nil {
		return fmt.Errorf("%s %s", userName(u), refused)
	}
	return nil
}

// addressMay says why a workflow may not email an address, or nil: the
// server's workflows email anyone, an account's only its own people who
// may see the workflow, and a reseller's tells people rather than
// addresses.
func addressMay(ctx context.Context, svc *modules.Services, addr string, wf store.Meta) error {
	switch wf.Scope.Level {
	case store.ScopeServer:
		return nil
	case store.ScopeAccount:
	default:
		return errors.New("a reseller's workflow tells people, by their notification settings, rather than addresses")
	}
	if svc.Identity == nil || svc.Authorizer == nil {
		return errors.New("the panel can't say whose address it is")
	}
	members, err := svc.Identity.Members(ctx, wf.Scope.ID)
	if err != nil {
		return err
	}
	read := auth.KindPermission(Workflow.Name(), "read")
	for _, u := range members {
		if !u.Disabled && strings.EqualFold(strings.TrimSpace(u.Email), strings.TrimSpace(addr)) && authorizeUser(ctx, svc, u, read, wf) == nil {
			return nil
		}
	}
	return fmt.Errorf("%s isn't the address of someone who may see the workflow; an account's workflows email only its own people", addr)
}

func authorizeUser(ctx context.Context, svc *modules.Services, u auth.DirectoryUser, perm auth.Permission, wf store.Meta) error {
	actor := &auth.Actor{Type: auth.ActorUser, ID: u.ID, Name: u.Username, User: u.ID, Grants: u.Grants}
	return svc.Authorizer.Authorize(ctx, actor, perm, auth.Target{Scope: wf.Scope, Object: wf.ID})
}

func userName(u auth.DirectoryUser) string {
	if u.Username != "" {
		return u.Username
	}
	return string(u.ID)
}

// checkOwner checks the person a workflow names as responsible for its
// runs, whom the audit log names beside it, as they are named: the person
// saving it, or someone they may manage, holding no grant they couldn't
// give, who may see the workflow. Someone named before stays responsible
// through changes that keep them, such as pausing the workflow.
func checkOwner(ctx context.Context, svc *modules.Services, actor *auth.Actor, obj *store.Object[WorkflowSpec, WorkflowStatus]) error {
	owner := obj.Spec.Identity.Owner
	if owner == "" || owner == actor.Person() {
		return nil
	}
	if stored, err := Workflow.Get(ctx, svc.Store, obj.ID); err == nil && !stored.Deleted() && stored.Spec.Identity.Owner == owner {
		return nil
	}
	if err := mayName(ctx, svc, actor, owner, obj.Meta); err != nil {
		return i18n.Invalid(i18n.Field("identity.owner", i18n.ErrBadValue, "reason", err.Error()))
	}
	return nil
}

// mayName says why actor may not name a user as responsible for a
// workflow's runs, or nil. Someone the actor may not manage is described
// by the ID they gave alone, so naming people doesn't tell who they are.
func mayName(ctx context.Context, svc *modules.Services, actor *auth.Actor, user store.ID, wf store.Meta) error {
	gc, ok := svc.Authorizer.(auth.GrantChecker)
	if svc.Identity == nil || !ok {
		return errors.New("the panel can't say who that is, so name yourself")
	}
	refused := fmt.Errorf("%s isn't you or someone you may manage, so you can't make them responsible", user)
	u, err := svc.Identity.User(ctx, user)
	if err != nil || u.Disabled {
		return refused
	}
	for _, g := range u.Grants {
		if gc.CanGrant(ctx, actor, g) != nil {
			return refused
		}
	}
	if authorizeUser(ctx, svc, u, auth.KindPermission(Workflow.Name(), "read"), wf) != nil {
		return fmt.Errorf("%s may not see this workflow, so can't be responsible for its runs", userName(u))
	}
	return nil
}

// checkRecipients checks everyone a workflow tells, as it is saved: its
// notifications' recipients, the approvers it asks, who may decide, and
// who hears of failures. A change checks only those it adds to before,
// the version saved before, if any: those it keeps were checked as they
// were named, and each message is checked again as it is sent, so a
// change such as pausing the workflow isn't held up by someone whose
// access changed since.
func checkRecipients(ctx context.Context, svc *modules.Services, rd store.Reader, wf store.Meta, spec WorkflowSpec, before *WorkflowSpec) error {
	var fields []i18n.FieldError
	bad := func(path string, err error) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", err.Error()))
	}
	told, asked := namedRecipients(before)
	approve := auth.KindPermission(Workflow.Name(), "approve")
	for i, st := range spec.Steps {
		p := "steps[" + strconv.Itoa(i) + "]"
		if st.Notify != nil {
			for j, r := range st.Notify.To {
				if told[r] {
					continue
				}
				if err := mayTell(ctx, svc, rd, wf, r); err != nil {
					bad(p+".notify.to["+strconv.Itoa(j)+"]", err)
				}
			}
		}
		if st.Approval != nil {
			for j, u := range st.Approval.Approvers {
				if asked[u] {
					continue
				}
				if err := personMay(ctx, svc, u, approve, wf, "may not approve this workflow's runs"); err != nil {
					bad(p+".approval.approvers["+strconv.Itoa(j)+"]", err)
				}
			}
		}
	}
	for i, r := range spec.OnFailure {
		if told[r] {
			continue
		}
		if err := mayTell(ctx, svc, rd, wf, r); err != nil {
			bad("onFailure["+strconv.Itoa(i)+"]", err)
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// namedRecipients is whom a workflow tells, by its notifications or of
// failures, which the same checks allow, and the approvers it asks.
func namedRecipients(spec *WorkflowSpec) (told map[Recipient]bool, asked map[store.ID]bool) {
	told, asked = map[Recipient]bool{}, map[store.ID]bool{}
	if spec == nil {
		return told, asked
	}
	for _, st := range spec.Steps {
		if st.Notify != nil {
			for _, r := range st.Notify.To {
				told[r] = true
			}
		}
		if st.Approval != nil {
			for _, u := range st.Approval.Approvers {
				asked[u] = true
			}
		}
	}
	for _, r := range spec.OnFailure {
		told[r] = true
	}
	return told, asked
}
