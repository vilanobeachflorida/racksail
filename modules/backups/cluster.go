package backups

import (
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// In a cluster, what an account runs, such as its sites and its SFTP
// users, is on the server the account runs on, and a database is on its
// database server's. Backups, snapshots, replicas, restores and archives
// take and put back each resource's data there, through that server's
// agent: restic, dumps and snapshots run where the data is, and the
// restore points they make say which server they were taken on. A local
// destination is a directory of the panel's own server, out of the other
// servers' reach, so what runs on them goes only to the destinations they
// reach over the network.

// agentOn returns the agent of a server of the cluster, the panel's own
// for the empty ID.
func agentOn(ctx context.Context, svc *modules.Services, server store.ID) (agent.Client, error) {
	if server == "" {
		return svc.Agent, nil
	}
	client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, server)
	if err != nil {
		return nil, ErrUnreachable.New("server", serverName(ctx, svc, server), "reason", reasonOf(err))
	}
	return client, nil
}

// reach is agentOn for work that leaves something on the server, such as
// restic or snapshots, and records that the module runs something on
// another server, so removing the module reaches it too.
func (m *Module) reach(ctx context.Context, svc *modules.Services, server store.ID) (agent.Client, error) {
	client, err := agentOn(ctx, svc, server)
	if err != nil || server == "" {
		return client, err
	}
	if err := svc.Modules.RanOn(ctx, m.Manifest().ID, server); err != nil && svc.Log != nil {
		svc.Log.Warn("recording a server backups run something on", "server", server, "error", err)
	}
	return client, nil
}

// withRestic installs restic on a server the first time a backup or a
// restore there needs it, and its new release after an update brought one: on
// the panel's own server a job that goes on right after the update may be
// ahead of the destinations, which install it too. Servers are upgraded after
// the panel, and until then their agents take no restic but the release their
// own Racksail has, which is the one they run.
func (m *Module) withRestic(ctx context.Context, svc *modules.Services, server store.ID, client agent.Client) error {
	facts, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return err
	}
	steps, err := m.installSteps(ctx, svc.Store, facts)
	if err != nil {
		return err
	}
	if _, err = agent.Execute(ctx, client, steps, agent.CallOptions{}, nil); server == "" || !agent.ErrInvalidInput.Is(err) {
		return err
	}
	list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: modules.RuntimeDir("restic", "")}, agent.CallOptions{})
	if err != nil || len(list.Entries) == 0 {
		return ErrOlderServer.New("server", serverName(ctx, svc, server))
	}
	return nil
}

// byServer splits a scope's work by the server each of its resources runs
// on, the panel's own first. The server's further paths and the panel's
// state are the panel's own server's, and an account whose resources hold
// no data still has the settings of its resources kept, there too.
func byServer(w scopeWork) []scopeWork {
	parts := map[store.ID]*scopeWork{}
	var order []store.ID
	part := func(server store.ID) *scopeWork {
		if p, ok := parts[server]; ok {
			return p
		}
		p := &scopeWork{Scope: w.Scope, Slug: w.Slug, Server: server}
		parts[server] = p
		order = append(order, server)
		return p
	}
	if len(w.Paths) > 0 || w.Panel || len(w.Resources) == 0 {
		p := part("")
		p.Paths, p.Panel = w.Paths, w.Panel
	}
	for _, r := range w.Resources {
		p := part(r.Resource.Server)
		p.Resources = append(p.Resources, r)
	}
	for _, l := range w.Lacks {
		p := part(l.Server)
		p.Lacks = append(p.Lacks, l)
	}
	slices.Sort(order)
	out := make([]scopeWork, 0, len(order))
	for _, server := range order {
		out = append(out, *parts[server])
	}
	return out
}

// pathsByServer gathers the paths of work, as snapshots take them, by the
// server they are on.
func pathsByServer(work []scopeWork, withState bool) map[store.ID][]string {
	out := map[store.ID][]string{}
	for _, w := range work {
		for _, p := range byServer(w) {
			paths := p.allPaths(false)
			if withState && p.Panel {
				paths = append(paths, system.StateDir)
			}
			if len(paths) > 0 {
				out[p.Server] = dedupe(append(out[p.Server], paths...))
			}
		}
	}
	return out
}

// sortedServers lists the servers of a map, the panel's own first.
func sortedServers[T any](by map[store.ID]T) []store.ID {
	out := make([]store.ID, 0, len(by))
	for server := range by {
		out = append(out, server)
	}
	slices.Sort(out)
	return out
}

// onServer marks snapshots taken on a server as its, as the panel keeps
// them.
func onServer(snaps []agent.Snapshot, server store.ID) []agent.Snapshot {
	out := slices.Clone(snaps)
	for i := range out {
		out[i].Server = string(server)
	}
	return out
}

// mountsByServer gathers snapshots by the server they are on.
func mountsByServer(snaps []agent.Snapshot) map[store.ID][]agent.Snapshot {
	out := map[store.ID][]agent.Snapshot{}
	for _, s := range snaps {
		server := store.ID(s.Server)
		if !slices.ContainsFunc(out[server], func(x agent.Snapshot) bool { return x.Path == s.Path }) {
			out[server] = append(out[server], s)
		}
	}
	return out
}

// localElsewhere says why what runs on another server isn't backed up to,
// or restored from, a local destination: the destination's directory is
// on the panel's own server.
func localElsewhere(ctx context.Context, svc *modules.Services, what string, server store.ID, destination string) error {
	return ErrLocalAway.New("what", what, "server", serverName(ctx, svc, server), "destination", destination)
}

// resourceWhat names a resource for messages, as its kind's screens do.
func resourceWhat(svc *modules.Services, res *store.Resource) string {
	if res.Kind == account.Kind.Name() {
		if acct, err := account.Kind.Decode(res); err == nil {
			return "Account " + acct.Spec.Slug
		}
	}
	return kindTitle(svc.Kinds, res.Kind) + " " + titleOf(svc.Kinds, res)
}

// serverName is what the cluster calls a server: its name, or its ID when
// it has left; the panel's own is the panel's own server.
func serverName(ctx context.Context, svc *modules.Services, server store.ID) string {
	if server == "" {
		return "the panel's own server"
	}
	if name := serverNames(ctx, svc)[server]; name != "" {
		return name
	}
	return string(server)
}

// serverNames names the cluster's other servers by their IDs; it is empty
// when Multi-server is off.
func serverNames(ctx context.Context, svc *modules.Services) map[store.ID]string {
	out := map[store.ID]string{}
	cluster, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return out
	}
	list, err := cluster.Servers(ctx, svc.Store)
	if err != nil {
		return out
	}
	for _, s := range list {
		if s.ID != "" {
			out[s.ID] = s.Name
		}
	}
	return out
}

// joinedServers lists the cluster's other servers whose agents answer;
// none when Multi-server is off.
func joinedServers(ctx context.Context, svc *modules.Services) []store.ID {
	cluster, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	list, err := cluster.Servers(ctx, svc.Store)
	if err != nil {
		return nil
	}
	var out []store.ID
	for _, s := range list {
		if s.ID != "" && s.Online {
			out = append(out, s.ID)
		}
	}
	slices.Sort(out)
	return out
}

// kindTitle is what a kind's screens call one of its resources.
func kindTitle(kinds *store.KindRegistry, kind string) string {
	if kinds != nil {
		if k, ok := kinds.Get(kind); ok && k.Info().Title != "" {
			return k.Info().Title
		}
	}
	return kind
}
