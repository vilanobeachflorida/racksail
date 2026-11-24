package performance

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// In a cluster a site runs on the server its account runs on, with its
// PHP pool and the edge that serves it, and a database server on the
// server it was placed on: what reads them, and the tools that load a
// site or optimize its images, reach that server.

// agentOn is the agent of the server something runs on: the panel's own
// for "", and a joined server's through the cluster.
func (m *Module) agentOn(ctx context.Context, server store.ID) (agent.Client, error) {
	svc := m.services()
	return capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, server)
}

// accessLogOf is the access log of the edge that serves what runs on a
// server, when that edge keeps one.
func (m *Module) accessLogOf(ctx context.Context, server store.ID) (edge.AccessLogReader, bool) {
	svc := m.services()
	if svc == nil {
		return nil, false
	}
	router, err := capabilities.EdgeOf(ctx, svc.Capabilities, svc.Edge, server)
	if err != nil || router == nil {
		return nil, false
	}
	reader, ok := router.(edge.AccessLogReader)
	return reader, ok
}
