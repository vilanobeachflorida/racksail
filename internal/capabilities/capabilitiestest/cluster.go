package capabilitiestest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Cluster is a fake of cluster.servers: servers with the agents that
// answer for them, such as agents of simulated servers, the standby pairs
// that join them and the moves it was told of.
type Cluster struct {
	// Err, when set, is what every call answers.
	Err error

	mu      sync.Mutex
	servers []capabilities.ClusterServer
	agents  map[store.ID]agent.Client
	moved   map[store.ID]store.ID
	// pairs are the standby pairs, by primary and standby.
	pairs map[[2]store.ID]bool
}

var (
	_ capabilities.ClusterServers = (*Cluster)(nil)
	_ capabilities.ClusterStandby = (*Cluster)(nil)
)

// NewCluster returns a fake whose own server, the panel's, has the agent
// given.
func NewCluster(own capabilities.ClusterServer, client agent.Client) *Cluster {
	own.ID = ""
	return &Cluster{servers: []capabilities.ClusterServer{own}, agents: map[store.ID]agent.Client{"": client}, moved: map[store.ID]store.ID{}, pairs: map[[2]store.ID]bool{}}
}

// Join adds a server with the agent that answers for it.
func (c *Cluster) Join(s capabilities.ClusterServer, client agent.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.servers = append(c.servers, s)
	c.agents[s.ID] = client
}

// Pair joins two servers with a standby pair, the panel's own for an empty
// ID, as the cluster module does once one is added.
func (c *Cluster) Pair(primary, standby store.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pairs[[2]store.ID{primary, standby}] = true
}

// Unpair removes the standby pair of two servers, as removing it does.
func (c *Cluster) Unpair(primary, standby store.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pairs, [2]store.ID{primary, standby})
}

// Moves lists the resources it was told moved, and where to.
func (c *Cluster) Moves() map[store.ID]store.ID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.moved)
}

// Servers implements capabilities.ClusterServers.
func (c *Cluster) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	if c.Err != nil {
		return nil, c.Err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.servers), nil
}

// Agent implements capabilities.ClusterServers.
func (c *Cluster) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	if c.Err != nil {
		return nil, c.Err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.agents[server]
	if !ok {
		return nil, fmt.Errorf("no server %s in the cluster", server)
	}
	return a, nil
}

// Moved implements capabilities.ClusterServers.
func (c *Cluster) Moved(ctx context.Context, resource, server store.ID) error {
	if c.Err != nil {
		return c.Err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.agents[server]; !ok {
		return fmt.Errorf("no server %s in the cluster", server)
	}
	c.moved[resource] = server
	return nil
}

// Paired implements capabilities.ClusterStandby.
func (c *Cluster) Paired(ctx context.Context, rd store.Reader, a, b store.ID) (bool, error) {
	if c.Err != nil {
		return false, c.Err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return a != b && (c.pairs[[2]store.ID{a, b}] || c.pairs[[2]store.ID{b, a}]), nil
}
