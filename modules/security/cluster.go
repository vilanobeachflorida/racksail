package security

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// In a cluster an account's files, and its sites' releases with them, are
// on the server the account runs on. The checks of what a deploy puts
// live, and what scans read through the files capability, reach them
// there, and a file found there is quarantined there and kept there.
// ClamAV runs on the panel's own server alone, so the files of an account
// on another server are read with the rules alone.

// accountServer is the server an account runs on: "" for the panel's own,
// and for an account that can't be read.
func accountServer(ctx context.Context, rd store.Reader, acct store.ID) store.ID {
	r, err := rd.Get(ctx, acct)
	if err != nil {
		return ""
	}
	return r.Server
}

// siteServer is the server a site runs on: the site's own once it is
// there, else the one a change places it on, else its account's.
func siteServer(ctx context.Context, rd store.Reader, site, placed, acct store.ID) store.ID {
	if r, err := rd.Get(ctx, site); err == nil {
		return r.Server
	}
	if placed != "" {
		return placed
	}
	return accountServer(ctx, rd, acct)
}

// agentOn is the agent of a server: the panel's own for "", and a joined
// server's through the cluster.
func agentOn(ctx context.Context, svc *modules.Services, server store.ID) (agent.Client, error) {
	return capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, server)
}

// serverName is the name of a joined server of the cluster, or its ID when
// the cluster can't say. Messages about the panel's own server, "", say so
// in words of their own, which a parameter would leave untranslated.
func serverName(ctx context.Context, svc *modules.Services, server store.ID) string {
	if cluster, err := capabilities.Servers.Get(svc.Capabilities); err == nil {
		if list, err := cluster.Servers(ctx, svc.Store); err == nil {
			for _, s := range list {
				if s.ID == server {
					return s.Name
				}
			}
		}
	}
	return string(server)
}
