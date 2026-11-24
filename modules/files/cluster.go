package files

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An account's files are on the server it runs on. In a cluster the file
// manager, the terminal and the housekeeping reach them through that
// server's agent, and its SFTP users and shell access are set up there,
// beside them.

// agentFor is the agent of the server an account runs on: the panel's own,
// or a joined server's through the cluster.
func agentFor(ctx context.Context, svc *modules.Services, acct *store.Object[account.AccountSpec, account.AccountStatus]) (agent.Client, error) {
	if acct.Server == "" {
		return svc.Agent, nil
	}
	servers, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return nil, err
	}
	return servers.Agent(ctx, acct.Server)
}

// serverAgents are the agents of the panel's own server and of the
// cluster's other servers that answer, for the housekeeping each server's
// files need.
func serverAgents(ctx context.Context, svc *modules.Services) []agent.Client {
	var out []agent.Client
	if svc.Agent != nil {
		out = append(out, svc.Agent)
	}
	servers, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return out
	}
	list, err := servers.Servers(ctx, svc.Store)
	if err != nil {
		return out
	}
	for _, s := range list {
		if s.ID == "" || !s.Online {
			continue
		}
		if c, err := servers.Agent(ctx, s.ID); err == nil && c != nil {
			out = append(out, c)
		}
	}
	return out
}
