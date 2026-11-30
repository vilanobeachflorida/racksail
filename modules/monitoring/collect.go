package monitoring

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Every minute the collector samples the machine through the agent, the
// control groups of what runs on it, what the edge served for each owner
// and every module's own metrics. The agent reports counters that only
// grow; rates are what grew since the sample before, per second.

// maxUnitsPerCall is how many units one GetMetrics call may measure.
const maxUnitsPerCall = 1000

// latestValue is a series' value from the last round.
type latestValue struct {
	Scope    store.Scope
	Resource store.ID
	Value    float64
	At       time.Time
}

// counterMark is a counter's value when it was last read.
type counterMark struct {
	Value float64
	At    time.Time
}

// collector samples metrics.
type collector struct {
	m *Module

	mu     sync.Mutex
	prev   *agent.MachineMetrics
	prevAt time.Time
	// traffic is what each server's edge said it served at the last
	// round, by server, "" for the panel's own.
	traffic  map[store.ID]*edge.Traffic
	trafficT map[store.ID]time.Time
	counters map[seriesKey]counterMark
	latest   map[seriesKey]latestValue
	// samples are the modules' own metrics as they reported them, for the
	// Prometheus endpoint.
	samples []capabilities.MetricSample
	targets []watched
	stats   collectStats
}

// collectStats are how the rounds go, the module's own metrics.
type collectStats struct {
	Rounds   int64
	Failures int64
	LastAt   time.Time
	Duration time.Duration
	Series   int
	LastErr  string
}

func newCollector(m *Module) *collector {
	return &collector{m: m, counters: map[seriesKey]counterMark{}, latest: map[seriesKey]latestValue{}}
}

// round samples everything once and keeps the values of the minute.
func (c *collector) round(ctx context.Context, now time.Time) error {
	start := time.Now()
	m := c.m
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return errNoServices
	}
	ds, err := m.store(ctx)
	if err != nil {
		return err
	}
	targets := m.watchedTargets(ctx)
	var units []string
	for _, t := range targets {
		for _, u := range measuredUnits(t.MonitoringTarget) {
			if !slices.Contains(units, u) {
				units = append(units, u)
			}
		}
	}
	mm, err := c.measure(ctx, units)
	var samples []sample
	if err == nil {
		samples = c.machineSamples(mm, targets, now)
	}
	samples = append(samples, c.trafficSamples(ctx, now)...)
	samples = append(samples, c.moduleSamples(ctx, now)...)
	writeErr := ds.metrics.Write(ctx, now, samples)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.targets = targets
	for _, s := range samples {
		c.latest[s.Key] = latestValue{Scope: s.Scope, Resource: s.Resource, Value: s.Value, At: now}
	}
	// What wasn't measured for ten minutes is gone, such as a stopped
	// service's.
	for k, v := range c.latest {
		if now.Sub(v.At) > 10*time.Minute {
			delete(c.latest, k)
		}
	}
	c.stats.Rounds++
	c.stats.LastAt, c.stats.Duration, c.stats.Series = now, time.Since(start), len(c.latest)
	err = errors.Join(err, writeErr)
	if err != nil {
		c.stats.Failures++
		c.stats.LastErr = err.Error()
	} else {
		c.stats.LastErr = ""
	}
	return err
}

// measure asks the agent for the machine's and the units' counters.
func (c *collector) measure(ctx context.Context, units []string) (agent.MachineMetrics, error) {
	svc := c.m.services()
	if len(units) == 0 {
		return agent.GetMetrics.Call(ctx, svc.Agent, agent.MetricsInput{}, agent.CallOptions{})
	}
	var out agent.MachineMetrics
	for i := 0; i < len(units); i += maxUnitsPerCall {
		batch := units[i:min(i+maxUnitsPerCall, len(units))]
		mm, err := agent.GetMetrics.Call(ctx, svc.Agent, agent.MetricsInput{Units: batch}, agent.CallOptions{})
		if err != nil {
			return out, err
		}
		if i == 0 {
			out.System = mm.System
		}
		out.Units = append(out.Units, mm.Units...)
	}
	return out, nil
}

// rate is how fast a counter grew between two readings, per second; false
// when it went back, as after a restart.
func rate(cur, prev float64, dt time.Duration) (float64, bool) {
	if dt <= 0 || cur < prev {
		return 0, false
	}
	return (cur - prev) / dt.Seconds(), true
}

// machineSamples turns the agent's counters into the minute's values.
func (c *collector) machineSamples(mm agent.MachineMetrics, targets []watched, now time.Time) []sample {
	c.mu.Lock()
	prev, prevAt := c.prev, c.prevAt
	c.prev, c.prevAt = &mm, now
	c.mu.Unlock()
	server := store.ServerScope()
	var out []sample
	add := func(name, target string, v float64) {
		out = append(out, sample{Key: seriesKey{Name: name, Target: target}, Scope: server, Value: v})
	}
	sys := mm.System
	mem := sys.Memory
	add(MetricLoad, "", sys.Load.One)
	add(MetricMemory, "", float64(mem.UsedBytes()))
	if mem.TotalBytes > 0 {
		add(MetricMemoryPercent, "", 100*float64(mem.UsedBytes())/float64(mem.TotalBytes))
	}
	add(MetricSwap, "", float64(mem.SwapTotalBytes-mem.SwapFreeBytes))
	add(MetricPressureCPU, "", sys.Pressure.CPU.Some60)
	add(MetricPressureMemory, "", sys.Pressure.Memory.Some60)
	add(MetricPressureIO, "", sys.Pressure.IO.Some60)
	for _, fs := range sys.Filesystems {
		add(MetricFSUsed, fs.Mount, float64(fs.UsedBytes))
		if total := fs.UsedBytes + fs.FreeBytes; total > 0 {
			add(MetricFSPercent, fs.Mount, 100*float64(fs.UsedBytes)/float64(total))
		}
		if fs.InodesTotal > 0 {
			add(MetricFSInodes, fs.Mount, 100*float64(fs.InodesTotal-fs.InodesFree)/float64(fs.InodesTotal))
		}
	}
	if prev != nil {
		dt := now.Sub(prevAt)
		if total := sys.CPU.Total() - prev.System.CPU.Total(); total > 0 {
			busy := sys.CPU.Busy() - prev.System.CPU.Busy()
			add(MetricCPU, "", min(100, max(0, 100*float64(busy)/float64(total))))
		}
		before := map[string]system.DiskIO{}
		for _, d := range prev.System.Disks {
			before[d.Name] = d
		}
		for _, d := range sys.Disks {
			if strings.HasPrefix(d.Name, "loop") || strings.HasPrefix(d.Name, "ram") {
				continue
			}
			if p, ok := before[d.Name]; ok {
				if r, ok := rate(float64(d.ReadBytes), float64(p.ReadBytes), dt); ok {
					add(MetricDiskRead, d.Name, r)
				}
				if r, ok := rate(float64(d.WriteBytes), float64(p.WriteBytes), dt); ok {
					add(MetricDiskWrite, d.Name, r)
				}
			}
		}
		nets := map[string]system.NetIO{}
		for _, n := range prev.System.Networks {
			nets[n.Interface] = n
		}
		for _, n := range sys.Networks {
			if n.Interface == "lo" {
				continue
			}
			if p, ok := nets[n.Interface]; ok {
				if r, ok := rate(float64(n.RxBytes), float64(p.RxBytes), dt); ok {
					add(MetricNetRx, n.Interface, r)
				}
				if r, ok := rate(float64(n.TxBytes), float64(p.TxBytes), dt); ok {
					add(MetricNetTx, n.Interface, r)
				}
			}
		}
	}

	cur := map[string]system.UnitMetrics{}
	for _, u := range mm.Units {
		cur[u.Unit] = u
	}
	old := map[string]system.UnitMetrics{}
	if prev != nil {
		for _, u := range prev.Units {
			old[u.Unit] = u
		}
	}
	for _, t := range targets {
		var total, before system.UnitMetrics
		found, hadBefore := false, true
		for _, u := range measuredUnits(t.MonitoringTarget) {
			um, ok := cur[u]
			if !ok {
				continue
			}
			found = true
			total.CPUUsage += um.CPUUsage
			total.MemoryBytes += um.MemoryBytes
			total.IOReadBytes += um.IOReadBytes
			total.IOWriteBytes += um.IOWriteBytes
			total.Tasks += um.Tasks
			// A resource's units wait as much as the one that waits most.
			total.Pressure.CPU.Some60 = max(total.Pressure.CPU.Some60, um.Pressure.CPU.Some60)
			total.Pressure.Memory.Some60 = max(total.Pressure.Memory.Some60, um.Pressure.Memory.Some60)
			total.Pressure.IO.Some60 = max(total.Pressure.IO.Some60, um.Pressure.IO.Some60)
			if p, ok := old[u]; ok {
				before.CPUUsage += p.CPUUsage
				before.IOReadBytes += p.IOReadBytes
				before.IOWriteBytes += p.IOWriteBytes
			} else {
				hadBefore = false
			}
		}
		if !found {
			continue
		}
		res := func(name string, v float64) {
			out = append(out, sample{Key: seriesKey{Name: name, Target: t.Key}, Scope: t.Scope, Resource: t.Resource, Value: v})
		}
		res(MetricResMemory, float64(total.MemoryBytes))
		res(MetricResTasks, float64(total.Tasks))
		res(MetricResPressureCPU, total.Pressure.CPU.Some60)
		res(MetricResPressureMemory, total.Pressure.Memory.Some60)
		res(MetricResPressureIO, total.Pressure.IO.Some60)
		if prev != nil && hadBefore {
			dt := now.Sub(prevAt)
			if r, ok := rate(float64(total.CPUUsage), float64(before.CPUUsage), dt); ok {
				res(MetricResCPU, 100*r/float64(time.Second))
			}
			if r, ok := rate(float64(total.IOReadBytes), float64(before.IOReadBytes), dt); ok {
				res(MetricResRead, r)
			}
			if r, ok := rate(float64(total.IOWriteBytes), float64(before.IOWriteBytes), dt); ok {
				res(MetricResWrite, r)
			}
		}
	}
	return out
}

// trafficSamples are the requests and bytes the edges served for each
// owner since the round before: the panel's own server's edge, and that of
// every other server of the cluster, each against what it said the round
// before.
func (c *collector) trafficSamples(ctx context.Context, now time.Time) []sample {
	svc := c.m.services()
	sums := map[seriesKey]*sample{}
	var order []seriesKey
	add := func(s sample) {
		if have, ok := sums[s.Key]; ok {
			have.Value += s.Value
			return
		}
		sums[s.Key] = &s
		order = append(order, s.Key)
	}
	scopes := newScopeCache(svc.Store)
	for _, server := range edgeServers(ctx, svc) {
		router, err := capabilities.EdgeOf(ctx, svc.Capabilities, svc.Edge, server)
		if err != nil {
			continue
		}
		reader, ok := router.(edge.TrafficReader)
		if !ok {
			continue
		}
		tr, err := reader.Traffic(ctx)
		if err != nil {
			continue
		}
		c.mu.Lock()
		if c.traffic == nil {
			c.traffic, c.trafficT = map[store.ID]*edge.Traffic{}, map[store.ID]time.Time{}
		}
		prev, prevAt := c.traffic[server], c.trafficT[server]
		c.traffic[server], c.trafficT[server] = &tr, now
		c.mu.Unlock()
		if prev == nil || !prev.Since.Equal(tr.Since) {
			continue
		}
		before := map[store.ID]edge.OwnerTraffic{}
		for _, o := range prev.Owners {
			before[o.Owner] = o
		}
		dt := now.Sub(prevAt)
		for _, o := range tr.Owners {
			p := before[o.Owner]
			scope, ok := scopes.of(ctx, o.Owner)
			if !ok {
				continue
			}
			if r, ok := rate(float64(o.Requests), float64(p.Requests), dt); ok {
				add(sample{Key: seriesKey{Name: MetricRequests, Target: string(o.Owner)}, Scope: scope, Resource: o.Owner, Value: r})
			}
			if r, ok := rate(float64(o.Bytes), float64(p.Bytes), dt); ok {
				add(sample{Key: seriesKey{Name: MetricBandwidth, Target: string(o.Owner)}, Scope: scope, Resource: o.Owner, Value: r})
			}
		}
	}
	out := make([]sample, 0, len(order))
	for _, k := range order {
		out = append(out, *sums[k])
	}
	return out
}

// edgeServers are the servers whose edges serve sites: the panel's own,
// "", and every other server of the cluster.
func edgeServers(ctx context.Context, svc *modules.Services) []store.ID {
	out := []store.ID{""}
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
			out = append(out, s.ID)
		}
	}
	return out
}

// moduleSamples are every module's own metrics: gauges as they are, and
// counters as how fast they grew.
func (c *collector) moduleSamples(ctx context.Context, now time.Time) []sample {
	svc := c.m.services()
	if svc.Capabilities == nil {
		return nil
	}
	var raw []capabilities.MetricSample
	for _, p := range capabilities.Monitoring.All(svc.Capabilities) {
		got, err := p.Impl.Collect(ctx)
		if err != nil && svc.Log != nil {
			svc.Log.Warn("reading a module's metrics", "module", p.Module, "error", err)
		}
		for _, s := range got {
			if s.Validate() == nil && strings.HasPrefix(s.Name, "racksail_"+p.Module+"_") {
				raw = append(raw, s)
			}
		}
	}
	scopes := newScopeCache(svc.Store)
	var out []sample
	c.mu.Lock()
	defer c.mu.Unlock()
	c.samples = raw
	seen := map[seriesKey]bool{}
	for _, s := range raw {
		key := seriesKey{Name: s.Name, Target: string(s.Resource), Labels: labelString(s.Labels)}
		if seen[key] {
			continue
		}
		seen[key] = true
		scope := store.ServerScope()
		if s.Resource != "" {
			sc, ok := scopes.of(ctx, s.Resource)
			if !ok {
				continue
			}
			scope = sc
		}
		v := s.Value
		if s.Counter {
			prev, had := c.counters[key]
			c.counters[key] = counterMark{Value: s.Value, At: now}
			r, ok := rate(s.Value, prev.Value, now.Sub(prev.At))
			if !had || !ok {
				continue
			}
			v = r
		}
		out = append(out, sample{Key: key, Scope: scope, Resource: s.Resource, Value: v})
	}
	for k, mark := range c.counters {
		if now.Sub(mark.At) > 10*time.Minute {
			delete(c.counters, k)
		}
	}
	return out
}

// current returns a copy of the latest values.
func (c *collector) current() map[seriesKey]latestValue {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[seriesKey]latestValue, len(c.latest))
	for k, v := range c.latest {
		out[k] = v
	}
	return out
}

// lastTargets returns what the last round watched.
func (c *collector) lastTargets() []watched {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.targets)
}

// moduleMetrics returns the modules' own metrics as they last reported
// them.
func (c *collector) moduleMetrics() []capabilities.MetricSample {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.samples)
}

// statistics returns how the rounds go.
func (c *collector) statistics() collectStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

// scopeCache finds who resources belong to, reading each once.
type scopeCache struct {
	rd   store.Reader
	seen map[store.ID]*store.Scope
}

func newScopeCache(rd store.Reader) *scopeCache {
	return &scopeCache{rd: rd, seen: map[store.ID]*store.Scope{}}
}

// of returns who a resource belongs to; false for what isn't a resource,
// or is gone.
func (s *scopeCache) of(ctx context.Context, id store.ID) (store.Scope, bool) {
	if sc, ok := s.seen[id]; ok {
		if sc == nil {
			return store.Scope{}, false
		}
		return *sc, true
	}
	if !id.Valid() || s.rd == nil {
		s.seen[id] = nil
		return store.Scope{}, false
	}
	r, err := s.rd.Get(ctx, id)
	if err != nil {
		s.seen[id] = nil
		return store.Scope{}, false
	}
	sc := r.Scope
	s.seen[id] = &sc
	return sc, true
}
