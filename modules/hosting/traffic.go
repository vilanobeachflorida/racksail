package hosting

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An account's bandwidth and domains come from what the edge serves for
// it: every route whose owner, such as a site or an app, belongs to the
// account. The edge counts the bytes it sends for each owner since it
// started; each round adds what it sent since the round before to the
// account's month, so a month's bandwidth is what its rounds read in it.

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

// countTraffic adds what the edge served for accounts since it was last
// read to their month's bandwidth. It reports false when the router can't
// say what the edge served, so bandwidth isn't measured.
func (m *Module) countTraffic(ctx context.Context, router edge.Router, owners *ownerAccounts, now time.Time) (bool, error) {
	reader, ok := router.(edge.TrafficReader)
	if !ok {
		return false, nil
	}
	t, err := reader.Traffic(ctx)
	if err != nil {
		return false, err
	}
	// An edge that doesn't run served nothing since it was last read.
	if t.Since.IsZero() {
		return true, nil
	}
	usage := m.usageStore()
	marks, err := usage.TrafficMarks(ctx)
	if err != nil {
		return false, err
	}
	next, served, err := trafficSince(ctx, marks, t, owners)
	if err != nil {
		return false, err
	}
	return true, usage.RecordTraffic(ctx, next, served, monthOf(now))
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
