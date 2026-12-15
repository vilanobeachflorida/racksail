package performance

import (
	"context"
	"math"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Defaults are the settings the module measures as right for this server:
// worked out from its memory and processors, the sites and database
// servers it runs, and what PHP's requests were measured to use, rather
// than fixed numbers.
type Defaults struct {
	// What they were measured from.
	MemoryMB    int     `json:"memoryMB" doc:"The server's memory, in MB"`
	CPUs        int     `json:"cpus" doc:"The server's processor threads"`
	PHPSites    int     `json:"phpSites" doc:"The PHP sites it runs"`
	SQLServers  int     `json:"sqlServers" doc:"The SQL database servers it runs"`
	RequestMB   float64 `json:"requestMB" doc:"The memory a PHP request was measured to use, 95th percentile across sites, in MB; an estimate until measured"`
	Measured    bool    `json:"measured" doc:"Whether RequestMB was measured rather than estimated"`
	PHPBudgetMB int     `json:"phpBudgetMB" doc:"The memory left for PHP once the system and the database servers have theirs, in MB"`
	// The defaults.
	Workers             int `json:"workers" doc:"PHP workers a site gets"`
	OPcacheMB           int `json:"opcacheMB" doc:"OPcache memory a PHP site gets, in MiB"`
	DatabaseMemoryMB    int `json:"databaseMemoryMB" doc:"Memory for a shared SQL server's buffers, in MB"`
	DatabaseConnections int `json:"databaseConnections" doc:"Connections a shared SQL server takes"`
	CacheMemoryMB       int `json:"cacheMemoryMB" doc:"Memory for an object cache, in MB"`
}

// What the defaults keep for the system itself, Racksail's own services
// included, and assume of a PHP request until one is measured.
const (
	reservedMB         = 768
	estimatedRequestMB = 48
	maxDefaultWorkers  = 32
)

// workload is what the server runs, as the defaults count it.
type workload struct {
	phpSites    int
	sqlServers  int
	sqlMemoryMB int
	cacheMB     int
	requestMB   []float64
	// workers is how many PHP workers the sites using each SQL server
	// have, by server.
	workers map[store.ID]int
}

// measureDefaults works the defaults out from the machine and what it runs.
func measureDefaults(facts system.MachineFacts, w workload) Defaults {
	d := Defaults{
		MemoryMB: int(facts.UsableMemory() >> 20), CPUs: max(facts.CPU.Threads, facts.CPU.Cores, 1),
		PHPSites: w.phpSites, SQLServers: w.sqlServers, RequestMB: estimatedRequestMB,
	}
	if len(w.requestMB) > 0 {
		d.RequestMB, d.Measured = math.Ceil(percentile(append([]float64(nil), w.requestMB...), 95)), true
	}
	if d.MemoryMB <= 0 {
		d.MemoryMB = 1024
	}
	// A shared SQL server takes a quarter of the memory on a server that
	// also runs sites, and half on one that doesn't.
	share := 0.25
	if w.phpSites == 0 {
		share = 0.5
	}
	d.DatabaseMemoryMB = clamp(int(float64(d.MemoryMB)*share), 128, 32768)
	sqlMB := w.sqlMemoryMB
	if sqlMB == 0 && w.sqlServers > 0 {
		sqlMB = d.DatabaseMemoryMB
	}
	d.PHPBudgetMB = max(d.MemoryMB-reservedMB-sqlMB-w.cacheMB, 256)
	perSite := float64(d.PHPBudgetMB) / float64(max(w.phpSites, 1))
	d.Workers = clamp(int(perSite/d.RequestMB), 2, min(4*d.CPUs, maxDefaultWorkers))
	d.OPcacheMB = 128
	switch {
	case d.MemoryMB < 2048:
		d.OPcacheMB = 64
	case d.MemoryMB >= 16384:
		d.OPcacheMB = 256
	}
	d.CacheMemoryMB = 64
	if d.MemoryMB >= 4096 {
		d.CacheMemoryMB = 128
	}
	d.DatabaseConnections = 100
	for _, n := range w.workers {
		d.DatabaseConnections = max(d.DatabaseConnections, n+n/5+10)
	}
	d.DatabaseConnections = min(d.DatabaseConnections, 1000)
	return d
}

func clamp(v, lo, hi int) int { return max(lo, min(v, hi)) }

// machine asks the agent what the server has.
func (m *Module) machine(ctx context.Context) (system.MachineFacts, error) {
	svc := m.services()
	return agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
}

// currentDefaults are the defaults the last round measured, or what they
// are now when no round has run yet, as right after the panel starts.
func (m *Module) currentDefaults(ctx context.Context) Defaults {
	m.mu.Lock()
	d, facts := m.lastDefaults, m.facts
	m.mu.Unlock()
	if d != nil {
		return *d
	}
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return Defaults{}
	}
	if facts == nil {
		f, err := m.machine(ctx)
		if err != nil {
			return Defaults{}
		}
		m.setFacts(f)
		facts = &f
	}
	w, err := m.readWorld(ctx, svc.Store)
	if err != nil {
		return Defaults{}
	}
	measured := measureDefaults(*facts, w.workload(nil))
	m.setDefaults(measured)
	return measured
}
