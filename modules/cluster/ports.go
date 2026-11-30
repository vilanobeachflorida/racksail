package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What runs on one server of the cluster and takes connections from
// others, such as a database server the sites on another server use, has
// its port opened to those alone: each server's firewall keeps the
// networks and ports in sets of its own (system.ClusterTCPSet), which the
// cluster fills every minute from what the modules say, and empties of what
// they no longer say, and in between as soon as what they say changes.

// wantedPorts are the elements each server's cluster port sets should
// hold, by server, the panel's own under the empty ID: what the databases
// module's provisioning says its servers take connections from
// (capabilities.ClusterPorts).
func (m *Module) wantedPorts(ctx context.Context) (map[store.ID][]string, error) {
	svc := m.services()
	out := map[store.ID][]string{}
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		return out, nil
	}
	lister, ok := provider.(capabilities.ClusterPorts)
	if !ok {
		return out, nil
	}
	ports, err := lister.ClusterPorts(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	for _, port := range ports {
		if port.Port <= 0 || port.Port > 65535 {
			continue
		}
		for _, from := range port.From {
			v := from.Masked().String()
			if from.IsSingleIP() {
				v = from.Addr().String()
			}
			v += " . " + strconv.Itoa(port.Port)
			if system.ValidPortElement(v) && !slices.Contains(out[port.Server], v) {
				out[port.Server] = append(out[port.Server], v)
			}
		}
	}
	return out, nil
}

// openPorts opens the ports what runs on the cluster's servers takes
// connections on, on every server that answers, and closes the rest.
func (m *Module) openPorts(ctx context.Context, servers []*store.Object[ServerSpec, ServerStatus]) {
	m.syncPorts(ctx, servers, false)
}

// portEvents are the events of what the ports database servers open
// depend on: the database servers, their databases and users, the sites
// and apps that use them, and any of those moving to another server.
var portEvents = []string{databaseServerKind + ".*", "databases.database.*", "databases.user.*", webSiteKind + ".*", "containers.app.*", "containers.stack.*", EventMoved}

// openChangedPorts syncs the cluster port sets of the servers whose ports
// changed since they were last synced, as soon as what they depend on
// changes, so a site that starts using a database server on another
// server reaches it before the minute's reading.
func (m *Module) openChangedPorts(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	servers, err := listServers(ctx, svc.Store)
	if err != nil || len(servers) == 0 {
		return
	}
	m.syncPorts(ctx, servers, true)
}

// syncPorts makes the cluster port sets of every server that answers hold
// what the modules say, or, for changed, only of those whose ports changed
// since they were last synced.
func (m *Module) syncPorts(ctx context.Context, servers []*store.Object[ServerSpec, ServerStatus], changed bool) {
	svc := m.services()
	m.portsMu.Lock()
	defer m.portsMu.Unlock()
	want, err := m.wantedPorts(ctx)
	if err != nil {
		if svc.Log != nil {
			svc.Log.Warn("reading which ports the cluster's servers open to each other", "error", err)
		}
		return
	}
	targets := []store.ID{""}
	for _, s := range servers {
		if !s.Deleted() && s.Status.JoinedAt != nil {
			if on, _ := m.online(s.ID); on {
				targets = append(targets, s.ID)
			}
		}
	}
	if m.opened == nil {
		m.opened = map[store.ID][]string{}
	}
	for _, server := range targets {
		last, synced := m.opened[server]
		if changed && synced && slices.Equal(last, want[server]) {
			continue
		}
		client, err := m.agentOf(ctx, server)
		if err == nil && client != nil {
			err = syncPortSets(ctx, client, want[server])
		}
		if err != nil {
			delete(m.opened, server)
			if svc.Log != nil {
				svc.Log.Warn("opening the ports a server's databases take other servers' connections on", "server", server, "error", err)
			}
			continue
		}
		m.opened[server] = slices.Clone(want[server])
	}
}

// drain takes whatever else is waiting on c, so a burst of events makes
// one pass.
func drain(c <-chan events.Event) {
	for {
		select {
		case _, ok := <-c:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

// syncPortSets makes a server's cluster port sets hold what is wanted. A
// server without Racksail's firewall, or with a ruleset from before the
// sets, has nothing to open.
func syncPortSets(ctx context.Context, client agent.Client, want []string) error {
	for _, v6 := range []bool{false, true} {
		set := system.FirewallSet(system.ClusterTCPSet, v6)
		list, err := agent.ListFirewallElements.Call(ctx, client, agent.SetRefInput{Set: set}, agent.CallOptions{})
		if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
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
		for _, v := range want {
			if portElementIs6(v) == v6 && !have[v] {
				add = append(add, system.SetElement{Value: v})
			}
		}
		for v := range have {
			if !slices.Contains(want, v) {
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
	return nil
}

// portElementIs6 reports whether an element of the port sets is an IPv6
// network's.
func portElementIs6(v string) bool {
	network, _, _ := strings.Cut(v, " . ")
	if p, err := netip.ParsePrefix(network); err == nil {
		return p.Addr().Is6()
	}
	a, err := netip.ParseAddr(network)
	return err == nil && a.Is6()
}

// Kinds of the databases module the cluster reconciles again when what
// connects to them moves.
const (
	databaseKindName = "databases.database"
	databaseUserKind = "databases.user"
)

// reconnect has what decides where databases are reached from reconciled
// again once resources moved to another server: for a moved account, its
// database users, whose hosts are the servers it runs on, and the servers
// of its databases, which listen for it and keep its rules; for a moved
// database server, the sites and apps of the accounts whose databases it
// keeps, which reach it at its new address, and its users. The cluster's
// port sets follow within the minute.
func (m *Module) reconnect(ctx context.Context, moved []*store.Resource) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return
	}
	for _, r := range m.reconnecting(ctx, moved) {
		svc.Modules.Enqueue(r.id, r.why)
	}
}

// reconnection is a resource to reconcile again, and why.
type reconnection struct {
	id  store.ID
	why string
}

// reconnecting lists what reconnect reconciles again.
func (m *Module) reconnecting(ctx context.Context, moved []*store.Resource) []reconnection {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil
	}
	if _, ok := svc.Kinds.Get(databaseKindName); !ok {
		return nil
	}
	queue := map[store.ID]bool{}
	for _, r := range moved {
		queue[r.ID] = true
	}
	var out []reconnection
	enqueue := func(id store.ID, why string) {
		if id != "" && !queue[id] {
			queue[id] = true
			out = append(out, reconnection{id, why})
		}
	}
	var accounts []store.ID
	for _, r := range moved {
		switch r.Kind {
		case "core.account":
			scope := store.AccountScope(r.ID)
			for _, kind := range []string{databaseUserKind, databaseKindName} {
				_ = eachOfKind(ctx, svc.Store, kind, &scope, func(o *store.Resource) {
					if kind == databaseUserKind {
						enqueue(o.ID, "the account it is for moved to another server")
						return
					}
					enqueue(specServer(o), "an account whose database it keeps moved to another server")
				})
			}
		case databaseServerKind:
			_ = eachOfKind(ctx, svc.Store, databaseUserKind, nil, func(o *store.Resource) {
				if specServer(o) == r.ID {
					enqueue(o.ID, "its database server moved to another server")
				}
			})
			_ = eachOfKind(ctx, svc.Store, databaseKindName, nil, func(o *store.Resource) {
				if specServer(o) == r.ID && o.Scope.Level == store.ScopeAccount && !slices.Contains(accounts, o.Scope.ID) {
					accounts = append(accounts, o.Scope.ID)
				}
			})
		}
	}
	for _, account := range accounts {
		scope := store.AccountScope(account)
		for _, k := range svc.Kinds.All() {
			if name := k.Info().Name; followsAccount(name) {
				_ = eachOfKind(ctx, svc.Store, name, &scope, func(o *store.Resource) {
					enqueue(o.ID, "the server of its database moved to another server")
				})
			}
		}
	}
	return out
}

// eachOfKind calls fn with every resource of a kind, in a scope when one
// is given, that isn't being deleted.
func eachOfKind(ctx context.Context, rd store.Reader, kind string, scope *store.Scope, fn func(*store.Resource)) error {
	q := store.Query{Kind: kind, Scope: scope, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			if !r.Deleted() {
				fn(r)
			}
		}
		if page.Next == "" {
			return nil
		}
		q.Cursor = page.Next
	}
}

// specServer is the database server a database or a user is on, as its
// spec names it.
func specServer(r *store.Resource) store.ID {
	var spec struct {
		Server store.ID `json:"server"`
	}
	_ = json.Unmarshal(r.Spec, &spec)
	return spec.Server
}
