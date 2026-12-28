package hosting

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// throttleDropIn is the drop-in that slows a throttled account's slice
// down; it overrides the slice's own limits until it is removed.
const throttleDropIn = "racksail-hosting-throttle"

// renderThrottle is the throttle drop-in of an account's slice.
func renderThrottle(t ThrottleSettings) []byte {
	return fmt.Appendf(nil, "# Slows the account down while it is over a limit of its plan.\n[Slice]\nCPUQuota=%d%%\nIOWeight=%d\n", t.CPU, t.DiskSpeed)
}

// accountSteps are what makes an account's slice and files match its
// customer: the disk quota, the throttle and, unless freeze is nil,
// whether its processes are frozen.
func accountSteps(slug string, sub CustomerSpec, plan PlanSpec, freeze *bool) []agent.Step {
	limits := sub.Limits(plan)
	slice := system.AccountSlice(slug)
	steps := []agent.Step{AccountQuota.Titled("Limit the disk space of "+slug, AccountQuotaInput{Slug: slug, LimitBytes: limits[MeterDisk]})}
	if sub.Throttle != nil {
		steps = append(steps, agent.EnsureDropIn.Titled("Slow "+slug+" down", agent.DropInInput{
			Unit: slice, Name: throttleDropIn, Content: renderThrottle(plan.slowedDown()),
		}))
	} else {
		steps = append(steps, agent.RemoveDropIn.Titled("Let "+slug+" run at full speed", agent.DropInInput{Unit: slice, Name: throttleDropIn}))
	}
	if freeze != nil {
		if *freeze {
			steps = append(steps, agent.FreezeUnit.Titled("Freeze what "+slug+" runs", agent.FreezeInput{Name: slice}))
		} else {
			steps = append(steps, agent.ThawUnit.Titled("Let what "+slug+" runs carry on", agent.FreezeInput{Name: slice}))
		}
	}
	return steps
}

// releaseSteps undo what a customer did to an account that stays.
func releaseSteps(slug string) []agent.Step {
	slice := system.AccountSlice(slug)
	return []agent.Step{
		agent.ThawUnit.Titled("Let what "+slug+" runs carry on", agent.FreezeInput{Name: slice}),
		agent.RemoveDropIn.Titled("Let "+slug+" run at full speed", agent.DropInInput{Unit: slice, Name: throttleDropIn}),
		AccountQuota.Titled("Remove the disk limit of "+slug, AccountQuotaInput{Slug: slug}),
	}
}

// markReady records a reconcile that had nothing to run on the server.
func markReady(st *store.Status, generation int64, now time.Time) {
	st.ObservedGeneration = generation
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: generation}, now)
}

// markFailed records a reconcile whose steps failed.
func markFailed(st *store.Status, generation int64, err error, now time.Time) {
	e := i18n.From(err)
	st.ObservedGeneration = generation
	st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
}

// markDegraded records a reconcile that worked only in part.
func markDegraded(st *store.Status, generation int64, err error, now time.Time) {
	e := i18n.From(err)
	st.ObservedGeneration = generation
	st.Phase, st.Message, st.Code, st.Params = store.PhaseDegraded, e.Message, e.Code, e.Params
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "Degraded", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
}

// planReconciler keeps the quotas and throttles of a plan's accounts in
// line with the plan, so changing a plan changes them all; the accounts'
// slices follow from their limits, which the plan's changes update.
type planReconciler struct{ m *Module }

func (r *planReconciler) Plan(ctx context.Context, obj *store.Object[PlanSpec, PlanStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() || req.Read == nil {
		return reconcile.Plan{}, nil
	}
	subs, err := planCustomers(ctx, req.Read, obj.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	var steps []agent.Step
	for _, sub := range subs {
		acct, err := account.Kind.Get(ctx, req.Read, sub.Scope.ID)
		if err != nil {
			if store.ErrNotFound.Is(err) {
				continue
			}
			return reconcile.Plan{}, err
		}
		steps = append(steps, accountSteps(acct.Spec.Slug, sub.Spec, obj.Spec, nil)...)
	}
	return reconcile.Plan{Steps: steps}, nil
}

func (r *planReconciler) Apply(ctx context.Context, obj *store.Object[PlanSpec, PlanStatus], plan reconcile.Plan, ex reconcile.Executor) (PlanStatus, error) {
	st := obj.Status
	now := time.Now().UTC()
	results, err := ex.Run(ctx, plan.Steps)
	if err != nil {
		markFailed(&st.Status, obj.Generation, err, now)
		return st, err
	}
	markReady(&st.Status, obj.Generation, now)
	svc := r.m.services()
	if svc == nil || obj.Deleted() {
		return st, nil
	}
	subs, err := planCustomers(ctx, svc.Store, obj.ID)
	if err != nil {
		r.m.log().Warn("reading a plan's customers", "plan", obj.ID, "error", err)
		return st, nil
	}
	st.Accounts = len(subs)
	quotas := quotaResults(results)
	for _, sub := range subs {
		r.m.planApplied(ctx, svc.Store, sub, obj, quotas)
	}
	if obj.Scope.Level == store.ScopeReseller {
		r.m.recountReseller(ctx, svc.Store, obj.Scope.ID)
	}
	// The accounts stand against new limits, which the next round
	// measures them against now rather than in a while.
	if len(subs) > 0 {
		r.m.Measure()
	}
	return st, nil
}

// quotaResults are the disk quotas a plan's reconcile set, by the slug of
// the account each is for.
func quotaResults(results []agent.StepResult) map[string]AccountQuotaResult {
	out := map[string]AccountQuotaResult{}
	for _, res := range results {
		if res.Step.Op != AccountQuota.Name() {
			continue
		}
		// The step's input is as it was planned, typed or decoded.
		raw, err := json.Marshal(res.Step.Input)
		if err != nil {
			continue
		}
		var in AccountQuotaInput
		var q AccountQuotaResult
		if json.Unmarshal(raw, &in) == nil && json.Unmarshal(res.Output, &q) == nil {
			out[in.Slug] = q
		}
	}
	return out
}

// planApplied brings what a customer's status says of its plan in line
// with the plan as it was just applied: the plan's summary, the limits and
// resources that apply, the disk quota, and its usage against the new
// limits.
func (m *Module) planApplied(ctx context.Context, st store.Store, sub *store.Object[CustomerSpec, CustomerStatus], plan *store.Object[PlanSpec, PlanStatus], quotas map[string]AccountQuotaResult) {
	limits := sub.Spec.Limits(plan.Spec)
	lines, at, err := m.usageLines(ctx, sub, limits)
	if err != nil {
		m.log().Warn("reading a customer's usage", "customer", sub.ID, "error", err)
	}
	var quota *AccountQuotaResult
	if acct, err := account.Kind.Get(ctx, st, sub.Scope.ID); err == nil {
		if q, ok := quotas[acct.Spec.Slug]; ok {
			quota = &q
		}
	}
	err = updateStatusOf(ctx, st, sub.ID, func(s *CustomerStatus) {
		s.Plan, s.Limits, s.Resources = summary(plan.ID, plan.Spec), limits, plan.Spec.Resources
		s.Quota.LimitBytes = limits[MeterDisk]
		if quota != nil {
			s.Quota.Enforced, s.Quota.Note, s.Quota.Reason = quota.Enforced, quota.Note, quota.Reason
		}
		if len(lines) > 0 {
			s.Usage = lines
			if at != nil {
				s.UsageAt = at
			}
		}
	})
	if err != nil && !store.ErrNotFound.Is(err) {
		m.log().Warn("updating a customer after its plan changed", "customer", sub.ID, "error", err)
	}
}

// recount keeps the account counts of plans and of an account's reseller
// current as customers come, move between plans and go, rather than only
// when the plan or reseller itself changes.
func (m *Module) recount(ctx context.Context, st store.Store, acct store.ID, plans ...store.ID) {
	seen := map[store.ID]bool{}
	for _, id := range plans {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		subs, err := planCustomers(ctx, st, id)
		if err != nil {
			continue
		}
		n := len(subs)
		if p, err := Plan.Get(ctx, st, id); err != nil || p.Status.Accounts == n {
			continue
		}
		if err := updateStatusOf(ctx, st, id, func(s *PlanStatus) { s.Accounts = n }); err != nil && !store.ErrNotFound.Is(err) {
			m.log().Warn("counting a plan's accounts", "plan", id, "error", err)
		}
	}
	a, err := account.Kind.Get(ctx, st, acct)
	if err != nil || a.Spec.Reseller == "" {
		return
	}
	m.recountReseller(ctx, st, a.Spec.Reseller)
}

// recountReseller keeps a reseller's account count and what its
// customers' limits add up to current.
func (m *Module) recountReseller(ctx context.Context, st store.Store, reseller store.ID) {
	r, err := Reseller.Get(ctx, st, reseller)
	if err != nil {
		return
	}
	subs, err := resellerCustomers(ctx, st, r.ID)
	if err != nil {
		return
	}
	allocated, err := allocatedLines(ctx, st, r, subs, m.meters())
	if err != nil {
		return
	}
	n := len(subs)
	if r.Status.Accounts == n && reflect.DeepEqual(r.Status.Allocated, allocated) {
		return
	}
	if err := updateStatusOf(ctx, st, r.ID, func(s *ResellerStatus) { s.Accounts, s.Allocated = n, allocated }); err != nil && !store.ErrNotFound.Is(err) {
		m.log().Warn("counting a reseller's accounts", "reseller", r.ID, "error", err)
	}
}

// planCustomers lists the customers on a plan.
func planCustomers(ctx context.Context, rd store.Reader, plan store.ID) ([]*store.Object[CustomerSpec, CustomerStatus], error) {
	all, err := listAll(ctx, rd, store.Query{Kind: Customer.Name(), Index: map[string]string{"plan": string(plan)}})
	if err != nil {
		return nil, err
	}
	out := make([]*store.Object[CustomerSpec, CustomerStatus], 0, len(all))
	for _, res := range all {
		obj, err := Customer.Decode(res)
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return out, nil
}

// customerReconciler makes an account's slice, files and sites match
// its customer: its quota, its throttle, its processes frozen while it
// is suspended, and the suspension page on its sites.
type customerReconciler struct{ m *Module }

func (r *customerReconciler) Plan(ctx context.Context, obj *store.Object[CustomerSpec, CustomerStatus], req reconcile.Request) (reconcile.Plan, error) {
	acct, err := account.Kind.Get(ctx, req.Read, obj.Scope.ID)
	if err != nil {
		if obj.Deleted() && store.ErrNotFound.Is(err) {
			return reconcile.Plan{}, nil
		}
		return reconcile.Plan{}, err
	}
	if obj.Deleted() {
		return reconcile.Plan{Steps: releaseSteps(acct.Spec.Slug)}, nil
	}
	plan, err := Plan.Get(ctx, req.Read, obj.Spec.Plan)
	if err != nil {
		return reconcile.Plan{}, err
	}
	freeze := obj.Spec.effectiveState() != StateActive
	return reconcile.Plan{Steps: accountSteps(acct.Spec.Slug, obj.Spec, plan.Spec, &freeze)}, nil
}

func (r *customerReconciler) Apply(ctx context.Context, obj *store.Object[CustomerSpec, CustomerStatus], plan reconcile.Plan, ex reconcile.Executor) (CustomerStatus, error) {
	st := obj.Status
	now := time.Now().UTC()
	results, err := ex.Run(ctx, plan.Steps)
	if err != nil {
		markFailed(&st.Status, obj.Generation, err, now)
		return st, err
	}
	svc := r.m.services()
	// The plans it was and is on count their accounts again once it is done.
	if svc != nil {
		defer r.m.recount(ctx, svc.Store, obj.Scope.ID, st.Plan.ID, obj.Spec.Plan)
	}
	if obj.Deleted() {
		router, err := r.m.edgeOf(ctx, obj)
		if err != nil {
			return st, err
		}
		if router != nil {
			if err := router.DeleteRoutes(ctx, obj.ID); err != nil {
				return st, err
			}
		}
		if svc != nil {
			if err := r.m.usageStore().Forget(ctx, obj.Scope.ID); err != nil {
				return st, err
			}
		}
		markReady(&st.Status, obj.Generation, now)
		return st, nil
	}
	for _, res := range results {
		if res.Step.Op == AccountQuota.Name() {
			var q AccountQuotaResult
			if json.Unmarshal(res.Output, &q) == nil {
				st.Quota = Quota{Enforced: q.Enforced, Note: q.Note, Reason: q.Reason}
			}
		}
	}
	state := obj.Spec.effectiveState()
	if st.State != state {
		switch state {
		case StateSuspended:
			st.SuspendedAt, st.TerminatedAt, st.RemoveAt = &now, nil, nil
		case StateTerminated:
			if st.SuspendedAt == nil {
				st.SuspendedAt = &now
			}
			st.TerminatedAt = &now
		default:
			st.SuspendedAt, st.TerminatedAt, st.RemoveAt = nil, nil, nil
		}
	}
	if state == StateTerminated && obj.Spec.Termination != nil && st.TerminatedAt != nil {
		end := retentionEnd(*st.TerminatedAt, obj.Spec.Termination.RetentionDays)
		st.RemoveAt = &end
	}
	st.State = state
	st.Frozen = state != StateActive
	switch {
	case obj.Spec.Throttle != nil && st.ThrottledAt == nil:
		st.ThrottledAt = &now
	case obj.Spec.Throttle == nil:
		st.ThrottledAt = nil
	}
	st.Throttled = obj.Spec.Throttle != nil
	if svc == nil {
		markReady(&st.Status, obj.Generation, now)
		return st, nil
	}
	if plan, err := Plan.Get(ctx, svc.Store, obj.Spec.Plan); err == nil {
		st.Plan = summary(plan.ID, plan.Spec)
		st.Limits = obj.Spec.Limits(plan.Spec)
		st.Resources = plan.Spec.Resources
		st.Quota.LimitBytes = st.Limits[MeterDisk]
	}
	if lines, at, err := r.m.usageLines(ctx, obj, st.Limits); err == nil && len(lines) > 0 {
		st.Usage, st.UsageAt = lines, at
	}
	st.Addresses = dedicatedAddresses(ctx, svc.Capabilities, svc.Store, obj.Scope.ID)
	st.Hosts, st.Ports, err = r.m.applySuspensionPage(ctx, obj, state)
	if err != nil {
		r.m.log().Warn("showing the suspension page", "customer", obj.ID, "error", err)
		markDegraded(&st.Status, obj.Generation, err, now)
		return st, nil
	}
	markReady(&st.Status, obj.Generation, now)
	return st, nil
}

// applySuspensionPage puts the suspension page in front of a suspended or
// terminated account's sites, on the edge that serves them, or takes it
// away, and returns the names and the ports it covers.
func (m *Module) applySuspensionPage(ctx context.Context, obj *store.Object[CustomerSpec, CustomerStatus], state State) (names []string, ports []int, err error) {
	svc := m.services()
	router, err := m.edgeOf(ctx, obj)
	if err != nil || router == nil {
		return nil, nil, err
	}
	if state == StateActive {
		return nil, nil, router.DeleteRoutes(ctx, obj.ID)
	}
	hosts, ports, err := accountHosts(ctx, router, svc.Store, obj.Scope.ID, obj.ID)
	if err != nil {
		return nil, nil, err
	}
	if len(hosts) == 0 && len(ports) == 0 {
		return nil, nil, router.DeleteRoutes(ctx, obj.ID)
	}
	c, err := m.addresseeOf(ctx, svc.Store, obj)
	if err != nil {
		return nil, nil, err
	}
	pkg := m.sellerTheme(ctx, svc.Store, c.seller)
	routes, err := suspensionRoutes(obj.ID, hosts, ports, m.serverName(ctx), func(site string) (string, error) { return suspensionPage(pkg, c, state, site) })
	if err != nil {
		return nil, nil, err
	}
	for h := range hosts {
		names = append(names, h)
	}
	return sortedStrings(names), ports, router.SetRoutes(ctx, obj.ID, routes)
}

// dedicatedAddresses lists the addresses the network module dedicated to
// an account; none while it is off.
func dedicatedAddresses(ctx context.Context, caps *capabilities.Registry, rd store.Reader, acct store.ID) []string {
	addrs, err := capabilities.Addresses.Get(caps)
	if err != nil {
		return nil
	}
	list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{Role: capabilities.AddressDedicated})
	if err != nil {
		return nil
	}
	var out []string
	for _, a := range list {
		if a.Owner == acct {
			out = append(out, a.Reached().String())
		}
	}
	return sortedStrings(out)
}

// PlanAction implements reconcile.ActionPlanner: the lifecycle actions
// change the customer's state, which its reconcile then carries out.
func (r *customerReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Customer.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	spec := obj.Spec
	state := spec.effectiveState()
	wrong := func() error { return ErrWrongState.New("state", string(state), "action", req.Action) }
	switch req.Action {
	case ActionSuspendAccount:
		var in SuspendInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if state == StateTerminated {
			return reconcile.ActionPlan{}, wrong()
		}
		if in.Reason == "" {
			in.Reason = ReasonOther
		}
		if in.Meter != "" && (in.Reason != ReasonOverLimit || !meterNamePattern.MatchString(in.Meter)) {
			return reconcile.ActionPlan{}, i18n.Invalid(i18n.Field("input.meter", i18n.ErrBadValue, "reason", "only a suspension for going over a limit names a meter, as <module>.<meter>"))
		}
		spec.State = StateSuspended
		spec.Suspension = &Suspension{Reason: in.Reason, Message: in.Message, Meter: in.Meter, Automatic: in.Meter != ""}
	case ActionUnsuspendAccount:
		if state != StateSuspended {
			return reconcile.ActionPlan{}, wrong()
		}
		spec.State, spec.Suspension = StateActive, nil
	case ActionTerminateAccount:
		var in TerminateInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if state == StateTerminated {
			return reconcile.ActionPlan{}, wrong()
		}
		days := in.RetentionDays
		if days == 0 {
			days = r.m.settings(ctx).retentionDays()
		}
		spec.State, spec.Suspension, spec.Termination = StateTerminated, nil, &Termination{RetentionDays: days, Reason: in.Reason}
	case ActionReinstateAccount:
		if state != StateTerminated {
			return reconcile.ActionPlan{}, wrong()
		}
		spec.State, spec.Termination = StateActive, nil
	case ActionThrottleAccount:
		var in ThrottleInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if spec.Throttle != nil {
			return reconcile.ActionPlan{}, ErrWrongState.New("state", "throttled", "action", req.Action)
		}
		if in.Meter != "" && !meterNamePattern.MatchString(in.Meter) {
			return reconcile.ActionPlan{}, i18n.Invalid(i18n.Field("input.meter", i18n.ErrBadValue, "reason", "name a meter as <module>.<meter>, such as hosting.bandwidth"))
		}
		spec.Throttle = &Throttle{Reason: in.Reason, Meter: in.Meter, Automatic: in.Meter != ""}
	case ActionUnthrottle:
		if spec.Throttle == nil {
			return reconcile.ActionPlan{}, ErrWrongState.New("state", "full_speed", "action", req.Action)
		}
		spec.Throttle = nil
	case ActionNotifyCustomer:
		var in NotifyInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if in.Template == EmailMessage && (in.Subject == "" || in.Body == "") {
			return reconcile.ActionPlan{}, i18n.Invalid(i18n.Field("input.body", i18n.ErrRequired))
		}
		return reconcile.ActionPlan{}, nil
	default:
		return reconcile.ActionPlan{}, fmt.Errorf("hosting: customers have no action %q", req.Action)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{Spec: raw}, nil
}

// ApplyAction implements reconcile.ActionApplier: the notify action's
// email goes out once the change set is applied.
func (r *customerReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != ActionNotifyCustomer {
		return nil, nil
	}
	obj, err := Customer.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	var in NotifyInput
	if err := decodeInput(req.Input, &in); err != nil {
		return nil, err
	}
	template := TemplateWelcome
	var vars map[string]any
	if in.Template == EmailMessage {
		template, vars = templateMessage, map[string]any{"subject": in.Subject, "body": in.Body}
	} else {
		vars, err = r.m.welcomeVars(ctx, req.Read, obj)
		if err != nil {
			return nil, err
		}
	}
	to, err := r.m.sendEmail(ctx, req.Read, obj, template, vars, "", string(obj.ID)+"/"+template+"/"+time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	return NotifyOutput{Recipients: to}, nil
}

// welcomeVars are the welcome email's variables.
func (m *Module) welcomeVars(ctx context.Context, rd store.Reader, sub *store.Object[CustomerSpec, CustomerStatus]) (map[string]any, error) {
	plan, err := Plan.Get(ctx, rd, sub.Spec.Plan)
	if err != nil {
		return nil, err
	}
	return map[string]any{"plan": plan.Spec.Name}, nil
}

// decodeInput reads an action's input, which may be empty.
func decodeInput(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// resellerReconciler serves the panel under a reseller's host name and
// keeps the reseller's status: its accounts, its name servers and
// addresses.
type resellerReconciler struct{ m *Module }

func (r *resellerReconciler) Plan(ctx context.Context, obj *store.Object[ResellerSpec, ResellerStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *resellerReconciler) Apply(ctx context.Context, obj *store.Object[ResellerSpec, ResellerStatus], plan reconcile.Plan, ex reconcile.Executor) (ResellerStatus, error) {
	st := obj.Status
	now := time.Now().UTC()
	svc := r.m.services()
	if svc == nil {
		markReady(&st.Status, obj.Generation, now)
		return st, nil
	}
	if obj.Deleted() {
		if svc.Edge != nil {
			if err := svc.Edge.DeleteRoutes(ctx, obj.ID); err != nil {
				return st, err
			}
		}
		markReady(&st.Status, obj.Generation, now)
		return st, nil
	}
	if subs, err := resellerCustomers(ctx, svc.Store, obj.ID); err == nil {
		st.Accounts = len(subs)
		if lines, err := allocatedLines(ctx, svc.Store, obj, subs, r.m.meters()); err == nil {
			st.Allocated = lines
		}
	}
	st.Nameservers = r.m.nameserverStatus(ctx, obj)
	st.Addresses = dedicatedAddresses(ctx, svc.Capabilities, svc.Store, obj.ID)
	var problem error
	host := obj.Spec.Branding.PanelHostname
	st.Panel = PanelStatus{Hostname: host, URL: obj.Spec.Branding.panelURL()}
	switch {
	case svc.Edge == nil:
		st.Panel.Reason = panelNoEdge
		st.Panel.Note = "The panel has no edge to serve the host name with."
	case host == "":
		problem = svc.Edge.DeleteRoutes(ctx, obj.ID)
	default:
		// The name may have come to be the panel's or someone else's
		// since it was given; the reseller's route then comes down. When
		// the edge can't say, what it serves stays until the next try.
		if err := r.m.panelHostProblem(ctx, obj.ID, host); err != nil {
			st.Panel.Reason, st.Panel.Note = panelEdgeFailed, err.Error()
			if own, taken := ErrPanelHostOwn.Is(err), ErrPanelHostTaken.Is(err); own || taken {
				st.Panel.Reason = panelHostTaken
				if own {
					st.Panel.Reason = panelHostOwn
				}
				if derr := svc.Edge.DeleteRoutes(ctx, obj.ID); derr != nil {
					r.m.log().Warn("taking a reseller's panel off the edge", "reseller", obj.ID, "error", derr)
				}
			}
			markDegraded(&st.Status, obj.Generation, err, now)
			return st, nil
		}
		route, err := r.m.panelRoute(ctx, obj.ID, host)
		if err == nil {
			err = svc.Edge.SetRoutes(ctx, obj.ID, []edge.Route{route})
		}
		if err != nil {
			st.Panel.Reason = panelEdgeFailed
			st.Panel.Note = err.Error()
			problem = err
		} else {
			st.Panel.Routed = true
		}
	}
	if problem != nil {
		markDegraded(&st.Status, obj.Generation, problem, now)
		return st, nil
	}
	markReady(&st.Status, obj.Generation, now)
	return st, nil
}

// nameserverStatus says where the records of a reseller's name servers
// are.
func (m *Module) nameserverStatus(ctx context.Context, obj *store.Object[ResellerSpec, ResellerStatus]) []NameserverStatus {
	svc := m.services()
	if len(obj.Spec.Nameservers) == 0 || svc == nil {
		return nil
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	out := make([]NameserverStatus, 0, len(obj.Spec.Nameservers))
	for _, ns := range obj.Spec.Nameservers {
		s := NameserverStatus{Name: ns}
		if addrs, aerr := nameserverAddresses(ctx, svc.Capabilities, svc.Store, obj); aerr == nil {
			for _, a := range addrs {
				s.Addresses = append(s.Addresses, a.String())
			}
		}
		if err == nil {
			if zone, ok, zerr := dns.Zone(ctx, svc.Store, ns); zerr == nil && ok {
				s.Zone = zone.Name
			}
		}
		out = append(out, s)
	}
	return out
}

// noticeReconciler sends notices: their send action emails every account
// they are for.
type noticeReconciler struct{ m *Module }

func (r *noticeReconciler) Plan(ctx context.Context, obj *store.Object[NoticeSpec, NoticeStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *noticeReconciler) Apply(ctx context.Context, obj *store.Object[NoticeSpec, NoticeStatus], plan reconcile.Plan, ex reconcile.Executor) (NoticeStatus, error) {
	st := obj.Status
	markReady(&st.Status, obj.Generation, time.Now().UTC())
	return st, nil
}

// PlanAction implements reconcile.ActionPlanner: sending changes no
// settings, and refuses a notice that would reach nobody.
func (r *noticeReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != ActionSendNotice {
		return reconcile.ActionPlan{}, fmt.Errorf("hosting: notices have no action %q", req.Action)
	}
	obj, err := Notice.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	subs, err := noticeAudience(ctx, req.Read, obj)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if len(subs) == 0 {
		return reconcile.ActionPlan{}, ErrNoticeEmpty.New()
	}
	return reconcile.ActionPlan{}, nil
}

// ApplyAction implements reconcile.ActionApplier: the emails go out once
// the change set is applied.
func (r *noticeReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Notice.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	subs, err := noticeAudience(ctx, req.Read, obj)
	if err != nil {
		return nil, err
	}
	out := SendNoticeOutput{}
	sent := time.Now().UTC()
	for _, sub := range subs {
		to, err := r.m.sendEmail(ctx, req.Read, sub, TemplateNotice, map[string]any{"subject": obj.Spec.Subject, "body": obj.Spec.Body},
			obj.Spec.severity(), string(obj.ID)+"/"+string(sub.ID)+"/"+sent.Format(time.RFC3339Nano))
		if err != nil {
			if ErrNoRecipients.Is(err) {
				out.Skipped++
				continue
			}
			return out, err
		}
		out.Accounts++
		out.Recipients += len(to)
	}
	if svc := r.m.services(); svc != nil {
		err := updateStatusOf(ctx, svc.Store, obj.ID, func(st *NoticeStatus) {
			st.SentAt, st.Recipients, st.Accounts, st.Skipped = &sent, out.Recipients, out.Accounts, out.Skipped
		})
		if err != nil {
			r.m.log().Warn("recording a notice sent", "notice", obj.ID, "error", err)
		}
	}
	return out, nil
}

// storedReconciler is for kinds whose resources only keep settings that
// the module reads when it needs them.
type storedReconciler[S, T any] struct{}

func (storedReconciler[S, T]) Plan(ctx context.Context, obj *store.Object[S, T], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (storedReconciler[S, T]) Apply(ctx context.Context, obj *store.Object[S, T], plan reconcile.Plan, ex reconcile.Executor) (T, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, commonStatus(&st), time.Now())
	return st, err
}

// commonStatus is the shared part of a status.
func commonStatus(st any) *store.Status {
	if s, ok := st.(interface{ CommonStatus() *store.Status }); ok {
		return s.CommonStatus()
	}
	return &store.Status{}
}

// billingReconciler checks that a billing connection's provider is there:
// a connection whose add-on was removed is degraded until it comes back.
type billingReconciler struct{ m *Module }

func (r *billingReconciler) Plan(ctx context.Context, obj *store.Object[BillingSpec, BillingStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *billingReconciler) Apply(ctx context.Context, obj *store.Object[BillingSpec, BillingStatus], plan reconcile.Plan, ex reconcile.Executor) (BillingStatus, error) {
	st := obj.Status
	now := time.Now().UTC()
	svc := r.m.services()
	if obj.Deleted() || svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		markReady(&st.Status, obj.Generation, now)
		return st, nil
	}
	if _, ok := svc.Hooks.Registry.Provider(billingPoint, obj.Spec.Provider); !ok {
		markDegraded(&st.Status, obj.Generation, ErrNoBillingProvider.New("provider", obj.Spec.Provider), now)
		return st, nil
	}
	markReady(&st.Status, obj.Generation, now)
	return st, nil
}

// log is the module's logger.
func (m *Module) log() *slog.Logger {
	if svc := m.services(); svc != nil && svc.Log != nil {
		return svc.Log.With("module", "hosting")
	}
	return slog.Default()
}
