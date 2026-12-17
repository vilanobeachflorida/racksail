package network

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ConfirmSeconds is how long someone has to keep a network change from the
// panel before the server goes back to the configuration before it.
const ConfirmSeconds = 60

// netPlan is the networkd part of a plan, shared by the reconcilers of
// interfaces, addresses, routes and bridges, which all apply the whole
// configuration: applying it again changes nothing, so a change set that
// changes several of them applies it once.
type netPlan struct {
	steps   []agent.Step
	effects []system.Effect
	hash    string
	// confirm is whether the change waits to be kept.
	confirm bool
}

// holdAction marks a plan that leaves the network as it is, because the
// configuration the resources describe was rolled back or undone and isn't
// applied again until someone asks.
const holdAction = "hold"

// holdEffect is what such a plan says it does.
var holdEffect = system.Effect{
	Type: system.EffectNetwork, Action: holdAction, Target: "systemd-networkd",
	Detail: "the network change was rolled back, so nothing is applied until it is undone or applied again",
}

// held reports whether a plan leaves the network as it is.
func (p netPlan) held() bool {
	return slices.ContainsFunc(p.effects, func(e system.Effect) bool { return e.Type == system.EffectNetwork && e.Action == holdAction })
}

// networkdPlanner plans the networkd part of a resource's reconcile from
// what rd holds.
type networkdPlanner func(ctx context.Context, rd store.Reader) (netPlan, error)

// wholeNetworkd plans the whole networkd configuration, as interfaces,
// routes and bridges apply it.
func (m *Module) wholeNetworkd(ctx context.Context, rd store.Reader) (netPlan, error) {
	return m.planNetworkd(ctx, rd, false)
}

// renderedNetworkd is the networkd configuration the resources describe.
type renderedNetworkd struct {
	files map[string][]byte
	// standalone names the files of bridges nothing is bridged into, whose
	// change alone can't cut the server off.
	standalone []string
	// hash fingerprints the other files, which a change of waits to be
	// kept: what was kept and what was rolled back are recorded by it, so
	// bridges coming and going for VMs and containers change neither.
	hash         string
	patchEffects []system.Effect
	cfg          *netConfig
}

// renderNetworkd renders the whole networkd configuration as rd sees it.
func (m *Module) renderNetworkd(ctx context.Context, rd store.Reader) (renderedNetworkd, error) {
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return renderedNetworkd{}, err
	}
	accounts, err := accountUsers(ctx, rd)
	if err != nil {
		return renderedNetworkd{}, err
	}
	nc, err := cfg.networkd(accounts)
	if err != nil {
		return renderedNetworkd{}, err
	}
	nc, patchEffects, err := m.patchNetworkd(ctx, nc)
	if err != nil {
		return renderedNetworkd{}, err
	}
	files, err := nc.Render()
	if err != nil {
		return renderedNetworkd{}, err
	}
	standalone, err := standaloneFiles(ctx, rd)
	if err != nil {
		return renderedNetworkd{}, err
	}
	rest := maps.Clone(files)
	for _, name := range standalone {
		delete(rest, name)
	}
	return renderedNetworkd{files: files, standalone: standalone, hash: fingerprint(rest), patchEffects: patchEffects, cfg: cfg}, nil
}

// standaloneFiles names the files of nat and isolated bridges, those being
// deleted included, so removing one is a change of them alone.
func standaloneFiles(ctx context.Context, rd store.Reader) ([]string, error) {
	var out []string
	q := store.Query{Limit: store.MaxLimit}
	for {
		page, next, err := Bridge.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, b := range page {
			if b.Spec.Mode != capabilities.BridgeLAN && b.Spec.Uplink == "" {
				out = append(out, system.NetworkdFileName(b.Spec.Name, "netdev"), system.NetworkdFileName(b.Spec.Name, "network"))
			}
		}
		if next == "" {
			slices.Sort(out)
			return slices.Compact(out), nil
		}
		q.Cursor = next
	}
}

// planNetworkd plans applying the whole networkd configuration as the
// request sees it: on probation unless it is the one someone last kept, as
// when the resync puts back files someone edited, or only bridges nothing
// is bridged into changed. A configuration that was rolled back plans
// nothing more than those bridges and saying so, unless again asks for it.
// The agent holds to that too, for a configuration that went back before
// the panel heard of it.
func (m *Module) planNetworkd(ctx context.Context, rd store.Reader, again bool) (netPlan, error) {
	r, err := m.renderNetworkd(ctx, rd)
	if err != nil {
		return netPlan{}, err
	}
	var st SettingsStatus
	if r.cfg.settings != nil {
		st = r.cfg.settings.Status
	}
	if !again && st.RolledBack != "" && st.RolledBack == r.hash {
		p := netPlan{hash: r.hash, effects: []system.Effect{holdEffect}}
		if len(r.standalone) > 0 {
			input := agent.NetworkConfigInput{Files: map[string]string{}, Standalone: r.standalone, StandaloneOnly: true}
			for _, name := range r.standalone {
				if data, ok := r.files[name]; ok {
					input.Files[name] = string(data)
				}
			}
			p.steps = append(p.steps, agent.ApplyNetworkConfig.Titled("Apply the bridges VMs and containers use", input))
		}
		return p, nil
	}
	within := ConfirmSeconds
	if st.Confirmed == r.hash {
		within = 0
	}
	// The fingerprint goes with the files, so how a change on probation
	// ends is recorded against what was applied.
	input := agent.NetworkConfigInput{Files: map[string]string{}, ConfirmWithin: within, Fingerprint: r.hash, Standalone: r.standalone, Again: again}
	for name, data := range r.files {
		input.Files[name] = string(data)
	}
	p := netPlan{hash: r.hash, confirm: within > 0, effects: r.patchEffects}
	p.steps = append(p.steps, agent.ApplyNetworkConfig.Titled("Apply the network configuration", input))
	if fwd := forwarding(r.cfg); fwd.IPv4 || fwd.IPv6 {
		p.steps = append(p.steps, EnableForwarding.Titled("Let the server forward traffic for its NAT bridges", fwd))
	}
	p.steps = append(p.steps, agent.GetNetworkState.Titled("Read the interfaces back", agent.Empty{}))
	if within > 0 {
		p.effects = append(p.effects, system.Effect{
			Type: system.EffectNetwork, Action: "confirm", Target: "systemd-networkd",
			Detail: fmt.Sprintf("kept only if confirmed from the panel within %d seconds, unless all it changes is bridges nothing is attached to", within),
		})
	}
	return p, nil
}

// accountUsers maps accounts to their Linux users and names, for the
// outbound addresses of those that have one.
func accountUsers(ctx context.Context, rd store.Reader) (map[store.ID]accountUser, error) {
	out := map[store.ID]accountUser{}
	q := store.Query{Limit: store.MaxLimit}
	for {
		page, next, err := account.Kind.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, a := range page {
			if !a.Deleted() && a.Status.UID != 0 {
				out[a.ID] = accountUser{UID: a.Status.UID, Slug: a.Spec.Slug}
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// applyNetworkd plans the networkd part of a reconcile from what the store
// holds when it runs and applies it, one apply at a time, then records what
// the server reported and sends the event that tells the panel a change
// waits to be kept. Every resource of the configuration applies all of it,
// so a plan made before could land after the apply of a change committed
// later, taking that change back until the next apply, as a plan made for
// an address before a VM's bridge was added would take the bridge away;
// planned here, the last apply always has every change committed before it
// started, and a change committed after starts another.
//
// A plan that holds the network as it is says why in the status, which is
// waiting for someone rather than failing, since nothing went wrong. So
// does one made while another change waits to be kept: once that one is
// kept or goes back, every resource of the configuration is reconciled
// again, and this change is applied with a countdown of its own. Its
// bridges that nothing is bridged into don't wait, since they can't cut the
// server off: they are applied at once, for the VMs and containers that
// need them. It reports whether the configuration was applied, which
// neither of those is, and whether it was held.
func (m *Module) applyNetworkd(ctx context.Context, ex reconcile.Executor, generation int64, status *store.Status, plan networkdPlanner) (state *agent.NetworkState, applied, held bool, err error) {
	m.netMu.Lock()
	defer m.netMu.Unlock()
	var p netPlan
	var results []agent.StepResult
	err = errNoServices
	if svc := m.services(); svc != nil {
		if p, err = plan(ctx, svc.Store); err == nil {
			results, err = ex.Run(ctx, p.steps)
		}
	}
	now := time.Now()
	status.ObservedGeneration = generation
	waits := err != nil && agent.ErrConflict.Is(err) && strings.Contains(err.Error(), "waiting to be confirmed")
	// The agent refuses to put on probation again the configuration whose
	// change went back last, when the panel hasn't heard it went back: the
	// reconcile ran first, or the agent's report never arrived.
	wentBack := err != nil && agent.IsNetworkWentBack(err)
	if waits || wentBack {
		err = nil
		if steps := standaloneSteps(p.steps); len(steps) > 0 {
			_, err = ex.Run(ctx, steps)
		}
	}
	if err != nil {
		e := i18n.From(err)
		status.Phase, status.Message, status.Code, status.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		status.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
		return nil, false, false, e
	}
	if waits {
		e := ErrChangeWaits.New()
		status.Phase, status.Message, status.Code, status.Params = store.PhasePending, e.Message, e.Code, e.Params
		status.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ChangeWaiting", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
		return nil, false, false, nil
	}
	if wentBack {
		m.heardWentBack(ctx, planFingerprint(p.steps))
	}
	if wentBack || p.held() {
		e := ErrRolledBack.New()
		if st, ok := m.settingsStatus(ctx); ok && st.Undone {
			e = ErrWentBack.New()
		}
		status.Phase, status.Message, status.Code, status.Params = store.PhasePending, e.Message, e.Code, e.Params
		status.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "RolledBack", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
		return nil, false, true, nil
	}
	for _, r := range results {
		switch r.Step.Op {
		case agent.ApplyNetworkConfig.Name():
			var out agent.NetworkApplyResult
			// Files that were on probation already announce nothing new.
			if json.Unmarshal(r.Output, &out) == nil && out.Changed && out.Pending != nil {
				m.publish(ctx, events.Event{
					Type: EventChangePending, Severity: events.SeverityNotice,
					Message: "A network change waits to be kept. Unless someone keeps it from the panel in time, the server goes back to the configuration before it.",
					Data:    eventData(PendingData{Deadline: out.Pending.Deadline}),
				})
			}
		case agent.GetNetworkState.Name():
			var st agent.NetworkState
			if json.Unmarshal(r.Output, &st) == nil {
				state = &st
			}
		}
	}
	m.movedOn(ctx)
	status.Phase, status.Message, status.Code, status.Params = store.PhaseReady, "", "", nil
	status.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: generation}, now)
	return state, true, false, nil
}

// planFingerprint is the fingerprint the networkd configuration of a
// plan's steps is applied with; empty when they apply none on probation.
func planFingerprint(steps []agent.Step) string {
	for _, s := range steps {
		if s.Op != agent.ApplyNetworkConfig.Name() {
			continue
		}
		raw, err := json.Marshal(s.Input)
		if err != nil {
			return ""
		}
		var in agent.NetworkConfigInput
		if json.Unmarshal(raw, &in) != nil {
			return ""
		}
		return in.Fingerprint
	}
	return ""
}

// heardWentBack records that the configuration with the fingerprint hash
// went back, as the agent keeps it, when the agent refused to put it on
// probation again because the panel hadn't heard: from then on it is held
// until someone applies it again or changes it. What the agent says is
// recorded whatever the panel recorded before, which can only be older.
func (m *Module) heardWentBack(ctx context.Context, hash string) {
	svc := m.services()
	if svc == nil || hash == "" {
		return
	}
	at, undone := time.Now().UTC(), false
	if st, err := agent.GetNetworkChange.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{}); err == nil && st.Last != nil && st.Last.Fingerprint == hash {
		at, undone = st.Last.Time.UTC(), st.Last.Undone
	}
	if err := m.setSettingsStatus(ctx, "outcome", func(st *SettingsStatus) {
		st.RolledBack, st.RolledBackAt, st.Undone = hash, &at, undone
	}); err != nil && svc.Log != nil {
		svc.Log.Warn("recording a network change that went back", "error", err)
	}
}

// standaloneSteps are the steps of a networkd plan that apply only its
// bridges nothing is bridged into, and let the server forward for those
// behind NAT, for when the rest of the plan has to wait; none when the plan
// has no such bridges.
func standaloneSteps(steps []agent.Step) []agent.Step {
	var out []agent.Step
	for _, s := range steps {
		switch s.Op {
		case agent.ApplyNetworkConfig.Name():
			raw, err := json.Marshal(s.Input)
			if err != nil {
				return nil
			}
			var in agent.NetworkConfigInput
			if json.Unmarshal(raw, &in) != nil || len(in.Standalone) == 0 || in.StandaloneOnly {
				return nil
			}
			only := agent.NetworkConfigInput{Files: map[string]string{}, Standalone: in.Standalone, StandaloneOnly: true}
			for _, name := range in.Standalone {
				if data, ok := in.Files[name]; ok {
					only.Files[name] = data
				}
			}
			out = append(out, agent.ApplyNetworkConfig.Titled("Apply the bridges VMs and containers use", only))
		case EnableForwarding.Name():
			out = append(out, s)
		}
	}
	if len(out) == 0 || out[0].Op != agent.ApplyNetworkConfig.Name() {
		return nil
	}
	return out
}

// movedOn forgets a configuration that was rolled back once the resources
// describe another one, as when the change was undone, so it isn't
// reported any more.
func (m *Module) movedOn(ctx context.Context) {
	svc := m.services()
	st, ok := m.settingsStatus(ctx)
	if svc == nil || !ok || st.RolledBack == "" {
		return
	}
	hash, err := m.desiredFingerprint(ctx, svc.Store)
	if err != nil || hash == st.RolledBack {
		return
	}
	if err := m.setSettingsStatus(ctx, "outcome", func(st *SettingsStatus) {
		if st.RolledBack != hash {
			st.RolledBack, st.RolledBackAt, st.Undone = "", nil, false
		}
	}); err != nil && svc.Log != nil {
		svc.Log.Warn("forgetting a network change that was rolled back", "error", err)
	}
}

// settingsStatus reads the network settings' status as the store holds it.
func (m *Module) settingsStatus(ctx context.Context) (SettingsStatus, bool) {
	svc := m.services()
	if svc == nil {
		return SettingsStatus{}, false
	}
	s, err := singleton(ctx, svc.Store, Settings)
	if err != nil || s == nil {
		return SettingsStatus{}, false
	}
	return s.Status, true
}

func findInterface(state *agent.NetworkState, name string) *system.Interface {
	if state == nil {
		return nil
	}
	for i := range state.Interfaces {
		if state.Interfaces[i].Name == name {
			return &state.Interfaces[i]
		}
	}
	return nil
}

// interfaceReconciler applies network.interface.
type interfaceReconciler struct{ m *Module }

func (r interfaceReconciler) Plan(ctx context.Context, obj *store.Object[InterfaceSpec, InterfaceStatus], req reconcile.Request) (reconcile.Plan, error) {
	p, err := r.m.planNetworkd(ctx, req.Read, false)
	return reconcile.Plan{Steps: p.steps, Effects: p.effects}, err
}

func (r interfaceReconciler) Apply(ctx context.Context, obj *store.Object[InterfaceSpec, InterfaceStatus], plan reconcile.Plan, ex reconcile.Executor) (InterfaceStatus, error) {
	st := obj.Status
	state, applied, _, err := r.m.applyNetworkd(ctx, ex, obj.Generation, &st.Status, r.m.wholeNetworkd)
	if applied {
		ifc := findInterface(state, obj.Spec.Name)
		st.Present = ifc != nil
		if ifc != nil {
			st.Up, st.Carrier, st.NetworkFile = ifc.Up, ifc.Carrier, ifc.NetworkFile
		} else {
			st.Up, st.Carrier, st.NetworkFile = false, false, ""
		}
	}
	return st, err
}

// addressReconciler applies network.address: the networkd configuration,
// and the firewall, whose outbound addresses and openings name addresses.
type addressReconciler struct{ m *Module }

// networkd plans the address's networkd part, the whole configuration. An
// address configured elsewhere puts nothing in the configuration that was
// rolled back, unless it carries an account's traffic, so it has nothing to
// wait for: while that configuration is held, its part is empty.
func (r addressReconciler) networkd(obj *store.Object[AddressSpec, AddressStatus]) networkdPlanner {
	return func(ctx context.Context, rd store.Reader) (netPlan, error) {
		p, err := r.m.planNetworkd(ctx, rd, false)
		if err == nil && obj.Spec.External && !obj.Spec.Outbound && p.held() {
			p = netPlan{}
		}
		return p, err
	}
}

func (r addressReconciler) Plan(ctx context.Context, obj *store.Object[AddressSpec, AddressStatus], req reconcile.Request) (reconcile.Plan, error) {
	p, err := r.networkd(obj)(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	fw, err := r.m.planFirewall(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: append(p.steps, fw.steps...), Effects: append(p.effects, fw.effects...)}, nil
}

func (r addressReconciler) Apply(ctx context.Context, obj *store.Object[AddressSpec, AddressStatus], plan reconcile.Plan, ex reconcile.Executor) (AddressStatus, error) {
	st := obj.Status
	state, applied, _, err := r.m.applyNetworkd(ctx, ex, obj.Generation, &st.Status, r.networkd(obj))
	if err == nil {
		err = r.m.applyFirewall(ctx, ex, obj.Generation, &st.Status)
	}
	// What the checks found meanwhile comes from the store, read last,
	// since they write it while reconciles run.
	if latest, ok := latestStatus(ctx, r.m, Address, obj.ID); ok {
		st.ReverseNames, st.Blocklists, st.Listed, st.CheckedAt, st.RoutedHere = latest.ReverseNames, latest.Blocklists, latest.Listed, latest.CheckedAt, latest.RoutedHere
	}
	if applied {
		if state == nil {
			state = r.m.networkState(ctx)
		}
		st.Present = false
		if addr, perr := netip.ParseAddr(obj.Spec.Address); perr == nil && state != nil {
			for _, ifc := range state.Interfaces {
				for _, a := range ifc.Addresses {
					if p, err := netip.ParsePrefix(a.CIDR); err == nil && p.Addr() == addr.Unmap() {
						st.Present = true
					}
				}
			}
		}
	}
	if err == nil {
		r.m.refreshFirewall("an address changed")
	}
	return st, err
}

// networkState asks the server for its interfaces and routes, for the
// status of a resource whose plan didn't read them.
func (m *Module) networkState(ctx context.Context) *agent.NetworkState {
	svc := m.services()
	if svc == nil {
		return nil
	}
	st, err := agent.GetNetworkState.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil
	}
	return &st
}

func (r addressReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != ActionTakeOver {
		return reconcile.ActionPlan{}, fmt.Errorf("network: network.address has no action %q", req.Action)
	}
	obj, err := Address.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if obj.Spec.Failover == nil {
		return reconcile.ActionPlan{}, ErrNotFailover.New("address", obj.Spec.Address)
	}
	if _, err := FailoverProvider.Get(ctx, req.Read, obj.Spec.Failover.Provider); err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{}, nil
}

func (r addressReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Address.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	return r.m.takeOver(ctx, req.Read, req.Secrets, obj)
}

// routeReconciler applies network.route.
type routeReconciler struct{ m *Module }

func (r routeReconciler) Plan(ctx context.Context, obj *store.Object[RouteSpec, RouteStatus], req reconcile.Request) (reconcile.Plan, error) {
	p, err := r.m.planNetworkd(ctx, req.Read, false)
	return reconcile.Plan{Steps: p.steps, Effects: p.effects}, err
}

func (r routeReconciler) Apply(ctx context.Context, obj *store.Object[RouteSpec, RouteStatus], plan reconcile.Plan, ex reconcile.Executor) (RouteStatus, error) {
	st := obj.Status
	state, applied, _, err := r.m.applyNetworkd(ctx, ex, obj.Generation, &st.Status, r.m.wholeNetworkd)
	if err != nil || !applied {
		return st, err
	}
	st.Table = 0
	if src, perr := netip.ParsePrefix(obj.Spec.Source); perr == nil {
		if svc := r.m.services(); svc != nil {
			if cfg, err := loadConfig(ctx, svc.Store); err == nil {
				st.Table = cfg.sourceTables()[src.Masked().String()]
			}
		}
	}
	st.Present = routePresent(state, obj.Spec, st.Table)
	return st, nil
}

// routePresent finds a route in what the server reported.
func routePresent(state *agent.NetworkState, s RouteSpec, table int) bool {
	if state == nil {
		return false
	}
	gw, err := netip.ParseAddr(s.Gateway)
	if err != nil {
		return false
	}
	dst := s.Destination
	if dst == "" {
		dst = defaultRoute(gw.Unmap().Is4())
	}
	for _, rt := range state.Routes {
		if rt.Destination == dst && rt.Gateway == gw.String() && (table == 0 || rt.Table == table) {
			return true
		}
	}
	return false
}

// bridgeReconciler applies network.bridge: the networkd configuration,
// and the firewall, which forwards and masquerades for NAT bridges.
type bridgeReconciler struct{ m *Module }

func (r bridgeReconciler) Plan(ctx context.Context, obj *store.Object[BridgeSpec, BridgeStatus], req reconcile.Request) (reconcile.Plan, error) {
	p, err := r.m.planNetworkd(ctx, req.Read, false)
	if err != nil {
		return reconcile.Plan{}, err
	}
	fw, err := r.m.planFirewall(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: append(p.steps, fw.steps...), Effects: append(p.effects, fw.effects...)}, nil
}

func (r bridgeReconciler) Apply(ctx context.Context, obj *store.Object[BridgeSpec, BridgeStatus], plan reconcile.Plan, ex reconcile.Executor) (BridgeStatus, error) {
	st := obj.Status
	state, applied, held, err := r.m.applyNetworkd(ctx, ex, obj.Generation, &st.Status, r.m.wholeNetworkd)
	if err == nil {
		err = r.m.applyFirewall(ctx, ex, obj.Generation, &st.Status)
	}
	if err == nil && held && obj.Spec.Mode != capabilities.BridgeLAN && obj.Spec.Uplink == "" {
		// Nothing is bridged into it, so it was applied all the same.
		st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, time.Now())
		state, applied = r.m.networkState(ctx), true
	}
	if applied {
		ifc := findInterface(state, obj.Spec.Name)
		st.Present, st.Carrier = ifc != nil, ifc != nil && ifc.Carrier
	}
	if err == nil {
		r.m.refreshFirewall("a bridge changed")
	}
	return st, err
}

// runFirewall renders the firewall from what the store holds when it runs
// and applies it, one apply at a time. A plan is made when its change set
// is, so applying the ruleset it rendered could land after the ruleset of a
// change committed later, taking that change back until the next apply;
// rendered here, the last apply always has every change committed before it
// started, and a change committed after starts another.
func (m *Module) runFirewall(ctx context.Context, ex reconcile.Executor) ([]agent.StepResult, error) {
	m.fwMu.Lock()
	defer m.fwMu.Unlock()
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	p, err := m.planFirewall(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	return ex.Run(ctx, p.steps)
}

// applyFirewall runs the firewall for a resource whose plan applies it,
// saying so in its status when that fails.
func (m *Module) applyFirewall(ctx context.Context, ex reconcile.Executor, generation int64, status *store.Status) error {
	if _, err := m.runFirewall(ctx, ex); err != nil {
		e := i18n.From(err)
		status.Phase, status.Message, status.Code, status.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		status.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, time.Now())
		return e
	}
	return nil
}

// fwPlan is the firewall part of a plan.
type fwPlan struct {
	steps   []agent.Step
	effects []system.Effect
	open    []OpenPort
}

// planFirewall renders the firewall as the request sees it and plans
// applying it: nftables when it isn't there yet, the drop-ins that put
// accounts' slices in the sets their outbound addresses are marked by, the
// ruleset, forwarding for what owners route, filling the sets applying it
// empties, blocked countries' and accounts' slices', and the copy that
// loads at boot, which therefore has the countries in it.
func (m *Module) planFirewall(ctx context.Context, rd store.Reader) (fwPlan, error) {
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return fwPlan{}, err
	}
	in, err := m.firewallInputs(ctx, rd)
	if err != nil {
		return fwPlan{}, err
	}
	policy, open := cfg.firewallPolicy(in)
	policy, patchEffects, err := m.patchFirewall(ctx, policy)
	if err != nil {
		return fwPlan{}, err
	}
	ruleset, err := policy.Render()
	if err != nil {
		return fwPlan{}, err
	}
	p := fwPlan{open: open, effects: patchEffects}
	if man := m.Manifest(); man != nil {
		install, err := modules.InstallSteps(ctx, rd, man, "nftables", modules.Install{})
		if err != nil {
			return fwPlan{}, err
		}
		p.steps = append(p.steps, install...)
	}
	slugs := map[int]string{}
	for _, a := range in.Accounts {
		slugs[a.UID] = a.Slug
	}
	dropIns, outbound := outboundSteps(policy.Outbound, slugs)
	p.steps = append(p.steps, dropIns...)
	p.steps = append(p.steps, agent.ApplyFirewall.Titled("Apply the firewall", agent.ApplyFirewallInput{Ruleset: string(ruleset)}))
	// What the firewall routes is forwarded once the rules that hold it
	// to its interfaces are in place.
	if fwd := routeForwarding(cfg); fwd.IPv4 || fwd.IPv6 {
		p.steps = append(p.steps, EnableForwarding.Titled("Let the server forward what it routes", fwd))
	}
	if cfg.firewall != nil && len(cfg.firewall.Spec.Countries) > 0 {
		p.steps = append(p.steps, SyncCountrySets.Titled("Block the blocked countries", SyncCountrySetsInput{Countries: cfg.firewall.Spec.Countries}))
	}
	p.steps = append(p.steps, outbound)
	p.steps = append(p.steps, agent.PersistFirewall.Titled("Keep the firewall across reboots", agent.Empty{}))
	for _, o := range open {
		p.effects = append(p.effects, system.Effect{Type: system.EffectPort, Action: "open", Target: o.Protocol + "/" + o.Ports, Detail: o.Description})
	}
	return p, nil
}

// firewallInputs reads what the firewall depends on besides the module's
// resources: modules and their states, accounts, and where the panel
// listens.
func (m *Module) firewallInputs(ctx context.Context, rd store.Reader) (firewallInputs, error) {
	in := firewallInputs{PanelPort: 8443}
	if svc := m.services(); svc != nil {
		in.PanelPort = panelPort(svc.Config.Panel.Listen)
		in.PanelFrom = svc.Config.Panel.AllowFrom
	}
	accounts, err := accountUsers(ctx, rd)
	if err != nil {
		return in, err
	}
	in.Accounts = accounts
	states := map[string]modules.State{}
	q := store.Query{Limit: store.MaxLimit}
	for {
		page, next, err := modules.Kind.List(ctx, rd, q)
		if err != nil {
			return in, err
		}
		for _, mod := range page {
			states[mod.Spec.Module] = mod.Status.State
		}
		if next == "" {
			break
		}
		q.Cursor = next
	}
	for _, mod := range m.registered() {
		man := mod.Manifest()
		// The network module's own ports are SSH and the panel, which the
		// firewall opens on the ports they are configured on.
		if man == nil || len(man.Ports) == 0 || man.ID == "network" {
			continue
		}
		in.Modules = append(in.Modules, moduleState{ID: man.ID, Name: man.Name, Active: states[man.ID] == modules.StateActive, Ports: man.Ports})
	}
	return in, nil
}

// registered lists the modules the panel has.
func (m *Module) registered() []modules.Module {
	if svc := m.services(); svc != nil && svc.Modules != nil {
		return svc.Modules.Registry().All()
	}
	return modules.Default().All()
}

// firewallReconciler applies network.firewall.
type firewallReconciler struct{ m *Module }

func (r firewallReconciler) Plan(ctx context.Context, obj *store.Object[FirewallSpec, FirewallStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		// The firewall is never taken down; deleting it is refused before
		// this, so all that is left is to let the resource go.
		return reconcile.Plan{}, nil
	}
	p, err := r.m.planFirewall(ctx, req.Read)
	return reconcile.Plan{Steps: p.steps, Effects: p.effects}, err
}

func (r firewallReconciler) Apply(ctx context.Context, obj *store.Object[FirewallSpec, FirewallStatus], plan reconcile.Plan, ex reconcile.Executor) (FirewallStatus, error) {
	st := obj.Status
	var results []agent.StepResult
	var err error
	if !obj.Deleted() {
		results, err = r.m.runFirewall(ctx, ex)
	}
	now := time.Now()
	st.ObservedGeneration = obj.Generation
	if err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
		return st, err
	}
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, now)
	if obj.Deleted() {
		return st, nil
	}
	st.Jails = obj.Spec.jails()
	// What is open is worked out again from the store, which now holds
	// what the plan was made from.
	if svc := r.m.services(); svc != nil {
		if cfg, err := loadConfig(ctx, svc.Store); err == nil {
			if in, err := r.m.firewallInputs(ctx, svc.Store); err == nil {
				_, st.Open = cfg.firewallPolicy(in)
			}
		}
	}
	countries := st.Countries
	if latest, ok := latestStatus(ctx, r.m, Firewall, obj.ID); ok && latest.Countries != nil {
		countries = latest.Countries
	}
	if countries == nil {
		countries = &CountryData{}
	}
	for _, res := range results {
		if res.Step.Op != SyncCountrySets.Name() {
			continue
		}
		var out SyncCountrySetsResult
		if json.Unmarshal(res.Output, &out) == nil {
			countries.Blocked, countries.Missing = out.Blocked, out.Missing
			if t, err := time.Parse(time.RFC3339, out.UpdatedAt); err == nil {
				countries.UpdatedAt = &t
			}
		}
	}
	if len(obj.Spec.Countries) == 0 {
		countries.Blocked, countries.Missing = nil, nil
	}
	st.Countries = countries
	return st, nil
}

func (r firewallReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Firewall.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	switch req.Action {
	case ActionBan:
		var in BanInput
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, i18n.ErrBadRequest.Wrap(err, "reason", err.Error())
		}
		p, ok := parseAddrOrPrefix(strings.TrimSpace(in.Address))
		if !ok || !banable(p) {
			return reconcile.ActionPlan{}, i18n.Invalid(ErrBadBan.New("address", in.Address).At("input.address"))
		}
		if protectedBy(p, obj.Spec.Allow) || protectedBy(p, obj.Spec.Bans.Ignore) {
			return reconcile.ActionPlan{}, ErrAllowed.New("address", in.Address)
		}
		value := banValue(p)
		d := manualBanTime
		if in.Seconds > 0 {
			d = time.Duration(in.Seconds) * time.Second
		}
		ref := system.FirewallSet("ban_"+JailManual, p.Addr().Is6())
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
			BanNetwork.Titled("Ban "+value, BanNetworkInput{Set: ref, Address: value, Timeout: d}),
		}}}, nil
	case ActionUnban:
		var in UnbanInput
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, i18n.ErrBadRequest.Wrap(err, "reason", err.Error())
		}
		if _, ok := parseAddrOrPrefix(strings.TrimSpace(in.Address)); !ok {
			return reconcile.ActionPlan{}, i18n.Invalid(ErrBadBan.New("address", in.Address).At("input.address"))
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
			Unban.Titled("Lift the ban of "+in.Address, UnbanAddressInput{Address: strings.TrimSpace(in.Address)}),
		}}}, nil
	case ActionRefreshCountries:
		steps := []agent.Step{RefreshCountryData.Titled("Download the countries' address lists", agent.Empty{})}
		if len(obj.Spec.Countries) > 0 {
			steps = append(steps, SyncCountrySets.Titled("Block the blocked countries", SyncCountrySetsInput{Countries: obj.Spec.Countries}),
				agent.PersistFirewall.Titled("Keep the firewall across reboots", agent.Empty{}))
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps}}, nil
	}
	return reconcile.ActionPlan{}, fmt.Errorf("network: network.firewall has no action %q", req.Action)
}

func (r firewallReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	switch req.Action {
	case ActionBan:
		var in BanInput
		if err := json.Unmarshal(req.Input, &in); err == nil {
			p, _ := parseAddrOrPrefix(strings.TrimSpace(in.Address))
			d := manualBanTime
			if in.Seconds > 0 {
				d = time.Duration(in.Seconds) * time.Second
			}
			r.m.bans.recordManual(ctx, p, d, in.Reason)
		}
	case ActionUnban:
		var in UnbanInput
		if err := json.Unmarshal(req.Input, &in); err == nil {
			if p, ok := parseAddrOrPrefix(strings.TrimSpace(in.Address)); ok {
				r.m.bans.forget(ctx, p)
			}
		}
	case ActionRefreshCountries:
		r.m.refreshFirewall("country lists downloaded")
	}
	return nil, nil
}

// banable reports whether an address or network may be banned: not the
// whole internet, the server itself or link-local addresses.
func banable(p netip.Prefix) bool {
	a := p.Addr()
	if a.IsLoopback() || a.IsUnspecified() || a.IsLinkLocalUnicast() || a.IsMulticast() {
		return false
	}
	if a.Is4() {
		return p.Bits() >= 8
	}
	return p.Bits() >= 16
}

// protectedBy reports whether an address or network is inside one of the
// listed networks, which are never banned.
func protectedBy(p netip.Prefix, list []string) bool {
	for _, s := range list {
		if q, ok := parseAddrOrPrefix(s); ok && q.Overlaps(p) && q.Bits() <= p.Bits() {
			return true
		}
	}
	return false
}

// openingReconciler applies network.opening by applying the firewall.
type openingReconciler struct{ m *Module }

func (r openingReconciler) Plan(ctx context.Context, obj *store.Object[OpeningSpec, OpeningStatus], req reconcile.Request) (reconcile.Plan, error) {
	p, err := r.m.planFirewall(ctx, req.Read)
	return reconcile.Plan{Steps: p.steps, Effects: p.effects}, err
}

func (r openingReconciler) Apply(ctx context.Context, obj *store.Object[OpeningSpec, OpeningStatus], plan reconcile.Plan, ex reconcile.Executor) (OpeningStatus, error) {
	st := obj.Status
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, time.Now())
	st.ObservedGeneration = obj.Generation
	err := r.m.applyFirewall(ctx, ex, obj.Generation, &st.Status)
	if err != nil {
		return st, err
	}
	r.m.refreshFirewall("an opening changed")
	// Routes kept for an owner that has moved to another server since are
	// in no firewall, which the opening says rather than standing ready.
	if svc := r.m.services(); svc != nil && !obj.Deleted() {
		elsewhere, err := routesElsewhere(ctx, svc.Store, obj.Spec)
		if err != nil {
			return st, err
		}
		if elsewhere {
			e := ErrRouteElsewhere.New()
			st.Phase, st.Message, st.Code = store.PhaseDegraded, e.Message, e.Code
			st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "Degraded", Message: e.Message, Code: e.Code, ObservedGeneration: obj.Generation}, time.Now())
		}
	}
	return st, nil
}

// settingsReconciler applies network.settings: the host name, and the
// fully qualified name in /etc/hosts.
type settingsReconciler struct{ m *Module }

func (r settingsReconciler) Plan(ctx context.Context, obj *store.Object[SettingsSpec, SettingsStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	s := obj.Spec
	// Without a domain the full name is the host name alone, which is what
	// SetHostsName sets when it's given no full name.
	names := SetHostsNameInput{Hostname: s.Hostname}
	if s.Domain != "" {
		names.FQDN = s.Hostname + "." + s.Domain
	}
	return reconcile.Plan{Steps: []agent.Step{
		agent.SetHostname.Titled("Set the host name", agent.HostnameInput{Name: s.Hostname}),
		SetHostsName.Titled("Set the server's full name", names),
	}}, nil
}

func (r settingsReconciler) Apply(ctx context.Context, obj *store.Object[SettingsSpec, SettingsStatus], plan reconcile.Plan, ex reconcile.Executor) (SettingsStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	// What the network watchers recorded meanwhile, such as a change that
	// was kept, comes from the store, read last, rather than from the
	// request's copy.
	if latest, ok := latestStatus(ctx, r.m, Settings, obj.ID); ok {
		st.Confirmed, st.ConfirmedAt = latest.Confirmed, latest.ConfirmedAt
		st.RolledBack, st.RolledBackAt, st.Undone = latest.RolledBack, latest.RolledBackAt, latest.Undone
		st.Mail = latest.Mail
	}
	if err == nil && !obj.Deleted() {
		st.FQDN = obj.Spec.Hostname
		if obj.Spec.Domain != "" {
			st.FQDN += "." + obj.Spec.Domain
		}
	}
	return st, err
}

func (r settingsReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != ActionApplyAgain {
		return reconcile.ActionPlan{}, fmt.Errorf("network: network.settings has no action %q", req.Action)
	}
	p, err := r.m.planNetworkd(ctx, req.Read, true)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: p.steps, Effects: p.effects}}, nil
}

func (r settingsReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	// The configuration was applied again, so it isn't the one that was
	// rolled back any more, whatever its time to be kept brings.
	if err := r.m.setSettingsStatus(ctx, "outcome", func(st *SettingsStatus) { st.RolledBack, st.RolledBackAt, st.Undone = "", nil, false }); err != nil {
		return nil, err
	}
	r.m.enqueueNetwork("the network configuration was applied again")
	return nil, nil
}

// failoverReconciler checks a failover provider account.
type failoverReconciler struct{ m *Module }

func (r failoverReconciler) Plan(ctx context.Context, obj *store.Object[FailoverProviderSpec, FailoverProviderStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r failoverReconciler) Apply(ctx context.Context, obj *store.Object[FailoverProviderSpec, FailoverProviderStatus], plan reconcile.Plan, ex reconcile.Executor) (FailoverProviderStatus, error) {
	st := obj.Status
	st.ObservedGeneration = obj.Generation
	now := time.Now()
	if obj.Deleted() {
		return st, nil
	}
	addrs, err := r.m.failoverAddresses(ctx, obj, r.m.secretsReader())
	if err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ProviderFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
		return st, err
	}
	st.Addresses, st.CheckedAt = addrs, &now
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Checked", ObservedGeneration: obj.Generation}, now)
	return st, nil
}

func (r failoverReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != ActionRefresh {
		return reconcile.ActionPlan{}, fmt.Errorf("network: network.failover_provider has no action %q", req.Action)
	}
	return reconcile.ActionPlan{}, nil
}

func (r failoverReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := FailoverProvider.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	addrs, err := r.m.failoverAddresses(ctx, obj, req.Secrets)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if err := r.m.updateStatus(ctx, obj.ID, func(raw json.RawMessage) (any, error) {
		var st FailoverProviderStatus
		_ = json.Unmarshal(raw, &st)
		st.Addresses, st.CheckedAt = addrs, &now
		return st, nil
	}); err != nil {
		return nil, err
	}
	return addrs, nil
}

// reconcilers returns the module's reconcilers.
func (m *Module) reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(Settings, settingsReconciler{m}),
		reconcile.Typed(Interface, interfaceReconciler{m}),
		reconcile.Typed(Address, addressReconciler{m}),
		reconcile.Typed(Route, routeReconciler{m}),
		reconcile.Typed(Bridge, bridgeReconciler{m}),
		reconcile.Typed(Firewall, firewallReconciler{m}),
		reconcile.Typed(Opening, openingReconciler{m}),
		reconcile.Typed(FailoverProvider, failoverReconciler{m}),
	}
}

// latestStatus reads a resource's status as the store holds it now, for
// the fields that work outside the reconciler writes, such as checks.
func latestStatus[S, T any](ctx context.Context, m *Module, kind *store.KindOf[S, T], id store.ID) (T, bool) {
	var zero T
	svc := m.services()
	if svc == nil {
		return zero, false
	}
	obj, err := kind.Get(ctx, svc.Store, id)
	if err != nil {
		return zero, false
	}
	return obj.Status, true
}

// errNoServices is what work that needs the panel answers before the
// module has its services.
var errNoServices = errors.New("network: the module isn't started")

// contains reports whether a string list has a value, ignoring case.
func containsFold(list []string, v string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, v) })
}
