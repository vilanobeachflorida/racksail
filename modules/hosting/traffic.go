package hosting

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An account's bandwidth and domains come from what the edge serves for
// it: every route whose owner, such as a site or an app, belongs to the
// account. The edge counts the bytes it sends for each owner since it
// started; each round adds what it sent since the round before to the
// account's month, so a month's bandwidth is what its rounds read in it.
// In a cluster every server's edge counts what it serves, and each is
// read against what it said itself the round before.

// edgeView is what a round reads of the edge once, for every account.
type edgeView struct {
	// bandwidth says the edge said what it served, so bandwidth is
	// measured this round.
	bandwidth bool
	// domains are the registered domains each account's routes answer
	// on; nil when the routes couldn't be read.
	domains map[store.ID][]string
	// unread are the servers of a cluster whose edges couldn't be read,
	// whose accounts' domains aren't measured this round.
	unread unreadEdges
}

// readEdge counts what the edge served since the last round and finds the
// domains every account's routes answer on, those of the edges of a
// cluster's other servers included.
func (m *Module) readEdge(ctx context.Context, now time.Time) edgeView {
	var v edgeView
	svc := m.services()
	if svc == nil || svc.Edge == nil {
		return v
	}
	owners := ownerAccounts{rd: svc.Store, seen: map[store.ID]store.ID{}}
	counted, err := m.countTraffic(ctx, svc.Edge, &owners, now)
	if err != nil {
		m.log().Warn("reading what the edge served", "error", err)
	}
	v.bandwidth = counted
	routes, err := svc.Edge.Routes(ctx)
	if err != nil {
		m.log().Warn("reading the edge's routes", "error", err)
		return v
	}
	v.domains, err = accountDomains(ctx, routes, &owners, m.serverName(ctx))
	if err != nil {
		m.log().Warn("finding the domains accounts answer on", "error", err)
		v.domains = nil
		return v
	}
	v.unread = m.joinedDomains(ctx, &owners, v.domains)
	return v
}

// countTraffic adds what the edges served for accounts since they were
// last read to their month's bandwidth: the panel's own server's edge, and
// in a cluster that of every other server, each against the marks of its
// own last reading. It reports false when no edge can say what it served,
// so bandwidth isn't measured. The panel's own edge's error is returned;
// those of the other servers' edges are logged.
func (m *Module) countTraffic(ctx context.Context, own edge.Router, owners *ownerAccounts, now time.Time) (bool, error) {
	readings, keep, err := m.readTraffic(ctx, own)
	if len(readings) == 0 {
		return false, err
	}
	usage := m.usageStore()
	marks, merr := usage.TrafficMarks(ctx)
	if merr != nil {
		return false, merr
	}
	byServer := map[store.ID]map[store.ID]trafficMark{}
	for key, mk := range marks {
		server, owner := splitMark(key)
		if byServer[server] == nil {
			byServer[server] = map[store.ID]trafficMark{}
		}
		byServer[server][owner] = mk
	}
	next := map[store.ID]trafficMark{}
	served := map[store.ID]int64{}
	read := map[store.ID]bool{}
	for _, r := range readings {
		// An edge that doesn't run served nothing since it was last read.
		if r.traffic.Since.IsZero() {
			continue
		}
		read[r.server] = true
		marked, grew, err := trafficSince(ctx, byServer[r.server], r.traffic, owners)
		if err != nil {
			return false, err
		}
		for owner, mk := range marked {
			next[markKey(r.server, owner)] = mk
		}
		for acct, n := range grew {
			served[acct] += n
		}
	}
	if len(read) == 0 {
		return true, err
	}
	// The marks of an edge that wasn't read stay for the round that reads
	// it, unless its server left the cluster.
	for server, ms := range byServer {
		if read[server] || !keep(server) {
			continue
		}
		for owner, mk := range ms {
			next[markKey(server, owner)] = mk
		}
	}
	return true, errors.Join(err, usage.RecordTraffic(ctx, next, served, monthOf(now)))
}

// edgeReading is what the edge of a server said it served: "" for the
// panel's own server.
type edgeReading struct {
	server  store.ID
	traffic edge.Traffic
}

// readTraffic reads what the edges that can say so served: the panel's own
// server's and every other server's of a cluster. keep reports whether the
// marks of a server's edge stay when it isn't read: they go once the
// server has left the cluster. The error is the panel's own edge's.
func (m *Module) readTraffic(ctx context.Context, own edge.Router) ([]edgeReading, func(store.ID) bool, error) {
	svc := m.services()
	type server struct {
		id   store.ID
		name string
	}
	servers := []server{{}}
	in := map[store.ID]bool{"": true}
	keep := func(id store.ID) bool { return in[id] }
	if cluster, err := capabilities.Servers.Get(svc.Capabilities); err == nil {
		list, err := cluster.Servers(ctx, svc.Store)
		if err != nil {
			// The servers whose edges weren't read are unknown, so every
			// mark stays.
			keep = func(store.ID) bool { return true }
		}
		for _, s := range list {
			if s.ID != "" {
				servers = append(servers, server{id: s.ID, name: s.Name})
				in[s.ID] = true
			}
		}
	}
	var readings []edgeReading
	var ownErr error
	for _, s := range servers {
		t, ok, err := trafficOf(ctx, svc.Capabilities, own, s.id)
		switch {
		case err != nil && s.id == "":
			ownErr = err
		case err != nil:
			m.log().Warn("reading what the edge served", "server", s.name, "error", err)
		case ok:
			readings = append(readings, edgeReading{server: s.id, traffic: t})
		}
	}
	return readings, keep, ownErr
}

// trafficOf reads what the edge of a server served. It reports false when
// that edge's router can't say.
func trafficOf(ctx context.Context, caps *capabilities.Registry, own edge.Router, server store.ID) (edge.Traffic, bool, error) {
	router, err := capabilities.EdgeOf(ctx, caps, own, server)
	if err != nil {
		return edge.Traffic{}, false, err
	}
	reader, ok := router.(edge.TrafficReader)
	if !ok {
		return edge.Traffic{}, false, nil
	}
	t, err := reader.Traffic(ctx)
	if err != nil {
		return edge.Traffic{}, false, err
	}
	return t, true, nil
}

// markKey is the key a mark of what an edge served for an owner is kept
// under: the owner for the panel's own server's edge, and the server and
// the owner for another server's.
func markKey(server, owner store.ID) store.ID {
	if server == "" {
		return owner
	}
	return server + ":" + owner
}

// splitMark is the server and the owner of a mark's key.
func splitMark(key store.ID) (server, owner store.ID) {
	if s, o, ok := strings.Cut(string(key), ":"); ok {
		return store.ID(s), store.ID(o)
	}
	return "", key
}

// trafficSince works out what each account served since the marks of the
// last reading: what an owner's count grew by, or all of it when the edge
// started counting again since. It returns the reading's marks.
func trafficSince(ctx context.Context, marks map[store.ID]trafficMark, t edge.Traffic, owners *ownerAccounts) (map[store.ID]trafficMark, map[store.ID]int64, error) {
	next := make(map[store.ID]trafficMark, len(t.Owners))
	served := map[store.ID]int64{}
	for _, o := range t.Owners {
		prev, known := marks[o.Owner]
		delta := o.Bytes
		if known && prev.Since.Equal(t.Since) {
			delta = o.Bytes - prev.Bytes
		}
		acct := prev.Account
		if acct == "" || suspensionOwner(o.Owner) {
			var err error
			if acct, err = owners.account(ctx, o.Owner); err != nil {
				return nil, nil, err
			}
		}
		next[o.Owner] = trafficMark{Since: t.Since, Bytes: o.Bytes, Account: acct}
		if acct != "" && delta > 0 {
			served[acct] += delta
		}
	}
	return next, served, nil
}

// ownerAccounts finds the account the owner of a route belongs to, once
// per owner.
type ownerAccounts struct {
	rd   store.Reader
	seen map[store.ID]store.ID
}

// account is the account an owner belongs to, or empty for an owner that
// is no account's, such as the panel, or that is gone. The suspension
// pages of the module's own customers are the hosting business's rather
// than the account's: what they serve isn't the account's bandwidth, and
// the names they cover are its sites' already.
func (o *ownerAccounts) account(ctx context.Context, owner store.ID) (store.ID, error) {
	if acct, ok := o.seen[owner]; ok {
		return acct, nil
	}
	var acct store.ID
	if owner.Valid() && !suspensionOwner(owner) {
		r, err := o.rd.Get(ctx, owner)
		switch {
		case store.ErrNotFound.Is(err):
		case err != nil:
			return "", err
		case r.Scope.Level == store.ScopeAccount:
			acct = r.Scope.ID
		}
	}
	o.seen[owner] = acct
	return acct, nil
}

// suspensionOwner reports whether routes of an owner are the suspension
// pages of one of the module's customers.
func suspensionOwner(owner store.ID) bool {
	return owner.Prefix() == Customer.Info().Prefix
}

// accountDomains finds the registered domains every account's routes
// answer on.
func accountDomains(ctx context.Context, routes []edge.Route, owners *ownerAccounts, server string) (map[store.ID][]string, error) {
	hosts := map[store.ID][]string{}
	for _, r := range routes {
		if r.Owner == edge.PanelOwner {
			continue
		}
		acct, err := owners.account(ctx, r.Owner)
		if err != nil {
			return nil, err
		}
		if acct != "" {
			hosts[acct] = append(hosts[acct], r.Hosts...)
		}
	}
	out := make(map[store.ID][]string, len(hosts))
	for acct, names := range hosts {
		out[acct] = registeredDomains(names, server)
	}
	return out, nil
}

// temporarySuffixes are names that resolve to any address, which
// temporary addresses use when the server has no name of its own.
var temporarySuffixes = []string{".sslip.io", ".nip.io", ".localhost"}

// registeredDomains returns the registered domains among host names, such
// as example.com for www.example.com and shop.example.com, sorted and once
// each. Addresses, the catch-all, and the temporary names under the
// server's own name or a wildcard DNS service don't count.
func registeredDomains(names []string, server string) []string {
	server = strings.TrimSuffix(strings.ToLower(server), ".")
	var out []string
	for _, h := range names {
		h = strings.TrimSuffix(strings.ToLower(strings.TrimPrefix(h, "*.")), ".")
		if h == "" || h == edge.CatchAll || h == "localhost" {
			continue
		}
		if _, err := netip.ParseAddr(h); err == nil {
			continue
		}
		if server != "" && strings.Contains(server, ".") && (h == server || strings.HasSuffix(h, "."+server)) {
			continue
		}
		if slices.ContainsFunc(temporarySuffixes, func(s string) bool { return strings.HasSuffix(h, s) }) {
			continue
		}
		d, err := publicsuffix.EffectiveTLDPlusOne(h)
		if err != nil {
			continue
		}
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// serverName is the server's fully qualified name, under which sites get
// their temporary addresses; empty when the agent can't say.
func (m *Module) serverName(ctx context.Context) string {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return ""
	}
	name, _ := nameOf(ctx, svc.Agent)
	return name
}

// nameOf is the fully qualified name of the server an agent runs on, or
// its host name when it has no other.
func nameOf(ctx context.Context, client agent.Client) (string, error) {
	facts, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return "", err
	}
	if facts.FQDN != "" {
		return facts.FQDN, nil
	}
	return facts.Hostname, nil
}
