package databases

import (
	"context"
	"net/netip"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The servers of a cluster share database servers: the sites and apps of
// an account on one server use a database server running on another, such
// as one with the databases role, over the network. Such a server listens
// on every address and takes those clients over TLS alone; its users may
// connect from the servers their databases' accounts run on, and from
// nowhere else; and the cluster opens its port to those servers alone, in
// the firewall of the server it runs on.

// clusterView is where the servers of a cluster are reached, by server,
// the panel's own under the empty ID. Outside a cluster it is empty, and
// every client runs beside its database server.
type clusterView struct {
	addrs map[store.ID]netip.Addr
}

// cluster reads the cluster's servers and their addresses.
func (m *Module) cluster(ctx context.Context, rd store.Reader) clusterView {
	svc := m.services()
	if svc == nil || svc.Capabilities == nil {
		return clusterView{}
	}
	servers, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return clusterView{}
	}
	list, err := servers.Servers(ctx, rd)
	if err != nil || len(list) < 2 {
		return clusterView{}
	}
	v := clusterView{addrs: map[store.ID]netip.Addr{}}
	for _, s := range list {
		if s.Address.IsValid() {
			v.addrs[s.ID] = s.Address.Unmap()
		}
	}
	return v
}

// joined reports whether there is a cluster.
func (v clusterView) joined() bool { return len(v.addrs) > 0 }

// agentOn is the agent of a server: the panel's own for "", and a joined
// server's through the cluster. What reads or acts on a database server
// outside its reconcile, such as measuring it, reading its slow queries
// and what an action left there, reaches the server it runs on.
func (m *Module) agentOn(ctx context.Context, server store.ID) (agent.Client, error) {
	svc := m.services()
	return capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, server)
}

// placeName is the name of a server of the cluster, "the panel's own
// server" for "", or its ID when the cluster can't say.
func (m *Module) placeName(ctx context.Context, rd store.Reader, server store.ID) string {
	if server == "" {
		return "the panel's own server"
	}
	svc := m.services()
	if svc == nil {
		return string(server)
	}
	if servers, err := capabilities.Servers.Get(svc.Capabilities); err == nil {
		if list, err := servers.Servers(ctx, rd); err == nil {
			for _, s := range list {
				if s.ID == server {
					return s.Name
				}
			}
		}
	}
	return string(server)
}

// filesBeside checks that the account's files a database's import reads
// or its export writes are on the server its database server runs on,
// where the import and the export run.
func (m *Module) filesBeside(ctx context.Context, rd store.Reader, obj *store.Object[DatabaseSpec, DatabaseStatus], srv *store.Object[ServerSpec, ServerStatus]) error {
	if obj.Scope.Level != store.ScopeAccount {
		return nil
	}
	acct, err := rd.Get(ctx, obj.Scope.ID)
	if err != nil {
		return err
	}
	if acct.Server == srv.Server {
		return nil
	}
	return ErrFilesElsewhere.New("database", obj.Spec.Name, "server", m.placeName(ctx, rd, srv.Server))
}

// clientServer is the server the sites and apps that use a database, or a
// cache of a server's own, run on: its owner's, or its account's, whose
// sites and apps run beside the account's files. ok is false when neither
// says, as for a database of the server's own nobody owns.
func clientServer(ctx context.Context, rd store.Reader, meta store.Meta) (store.ID, bool) {
	if owner := store.ID(meta.Labels[capabilities.OwnerLabel]); owner != "" {
		if r, err := rd.Get(ctx, owner); err == nil && !r.Deleted() {
			return r.Server, true
		}
	}
	if meta.Scope.Level == store.ScopeAccount {
		if r, err := rd.Get(ctx, meta.Scope.ID); err == nil && !r.Deleted() {
			return r.Server, true
		}
	}
	return "", false
}

// remoteClient is the address a database's clients connect from when they
// run on another server than the one it is on, which is invalid while the
// cluster doesn't know it; remote is false when they run beside it.
func (v clusterView) remoteClient(ctx context.Context, rd store.Reader, meta store.Meta, on store.ID) (addr netip.Addr, remote bool) {
	if !v.joined() {
		return netip.Addr{}, false
	}
	from, ok := clientServer(ctx, rd, meta)
	if !ok || from == on {
		return netip.Addr{}, false
	}
	return v.addrs[from], true
}

// clients are the addresses of the servers whose sites and apps use an SQL
// server's databases from another server, by database ID. Caches have
// none: they run beside what uses them.
func (v clusterView) clients(ctx context.Context, rd store.Reader, srv *store.Object[ServerSpec, ServerStatus]) (map[store.ID]netip.Addr, error) {
	out := map[store.ID]netip.Addr{}
	if !v.joined() || srv.Deleted() || !mustEngine(srv.Spec.Engine).sql() {
		return out, nil
	}
	dbs, err := listOf(ctx, rd, Database, map[string]string{"onServer": string(srv.ID)})
	if err != nil {
		return nil, err
	}
	for _, db := range dbs {
		if db.Deleted() {
			continue
		}
		if addr, ok := v.remoteClient(ctx, rd, db.Meta, srv.Server); ok && addr.IsValid() {
			out[db.ID] = addr
		}
	}
	return out, nil
}

// hosts are the addresses a user connects from on other servers: those of
// the servers whose sites and apps use the databases it may use.
func (v clusterView) hosts(ctx context.Context, rd store.Reader, u *store.Object[UserSpec, UserStatus], on store.ID) []string {
	if !v.joined() {
		return nil
	}
	var out []string
	for _, g := range u.Spec.Grants {
		db, err := Database.Get(ctx, rd, g.Database)
		if err != nil || db.Deleted() {
			continue
		}
		if addr, ok := v.remoteClient(ctx, rd, db.Meta, on); ok && addr.IsValid() && !slices.Contains(out, addr.String()) {
			out = append(out, addr.String())
		}
	}
	slices.Sort(out)
	return out
}

// userInput is a user as EnsureUser takes it, with the addresses of the
// servers it connects from besides its remote hosts.
func (m *Module) userInput(ctx context.Context, rd store.Reader, sec secrets.Reader, ref ServerRef, srv *store.Object[ServerSpec, ServerStatus], u *store.Object[UserSpec, UserStatus], setPassword bool) (UserInput, error) {
	in, err := userInput(ctx, rd, sec, ref, u, setPassword)
	if err != nil {
		return in, err
	}
	hosts := m.cluster(ctx, rd).hosts(ctx, rd, u, srv.Server)
	if len(hosts) == 0 {
		return in, nil
	}
	// The user's own remote hosts stay as its spec has them.
	in.RemoteHosts = slices.Clone(in.RemoteHosts)
	for _, h := range hosts {
		if !slices.Contains(in.RemoteHosts, h) {
			in.RemoteHosts = append(in.RemoteHosts, h)
		}
	}
	return in, nil
}

// rules are the PostgreSQL host rules that let each user in from
// the servers whose sites and apps use its databases.
func (v clusterView) rules(ctx context.Context, rd store.Reader, srv *store.Object[ServerSpec, ServerStatus]) ([]RemoteRule, error) {
	if !v.joined() {
		return nil, nil
	}
	users, err := listOf(ctx, rd, User, map[string]string{"onServer": string(srv.ID)})
	if err != nil {
		return nil, err
	}
	var rules []RemoteRule
	for _, u := range users {
		if u.Deleted() {
			continue
		}
		for _, g := range u.Spec.Grants {
			db, err := Database.Get(ctx, rd, g.Database)
			if err != nil || db.Deleted() {
				continue
			}
			if addr, ok := v.remoteClient(ctx, rd, db.Meta, srv.Server); ok && addr.IsValid() {
				rules = append(rules, RemoteRule{Database: db.Spec.Name, User: u.Spec.Username, Network: netip.PrefixFrom(addr, addr.BitLen()).String()})
			}
		}
	}
	return rules, nil
}

// ClusterPorts implements capabilities.ClusterPorts: the port of each
// database server that sites and apps on other servers use, opened to
// those servers and to the server its replica runs on, and, on a server of
// the cluster other than the panel's, whose firewall the network module
// doesn't keep, to the networks its users may connect from too.
func (p *provisioning) ClusterPorts(ctx context.Context, rd store.Reader) ([]capabilities.ClusterPort, error) {
	v := p.m.cluster(ctx, rd)
	if !v.joined() {
		return nil, nil
	}
	var out []capabilities.ClusterPort
	var walkErr error
	err := eachServer(ctx, rd, func(srv *store.Object[ServerSpec, ServerStatus]) {
		if walkErr != nil || srv.Spec.Port == 0 {
			return
		}
		clients, err := v.clients(ctx, rd, srv)
		if err != nil {
			walkErr = err
			return
		}
		var from []netip.Prefix
		for _, addr := range clients {
			from = append(from, netip.PrefixFrom(addr, addr.BitLen()))
		}
		if r := v.replication(srv); r != nil {
			// Its replica follows it from the server it runs on.
			from = append(from, r.replicaNetworks()...)
		}
		if srv.Server != "" && srv.Spec.RemoteAccess {
			users, err := listOf(ctx, rd, User, map[string]string{"onServer": string(srv.ID)})
			if err != nil {
				walkErr = err
				return
			}
			for _, u := range users {
				if u.Deleted() {
					continue
				}
				nets, err := remotePrefixes(u.Spec.RemoteHosts)
				if err != nil {
					continue
				}
				from = append(from, nets...)
			}
		}
		if len(from) == 0 {
			return
		}
		slices.SortFunc(from, func(a, b netip.Prefix) int {
			if c := a.Addr().Compare(b.Addr()); c != 0 {
				return c
			}
			return a.Bits() - b.Bits()
		})
		out = append(out, capabilities.ClusterPort{Server: srv.Server, Port: srv.Spec.Port, From: slices.Compact(from), Owner: srv.ID})
	})
	if err == nil {
		err = walkErr
	}
	return out, err
}

var _ capabilities.ClusterPorts = (*provisioning)(nil)

// reach says how a database's sites and apps reach it from the server they
// run on: on its socket beside it, as connectionOf says, and from another
// server of a cluster over the network, with TLS. A cache is reached beside
// what uses it alone.
func (v clusterView) reach(ctx context.Context, rd store.Reader, conn capabilities.DatabaseConnection, srv *store.Object[ServerSpec, ServerStatus], meta store.Meta) (capabilities.DatabaseConnection, error) {
	_, remote := v.remoteClient(ctx, rd, meta, srv.Server)
	if !remote {
		return conn, nil
	}
	if !mustEngine(srv.Spec.Engine).sql() {
		return conn, ErrCacheElsewhere.New("server", srv.Spec.Name)
	}
	// Every SQL server listens on a port of its own besides its socket.
	host, ok := v.addrs[srv.Server]
	if !ok || srv.Spec.Port == 0 {
		return conn, ErrNoClusterAddress.New("server", srv.Spec.Name)
	}
	conn.Host, conn.Port, conn.Socket, conn.TLS = host.String(), srv.Spec.Port, "", true
	return conn, nil
}
