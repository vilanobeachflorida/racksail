package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// dataMount is the filesystem accounts' data is kept on, whose room
// placement weighs.
const dataMount = "/srv/racksail"

// listServers lists the cluster's servers, those being removed included.
func listServers(ctx context.Context, rd store.Reader) ([]*store.Object[ServerSpec, ServerStatus], error) {
	var out []*store.Object[ServerSpec, ServerStatus]
	q := store.Query{Limit: store.MaxLimit}
	for {
		objs, next, err := Server.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		out = append(out, objs...)
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// readerOf is the store as a change set being planned leaves it, or the
// store itself.
func readerOf(ctx context.Context, svc *modules.Services) store.Reader {
	if rd, ok := store.ReaderFrom(ctx); ok {
		return rd
	}
	if svc == nil || svc.Store == nil {
		return nil
	}
	return svc.Store
}

// agentOf returns the client of a server's agent: the panel's own for an
// empty ID, and the hub's connections for the others.
func (m *Module) agentOf(ctx context.Context, server store.ID) (agent.Client, error) {
	svc := m.services()
	if svc == nil {
		return nil, ErrHubUnavailable.New("reason", "the cluster module hasn't started")
	}
	if server == "" {
		return svc.Agent, nil
	}
	s, err := Server.Get(ctx, svc.Store, server)
	if err != nil {
		return nil, ErrNoServer.New("server", string(server))
	}
	if s.Status.JoinedAt == nil {
		return nil, ErrServerOffline.New("server", s.Spec.Name)
	}
	// A server whose release, or whose agent's protocol, doesn't work with
	// the panel's gets no work, which could mean something else there than
	// here, until it is upgraded; only upgrading it reaches it then.
	if !upgrading(ctx) && (s.Status.Skew == SkewUnsupported || s.Status.Skew == SkewAhead) {
		_, reason := SkewOf(updates.Build().Version, s.Status.Version, s.Status.Protocol)
		return nil, ErrSkew.New("server", s.Spec.Name, "version", s.Status.Version, "panel", updates.Build().Version, "reason", reason)
	}
	h, _ := m.running()
	if h == nil {
		if h, _, err = m.ensureHub(ctx); err != nil {
			return nil, err
		}
	}
	return m.clientOf(h, server), nil
}

// upgradeCall marks the context of an upgrade, which reaches a server
// whatever release it runs.
type upgradeCall struct{}

func upgrading(ctx context.Context) bool {
	ok, _ := ctx.Value(upgradeCall{}).(bool)
	return ok
}

// online reports whether a server's agent keeps connections open to the
// hub, and when it last opened one.
func (m *Module) online(server store.ID) (bool, *time.Time) {
	h, _ := m.running()
	if h == nil {
		return false, nil
	}
	for _, c := range h.Connected() {
		if c.Server == string(server) {
			seen := c.LastSeen.UTC()
			// Each call takes a connection, which the agent replaces at once,
			// so a server that just answered may have none idle for a moment.
			return c.Idle > 0 || time.Since(seen) < 15*time.Second, &seen
		}
	}
	return false, nil
}

// panelCandidate is the panel's own server as placement sees it.
func (m *Module) panelCandidate(ctx context.Context) Candidate {
	c := Candidate{Name: "panel", Panel: true, Online: true, Skew: SkewSame}
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return c
	}
	if facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{}); err == nil && facts.Hostname != "" {
		c.Name = facts.Hostname
	}
	st := ServerStatus{}
	measure(ctx, svc.Agent, &st)
	c.MemoryBytes, c.MemoryAvailableBytes, c.DiskBytes, c.DiskFreeBytes = st.MemoryBytes, st.MemoryAvailableBytes, st.DiskBytes, st.DiskFreeBytes
	return c
}

// measure reads a server's machine and capacity into its status.
func measure(ctx context.Context, client agent.Client, st *ServerStatus) error {
	facts, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return err
	}
	st.Arch, st.CPU, st.KVM = facts.Arch, facts.CPU.Model, facts.KVM
	st.CPUs = max(facts.CPU.Threads, facts.CPU.Cores)
	if st.Hostname == "" {
		st.Hostname = facts.Hostname
	}
	metrics, err := agent.GetMetrics.Call(ctx, client, agent.MetricsInput{}, agent.CallOptions{})
	if err != nil {
		return err
	}
	sys := metrics.System
	st.Load = sys.Load.One
	if sys.CPUs > 0 {
		st.CPUs = sys.CPUs
	}
	st.MemoryBytes, st.MemoryAvailableBytes = sys.Memory.TotalBytes, sys.Memory.AvailableBytes
	if st.MemoryBytes == 0 {
		st.MemoryBytes = facts.MemoryBytes
	}
	// The filesystem that holds accounts' data, or the root's.
	best := -1
	for i, fs := range sys.Filesystems {
		switch {
		case fs.Mount == dataMount:
			best = i
		case fs.Mount == "/" && best < 0:
			best = i
		}
	}
	if best >= 0 {
		st.DiskBytes, st.DiskFreeBytes = sys.Filesystems[best].SizeBytes, sys.Filesystems[best].FreeBytes
	}
	now := time.Now().UTC()
	st.CheckedAt = &now
	return nil
}

// versionOf asks a server's agent which release it runs.
func versionOf(ctx context.Context, client agent.Client) string {
	health, _ := healthOf(ctx, client)
	return health.Version
}

// healthOf asks a server's agent which release it runs and which version of
// the agent protocol it speaks, and false when it doesn't say.
func healthOf(ctx context.Context, client agent.Client) (agent.Health, bool) {
	if h, ok := client.(interface {
		Health(ctx context.Context) (agent.Health, error)
	}); ok {
		if health, err := h.Health(ctx); err == nil {
			return health, true
		}
	}
	return agent.Health{}, false
}

// serverReconciler keeps the hub running while the cluster has servers,
// reads each server's health and capacity, and cuts a removed server off.
type serverReconciler struct{ m *Module }

func (r *serverReconciler) Plan(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus], req reconcile.Request) (reconcile.Plan, error) {
	// The servers' agents are reached through the hub; nothing is written
	// on the panel's own server.
	return reconcile.Plan{}, nil
}

func (r *serverReconciler) Apply(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus], plan reconcile.Plan, ex reconcile.Executor) (ServerStatus, error) {
	m := r.m
	st := obj.Status
	svc := m.services()
	if svc != nil {
		// The hub may have recorded the join since this reconcile read the
		// server.
		if fresh, err := Server.Get(ctx, svc.Store, obj.ID); err == nil && fresh.Status.JoinedAt != nil {
			st.JoinedAt, st.Hostname = fresh.Status.JoinedAt, fresh.Status.Hostname
		}
	}
	if obj.Deleted() {
		if h, _ := m.running(); h != nil {
			// The server's firewall stops letting the others in while its
			// agent still answers.
			if on, _ := m.online(obj.ID); on && len(st.Peers) > 0 {
				callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				unpeer(callCtx, m.clientOf(h, obj.ID), st.Peers)
				cancel()
			}
			h.Remove(string(obj.ID))
			m.forget(obj.ID)
		}
		m.closeEdges(obj.ID)
		if svc != nil && obj.Spec.JoinToken != "" {
			ref := secrets.Ref(obj.Spec.JoinToken)
			if id, _, err := ref.Parse(); err == nil && id == obj.ID {
				_ = svc.Secrets.Delete(ctx, ref)
			}
		}
		m.stopHubWhenIdle(ctx, obj.ID)
		return st, nil
	}
	if _, _, err := m.ensureHub(ctx); err != nil {
		st.Status.Phase, st.Status.Message = store.PhaseDegraded, err.Error()
		st.Status.ObservedGeneration = obj.Generation
		return st, nil
	}
	_, expires, hasToken := tokenOf(ctx, svc, obj)
	st.TokenExpires = nil
	if hasToken && st.JoinedAt == nil {
		st.TokenExpires = &expires
	}
	wasOnline := st.Online
	st.Online, st.LastSeen = false, nil
	if st.JoinedAt != nil {
		st.Online, st.LastSeen = m.online(obj.ID)
	}
	counts, err := accountCounts(ctx, svc.Store)
	if err == nil {
		st.Accounts = counts[obj.ID]
	}
	st.Status.ObservedGeneration = obj.Generation
	switch {
	case st.JoinedAt == nil && hasToken && time.Now().After(expires):
		st.Status.Phase, st.Status.Message = store.PhaseDegraded, "The join token expired before the server joined. Give it a new one."
	case st.JoinedAt == nil && hasToken:
		st.Status.Phase, st.Status.Message = store.PhasePending, "Waiting for the server to join with its token."
	case st.JoinedAt == nil:
		st.Status.Phase, st.Status.Message = store.PhasePending, "The server needs a join token before it can join."
	case !st.Online:
		st.Status.Phase, st.Status.Message = store.PhaseDegraded, "The server's agent isn't connected to the panel."
		if wasOnline {
			m.publish(ctx, EventOffline, obj, "The server "+obj.Spec.Name+" stopped answering.", ServerData{Server: obj.ID, Name: obj.Spec.Name})
		}
	default:
		client, err := m.agentOf(context.WithValue(ctx, upgradeCall{}, true), obj.ID)
		if err == nil {
			callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err = measure(callCtx, client, &st)
			if health, ok := healthOf(callCtx, client); ok && health.Version != "" {
				st.Version, st.Protocol = health.Version, health.Protocol
			}
			cancel()
		}
		skew, reason := SkewOf(updates.Build().Version, st.Version, st.Protocol)
		st.Skew = skew
		switch {
		case err != nil:
			st.Status.Phase, st.Status.Message = store.PhaseDegraded, "The panel couldn't read the server: "+err.Error()
		case skew == SkewUnsupported || skew == SkewAhead:
			st.Status.Phase, st.Status.Message = store.PhaseDegraded, "Its Racksail release doesn't work with the panel's: "+reason+"."
		default:
			st.Status.Phase, st.Status.Message = store.PhaseReady, ""
			if !wasOnline {
				m.publish(ctx, EventOnline, obj, "The server "+obj.Spec.Name+" answers.", ServerData{Server: obj.ID, Name: obj.Spec.Name})
			}
			callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if err := m.peer(callCtx, client, obj.ID, &st); err != nil && svc.Log != nil {
				svc.Log.Warn("letting the cluster's servers through a server's firewall", "server", obj.Spec.Name, "error", err)
			}
			cancel()
		}
	}
	return st, nil
}

// peerAddrs are the addresses a server's firewall lets reach the cluster's
// ports: those of every other joined server and of the panel's own.
func (m *Module) peerAddrs(ctx context.Context, self store.ID) []netip.Addr {
	svc := m.services()
	out := m.serverAddrs(ctx, "")
	servers, err := listServers(ctx, svc.Store)
	if err != nil {
		return out
	}
	for _, s := range servers {
		if s.ID == self || s.Deleted() || s.Status.JoinedAt == nil {
			continue
		}
		out = append(out, m.serverAddrs(ctx, s.ID)...)
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return slices.Compact(out)
}

// peer lets the cluster's other servers reach a joined server's cluster
// ports (system.ClusterPorts), and nothing else of it: their addresses go
// into the cluster sets of Racksail's ruleset there, which only the
// cluster fills and whose rules accept those ports alone, and those of
// servers that left come out again. A server without Racksail's firewall
// has nothing to open.
func (m *Module) peer(ctx context.Context, client agent.Client, self store.ID, st *ServerStatus) error {
	want := m.peerAddrs(ctx, self)
	wanted := make([]string, 0, len(want))
	for _, a := range want {
		wanted = append(wanted, a.String())
	}
	for _, v6 := range []bool{false, true} {
		set := system.FirewallSet(clusterSet, v6)
		list, err := agent.ListFirewallElements.Call(ctx, client, agent.SetRefInput{Set: set}, agent.CallOptions{})
		if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
			st.Peers = nil
			return nil
		}
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for _, e := range list.Elements {
			have[e.Value] = true
		}
		var add, drop []system.SetElement
		for _, a := range want {
			if a.Is6() == v6 && !have[a.String()] {
				add = append(add, system.SetElement{Value: a.String()})
			}
		}
		for v := range have {
			if !slices.Contains(wanted, v) {
				drop = append(drop, system.SetElement{Value: v})
			}
		}
		if len(add) > 0 {
			if _, err := agent.AddFirewallElements.Call(ctx, client, agent.SetElementsInput{Set: set, Elements: add}, agent.CallOptions{}); err != nil {
				return err
			}
		}
		if len(drop) > 0 {
			slices.SortFunc(drop, func(a, b system.SetElement) int { return strings.Compare(a.Value, b.Value) })
			if _, err := agent.DeleteFirewallElements.Call(ctx, client, agent.SetElementsInput{Set: set, Elements: drop}, agent.CallOptions{}); err != nil {
				return err
			}
		}
	}
	st.Peers = wanted
	return nil
}

// clusterSet names the sets of Racksail's ruleset the cluster keeps its
// servers' addresses in.
const clusterSet = "cluster"

// unpeer empties a leaving server's cluster sets, as far as its agent
// still lets it.
func unpeer(ctx context.Context, client agent.Client, peers []string) {
	for _, v6 := range []bool{false, true} {
		var drop []system.SetElement
		for _, v := range peers {
			if a, err := netip.ParseAddr(v); err == nil && a.Is6() == v6 {
				drop = append(drop, system.SetElement{Value: v})
			}
		}
		if len(drop) > 0 {
			_, _ = agent.DeleteFirewallElements.Call(ctx, client, agent.SetElementsInput{Set: system.FirewallSet(clusterSet, v6), Elements: drop}, agent.CallOptions{})
		}
	}
}

// PlanAction implements reconcile.ActionPlanner. The server's actions work
// from the panel through the server's agent, so the plan has no steps on
// the panel's own server; an upgrade lists what it does on the other.
func (r *serverReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != "upgrade" {
		return reconcile.ActionPlan{}, nil
	}
	obj, err := Server.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	panel := updates.Build().Version
	want, err := updates.ParseVersion(panel)
	if err != nil {
		return reconcile.ActionPlan{}, ErrUpgrade.New("server", obj.Spec.Name, "reason", "the panel runs a development build, which only a release can be upgraded to")
	}
	if obj.Status.JoinedAt == nil {
		return reconcile.ActionPlan{}, ErrServerOffline.New("server", obj.Spec.Name)
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: upgradeEffects(obj.ID, want.String())}}, nil
}

// upgradeEffects is what upgrading a server to a release does there.
func upgradeEffects(server store.ID, version string) []system.Effect {
	srv := string(server)
	return []system.Effect{
		{Type: system.EffectDownload, Action: "download", Target: "racksail", Detail: version,
			Source: "the release's signed binary for the server's architecture", Server: srv},
		{Type: system.EffectStorage, Action: "snapshot", Target: updates.SnapshotLabel(updates.LabelServer, version), Server: srv},
		{Type: system.EffectFile, Action: "replace", Target: updates.Binaries[0], Detail: version, Server: srv},
		{Type: system.EffectService, Action: "restart", Target: system.AgentUnit, Server: srv},
	}
}

// ApplyAction implements reconcile.ActionApplier.
func (r *serverReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Server.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	switch req.Action {
	case "refresh":
		r.m.svcEnqueue(ctx, obj.ID)
		return nil, nil
	case "upgrade":
		return r.m.upgrade(ctx, obj)
	}
	return nil, errors.New("unknown action " + req.Action)
}

// svcEnqueue has a server reconciled again, which reads it anew.
func (m *Module) svcEnqueue(ctx context.Context, id store.ID) {
	if svc := m.services(); svc != nil && svc.Modules != nil {
		svc.Modules.Enqueue(id, "checked by hand")
	}
}

// stopHubWhenIdle stops the hub once no server is left but the one going.
func (m *Module) stopHubWhenIdle(ctx context.Context, going store.ID) {
	svc := m.services()
	if svc == nil {
		return
	}
	servers, err := listServers(ctx, svc.Store)
	if err != nil {
		return
	}
	for _, s := range servers {
		if s.ID != going && !s.Deleted() {
			return
		}
	}
	m.stopHub()
}

// placementReconciler says where the next account would go.
type placementReconciler struct{ m *Module }

func (r *placementReconciler) Plan(ctx context.Context, obj *store.Object[PlacementSpec, PlacementStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *placementReconciler) Apply(ctx context.Context, obj *store.Object[PlacementSpec, PlacementStatus], plan reconcile.Plan, ex reconcile.Executor) (PlacementStatus, error) {
	st := obj.Status
	st.Status.ObservedGeneration = obj.Generation
	if obj.Deleted() {
		return st, nil
	}
	svc := r.m.services()
	st.Next, st.NextName, st.Eligible = "", "", 0
	cands, err := r.m.candidates(ctx, svc.Store)
	if err != nil {
		return st, err
	}
	ranked := Rank(obj.Spec, RoleWeb, cands)
	for _, c := range ranked {
		if c.Eligible {
			st.Eligible++
		}
	}
	if len(ranked) > 0 && ranked[0].Eligible {
		st.Next, st.NextName = ranked[0].ID, ranked[0].Name
		st.Status.Phase, st.Status.Message = store.PhaseReady, ""
	} else {
		st.Status.Phase, st.Status.Message = store.PhaseDegraded, "No server can take new accounts now."
	}
	return st, nil
}

// servers is cluster.servers.
type servers struct{ m *Module }

var (
	_ capabilities.ClusterServers   = (*servers)(nil)
	_ capabilities.ClusterPlacement = (*servers)(nil)
	_ capabilities.ClusterAddresses = (*servers)(nil)
	_ capabilities.ClusterStandby   = (*servers)(nil)
)

// Paired implements capabilities.ClusterStandby, by the pairs rd has, so a
// change planned with a pair's removal finds it gone.
func (c *servers) Paired(ctx context.Context, rd store.Reader, a, b store.ID) (bool, error) {
	if a == b {
		return false, nil
	}
	if rd == nil {
		svc := c.m.services()
		if svc == nil || svc.Store == nil {
			return false, nil
		}
		rd = svc.Store
	}
	q := store.Query{Limit: store.MaxLimit}
	for {
		pairs, next, err := Standby.List(ctx, rd, q)
		if err != nil {
			return false, err
		}
		for _, p := range pairs {
			if p.Deleted() {
				continue
			}
			if (p.Spec.Primary == a && p.Spec.Standby == b) || (p.Spec.Primary == b && p.Spec.Standby == a) {
				return true, nil
			}
		}
		if next == "" {
			return false, nil
		}
		q.Cursor = next
	}
}

// Place implements capabilities.ClusterPlacement.
func (c *servers) Place(ctx context.Context, rd store.Reader, r *store.Resource) (store.ID, error) {
	return c.m.place(ctx, rd, r)
}

// Servers implements capabilities.ClusterServers.
func (c *servers) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	m := c.m
	svc := m.services()
	if rd == nil && svc != nil {
		rd = svc.Store
	}
	own := capabilities.ClusterServer{Name: "panel", Online: true, Roles: slices.Clone(Roles)}
	if svc != nil && svc.Agent != nil {
		if facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{}); err == nil {
			own.Name, own.Arch, own.KVM, own.CPU = facts.Hostname, facts.Arch, facts.KVM, facts.CPU.Model
		}
		if state, err := agent.GetNetworkState.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{}); err == nil {
			own.Address = clusterAddress(state.Interfaces)
		}
	}
	out := []capabilities.ClusterServer{own}
	list, err := listServers(ctx, rd)
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		if s.Deleted() || s.Status.JoinedAt == nil {
			continue
		}
		cs := capabilities.ClusterServer{ID: s.ID, Name: s.Spec.Name, Roles: slices.Clone(s.Spec.Roles),
			Arch: s.Status.Arch, KVM: s.Status.KVM, CPU: s.Status.CPU}
		cs.Online, _ = m.online(s.ID)
		if a, err := netip.ParseAddr(s.Spec.Address); err == nil {
			cs.Address = a
		}
		out = append(out, cs)
	}
	return out, nil
}

// panelAddress is the panel's own address the other servers reach it at,
// or the zero address when the panel's agent doesn't say.
func (m *Module) panelAddress(ctx context.Context) netip.Addr {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return netip.Addr{}
	}
	state, err := agent.GetNetworkState.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return netip.Addr{}
	}
	return clusterAddress(state.Interfaces)
}

// panelPrivate reports whether the panel has an address on a private
// network, which servers on one reach it at.
func (m *Module) panelPrivate(ctx context.Context) bool {
	a := m.panelAddress(ctx)
	return a.IsValid() && a.IsPrivate()
}

// clusterAddress is the panel's own address the other servers reach it
// at: its first private address, or else its first other one.
func clusterAddress(ifaces []system.Interface) netip.Addr {
	var first netip.Addr
	for _, nic := range ifaces {
		if nic.Type == "loopback" {
			continue
		}
		for _, addr := range nic.Addresses {
			p, err := netip.ParsePrefix(addr.CIDR)
			if err != nil {
				continue
			}
			a := p.Addr()
			if a.IsLoopback() || a.IsLinkLocalUnicast() {
				continue
			}
			if a.IsPrivate() {
				return a
			}
			if !first.IsValid() {
				first = a
			}
		}
	}
	return first
}

// Agent implements capabilities.ClusterServers.
func (c *servers) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	return c.m.agentOf(ctx, server)
}

// AccountAddresses implements capabilities.ClusterAddresses, for the
// records of an account that runs on a server of the cluster. The records
// of a standby pair's primary's accounts point at the pair's failover
// address when it fails over by moving one, so they follow it to the
// standby and back.
func (c *servers) AccountAddresses(ctx context.Context, rd store.Reader, account store.ID) ([]netip.Addr, bool, error) {
	acct, err := rd.Get(ctx, account)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil || acct.Server == "" {
		return nil, false, err
	}
	if a, ok, err := c.failoverAddress(ctx, rd, account, acct.Server); err != nil || ok {
		if err != nil {
			return nil, false, err
		}
		return []netip.Addr{a}, true, nil
	}
	s, err := Server.Get(ctx, rd, acct.Server)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var out []netip.Addr
	for _, v := range s.Spec.PublicAddresses {
		if a, err := netip.ParseAddr(v); err == nil {
			out = append(out, a)
		}
	}
	if a, err := netip.ParseAddr(s.Spec.Address); err == nil && len(out) == 0 {
		out = append(out, a)
	}
	return out, len(out) > 0, nil
}

// failoverAddress is the failover address of a standby pair that fails
// over by moving it, for an account on server, while the address is placed
// there too: on the primary, for each of its accounts, until a failover
// moves it to the standby with them, and back. The standby's own accounts
// keep the standby's addresses, which stay theirs once it fails back.
func (c *servers) failoverAddress(ctx context.Context, rd store.Reader, account, server store.ID) (netip.Addr, bool, error) {
	pairs, _, err := Standby.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return netip.Addr{}, false, err
	}
	for _, p := range pairs {
		f := p.Spec.Failover
		if p.Deleted() || f.Method != FailoverFloatingIP || f.Address == "" {
			continue
		}
		if p.Spec.Primary != server && (p.Spec.Standby != server || !slices.Contains(p.Status.Resources, account)) {
			continue
		}
		r, err := rd.Get(ctx, f.Address)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return netip.Addr{}, false, err
		}
		if r.Deleted() || r.Server != server {
			continue
		}
		svc := c.m.services()
		if svc == nil || svc.Capabilities == nil {
			continue
		}
		addrs, err := capabilities.Addresses.Get(svc.Capabilities)
		if err != nil {
			continue
		}
		list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{})
		if err != nil {
			return netip.Addr{}, false, err
		}
		for _, a := range list {
			if a.ID == f.Address && a.Reached().IsValid() {
				return a.Reached(), true, nil
			}
		}
	}
	return netip.Addr{}, false, nil
}

// Moved implements capabilities.ClusterServers: it places the resource on
// the server, so its reconciles and agent steps go there from now on.
func (c *servers) Moved(ctx context.Context, resource, server store.ID) error {
	m := c.m
	svc := m.services()
	if svc == nil {
		return ErrHubUnavailable.New("reason", "the cluster module hasn't started")
	}
	if server != "" {
		s, err := Server.Get(ctx, svc.Store, server)
		if err != nil || s.Deleted() || s.Status.JoinedAt == nil {
			return ErrNoServer.New("server", string(server))
		}
	}
	var moved *store.Resource
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "module:cluster"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, resource)
		if err != nil {
			return err
		}
		if r.Server == server {
			return nil
		}
		r.Server = server
		if err := tx.Update(ctx, r); err != nil {
			return err
		}
		moved = r
		return nil
	})
	if err != nil || moved == nil {
		return err
	}
	if svc.Events != nil {
		raw, _ := json.Marshal(MovedData{Resource: moved.ID, Server: server})
		_ = svc.Events.Publish(ctx, events.Event{
			Type: EventMoved, Severity: events.SeverityInfo, Subject: moved.ID, Kind: moved.Kind, Scope: moved.Scope,
			Actor: auth.System("cluster"), Message: "A resource runs on another server of the cluster now.", Data: raw,
		})
	}
	// What the edge publishes for it goes along, since only the edge of
	// the server it runs on now reaches it.
	if moved.Kind == publicationKind {
		return nil
	}
	pubs, err := m.publicationsOf(ctx, svc.Store, moved)
	if err != nil {
		return err
	}
	for _, pub := range pubs {
		if pub.Server == server {
			continue
		}
		if err := c.Moved(ctx, pub.ID, server); err != nil {
			return err
		}
		if svc.Modules != nil {
			svc.Modules.Enqueue(pub.ID, "what it publishes moved to another server of the cluster")
		}
	}
	return nil
}

// publicationsOf lists what the edge publishes for a resource, such as an
// app's web interface; none while the core's publishing isn't there.
func (m *Module) publicationsOf(ctx context.Context, rd store.Reader, owner *store.Resource) ([]*store.Resource, error) {
	svc := m.services()
	if svc == nil || svc.Kinds == nil {
		return nil, nil
	}
	if _, ok := svc.Kinds.Get(publicationKind); !ok {
		return nil, nil
	}
	var out []*store.Resource
	scope := owner.Scope
	q := store.Query{Kind: publicationKind, Scope: &scope, Labels: map[string]string{capabilities.OwnerLabel: string(owner.ID)}, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if !r.Deleted() {
				out = append(out, r)
			}
		}
		if page.Next == "" {
			return out, nil
		}
		q.Cursor = page.Next
	}
}
