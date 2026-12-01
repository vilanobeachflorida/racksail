package capabilities

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Servers is cluster.servers: the servers of a multi-server installation
// and their agents, which the cluster module provides. Work that spans
// servers, such as moving a virtual machine to another one, reaches the
// other server's agent through it, and the cluster module, which keeps
// where resources run, records the move.
var Servers = Define[ClusterServers](Info{
	Name: "cluster.servers", Title: "Cluster servers",
	Description: "Lists the servers of a multi-server installation with their roles and addresses, reaches their agents, and records where a resource runs once its module moved it.",
})

// ClusterServers reaches the servers of a cluster.
type ClusterServers interface {
	// Servers lists the cluster's servers, the panel's own among them
	// with an empty ID.
	Servers(ctx context.Context, rd store.Reader) ([]ClusterServer, error)
	// Agent returns a client of a server's agent: the panel's own for an
	// empty ID. Servers of a cluster reach each other on their cluster
	// addresses, which their firewalls let them.
	Agent(ctx context.Context, server store.ID) (agent.Client, error)
	// Moved records that a resource runs on another server now, once its
	// module moved what it holds there, so its reconciles and its agent
	// steps go to that server from then on.
	Moved(ctx context.Context, resource, server store.ID) error
}

// ClusterServer is one server of a cluster.
type ClusterServer struct {
	// ID is the server's; empty for the server the panel runs on.
	ID   store.ID `json:"id,omitempty" doc:"The server; empty for the one the panel runs on"`
	Name string   `json:"name" doc:"The server's name" example:"web2"`
	// Address is where the other servers reach it.
	Address netip.Addr `json:"address" doc:"Where the other servers reach it" example:"10.0.0.12"`
	// Roles are what it is for, such as web or vms.
	Roles  []string `json:"roles,omitempty" doc:"What the server is for, such as web or vms"`
	Online bool     `json:"online" doc:"Whether its agent answers"`
	// Arch, KVM and CPU say what it can run: virtual machines move only
	// between servers of one architecture, and live only to a CPU like the
	// one they run on.
	Arch string `json:"arch,omitempty" doc:"amd64 or arm64"`
	KVM  bool   `json:"kvm,omitempty" doc:"Whether it can run virtual machines"`
	CPU  string `json:"cpu,omitempty" doc:"Its CPU's model"`
}

// ClusterAddresses is what cluster.servers also does when the cluster
// module provides it: say where an account's records point while the
// account runs on a server of the cluster rather than the panel's own.
type ClusterAddresses interface {
	// AccountAddresses returns the public addresses of the server the
	// account runs on, or its address when it has none; ok is false while
	// the account runs on the panel's own server.
	AccountAddresses(ctx context.Context, rd store.Reader, account store.ID) (addrs []netip.Addr, ok bool, err error)
}

// AccountAddressesOf returns where the records of an account's sites and
// apps point while the account runs on a server of the cluster other than
// the panel's own: that server's public addresses, or its address when it
// has none. ok is false while the account runs on the panel's own server,
// and while no module that keeps a cluster provides cluster.servers.
func AccountAddressesOf(ctx context.Context, reg *Registry, rd store.Reader, account store.ID) (addrs []netip.Addr, ok bool, err error) {
	servers, err := Servers.Get(reg)
	if err != nil {
		return nil, false, nil
	}
	c, isCluster := servers.(ClusterAddresses)
	if !isCluster {
		return nil, false, nil
	}
	return c.AccountAddresses(ctx, rd, account)
}

// PlaceOnPanelLabel on a new account keeps it, and what follows it, on the
// panel's own server whatever the placement settings say. A migration
// labels the accounts it brings, since it puts their data on the panel's
// own server; they move to another server from there.
const PlaceOnPanelLabel = "racksail.com/place-on-panel"

// ClusterPlacement is what cluster.servers also does when the cluster
// module provides it: choose the server a new resource goes on, by the
// cluster's placement settings and the servers' roles.
type ClusterPlacement interface {
	// Place chooses the server a new resource goes on when its change
	// names none: "" for the panel's own.
	Place(ctx context.Context, rd store.Reader, r *store.Resource) (store.ID, error)
}

// ClusterEdges is what cluster.servers also does when the cluster module
// provides it: reach the edge of a joined server. An edge reaches only what
// runs on its own server, so the routes of a site or an app placed on a
// joined server go to that server's edge.
type ClusterEdges interface {
	// Edge returns the router of a joined server's edge.
	Edge(ctx context.Context, server store.ID) (edge.Router, error)
}

// ClusterStandby is what cluster.servers also does when the cluster module
// provides it: say which servers of the cluster its standby pairs join,
// the only servers database servers keep replicas between.
type ClusterStandby interface {
	// Paired reports whether a standby pair joins two servers of the
	// cluster, the panel's own for an empty ID, either one being its
	// primary: the primary's database servers keep their replicas on the
	// standby, and while the pair fails back, those that failed over keep
	// theirs on the primary.
	Paired(ctx context.Context, rd store.Reader, a, b store.ID) (bool, error)
}

// StandbyPaired reports whether a standby pair joins two servers of the
// cluster (ClusterStandby), as rd has the pairs. No pair joins any while no
// module that keeps a cluster provides cluster.servers.
func StandbyPaired(ctx context.Context, reg *Registry, rd store.Reader, a, b store.ID) (bool, error) {
	servers, err := Servers.Get(reg)
	if err != nil {
		return false, nil
	}
	s, ok := servers.(ClusterStandby)
	if !ok {
		return false, nil
	}
	return s.Paired(ctx, rd, a, b)
}

// ClusterPorts is what a capability's provider also does when what its
// module runs on one server of a cluster takes connections from others:
// databases.provisioning does, for the database servers that sites and
// apps on other servers use. The cluster module opens each port in the
// firewall of the server it is on to the networks listed alone, and closes
// what is no longer listed.
type ClusterPorts interface {
	// ClusterPorts lists the TCP ports to open, by server.
	ClusterPorts(ctx context.Context, rd store.Reader) ([]ClusterPort, error)
}

// ClusterPort is a TCP port of a server of a cluster that networks may
// reach.
type ClusterPort struct {
	// Server is the server the port is on; empty for the panel's own.
	Server store.ID
	Port   int
	// From are the networks that may reach it, such as the address of the
	// server whose sites use a database server.
	From []netip.Prefix
	// Owner is what listens on the port, such as a database server.
	Owner store.ID
}

// EdgeOf returns the router of the edge that serves what runs on server:
// own, the panel's, for the panel's own server, and the joined server's
// through the cluster otherwise.
func EdgeOf(ctx context.Context, reg *Registry, own edge.Router, server store.ID) (edge.Router, error) {
	if server == "" {
		return own, nil
	}
	if servers, err := Servers.Get(reg); err == nil {
		if e, ok := servers.(ClusterEdges); ok {
			return e.Edge(ctx, server)
		}
	}
	return nil, fmt.Errorf("it runs on the server %s, whose edge no module reaches", server)
}

// AgentOf returns the agent of the server something runs on: own, the
// panel's, for the panel's own server, and the joined server's through the
// cluster otherwise.
func AgentOf(ctx context.Context, reg *Registry, own agent.Client, server store.ID) (agent.Client, error) {
	if server == "" {
		return own, nil
	}
	servers, err := Servers.Get(reg)
	if err != nil {
		return nil, fmt.Errorf("it runs on the server %s, which no module reaches", server)
	}
	return servers.Agent(ctx, server)
}

// Placer is the change pipeline's Place for a registry: the cluster's
// placement while cluster.servers is provided by something that places,
// and the panel's own server otherwise.
func Placer(reg *Registry) func(ctx context.Context, rd store.Reader, r *store.Resource) (store.ID, error) {
	return func(ctx context.Context, rd store.Reader, r *store.Resource) (store.ID, error) {
		servers, err := Servers.Get(reg)
		if err != nil {
			return "", nil
		}
		p, ok := servers.(ClusterPlacement)
		if !ok {
			return "", nil
		}
		return p.Place(ctx, rd, r)
	}
}
