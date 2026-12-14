package hosting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// hookOwner is who the module's hooks are, in previews and the audit log.
const hookOwner = "module:hosting"

// LabelImported marks a customer that came from an archive or a
// migration, whose customer gets no welcome email.
const LabelImported = "hosting.racksail.com/imported"

// LabelNoWelcome marks a customer whose customer gets no welcome
// email, as when the billing system that opened it sends its own.
const LabelNoWelcome = "hosting.racksail.com/no-welcome"

// Hooks implements modules.HookProvider.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	validate := func(point string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{Point: hooks.Point(point), Kind: hooks.Validate, Owner: hookOwner, Failure: hooks.Block, Deadline: 5 * time.Second, OnValidate: fn}
	}
	modify := func(point string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{Point: hooks.Point(point), Kind: hooks.Modify, Owner: hookOwner, Failure: hooks.Block, Deadline: 5 * time.Second, OnModify: fn}
	}
	regs := []hooks.Registration{
		validate("*.*.create.validate", m.checkCountLimits),
		validate("*.*.*.validate", m.checkSuspended),
		validate("hosting.plan.delete.validate", m.checkPlanUnused),
		validate("hosting.reseller.delete.validate", m.checkResellerRemovable),
		validate("core.account.create.validate", m.checkAccountAllocation),
		validate("core.account.create.validate", m.checkAccountLimits),
		validate("core.account.update.validate", m.checkAccountLimits),
		validate("hosting.reseller.create.validate", m.checkPanelHost),
		validate("hosting.reseller.update.validate", m.checkPanelHost),
		modify("hosting.customer.create.plan", m.customerPlanned),
		modify("hosting.customer.update.plan", m.customerPlanned),
		modify("hosting.customer.delete.plan", m.customerReleased),
		modify("hosting.plan.update.plan", m.planChanged),
		modify("hosting.reseller.create.plan", m.resellerPlanned),
		modify("hosting.reseller.update.plan", m.resellerPlanned),
		modify("hosting.reseller.delete.plan", m.resellerReleased),
		{Point: "hosting.customer.*.applied", Kind: hooks.Observe, Owner: hookOwner, OnObserve: m.customerApplied},
	}
	// A reseller's panel follows a change of its theme, where the panel
	// keeps themes.
	if svc != nil && svc.Kinds != nil {
		if _, ok := svc.Kinds.Get(themes.Kind.Name()); ok {
			regs = append(regs, themes.ChangedHooks(hookOwner, "Hosting", m.resellerThemesChanged)...)
		}
	}
	return regs
}

// checkCountLimits refuses creating a resource an account's plan has no
// room for, by the count meters that count resources of its kind.
func (m *Module) checkCountLimits(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op != changeset.OpCreate || ch.Scope.Level != store.ScopeAccount {
		return nil
	}
	meters := m.meters()
	counted := meters.kindMeters(ch.Kind)
	if len(counted) == 0 {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	sub, err := customerOf(ctx, rd, ch.Scope.ID)
	if err != nil || sub == nil {
		return err
	}
	plan, err := Plan.Get(ctx, rd, sub.Spec.Plan)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return nil
		}
		return err
	}
	limits := sub.Spec.Limits(plan.Spec)
	for _, meter := range counted {
		limit, ok := limits[meter]
		if !ok {
			continue
		}
		scope := ch.Scope
		existing, err := listAll(ctx, rd, store.Query{Kind: ch.Kind, Scope: &scope})
		if err != nil {
			return err
		}
		if count := int64(len(existing)); count >= limit {
			return ErrLimitReached.New("limit", limit, "what", meters.title(meter), "meter", meterKey(meter), "count", count)
		}
	}
	return nil
}

// checkSuspended keeps a suspended or terminated account's own people from
// changing anything in it; its reseller and the server's admins still can.
func (m *Module) checkSuspended(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Scope.Level != store.ScopeAccount || ch.Kind == Customer.Name() {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	sub, err := customerOf(ctx, rd, ch.Scope.ID)
	if err != nil || sub == nil {
		return err
	}
	state := sub.Spec.effectiveState()
	if state == StateActive || m.mayChangeAccount(ctx, c.Actor, ch.Scope.ID) {
		return nil
	}
	name := string(ch.Scope.ID)
	if acct, err := account.Kind.Get(ctx, rd, ch.Scope.ID); err == nil {
		name = acct.Spec.Name
	}
	return ErrAccountReadOnly.New("account", name, "state", string(state))
}

// mayChangeAccount reports whether an actor may change an account itself,
// as its reseller and the server's admins may and its own people can't.
func (m *Module) mayChangeAccount(ctx context.Context, actor *auth.Actor, acct store.ID) bool {
	svc := m.services()
	if actor == nil || svc == nil || svc.Authorizer == nil {
		return false
	}
	return svc.Authorizer.Authorize(ctx, actor, "core.account.update", auth.Target{Scope: store.AccountScope(acct)}) == nil
}

// isAdmin reports whether an actor holds a grant on the whole server.
func (m *Module) isAdmin(ctx context.Context, actor *auth.Actor) bool {
	svc := m.services()
	if actor == nil || svc == nil || svc.Authorizer == nil {
		return false
	}
	return svc.Authorizer.Authorize(ctx, actor, "hosting.reseller.create", auth.Target{Scope: store.ServerScope()}) == nil
}

// checkPlanUnused refuses deleting a plan accounts are on. Customers
// deleted earlier in the same change set don't count, so removing the
// module, which deletes the customers before the plans, may delete it.
func (m *Module) checkPlanUnused(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok || c.Change == nil {
		return nil
	}
	id := c.Change.ID
	subs, err := planCustomers(ctx, rd, id)
	if err != nil || len(subs) == 0 {
		return err
	}
	name := string(id)
	if plan, err := Plan.Get(ctx, rd, id); err == nil {
		name = plan.Spec.Name
	}
	return ErrPlanInUse.New("plan", name, "count", len(subs))
}

// checkResellerRemovable lets only the server's admins remove a reseller,
// and only once it has no accounts and nothing else belongs to it, as an
// account can't go while it holds resources: what is left would belong to
// nobody. Resources deleted earlier in the same change set don't count, so
// removing a reseller with everything it has, which deletes them first,
// may delete it.
func (m *Module) checkResellerRemovable(ctx context.Context, c *hooks.Context) error {
	if !m.isAdmin(ctx, c.Actor) {
		return ErrAdminOnly.New()
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok || c.Change == nil {
		return nil
	}
	id := c.Change.ID
	name := string(id)
	if r, err := Reseller.Get(ctx, rd, id); err == nil {
		name = r.Spec.Name
	}
	accounts, err := listAll(ctx, rd, store.Query{Kind: account.Kind.Name(), Index: map[string]string{"reseller": string(id)}})
	if err != nil {
		return err
	}
	if len(accounts) > 0 {
		return ErrResellerHasUsers.New("reseller", name, "count", len(accounts))
	}
	svc := m.services()
	if svc == nil || svc.Kinds == nil {
		return nil
	}
	left, err := resellerHoldings(ctx, rd, svc.Kinds, id)
	if err != nil || len(left) == 0 {
		return err
	}
	return ErrResellerNotEmpty.New("reseller", name, "count", len(left), "kinds", holdingsList(svc.Kinds, left))
}

// resellerHoldings lists what belongs to a reseller besides itself and its
// customers' accounts, by kind in the order a removal deletes them: the
// resources of every kind kept for resellers, its people last, newest
// first within a kind.
func resellerHoldings(ctx context.Context, rd store.Reader, kinds *store.KindRegistry, reseller store.ID) ([]*store.Resource, error) {
	scope := store.ResellerScope(reseller)
	var out, people []*store.Resource
	for _, k := range kinds.All() {
		info := k.Info()
		if info.Name == Reseller.Name() || !info.OwnedAt(store.ScopeReseller) {
			continue
		}
		list, err := listAll(ctx, rd, store.Query{Kind: info.Name, Scope: &scope})
		if err != nil {
			return nil, err
		}
		slices.Reverse(list)
		if info.Name == identity.KindUser {
			people = append(people, list...)
			continue
		}
		out = append(out, list...)
	}
	return append(out, people...), nil
}

// holdingsList names the kinds of a list of resources by their titles,
// with how many there are of each, in the order the list has them, such
// as "Theme: 1, Customer email: 1, Plan: 2": the titles are how the panel
// names its kinds, and the rest needs no words, so messages put the list
// beside a count they word themselves.
func holdingsList(kinds *store.KindRegistry, list []*store.Resource) string {
	var order []string
	counts := map[string]int{}
	for _, r := range list {
		if counts[r.Kind] == 0 {
			order = append(order, r.Kind)
		}
		counts[r.Kind]++
	}
	parts := make([]string, 0, len(order))
	for _, kind := range order {
		title := kind
		if k, ok := kinds.Get(kind); ok {
			title = k.Info().Title
		}
		parts = append(parts, title+": "+strconv.Itoa(counts[kind]))
	}
	return strings.Join(parts, ", ")
}

// resellerRemoval deletes a reseller with everything that belongs to it, in
// one change set: what it holds first, so undoing the change set puts the
// reseller back before the rest, then the reseller.
func resellerRemoval(ctx context.Context, rd store.Reader, kinds *store.KindRegistry, r *store.Object[ResellerSpec, ResellerStatus]) (changeset.Request, error) {
	held, err := resellerHoldings(ctx, rd, kinds, r.ID)
	if err != nil {
		return changeset.Request{}, err
	}
	changes := make([]changeset.Change, 0, len(held)+1)
	for _, res := range held {
		changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: res.Kind, ID: res.ID})
	}
	changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Reseller.Name(), ID: r.ID, Revision: r.Revision})
	return changeset.Request{Title: "Remove the reseller " + r.Spec.Name + " with everything it has", Changes: changes}, nil
}

// checkAccountAllocation keeps a reseller to the number of accounts its
// allocation gives it.
func (m *Module) checkAccountAllocation(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	rd, ok := store.ReaderFrom(ctx)
	if ch == nil || !ok {
		return nil
	}
	var spec account.AccountSpec
	if err := json.Unmarshal(ch.After, &spec); err != nil || spec.Reseller == "" {
		return nil
	}
	r, err := Reseller.Get(ctx, rd, spec.Reseller)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return nil
		}
		return err
	}
	limit := r.Spec.Allocation.Accounts
	if limit <= 0 {
		return nil
	}
	accounts, err := listAll(ctx, rd, store.Query{Kind: account.Kind.Name(), Index: map[string]string{"reseller": string(spec.Reseller)}})
	if err != nil {
		return err
	}
	total := 0
	for _, a := range accounts {
		if a.ID != ch.ID {
			total++
		}
	}
	if total+1 > limit {
		return ErrAllocation.New("reseller", r.Spec.Name, "what", "accounts", "limit", limit, "total", total+1)
	}
	return nil
}

// customerPlanned keeps what other parts of the panel hold for an
// account in line with its plan: the limits of the account's slice, and an
// address of its own when the plan gives one.
func (m *Module) customerPlanned(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var added []changeset.Change
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec CustomerSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		plan, err := Plan.Get(ctx, rd, spec.Plan)
		if err != nil {
			return err
		}
		limits, err := accountLimitsChange(ctx, rd, ch.Scope.ID, plan.Spec.Resources)
		if err != nil {
			return err
		}
		added = append(added, limits...)
		hadIP := false
		if len(ch.Before) > 0 {
			var before CustomerSpec
			if err := json.Unmarshal(ch.Before, &before); err == nil {
				if old, err := Plan.Get(ctx, rd, before.Plan); err == nil {
					hadIP = old.Spec.DedicatedIP
				}
			}
		}
		addrs, err := m.accountAddressChanges(ctx, rd, ch.Scope.ID, hadIP, plan.Spec.DedicatedIP)
		if err != nil {
			return err
		}
		if addrs, err = forAccount(ctx, rd, c.ChangeSet, added, ch.Scope.ID, addrs); err != nil {
			return err
		}
		added = append(added, addrs...)
	}
	return capabilities.Contribute(c.ChangeSet, added)
}

// customerReleased hands back the address a plan gave an account that
// stays without its customer.
func (m *Module) customerReleased(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var added []changeset.Change
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec CustomerSpec
		if err := json.Unmarshal(ch.Before, &spec); err != nil {
			return err
		}
		plan, err := Plan.Get(ctx, rd, spec.Plan)
		if err != nil || !plan.Spec.DedicatedIP {
			continue
		}
		changes, err := m.accountAddressChanges(ctx, rd, ch.Scope.ID, true, false)
		if err != nil {
			return err
		}
		if changes, err = forAccount(ctx, rd, c.ChangeSet, added, ch.Scope.ID, changes); err != nil {
			return err
		}
		added = append(added, changes...)
	}
	return capabilities.Contribute(c.ChangeSet, added)
}

// planChanged updates the accounts on a plan whose resources or dedicated
// address changed.
func (m *Module) planChanged(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var added []changeset.Change
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var before, after PlanSpec
		if err := json.Unmarshal(ch.Before, &before); err != nil {
			return err
		}
		if err := json.Unmarshal(ch.After, &after); err != nil {
			return err
		}
		if before.Resources == after.Resources && before.DedicatedIP == after.DedicatedIP {
			continue
		}
		subs, err := planCustomers(ctx, rd, ch.ID)
		if err != nil {
			return err
		}
		for _, sub := range subs {
			if before.Resources != after.Resources {
				changes, err := accountLimitsChange(ctx, rd, sub.Scope.ID, after.Resources)
				if err != nil {
					return err
				}
				added = append(added, changes...)
			}
			if before.DedicatedIP != after.DedicatedIP {
				changes, err := m.accountAddressChanges(ctx, rd, sub.Scope.ID, before.DedicatedIP, after.DedicatedIP)
				if err != nil {
					return err
				}
				if changes, err = forAccount(ctx, rd, c.ChangeSet, added, sub.Scope.ID, changes); err != nil {
					return err
				}
				added = append(added, changes...)
			}
		}
	}
	return capabilities.Contribute(c.ChangeSet, added)
}

// accountLimitsChange is the update that gives an account the limits of
// its plan's resources, or nothing when it has them already or is being
// removed.
func accountLimitsChange(ctx context.Context, rd store.Reader, acct store.ID, res PlanResources) ([]changeset.Change, error) {
	obj, err := account.Kind.Get(ctx, rd, acct)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return nil, nil
		}
		return nil, err
	}
	limits := res.AccountLimits()
	if obj.Deleted() || obj.Spec.Limits == limits {
		return nil, nil
	}
	spec := obj.Spec
	spec.Limits = limits
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return []changeset.Change{{Op: changeset.OpUpdate, Kind: account.Kind.Name(), ID: obj.ID, Scope: obj.Scope, Spec: raw}}, nil
}

// accountAddressChanges dedicates an IPv4 address to an account when its
// plan starts giving one, and hands it back when the plan stops, through
// the network module.
func (m *Module) accountAddressChanges(ctx context.Context, rd store.Reader, acct store.ID, had, has bool) ([]changeset.Change, error) {
	if had == has {
		if !has {
			return nil, nil
		}
	}
	svc := m.services()
	addrs, err := capabilities.Addresses.Get(svc.Capabilities)
	if err != nil {
		// Without the network module the plan's address waits; the
		// account's status says it has none.
		return nil, nil
	}
	owner := capabilities.Owner{ID: acct, Kind: account.Kind.Name(), Scope: store.AccountScope(acct)}
	if !has {
		return addrs.Release(ctx, rd, acct)
	}
	current, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{Role: capabilities.AddressDedicated, Family: 4})
	if err != nil {
		return nil, err
	}
	for _, a := range current {
		if a.Owner == acct {
			return nil, nil
		}
	}
	plan, err := addrs.Assign(ctx, rd, capabilities.AddressRequest{Owner: owner, Family: 4, Role: capabilities.AddressDedicated})
	if err != nil {
		return nil, err
	}
	return plan.Changes, nil
}

// forAccount returns the changes that dedicate an account's address or
// free it, after an update of the account when they need one. The network
// module makes those changes for the account (decision D8), and they stand
// for someone whose grants don't reach the server's addresses, as a
// reseller's don't, only when the change set changes the account with
// their own grants too. Hosting changes the account's limits when its plan
// gives others, but moving it to a plan with the same resources, a plan
// that starts or stops giving an address, and deleting its customer while
// it stays change nothing of the account itself. So unless the change set,
// or what hosting adds with these changes, changes the account already, or
// the person's grants reach the changes themselves, as the server's
// admins' do, an update that keeps the account as it is comes first.
func forAccount(ctx context.Context, rd store.Reader, cs *changeset.ChangeSet, added []changeset.Change, acct store.ID, changes []changeset.Change) ([]changeset.Change, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	for _, c := range cs.Changes {
		if c.ID == acct {
			return changes, nil
		}
	}
	for _, c := range added {
		if c.ID == acct {
			return changes, nil
		}
	}
	switch reach, err := grantsReach(ctx, rd, changes); {
	case err != nil:
		return nil, err
	case reach:
		return changes, nil
	}
	r, err := rd.Get(ctx, acct)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return changes, nil
		}
		return nil, err
	}
	if r.Kind != account.Kind.Name() || r.Deleted() {
		return changes, nil
	}
	touch := changeset.Change{Op: changeset.OpUpdate, Kind: r.Kind, ID: r.ID, Scope: r.Scope, Spec: r.Spec}
	return append([]changeset.Change{touch}, changes...), nil
}

// grantsReach reports whether the person the change pipeline plans for may
// make every one of changes with their own grants, as the pipeline asks
// for each change: on the resource where it is, or for a new one where it
// will be. Without a person or an authorizer to ask, it says they may not.
func grantsReach(ctx context.Context, rd store.Reader, changes []changeset.Change) (bool, error) {
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return false, nil
	}
	az, ok := auth.AuthorizerFrom(ctx)
	if !ok {
		return false, nil
	}
	for _, c := range changes {
		target := auth.Target{Scope: c.Scope}
		if c.Op != changeset.OpCreate {
			r, err := rd.Get(ctx, c.ID)
			switch {
			case store.ErrNotFound.Is(err):
				return false, nil
			case err != nil:
				return false, err
			}
			target = auth.Target{Scope: r.Scope, Object: r.ID}
		}
		if target.Scope.Level == "" {
			target.Scope = store.ServerScope()
		}
		if az.Authorize(ctx, actor, auth.KindPermission(c.Kind, string(c.Op)), target) != nil {
			return false, nil
		}
	}
	return true, nil
}

// resellerPlanned keeps a reseller's vanity name servers' address records
// and its dedicated addresses in line with its settings, through the DNS
// and network modules.
func (m *Module) resellerPlanned(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var added []changeset.Change
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec ResellerSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		obj := &store.Object[ResellerSpec, ResellerStatus]{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}, Spec: spec}
		addrs, err := m.resellerAddressChanges(ctx, rd, obj)
		if err != nil {
			return err
		}
		added = append(added, addrs...)
		records, err := m.nameserverRecords(ctx, rd, obj)
		if err != nil {
			return err
		}
		added = append(added, records...)
	}
	return capabilities.Contribute(c.ChangeSet, added)
}

// resellerReleased removes what a reseller had of the DNS and network
// modules.
func (m *Module) resellerReleased(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	svc := m.services()
	var added []changeset.Change
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if dns, err := capabilities.DNS.Get(svc.Capabilities); err == nil {
			changes, err := dns.Release(ctx, rd, ch.ID)
			if err != nil {
				return err
			}
			added = append(added, changes...)
		}
		if addrs, err := capabilities.Addresses.Get(svc.Capabilities); err == nil {
			changes, err := addrs.Release(ctx, rd, ch.ID)
			if err != nil {
				return err
			}
			added = append(added, changes...)
		}
	}
	return capabilities.Contribute(c.ChangeSet, added)
}

// nameserverRecords are the changes that give a reseller's name servers
// the addresses of the server's own, in the zones this server serves; the
// rest are made where those names' DNS is hosted, as glue at the
// registrar, which the reseller's status lists.
func (m *Module) nameserverRecords(ctx context.Context, rd store.Reader, r *store.Object[ResellerSpec, ResellerStatus]) ([]changeset.Change, error) {
	svc := m.services()
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return nil, nil
	}
	var records []capabilities.DNSRecord
	if len(r.Spec.Nameservers) > 0 {
		ips, err := nameserverAddresses(ctx, svc.Capabilities, rd, r)
		if err != nil && !capabilities.ErrUnavailable.Is(err) && !capabilities.ErrNotProvided.Is(err) {
			return nil, err
		}
		for _, ns := range r.Spec.Nameservers {
			for _, ip := range ips {
				typ := capabilities.DNSA
				if ip.Is6() {
					typ = capabilities.DNSAAAA
				}
				records = append(records, capabilities.DNSRecord{Name: ns, Type: typ, Value: ip.String()})
			}
		}
	}
	plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{Owner: capabilities.Owner{ID: r.ID, Kind: Reseller.Name(), Scope: r.Scope}, Records: records})
	if err != nil {
		return nil, err
	}
	return plan.Changes, nil
}

// resellerAddressChanges dedicates the addresses a reseller's settings list
// to it, handing back those it no longer lists.
func (m *Module) resellerAddressChanges(ctx context.Context, rd store.Reader, r *store.Object[ResellerSpec, ResellerStatus]) ([]changeset.Change, error) {
	svc := m.services()
	addrs, err := capabilities.Addresses.Get(svc.Capabilities)
	if err != nil {
		return nil, nil
	}
	dedicated, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{Role: capabilities.AddressDedicated})
	if err != nil {
		return nil, err
	}
	var current []string
	for _, a := range dedicated {
		if a.Owner == r.ID {
			current = append(current, a.IP.String())
		}
	}
	slices.Sort(current)
	wanted := slices.Sorted(slices.Values(r.Spec.Addresses))
	if slices.Equal(current, wanted) {
		return nil, nil
	}
	var out []changeset.Change
	assign := wanted
	if slices.ContainsFunc(current, func(a string) bool { return !slices.Contains(wanted, a) }) {
		// Addresses are handed back all at once, so those it keeps are
		// dedicated again with the rest.
		changes, err := addrs.Release(ctx, rd, r.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, changes...)
	} else {
		assign = nil
		for _, a := range wanted {
			if !slices.Contains(current, a) {
				assign = append(assign, a)
			}
		}
	}
	owner := capabilities.Owner{ID: r.ID, Kind: Reseller.Name(), Scope: r.Scope}
	for _, a := range assign {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			return nil, err
		}
		plan, err := addrs.Assign(ctx, rd, capabilities.AddressRequest{Owner: owner, Address: ip, Role: capabilities.AddressDedicated})
		if err != nil {
			return nil, err
		}
		out = append(out, plan.Changes...)
	}
	return out, nil
}

// customerApplied tells customers and billing systems what changed:
// welcome emails for new accounts, and emails and notices when an account
// is suspended, terminated, slowed down or let go.
func (m *Module) customerApplied(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil {
		return
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		for _, t := range transitions(ch) {
			sub, err := Customer.Get(ctx, svc.Store, ch.ID)
			// Observers run in the background once the change set is
			// applied, so the customer may be gone by now: removed by this
			// change, or by one applied since, as when an account is taken
			// off its plan right after it was put on one. Its billing
			// systems are told all the same, about the customer as the
			// change left it, so none hears an account was taken off its
			// plan without having heard it was put on one.
			gone := err != nil && (ch.Op == changeset.OpDelete || store.ErrNotFound.Is(err))
			if gone {
				sub, err = changedCustomer(ch)
			}
			if err != nil {
				if !store.ErrNotFound.Is(err) {
					m.log().Warn("reading a customer", "customer", ch.ID, "error", err)
				}
				continue
			}
			id := fmt.Sprintf("%s/%s/%s", c.ChangeSet.ID, ch.ID, t.event)
			// One that is gone gets no email, being no longer a customer.
			if t.email != "" && !gone && !(t.email == TemplateWelcome && (m.settings(ctx).NoWelcome || ch.Labels[LabelImported] != "" || ch.Labels[LabelNoWelcome] != "")) {
				vars, err := m.transitionVars(ctx, sub, t.email)
				if err == nil {
					_, err = m.sendEmail(ctx, svc.Store, sub, t.email, vars, t.severity, id)
				}
				if err != nil {
					m.log().Warn("emailing a customer", "customer", ch.ID, "email", t.email, "error", err)
				}
			}
			n := hooks.BillingNotice{ID: id, Event: t.event, Time: time.Now().UTC()}
			if at := c.ChangeSet.AppliedAt; at != nil {
				n.Time = *at
			}
			if sus := sub.Spec.Suspension; sus != nil {
				n.Reason = string(sus.Reason)
			}
			if err := m.tellBilling(ctx, sub, n); err != nil {
				m.log().Warn("keeping a billing notice to send again", "customer", ch.ID, "event", t.event, "error", err)
			}
		}
	}
}

// changedCustomer is a customer as a change left it, or, for a change that
// deleted it, as it was before.
func changedCustomer(ch changeset.ResourceChange) (*store.Object[CustomerSpec, CustomerStatus], error) {
	sub := &store.Object[CustomerSpec, CustomerStatus]{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}}
	spec := ch.After
	if ch.Op == changeset.OpDelete {
		spec = ch.Before
	}
	return sub, json.Unmarshal(spec, &sub.Spec)
}

// transition is a change in an account's life as a customer.
type transition struct {
	event    string
	email    string
	severity events.Severity
}

// transitions finds what a change of a customer did to the account.
func transitions(ch changeset.ResourceChange) []transition {
	var before, after CustomerSpec
	if ch.Op == changeset.OpCreate {
		if err := json.Unmarshal(ch.After, &after); err != nil {
			return nil
		}
		return []transition{{event: "hosting.customer.created", email: TemplateWelcome, severity: events.SeverityInfo}}
	}
	if ch.Op == changeset.OpDelete {
		return []transition{{event: "hosting.customer.deleted"}}
	}
	if json.Unmarshal(ch.Before, &before) != nil || json.Unmarshal(ch.After, &after) != nil {
		return nil
	}
	var out []transition
	from, to := before.effectiveState(), after.effectiveState()
	switch {
	case from == to:
	case to == StateSuspended:
		out = append(out, transition{event: "hosting.customer.suspended", email: TemplateSuspended, severity: events.SeverityWarning})
	case to == StateTerminated:
		out = append(out, transition{event: "hosting.customer.terminated", email: TemplateTerminated, severity: events.SeverityWarning})
	case from == StateTerminated:
		out = append(out, transition{event: "hosting.customer.reinstated", email: TemplateReinstated, severity: events.SeverityInfo})
	default:
		out = append(out, transition{event: "hosting.customer.unsuspended", email: TemplateUnsuspended, severity: events.SeverityInfo})
	}
	switch {
	case before.Throttle == nil && after.Throttle != nil:
		out = append(out, transition{event: "hosting.customer.throttled", email: TemplateThrottled, severity: events.SeverityWarning})
	case before.Throttle != nil && after.Throttle == nil:
		out = append(out, transition{event: "hosting.customer.unthrottled", email: TemplateUnthrottled, severity: events.SeverityInfo})
	}
	if before.Plan != after.Plan {
		out = append(out, transition{event: "hosting.customer.plan_changed"})
	}
	return out
}

// transitionVars are the variables of the email a transition sends.
func (m *Module) transitionVars(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], template string) (map[string]any, error) {
	svc := m.services()
	switch template {
	case TemplateWelcome:
		return m.welcomeVars(ctx, svc.Store, sub)
	case TemplateSuspended:
		vars := map[string]any{"reason": wordsOf("hosting.reason.other", nil), "message": ""}
		if s := sub.Spec.Suspension; s != nil {
			vars["reason"] = wordsOf("hosting.reason."+string(s.Reason), nil)
			if s.Message != "" {
				vars["message"] = "\n\n" + s.Message
			}
		}
		return vars, nil
	case TemplateTerminated:
		days := m.settings(ctx).retentionDays()
		if t := sub.Spec.Termination; t != nil {
			days = t.RetentionDays
		}
		removeAt := retentionEnd(time.Now().UTC(), days)
		if sub.Status.RemoveAt != nil {
			removeAt = *sub.Status.RemoveAt
		}
		return map[string]any{"removeAt": removeAt}, nil
	case TemplateThrottled:
		var reason any = wordsOf("hosting.throttle.manual", nil)
		if t := sub.Spec.Throttle; t != nil && t.Automatic {
			what := meterWords(t.Meter, m.meters().title(t.Meter))
			reason = localized(func(locale string) string {
				return words(locale, "hosting.throttle.over_limit", map[string]any{"what": what(locale)})
			})
		} else if t != nil && t.Reason != "" {
			reason = t.Reason
		}
		return map[string]any{"reason": reason}, nil
	}
	return map[string]any{}, nil
}

// ErrLimitsFromPlan refuses limits for an account other than its plan's.
var ErrLimitsFromPlan = i18n.Define("hosting.limits_from_plan", http.StatusUnprocessableEntity, "The account's limits come from its plan, {plan}. Change the plan's resources, or move the account to another plan.")

// checkAccountLimits keeps the limits of an account's slice to what its
// plan gives it, and those of a reseller's account to the reseller's
// allocation, for everyone but the server's admins. The module's own
// hooks set an account's limits from its plan when the customer or the
// plan changes; those changes are the plan's and pass.
func (m *Module) checkAccountLimits(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	rd, ok := store.ReaderFrom(ctx)
	if ch == nil || !ok || ch.Source.Type != changeset.RequestSource.Type {
		return nil
	}
	var before, after account.AccountSpec
	if err := json.Unmarshal(ch.After, &after); err != nil {
		return nil
	}
	if len(ch.Before) > 0 {
		if err := json.Unmarshal(ch.Before, &before); err != nil {
			return nil
		}
	}
	// A new account is checked even without limits, which leave it none.
	if (ch.Op == changeset.OpUpdate && before.Limits == after.Limits) || m.isAdmin(ctx, c.Actor) {
		return nil
	}
	if ch.Op == changeset.OpUpdate {
		plan, onPlan, err := m.accountPlan(ctx, rd, c.ChangeSet, ch.ID)
		if err != nil {
			return err
		}
		if onPlan {
			if plan != nil && after.Limits != plan.Resources.AccountLimits() {
				return ErrLimitsFromPlan.New("plan", plan.Name)
			}
			return nil
		}
	}
	if after.Reseller == "" {
		return nil
	}
	r, err := Reseller.Get(ctx, rd, after.Reseller)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return nil
		}
		return err
	}
	return checkLimitsAllocation(r, after.Limits)
}

// accountPlan returns the settings of the plan an account's customer is
// on, and whether it has a customer; the settings are nil when the plan is
// gone. In an undo it is the plan the undo leaves the customer on, with the
// settings it leaves the plan with, as the change set it undoes found
// them: an undo reverts the account first, since that change set changed
// it last, so its limits follow a plan the undo hasn't put back yet.
func (m *Module) accountPlan(ctx context.Context, rd store.Reader, cs *changeset.ChangeSet, acct store.ID) (*PlanSpec, bool, error) {
	var undone *changeset.ChangeSet
	if svc := m.services(); cs != nil && cs.UndoOf != "" && svc != nil && svc.Pipeline != nil {
		var err error
		if undone, err = svc.Pipeline.Get(ctx, cs.UndoOf); err != nil {
			return nil, false, err
		}
	}
	plan, changed, err := undoneCustomer(undone, acct)
	switch {
	case err != nil:
		return nil, false, err
	case changed && plan == "":
		// The change set gave the account its customer, which the undo
		// removes.
		return nil, false, nil
	case !changed:
		sub, err := customerOf(ctx, rd, acct)
		if err != nil || sub == nil {
			return nil, false, err
		}
		plan = sub.Spec.Plan
	}
	if spec, changed, err := undonePlan(undone, plan); changed || err != nil {
		return spec, err == nil, err
	}
	obj, err := Plan.Get(ctx, rd, plan)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	return &obj.Spec, true, nil
}

// undoneCustomer returns the plan an undo of cs puts an account's customer
// back on, as cs found it, and whether cs changed the account's customer.
// The plan is empty when cs gave the account its customer, which the undo
// removes.
func undoneCustomer(cs *changeset.ChangeSet, acct store.ID) (store.ID, bool, error) {
	if cs == nil {
		return "", false, nil
	}
	created := false
	for _, c := range cs.Changes {
		if c.Kind != Customer.Name() || c.Scope.Level != store.ScopeAccount || c.Scope.ID != acct {
			continue
		}
		if c.Op == changeset.OpCreate {
			created = true
			continue
		}
		var before CustomerSpec
		if err := json.Unmarshal(c.Before, &before); err != nil {
			return "", false, err
		}
		return before.Plan, true, nil
	}
	return "", created, nil
}

// undonePlan returns a plan's settings as cs found them, which an undo of
// cs puts back, and whether cs changed them; nil when cs made the plan.
func undonePlan(cs *changeset.ChangeSet, plan store.ID) (*PlanSpec, bool, error) {
	if cs == nil {
		return nil, false, nil
	}
	for _, c := range cs.Changes {
		if c.ID != plan || c.Kind != Plan.Name() {
			continue
		}
		if c.Op == changeset.OpCreate {
			return nil, true, nil
		}
		var before PlanSpec
		if err := json.Unmarshal(c.Before, &before); err != nil {
			return nil, false, err
		}
		return &before, true, nil
	}
	return nil, false, nil
}

// checkLimitsAllocation refuses limits for an account of a reseller that
// go beyond, or leave out, what the reseller's allocation caps.
func checkLimitsAllocation(r *store.Object[ResellerSpec, ResellerStatus], l account.AccountLimits) error {
	capped := r.Spec.Allocation.Resources
	over := func(what string, limit, asked any) error {
		return ErrOutsideAllocation.New("reseller", r.Spec.Name, "what", what, "limit", limit, "asked", asked)
	}
	switch {
	case capped.CPU > 0 && (l.CPU == 0 || l.CPU > capped.CPU):
		return over("cpu", capped.CPU, askedOrNone(l.CPU > 0, l.CPU))
	case capped.Memory > 0 && (l.MemoryMax == 0 || max(l.MemoryMax, l.MemoryHigh) > capped.Memory):
		return ErrOutsideAllocation.New(slices.Concat([]any{"reseller", r.Spec.Name, "what", "memory"},
			amountParams("limit", capabilities.UsageBytes, capped.Memory),
			askedParams(capabilities.UsageBytes, max(l.MemoryMax, l.MemoryHigh), l.MemoryMax > 0))...)
	case capped.Processes > 0 && (l.Tasks == 0 || l.Tasks > capped.Processes):
		return over("processes", capped.Processes, askedOrNone(l.Tasks > 0, l.Tasks))
	}
	return nil
}
