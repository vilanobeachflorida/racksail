package hosting

import (
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// In a cluster an account runs on one of its servers, with its files, its
// slice and its sites, and its customer runs beside it: the quota,
// throttle and freezing its plan and state call for apply on that server,
// the suspension page goes on the edge that serves its sites there, and
// what it uses of the server, and the domains its sites answer on, are
// read there.

// serverOf is the server a customer's account runs on: "" for the panel's
// own. Once the account can't be read, it is the customer's own, which
// runs beside it.
func serverOf(ctx context.Context, rd store.Reader, obj *store.Object[CustomerSpec, CustomerStatus]) store.ID {
	if r, err := rd.Get(ctx, obj.Scope.ID); err == nil {
		return r.Server
	}
	return obj.Server
}

// edgeOf is the router of the edge that serves a customer's sites: the
// panel's own server's, or that of the server of the cluster its account
// runs on. It is nil when the panel has no edge.
func (m *Module) edgeOf(ctx context.Context, obj *store.Object[CustomerSpec, CustomerStatus]) (edge.Router, error) {
	svc := m.services()
	if svc == nil || svc.Edge == nil {
		return nil, nil
	}
	return capabilities.EdgeOf(ctx, svc.Capabilities, svc.Edge, serverOf(ctx, svc.Store, obj))
}

// agentOn is the agent of a server: the panel's own for "", and a joined
// server's through the cluster. It is nil when the panel has no agent.
func (m *Module) agentOn(ctx context.Context, server store.ID) (agent.Client, error) {
	svc := m.services()
	if server == "" {
		return svc.Agent, nil
	}
	servers, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return nil, err
	}
	return servers.Agent(ctx, server)
}

// unreadEdges are the servers of a cluster whose edges couldn't be read in
// a round; all is every one but the panel's own, as when the cluster's
// servers can't be listed.
type unreadEdges struct {
	all     bool
	servers map[store.ID]bool
}

// has reports whether the edge of a server couldn't be read.
func (u unreadEdges) has(server store.ID) bool {
	return server != "" && (u.all || u.servers[server])
}

// joinedDomains adds the domains the routes of the edges of the cluster's
// other servers answer on to domains, by account, and returns the servers
// whose edges couldn't be read.
func (m *Module) joinedDomains(ctx context.Context, owners *ownerAccounts, domains map[store.ID][]string) unreadEdges {
	svc := m.services()
	cluster, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return unreadEdges{}
	}
	list, err := cluster.Servers(ctx, svc.Store)
	if err != nil {
		m.log().Warn("listing the cluster's servers", "error", err)
		return unreadEdges{all: true}
	}
	var u unreadEdges
	for _, s := range list {
		if s.ID == "" {
			continue
		}
		if err := m.serverDomains(ctx, cluster, s.ID, owners, domains); err != nil {
			m.log().Warn("finding the domains accounts answer on", "server", s.Name, "error", err)
			if u.servers == nil {
				u.servers = map[store.ID]bool{}
			}
			u.servers[s.ID] = true
		}
	}
	return u
}

// serverDomains adds the domains a joined server's edge answers on for the
// accounts whose sites it serves, leaving out the temporary names under
// that server's own name, as the panel's own server's are.
func (m *Module) serverDomains(ctx context.Context, cluster capabilities.ClusterServers, server store.ID, owners *ownerAccounts, domains map[store.ID][]string) error {
	svc := m.services()
	router, err := capabilities.EdgeOf(ctx, svc.Capabilities, svc.Edge, server)
	if err != nil {
		return err
	}
	routes, err := router.Routes(ctx)
	if err != nil {
		return err
	}
	client, err := cluster.Agent(ctx, server)
	if err != nil {
		return err
	}
	name, err := nameOf(ctx, client)
	if err != nil {
		return err
	}
	found, err := accountDomains(ctx, routes, owners, name)
	if err != nil {
		return err
	}
	for acct, names := range found {
		for _, d := range names {
			if !slices.Contains(domains[acct], d) {
				domains[acct] = append(domains[acct], d)
			}
		}
		slices.Sort(domains[acct])
	}
	return nil
}
