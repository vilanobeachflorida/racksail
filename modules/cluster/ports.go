package cluster

import (
	"cmp"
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
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What runs on one server of the cluster and takes connections from
// others, such as a database server the sites on another server use, has
// its port opened to those alone, and what runs on a joined server has the
// ports it opens opened in that server's firewall, which the network
// module leaves alone, as it keeps the panel's own server's: each server's
// firewall keeps the networks and ports in sets of its own
// (system.ClusterPortSets), which the cluster fills every minute from what
// the modules say, and empties of what they no longer say, and in between
// as soon as what they say changes.

// portElement is one element of a server's cluster port sets.
type portElement struct {
	// set is the set it goes in, by the name system.FirewallSet takes.
	set string
	// value is a network and a port or a range of ports, as
	// system.ValidPortElement takes it.
	value string
}

// everyone are the networks an opening to everyone opens to.
var everyone = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}

// openSet is the set of the ports of a protocol a joined server opens for
// what runs there; "" for a protocol it has none of.
func openSet(protocol string) string {
	switch protocol {
	case "tcp":
		return system.ClusterOpenTCPSet
	case "udp":
		return system.ClusterOpenUDPSet
	}
	return ""
}

// portSpan writes a port, or a range of them, as the sets hold it.
func portSpan(port, last int) string {
	if last > port {
		return strconv.Itoa(port) + "-" + strconv.Itoa(last)
	}
	return strconv.Itoa(port)
}

// addPort adds an element to a server's cluster port sets: the set, a
// network and a port or a range of them.
type addPort func(server store.ID, set string, from netip.Prefix, ports string)

// wantedPorts are the elements each server's cluster port sets should
// hold, by server, the panel's own under the empty ID: the ports the
// databases module's provisioning says its servers take other servers'
// connections on, and on each joined server what runs there opens.
func (m *Module) wantedPorts(ctx context.Context) (map[store.ID][]portElement, error) {
	svc := m.services()
	out := map[store.ID][]portElement{}
	add := func(server store.ID, set string, from netip.Prefix, ports string) {
		v := from.Masked().String()
		if from.IsSingleIP() {
			v = from.Addr().String()
		}
		e := portElement{set: set, value: v + " . " + ports}
		if set != "" && system.ValidPortElement(e.value) && !slices.Contains(out[server], e) {
			out[server] = append(out[server], e)
		}
	}
	if err := m.databasePorts(ctx, add); err != nil {
		return nil, err
	}
	if err := m.placedPorts(ctx, svc.Store, add); err != nil {
		return nil, err
	}
	for _, list := range out {
		slices.SortFunc(list, func(a, b portElement) int {
			return cmp.Or(strings.Compare(a.set, b.set), strings.Compare(a.value, b.value))
		})
	}
	return out, nil
}

// databasePorts adds what the databases module's provisioning says its
// servers take other servers' connections on (capabilities.ClusterPorts).
func (m *Module) databasePorts(ctx context.Context, add addPort) error {
	svc := m.services()
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	lister, ok := provider.(capabilities.ClusterPorts)
	if !ok {
		return nil
	}
	ports, err := lister.ClusterPorts(ctx, svc.Store)
	if err != nil {
		return err
	}
	for _, port := range ports {
		if port.Port <= 0 || port.Port > 65535 {
			continue
		}
		for _, from := range port.From {
			add(port.Server, system.ClusterTCPSet, from, strconv.Itoa(port.Port))
		}
	}
	return nil
}

// placedPorts adds, on each joined server, what runs there opens: the
// ports each resource placed there opens in the firewall, and the ports
// the manifest of each module that is on and runs something there opens,
// to everyone, such as a DNS secondary's DNS and a site's HTTP and HTTPS.
// Either opens on every address of the server. A module with something to
// run is active, or soon will be once the manager counts it.
func (m *Module) placedPorts(ctx context.Context, rd store.Reader, add addPort) error {
	servers, err := listServers(ctx, rd)
	if err != nil {
		return err
	}
	var joined []store.ID
	for _, s := range servers {
		if !s.Deleted() && s.Status.JoinedAt != nil {
			joined = append(joined, s.ID)
		}
	}
	if len(joined) == 0 {
		return nil
	}
	if err := m.openedPorts(ctx, rd, joined, add); err != nil {
		return err
	}
	svc := m.services()
	if svc.Modules == nil {
		return nil
	}
	for _, mod := range svc.Modules.Registry().All() {
		man := mod.Manifest()
		// The network module's ports are SSH and the panel, which each
		// server opens for itself.
		if man == nil || len(man.Ports) == 0 || man.ID == "network" || !svc.Modules.State(man.ID).IsOn() {
			continue
		}
		kinds := svc.Modules.KindsOf(man.ID)
		for _, server := range joined {
			runs, err := runsOn(ctx, rd, kinds, server)
			if err != nil {
				return err
			}
			if !runs {
				continue
			}
			for _, p := range man.Ports {
				if p.Port <= 0 || p.Port > 65535 {
					continue
				}
				for _, from := range everyone {
					add(server, openSet(p.Protocol), from, strconv.Itoa(p.Port))
				}
			}
		}
	}
	return nil
}

// openedPorts adds the ports each resource placed on a joined server opens
// in the firewall (capabilities.AllFirewallOpenings), to the networks it
// names or to everyone, there. A forward is a virtual machine's network
// card's, and such a machine runs on the panel's own server alone
// (panelOnly).
func (m *Module) openedPorts(ctx context.Context, rd store.Reader, joined []store.ID, add addPort) error {
	fw, err := capabilities.Firewall.Get(m.services().Capabilities)
	if err != nil {
		return nil
	}
	all, ok := fw.(capabilities.AllFirewallOpenings)
	if !ok {
		return nil
	}
	openings, err := all.AllOpenings(ctx, rd)
	if err != nil {
		return err
	}
	for owner, list := range openings {
		r, err := rd.Get(ctx, owner)
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return err
		}
		if r.Deleted() || !slices.Contains(joined, r.Server) {
			continue
		}
		for _, o := range list {
			if o.Forward != nil || o.Port == 0 {
				continue
			}
			from := o.From
			if len(from) == 0 {
				from = everyone
			}
			for _, p := range from {
				add(r.Server, openSet(o.Protocol), p, portSpan(int(o.Port), int(o.ToPort)))
			}
		}
	}
	return nil
}

// runsOn reports whether anything of the given kinds is placed on a server.
func runsOn(ctx context.Context, rd store.Reader, kinds []string, server store.ID) (bool, error) {
	for _, kind := range kinds {
		q := store.Query{Kind: kind, Server: &server, Limit: store.MaxLimit}
		for {
			page, err := rd.List(ctx, q)
			if err != nil {
				return false, err
			}
			if slices.ContainsFunc(page.Items, func(r *store.Resource) bool { return !r.Deleted() && r.Server == server }) {
				return true, nil
			}
			if page.Next == "" {
				break
			}
			q.Cursor = page.Next
		}
	}
	return false, nil
}

// openPorts opens the ports what runs on the cluster's servers takes
// connections on, on every server that answers, and closes the rest.
func (m *Module) openPorts(ctx context.Context, servers []*store.Object[ServerSpec, ServerStatus]) {
	m.syncPorts(ctx, servers, false)
}

// portEvents are the events of what the ports the cluster opens depend on:
// the database servers, their databases and users, the sites and apps
// that use them, what the firewall opens for resources, DNS secondaries,
// publications, modules turned on and off, and any of those moving to
// another server.
var portEvents = []string{
	databaseServerKind + ".*", "databases.database.*", "databases.user.*", webSiteKind + ".*", "containers.app.*", "containers.stack.*",
	openingKind + ".*", secondaryKind + ".*", publicationKind + ".*", modules.Kind.Name() + ".*", EventMoved,
}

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
			svc.Log.Warn("reading which ports the cluster's servers open", "error", err)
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
		m.opened = map[store.ID][]portElement{}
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
				svc.Log.Warn("opening the ports of what runs on a server of the cluster", "server", server, "error", err)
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
// server without Racksail's firewall has nothing to open, nor one whose
// ruleset is from before a set in that set.
func syncPortSets(ctx context.Context, client agent.Client, want []portElement) error {
	for _, name := range system.ClusterPortSets() {
		for _, v6 := range []bool{false, true} {
			set := system.FirewallSet(name, v6)
			list, err := agent.ListFirewallElements.Call(ctx, client, agent.SetRefInput{Set: set}, agent.CallOptions{})
			if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
				continue
			}
			if err != nil {
				return err
			}
			wanted, have := map[string]bool{}, map[string]bool{}
			for _, e := range want {
				if e.set == name && portElementIs6(e.value) == v6 {
					wanted[e.value] = true
				}
			}
			for _, e := range list.Elements {
				have[e.Value] = true
			}
			var add, drop []system.SetElement
			for v := range wanted {
				if !have[v] {
					add = append(add, system.SetElement{Value: v})
				}
			}
			for v := range have {
				if !wanted[v] {
					drop = append(drop, system.SetElement{Value: v})
				}
			}
			byValue := func(a, b system.SetElement) int { return strings.Compare(a.Value, b.Value) }
			if len(add) > 0 {
				slices.SortFunc(add, byValue)
				if _, err := agent.AddFirewallElements.Call(ctx, client, agent.SetElementsInput{Set: set, Elements: add}, agent.CallOptions{}); err != nil {
					return err
				}
			}
			if len(drop) > 0 {
				slices.SortFunc(drop, byValue)
				if _, err := agent.DeleteFirewallElements.Call(ctx, client, agent.SetElementsInput{Set: set, Elements: drop}, agent.CallOptions{}); err != nil {
					return err
				}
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

// Kinds of other modules whose changes change the ports the cluster opens:
// the network module's openings of the firewall, which it applies for what
// runs on the panel's own server alone, and the DNS module's secondaries.
const (
	openingKind   = "network.opening"
	secondaryKind = "dns.secondary"
)

// reconnect has what decides where databases are reached from reconciled
// again once resources moved to another server: for a moved account, its
// database users, whose hosts are the servers it runs on, and the servers
// of its databases, which listen for it and keep its rules; for a moved
// database server, the sites and apps of the accounts whose databases it
// keeps, which reach it at its new address, and its users. So are the
// openings of the firewall made for what moved, so the panel's firewall
// leaves out what runs elsewhere now, or opens what came back. The
// cluster's port sets follow within the minute.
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
	if _, ok := svc.Kinds.Get(openingKind); ok {
		for _, r := range moved {
			owned, _ := capabilities.OwnedBy(ctx, svc.Store, openingKind, r.ID)
			for _, o := range owned {
				enqueue(o.ID, "what it opens the firewall for moved to another server")
			}
		}
	}
	if _, ok := svc.Kinds.Get(databaseKindName); !ok {
		return out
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
