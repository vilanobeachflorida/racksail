package performance

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// roundStats are counts of the collection loop, for the health check and
// the module's metrics.
type roundStats struct {
	mu       sync.Mutex
	rounds   int64
	failures int64
	// targetFailures counts targets whose measurement failed.
	targetFailures int64
	last           time.Time
	lastOK         time.Time
	lastErr        string
}

func (s *roundStats) record(at time.Time, err error, failedTargets int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rounds++
	s.last = at
	s.targetFailures += int64(failedTargets)
	if err != nil {
		s.failures++
		s.lastErr = err.Error()
		return
	}
	s.lastOK, s.lastErr = at, ""
}

func (s *roundStats) snapshot() (rounds, failures, targetFailures int64, last, lastOK time.Time, lastErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rounds, s.failures, s.targetFailures, s.last, s.lastOK, s.lastErr
}

// world is what one round reads of the store: every site, database server
// and database, and the module's own resources by what they are about.
type world struct {
	sites       []*site
	servers     []*server
	dbServer    map[store.ID]store.ID
	profiles    map[store.ID]*profileObj
	caches      map[store.ID]*objectCacheObj
	comparisons []*comparisonObj
	images      []*imagesObj
	presets     map[store.ID]*presetObj
}

type (
	profileObj     = store.Object[ProfileSpec, ProfileStatus]
	presetObj      = store.Object[PresetSpec, PresetStatus]
	comparisonObj  = store.Object[ComparisonSpec, ComparisonStatus]
	capacityObj    = store.Object[CapacityTestSpec, CapacityTestStatus]
	objectCacheObj = store.Object[ObjectCacheSpec, ObjectCacheStatus]
	imagesObj      = store.Object[ImageOptimizationSpec, ImageOptimizationStatus]
)

// readWorld reads what a round looks at.
func (m *Module) readWorld(ctx context.Context, rd store.Reader) (*world, error) {
	svc := m.services()
	w := &world{
		dbServer: map[store.ID]store.ID{}, profiles: map[store.ID]*profileObj{}, caches: map[store.ID]*objectCacheObj{},
		presets: map[store.ID]*presetObj{},
	}
	if err := eachOf(ctx, rd, svc.Kinds, kindSite, func(r *store.Resource) error {
		s, err := siteOf(ctx, rd, r)
		if err != nil {
			return err
		}
		w.sites = append(w.sites, s)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := eachOf(ctx, rd, svc.Kinds, kindServer, func(r *store.Resource) error {
		s, err := serverOf(ctx, rd, r)
		if err != nil {
			return err
		}
		w.servers = append(w.servers, s)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := eachOf(ctx, rd, svc.Kinds, kindDatabase, func(r *store.Resource) error {
		var spec struct {
			Server store.ID `json:"server"`
		}
		if decodeJSON(r.Spec, &spec) == nil && spec.Server != "" {
			w.dbServer[r.ID] = spec.Server
		}
		return nil
	}); err != nil {
		return nil, err
	}
	profiles, err := listAll(ctx, rd, Profile)
	if err != nil {
		return nil, err
	}
	for _, p := range profiles {
		w.profiles[p.Spec.Target] = p
	}
	caches, err := listAll(ctx, rd, ObjectCache)
	if err != nil {
		return nil, err
	}
	for _, c := range caches {
		w.caches[c.Spec.Site] = c
	}
	presets, err := listAll(ctx, rd, Preset)
	if err != nil {
		return nil, err
	}
	for _, p := range presets {
		w.presets[p.Spec.Site] = p
	}
	if w.comparisons, err = listAll(ctx, rd, Comparison); err != nil {
		return nil, err
	}
	if w.images, err = listAll(ctx, rd, ImageOptimization); err != nil {
		return nil, err
	}
	return w, nil
}

// workload counts what the server runs, for the measured defaults.
func (w *world) workload(series func(store.ID) Series) workload {
	out := workload{workers: map[store.ID]int{}}
	for _, s := range w.servers {
		if s.cache() {
			out.cacheMB += s.memoryMB()
			continue
		}
		out.sqlServers++
		out.sqlMemoryMB += s.memoryMB()
	}
	for _, s := range w.sites {
		if !s.php() {
			continue
		}
		out.phpSites++
		if srv, ok := w.dbServer[s.spec.Database]; ok {
			out.workers[srv] += s.workers()
		}
		if series != nil {
			if v, ok := series(s.res.ID).Max(mMemoryP95); ok && v > 0 {
				out.requestMB = append(out.requestMB, v)
			}
		}
	}
	return out
}

// accountSites counts the PHP sites of each account, which share its
// limits.
func (w *world) accountSites() map[string]int {
	out := map[string]int{}
	for _, s := range w.sites {
		if s.php() && s.account != "" {
			out[s.account]++
		}
	}
	return out
}

// serverWorkers adds up the PHP workers of the sites whose databases a
// server holds.
func (w *world) serverWorkers(id store.ID) int {
	n := 0
	for _, s := range w.sites {
		if s.php() && w.dbServer[s.spec.Database] == id {
			n += s.workers()
		}
	}
	return n
}

// Round measures every site and database server once, evaluates the
// rules, decides the comparisons whose windows ended, lets auto-tune act,
// runs the image optimizations that are due and drops what is too old to
// keep. The module runs it every few minutes.
func (m *Module) Round(ctx context.Context) error {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil || !m.on() {
		return nil
	}
	m.rounds.Lock()
	defer m.rounds.Unlock()
	now := m.now()
	settings := m.settings(ctx)
	w, defaults, err := m.prepare(ctx, now)
	if err != nil {
		m.stats.record(now, err, 0)
		return err
	}
	failed := 0
	var firstErr error
	for _, s := range w.sites {
		if err := m.measureSite(ctx, w, s, settings, defaults, now); err != nil {
			failed++
			firstErr = cmp(firstErr, err)
			m.log().Warn("measuring a site", "site", s.res.ID, "error", err)
		}
	}
	for _, s := range w.servers {
		if err := m.measureServer(ctx, w, s, defaults, now); err != nil {
			failed++
			firstErr = cmp(firstErr, err)
			m.log().Warn("measuring a database server", "server", s.res.ID, "error", err)
		}
	}
	m.updateCaches(ctx, w, now)
	m.decideComparisons(ctx, w, now)
	m.autoTune(ctx, w, now)
	m.runDueImages(ctx, w, now)
	if err := m.tidy(ctx, w, settings, now); err != nil {
		m.log().Warn("dropping old measurements", "error", err)
	}
	if err := m.releaseCacheServers(ctx, w); err != nil {
		m.log().Warn("removing the servers of object caches that are gone", "error", err)
	}
	// A round in which every target failed failed as a whole; one that
	// measured some is a round that worked.
	var roundErr error
	if failed > 0 && failed == len(w.sites)+len(w.servers) {
		roundErr = firstErr
	}
	m.stats.record(now, roundErr, failed)
	return roundErr
}

// measureEvery is how often a target is measured on request at most:
// measuring runs programs in its PHP pool or on its database server.
const measureEvery = time.Minute

// measureTurn takes a target's turn to be measured on request, or only
// checks that it has one when take is false. Without one, it says how many
// seconds are left before the target may be measured again.
func (m *Module) measureTurn(id store.ID, take bool) (int, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if wait := m.asked[id].Add(measureEvery).Sub(now); wait > 0 {
		return int(math.Ceil(wait.Seconds())), false
	}
	if !take {
		return 0, true
	}
	// Turns that are over are forgotten, so the map holds the last minute's.
	maps.DeleteFunc(m.asked, func(_ store.ID, at time.Time) bool { return !at.Add(measureEvery).After(now) })
	if m.asked == nil {
		m.asked = map[store.ID]time.Time{}
	}
	m.asked[id] = now
	return 0, true
}

// measureNow measures one site or database server now, for whoever asked,
// and runs the rules again on what it found. Its own failure is the
// answer. It isn't one of the collection loop's rounds, whose counts and
// health stay as the rounds left them.
func (m *Module) measureNow(ctx context.Context, id store.ID) error {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil || !m.on() {
		return i18n.ErrUnavailable.New("what", "Performance")
	}
	m.rounds.Lock()
	defer m.rounds.Unlock()
	now := m.now()
	w, defaults, err := m.prepare(ctx, now)
	if err != nil {
		return err
	}
	for _, s := range w.sites {
		if s.res.ID == id {
			return m.measureSite(ctx, w, s, m.settings(ctx), defaults, now)
		}
	}
	for _, s := range w.servers {
		if s.res.ID == id {
			return m.measureServer(ctx, w, s, defaults, now)
		}
	}
	return store.ErrNotFound.New("what", string(id))
}

// prepare reads what measuring starts from: the store, the server's facts
// and the defaults they measure to.
func (m *Module) prepare(ctx context.Context, now time.Time) (*world, Defaults, error) {
	w, err := m.readWorld(ctx, m.services().Store)
	if err != nil {
		return nil, Defaults{}, err
	}
	facts, err := m.machine(ctx)
	if err != nil {
		return nil, Defaults{}, fmt.Errorf("reading the server's facts: %w", err)
	}
	m.setFacts(facts)
	data := m.store()
	defaults := measureDefaults(facts, w.workload(func(id store.ID) Series {
		s, _ := data.Series(ctx, id, now.Add(-24*time.Hour))
		return s
	}))
	m.setDefaults(defaults)
	return w, defaults, nil
}

func cmp(first, err error) error {
	if first != nil {
		return first
	}
	return err
}

// newState starts the state of a target after a reading.
func newState(prev collectorState, at time.Time) collectorState {
	return collectorState{At: at, Counters: map[string]float64{}, Started: prev.Started, Edge: prev.Edge, PHPLog: prev.PHPLog}
}

// counterDelta is how much a counter grew since the last reading, false
// when there is nothing to compare with: a first reading, or a counter
// that started over.
func counterDelta(prev collectorState, restarted bool, name string, cur float64) (float64, bool) {
	before, ok := prev.Counters[name]
	if !ok || restarted || cur < before {
		return 0, false
	}
	return cur - before, true
}

// measureSite reads a site's PHP and what the edge answered for it, records
// the sample and evaluates the rules.
func (m *Module) measureSite(ctx context.Context, w *world, s *site, settings Settings, defaults Defaults, now time.Time) error {
	data := m.store()
	prev, err := data.State(ctx, s.res.ID)
	if err != nil {
		return err
	}
	profile := w.profiles[s.res.ID]
	slowMS := settings.slowMS()
	if profile != nil && profile.Spec.SlowRequestMS > 0 {
		slowMS = profile.Spec.SlowRequestMS
	}
	sample := Sample{At: now, Values: map[string]float64{}}
	st := newState(prev, now)
	state := stateMeasured
	var readErr error
	phpRequests := -1.0
	var phpSlow []RequestDigest
	var access *PHPAccess
	elapsed := now.Sub(prev.At)
	if prev.At.IsZero() || elapsed <= 0 || elapsed > 24*time.Hour {
		elapsed = settings.interval()
	}
	if s.php() && s.account != "" && !s.suspended() {
		in := PHPInput{Account: s.account, Site: s.spec.Name, AccessFrom: prev.PHPLog, SlowMS: slowMS}
		client, err := m.agentOn(ctx, s.res.Server)
		var reading PHPReading
		if err == nil {
			reading, err = ReadPHP.Call(ctx, client, in, agent.CallOptions{Owner: s.res.ID})
		}
		switch {
		case err != nil:
			readErr, state = err, stateFailed
		case !reading.Running:
			state = stateAsleep
		default:
			phpRequests, phpSlow = recordPHP(&sample, &st, prev, reading, s, slowMS, elapsed)
			if reading.Pool == nil {
				state = statePartial
			}
		}
		if reading.AccessError != "" {
			m.log().Warn("reading a site's PHP access log", "site", s.res.ID, "error", reading.AccessError)
		}
		// What the log held happened whether or not PHP runs now.
		if access = reading.Access; access != nil {
			phpRequests = recordAccess(&sample, &st, access, phpRequests, elapsed)
		}
	}
	logged := m.recordEdge(ctx, &sample, &st, prev, s, slowMS, phpRequests, now)
	if access != nil {
		// PHP's own log holds every request it answered, once, with how
		// long PHP took and what it used.
		sample.Slow = accessDigests(access.Slow)
		sample.Values[mSlow] = float64(access.SlowRequests)
	} else {
		sample.Slow = withPHPSlow(sample.Slow, phpSlow, logged)
	}
	if len(sample.Values) == 0 && readErr == nil && state == stateMeasured {
		state = stateAsleep
	}
	if err := data.Record(ctx, s.res.ID, sample, st); err != nil {
		return err
	}
	f := Findings{At: now, State: state}
	if readErr != nil {
		f.Error = i18n.From(readErr).Message
	}
	return m.evaluate(ctx, w, target{site: s}, profile, defaults, f, now, readErr)
}

// recordPHP turns a reading of a site's pool into the sample's values and
// returns how many requests PHP answered since the last reading, or -1
// when the status page didn't say, and the slow last requests of the
// pool's idle workers that the last reading didn't see.
func recordPHP(sample *Sample, st *collectorState, prev collectorState, r PHPReading, s *site, slowMS int, elapsed time.Duration) (float64, []RequestDigest) {
	v := sample.Values
	v[mWorkersLimit] = float64(s.workers())
	requests := -1.0
	var slow []RequestDigest
	if p := r.Pool; p != nil {
		started := strconv.FormatInt(p.StartTime, 10)
		restarted := prev.Started != started
		st.Started = started
		v[mWorkersActive] = float64(p.ActiveProcesses)
		v[mWorkersPeak] = float64(p.MaxActiveProcesses)
		queue := float64(p.ListenQueue)
		if d, ok := counterDelta(prev, restarted, "maxListenQueue", float64(p.MaxListenQueue)); (ok && d > 0) || restarted {
			queue = max(queue, float64(p.MaxListenQueue))
		}
		v[mQueue] = queue
		st.Counters["maxListenQueue"] = float64(p.MaxListenQueue)
		st.Counters["maxChildrenReached"] = float64(p.MaxChildrenReached)
		st.Counters["accepted"] = float64(p.AcceptedConn)
		if d, ok := counterDelta(prev, restarted, "maxChildrenReached", float64(p.MaxChildrenReached)); ok {
			v[mSaturated] = d
		} else if restarted {
			v[mSaturated] = float64(p.MaxChildrenReached)
		}
		if d, ok := counterDelta(prev, restarted, "accepted", float64(p.AcceptedConn)); ok {
			requests = d
		} else if restarted {
			requests = float64(p.AcceptedConn)
		}
		// What the workers' last requests used samples PHP's memory and
		// processor time; the status page's own requests aren't among them.
		var memory []float64
		var cpu float64
		cpuN := 0
		for _, pr := range p.Processes {
			if pr.RequestURI == statusPath || strings.HasPrefix(pr.RequestURI, statusPath+"?") {
				continue
			}
			if pr.LastRequestMem > 0 {
				memory = append(memory, float64(pr.LastRequestMem)/(1<<20))
			}
			if pr.LastRequestCPU > 0 && !math.IsNaN(pr.LastRequestCPU) && !math.IsInf(pr.LastRequestCPU, 0) {
				cpu += pr.LastRequestCPU
				cpuN++
			}
			if ms := float64(pr.DurationUS) / 1000; strings.EqualFold(pr.State, "Idle") && ms > float64(slowMS) {
				// An idle worker shows its last request until it answers
				// another, so one a reading saw isn't counted again.
				seen := fmt.Sprintf("slow:%d:%d:%d", pr.PID, pr.Requests, pr.DurationUS)
				st.Counters[seen] = 1
				if _, ok := prev.Counters[seen]; ok && !restarted {
					continue
				}
				if d, ok := slowDigest(pr.RequestMethod, pr.RequestURI, ms, float64(pr.LastRequestMem)/(1<<20), sample.At); ok {
					slow = append(slow, d)
				}
			}
		}
		if len(memory) > 0 {
			v[mMemoryP95] = round(percentile(memory, 95))
		}
		if cpuN > 0 {
			v[mCPUAvg] = round(cpu / float64(cpuN))
		}
	}
	if op := r.OPcache; op != nil {
		recordOPcache(v, st, prev, op)
	} else if r.OPcacheError == "" && r.Running {
		v[mOPcacheEnabled] = 0
	}
	if requests >= 0 {
		v[mRequests] = requests
		v[mRPM] = round(requests / elapsed.Minutes())
	}
	return requests, mergeDigests(slow)
}

// recordAccess adds what a site's PHP access log held since the last
// reading to the sample: what PHP's requests used, from every one of them
// rather than the workers' last, and how many there were when the status
// page didn't say. It returns the requests PHP answered, as recordEdge
// takes them.
func recordAccess(sample *Sample, st *collectorState, a *PHPAccess, requests float64, elapsed time.Duration) float64 {
	st.PHPLog = a.Next
	if a.Requests == 0 {
		return requests
	}
	v := sample.Values
	v[mMemoryP95] = a.MemoryP95MB
	v[mCPUAvg] = a.CPUAvg
	if requests < 0 {
		requests = float64(a.Requests)
		v[mRequests] = requests
		v[mRPM] = round(requests / elapsed.Minutes())
	}
	return requests
}

// accessDigests are the slow requests of a site's PHP access log, by page.
func accessDigests(slow []AccessRequest) []RequestDigest {
	var out []RequestDigest
	for _, r := range slow {
		if d, ok := slowDigest(r.Method, r.Path, r.DurationMS, r.MemoryMB, r.Finished); ok {
			out = append(out, d)
		}
	}
	return mergeDigests(out)
}

// withPHPSlow adds what PHP-FPM's workers said of a round's slow requests
// to what the edge logged of them, for a site whose pool has no access log
// yet. The edge logs every request the site answers, so the workers only
// add the memory their last requests used; without the edge's log, those
// last requests are all there is to go on.
func withPHPSlow(logged, php []RequestDigest, edgeLogged bool) []RequestDigest {
	if !edgeLogged {
		return mergeDigests(logged, php)
	}
	memory := map[string]float64{}
	for _, d := range php {
		key := d.Method + " " + d.Path
		memory[key] = max(memory[key], d.MemoryMB)
	}
	out := slices.Clone(logged)
	for i := range out {
		if mb, ok := memory[out[i].Method+" "+out[i].Path]; ok {
			out[i].MemoryMB = max(out[i].MemoryMB, mb)
		}
	}
	return out
}

// recordOPcache turns what the OPcache said into the sample's values.
func recordOPcache(v map[string]float64, st *collectorState, prev collectorState, op *OPcacheStatus) {
	if !op.Enabled {
		v[mOPcacheEnabled] = 0
		return
	}
	const mb = 1.0 / (1 << 20)
	v[mOPcacheEnabled] = 1
	v[mOPcacheUsed] = round(float64(op.Memory.Used) * mb)
	v[mOPcacheFree] = round(float64(op.Memory.Free) * mb)
	v[mOPcacheWasted] = round(float64(op.Memory.Wasted) * mb)
	limit := op.MemoryMB
	if limit <= 0 {
		limit = float64(op.Memory.Used+op.Memory.Free+op.Memory.Wasted) * mb
	}
	v[mOPcacheLimit] = round(limit)
	v[mOPcacheKeys] = float64(op.Statistics.Keys)
	if op.Statistics.MaxKeys > 0 {
		v[mOPcacheKeyLimit] = float64(op.Statistics.MaxKeys)
	}
	restarted := prev.Counters["opcacheStart"] != float64(op.Statistics.StartTime)
	st.Counters["opcacheStart"] = float64(op.Statistics.StartTime)
	hits, misses := float64(op.Statistics.Hits), float64(op.Statistics.Misses)
	restarts := float64(op.Statistics.OOMRestarts + op.Statistics.HashRestarts)
	st.Counters["opcacheHits"], st.Counters["opcacheMisses"], st.Counters["opcacheRestarts"] = hits, misses, restarts
	dh, ok1 := counterDelta(prev, restarted, "opcacheHits", hits)
	dm, ok2 := counterDelta(prev, restarted, "opcacheMisses", misses)
	switch {
	case ok1 && ok2 && dh+dm > 0:
		v[mOPcacheHitRate] = rate(dh, dh+dm)
	case hits+misses > 0:
		v[mOPcacheHitRate] = rate(hits, hits+misses)
	}
	if d, ok := counterDelta(prev, restarted, "opcacheRestarts", restarts); ok {
		v[mOPcacheRestarts] = d
	}
	if math.IsNaN(v[mOPcacheHitRate]) {
		delete(v, mOPcacheHitRate)
	}
}

// slowDigest makes one slow request's entry, leaving out what isn't a
// request a visitor made.
func slowDigest(method, uri string, ms, memoryMB float64, at time.Time) (RequestDigest, bool) {
	p := uri
	if q, _, ok := strings.Cut(p, "?"); ok {
		p = q
	}
	if !methodPattern.MatchString(method) || p == "" || !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00\r\n\t ") {
		return RequestDigest{}, false
	}
	if len(p) > 300 {
		p = p[:300]
	}
	return RequestDigest{Method: method, Path: p, Count: 1, TotalMS: round(ms), MaxMS: round(ms), MemoryMB: round(memoryMB), LastSeen: at.UTC()}, true
}

// staticTypes are the file types the edge serves from a site's files
// rather than asking its application, which response times leave out.
var staticTypes = map[string]bool{
	".css": true, ".js": true, ".mjs": true, ".map": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".avif": true, ".svg": true, ".ico": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true,
	".eot": true, ".mp4": true, ".webm": true, ".mp3": true, ".ogg": true, ".pdf": true, ".zip": true, ".gz": true,
	".txt": true, ".xml": true, ".json": true, ".wasm": true,
}

// static says a path names a file the edge serves itself.
func static(p string) bool { return staticTypes[strings.ToLower(path.Ext(p))] }

// edgeReadLimit is the most entries of a site's access log one reading
// takes; past it, rates come from the part of the round it covers.
const edgeReadLimit = 5000

// recordEdge adds what the edge answered for a site since the last reading
// to the sample: how much it answered itself, its page cache's hit rate,
// and the response times, errors and slow requests of the pages the site's
// application answered. It says whether the edge's log was read.
func (m *Module) recordEdge(ctx context.Context, sample *Sample, st *collectorState, prev collectorState, s *site, slowMS int, phpRequests float64, now time.Time) bool {
	reader, ok := m.accessLogOf(ctx, s.res.Server)
	if !ok {
		return false
	}
	since := prev.Edge
	if since.IsZero() || now.Sub(since) > 24*time.Hour {
		since = now.Add(-m.settings(ctx).interval())
	}
	entries, err := reader.AccessLog(ctx, s.res.ID, edge.AccessQuery{Since: since, Limit: edgeReadLimit})
	if err != nil {
		m.log().Warn("reading a site's access log", "site", s.res.ID, "error", err)
		return false
	}
	st.Edge = now
	summary := summarizeEdge(entries, since, now, slowMS)
	if summary.total == 0 {
		return true
	}
	v := sample.Values
	v[mEdgeRequests] = summary.total
	if summary.lookups > 0 {
		v[mPageHitRate] = rate(summary.hits, summary.lookups)
	}
	app := summary.dynamic
	if phpRequests >= 0 {
		app = phpRequests
	}
	v[mEdgeOffload] = round(max(0, summary.total-app) / summary.total * 100)
	if len(summary.times) > 0 {
		times := slices.Clone(summary.times)
		v[mTimeP50] = round(percentile(times, 50))
		v[mTimeP95] = round(percentile(times, 95))
		v[mTimeMax] = round(slices.Max(times))
		v[mErrors] = rate(summary.errors, float64(len(summary.times)))
		v[mSlow] = summary.slow
	}
	if phpRequests < 0 {
		// Without PHP's own count, the pages the application answered are
		// what the edge passed on to it.
		minutes := max(now.Sub(since).Minutes(), 1)
		v[mRequests] = summary.dynamic
		v[mRPM] = round(summary.dynamic / minutes)
	}
	sample.Slow = mergeDigests(sample.Slow, summary.slowPages)
	return true
}

// edgeSummary is what a site's access log said of a while.
type edgeSummary struct {
	// total is every request, scaled to the whole while when the log held
	// more than one reading takes.
	total float64
	// hits and lookups are the page cache's.
	hits, lookups float64
	// dynamic are the requests the site's application answered, and times
	// how long they took.
	dynamic   float64
	times     []float64
	errors    float64
	slow      float64
	slowPages []RequestDigest
}

// summarizeEdge reads the entries the edge logged between since and now,
// newest first as the log returns them.
func summarizeEdge(entries []edge.AccessEntry, since, now time.Time, slowMS int) edgeSummary {
	var out edgeSummary
	if len(entries) == 0 {
		return out
	}
	scale := 1.0
	if len(entries) >= edgeReadLimit {
		// The log holds more than one reading takes: what it returned
		// covers from its oldest entry on, and stands for the rest.
		covered := now.Sub(entries[len(entries)-1].Time)
		if covered > 0 && covered < now.Sub(since) {
			scale = now.Sub(since).Seconds() / covered.Seconds()
		}
	}
	slow := map[string]*RequestDigest{}
	for _, e := range entries {
		if e.Time.Before(since) {
			continue
		}
		out.total++
		switch e.Cache {
		case "hit":
			out.hits++
			out.lookups++
			continue
		case "miss":
			out.lookups++
		}
		if static(e.Path) || e.Status == 304 {
			continue
		}
		out.dynamic++
		out.times = append(out.times, e.DurationMS)
		if e.Status >= 500 {
			out.errors++
		}
		if e.DurationMS > float64(slowMS) {
			out.slow++
			d, ok := slowDigest(e.Method, e.Path, e.DurationMS, 0, e.Time)
			if !ok {
				continue
			}
			key := d.Method + " " + d.Path
			if cur, ok := slow[key]; ok {
				cur.Count++
				cur.TotalMS = round(cur.TotalMS + d.TotalMS)
				cur.MaxMS = max(cur.MaxMS, d.MaxMS)
				if d.LastSeen.After(cur.LastSeen) {
					cur.LastSeen = d.LastSeen
				}
				continue
			}
			slow[key] = &d
		}
	}
	for _, d := range slow {
		out.slowPages = append(out.slowPages, *d)
	}
	out.slowPages = mergeDigests(out.slowPages)
	out.total = math.Round(out.total * scale)
	out.dynamic = math.Round(out.dynamic * scale)
	out.hits, out.lookups = math.Round(out.hits*scale), math.Round(out.lookups*scale)
	out.slow = math.Round(out.slow * scale)
	return out
}

// measureServer reads a database server's statistics, records the sample
// and evaluates the rules.
func (m *Module) measureServer(ctx context.Context, w *world, s *server, defaults Defaults, now time.Time) error {
	data := m.store()
	prev, err := data.State(ctx, s.res.ID)
	if err != nil {
		return err
	}
	sample := Sample{At: now, Values: map[string]float64{}}
	st := newState(prev, now)
	state := stateMeasured
	var readErr error
	in := s.input()
	if s.spec.Engine == engineValkey {
		pw, err := m.cachePassword(ctx, s)
		if err != nil {
			readErr, state = err, stateFailed
		}
		in.Password = pw
	}
	if readErr == nil {
		client, err := m.agentOn(ctx, s.res.Server)
		var reading DatabaseReading
		if err == nil {
			reading, err = ReadDatabase.Call(ctx, client, in, agent.CallOptions{Owner: s.res.ID})
		}
		switch {
		case err != nil:
			readErr, state = err, stateFailed
		case !reading.Running:
			state = stateStopped
		default:
			recordDatabase(&sample, &st, prev, reading, s, now)
		}
	}
	if err := data.Record(ctx, s.res.ID, sample, st); err != nil {
		return err
	}
	f := Findings{At: now, State: state}
	if readErr != nil {
		f.Error = i18n.From(readErr).Message
	}
	return m.evaluate(ctx, w, target{server: s}, w.profiles[s.res.ID], defaults, f, now, readErr)
}

// cachePassword is what a Valkey server's clients sign in with, which the
// databases module keeps and says through its capability.
func (m *Module) cachePassword(ctx context.Context, s *server) (string, error) {
	if s.res.Scope.Level == store.ScopeAccount && s.spec.Port == 0 && s.spec.Password == "" {
		// Only its account reaches it, on its socket, without signing in.
		return "", nil
	}
	svc := m.services()
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		return "", nil
	}
	conn, err := provider.Connection(ctx, svc.Store, s.res.ID)
	if store.ErrNotFound.Is(err) {
		return "", nil
	}
	if err != nil || conn.Password == "" || svc.Secrets == nil {
		return "", err
	}
	raw, err := svc.Secrets.Get(ctx, secrets.Ref(conn.Password))
	if err != nil {
		return "", fmt.Errorf("the password of %s: %w", s.spec.Name, err)
	}
	return string(raw), nil
}

// recordDatabase turns a reading of a server's statistics into the
// sample's values.
func recordDatabase(sample *Sample, st *collectorState, prev collectorState, r DatabaseReading, s *server, now time.Time) {
	v := sample.Values
	started := strconv.FormatInt(r.Started, 10)
	restarted := prev.Started != started
	st.Started = started
	maps.Copy(st.Counters, r.Counters)
	seconds := now.Sub(prev.At).Seconds()
	if prev.At.IsZero() || seconds <= 0 {
		seconds = 0
	}
	delta := func(name string) (float64, bool) {
		cur, ok := r.Counters[name]
		if !ok {
			return 0, false
		}
		return counterDelta(prev, restarted, name, cur)
	}
	gauge := func(to, from string) {
		if n, ok := r.Gauges[from]; ok {
			v[to] = n
		}
	}
	if s.cache() {
		gauge(mCacheUsed, gUsedMB)
		gauge(mCacheLimit, gLimitMB)
		gauge(mCacheKeys, gKeys)
		gauge(mConnections, gConnections)
		if v[mCacheLimit] == 0 {
			v[mCacheLimit] = float64(s.memoryMB())
		}
		dh, ok1 := delta(cHits)
		dm, ok2 := delta(cMisses)
		if ok1 && ok2 && dh+dm > 0 {
			v[mCacheHitRate] = rate(dh, dh+dm)
		}
		if d, ok := delta(cEvictions); ok {
			v[mCacheEvictions] = d
		}
		if d, ok := delta(cQueries); ok && seconds > 0 {
			v[mQPS] = round(d / seconds)
		}
		return
	}
	gauge(mConnections, gConnections)
	gauge(mConnectionsPeak, gConnectionsPeak)
	gauge(mConnectionsLimit, gConnectionsLimit)
	gauge(mBufferSize, gBufferMB)
	if v[mConnectionsPeak] == 0 && v[mConnections] > 0 {
		v[mConnectionsPeak] = v[mConnections]
	}
	if s.status.SizeBytes > 0 {
		v[mDataSize] = round(float64(s.status.SizeBytes) / (1 << 20))
	}
	dReq, ok1 := delta(cBufferRequests)
	dReads, ok2 := delta(cBufferReads)
	if ok1 && ok2 && dReq > 0 {
		v[mBufferHitRate] = round(max(0, 100*(1-dReads/dReq)))
	}
	if d, ok := delta(cQueries); ok && seconds > 0 {
		v[mQPS] = round(d / seconds)
	}
	dTmp, ok1 := delta(cTmpTables)
	dDisk, ok2 := delta(cTmpDiskTables)
	if ok1 && ok2 && dTmp > 0 {
		v[mTmpDiskRate] = rate(dDisk, dTmp)
	}
	if d, ok := delta(cSlowQueries); ok {
		v[mSlowQueries] = d
	}
	if d, ok := delta(cRefused); ok {
		v[mRefused] = d
	}
	for k, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			delete(v, k)
		}
	}
}

// evaluate runs the rules for a target and keeps what they found.
func (m *Module) evaluate(ctx context.Context, w *world, t target, profile *profileObj, defaults Defaults, f Findings, now time.Time, readErr error) error {
	svc := m.services()
	data := m.store()
	id := t.res().ID
	series, err := data.Series(ctx, id, now.Add(-7*24*time.Hour))
	if err != nil {
		return err
	}
	before, _, err := data.Findings(ctx, id)
	if err != nil {
		return err
	}
	facts := &ruleFacts{
		now: now, t: t, day: series.Since(now, 24*time.Hour), week: series, limits: t.limits(), defaults: defaults,
	}
	if profile != nil {
		spec := profile.Spec
		facts.profile = &spec
	}
	if s := t.site; s != nil {
		facts.sites = w.accountSites()[s.account]
		_, facts.hasObjectCache = w.caches[id]
		facts.slow = facts.day.Slow()
		f.SlowRequests = facts.slow
	} else {
		facts.workers = w.serverWorkers(id)
	}
	facts.plan = m.planOf(ctx, svc.Store, t.res().Scope)
	f.Suggestions = evaluate(facts, before.Suggestions)
	if err := data.SetFindings(ctx, id, f); err != nil {
		return err
	}
	m.announce(ctx, t, before.Suggestions, f.Suggestions)
	if profile != nil {
		if err := m.updateProfileStatus(ctx, profile.ID, now, len(f.Suggestions)); err != nil {
			return err
		}
	}
	return readErr
}

// planOf is the hosting plan of an account's target, or nil when there is
// none to hold anything back.
func (m *Module) planOf(ctx context.Context, rd store.Reader, scope store.Scope) *capabilities.AccountPlan {
	if scope.Level != store.ScopeAccount {
		return nil
	}
	plans, err := capabilities.Plans.Get(m.services().Capabilities)
	if err != nil {
		return nil
	}
	p, has, err := plans.Plan(ctx, rd, scope.ID)
	if err != nil || !has {
		return nil
	}
	return &p
}

// updateProfileStatus records when a profile's target was measured.
func (m *Module) updateProfileStatus(ctx context.Context, id store.ID, at time.Time, suggestions int) error {
	return m.updateStatus(ctx, id, func(r *store.Resource) error {
		obj, err := Profile.Decode(r)
		if err != nil {
			return err
		}
		obj.Status.Collected, obj.Status.Suggestions = &at, suggestions
		return encodeStatus(r, obj.Status)
	})
}

// updateCaches records in each object cache's status how well its server
// works.
func (m *Module) updateCaches(ctx context.Context, w *world, now time.Time) {
	data := m.store()
	for _, c := range w.caches {
		if c.Spec.Server == "" {
			continue
		}
		series, err := data.Series(ctx, c.Spec.Server, now.Add(-24*time.Hour))
		if err != nil || len(series) == 0 {
			continue
		}
		hit, n := series.Mean(mCacheHitRate)
		used, _ := series.Last(mCacheUsed)
		keys, _ := series.Last(mCacheKeys)
		evicted := series.Sum(mCacheEvictions)
		if err := m.updateStatus(ctx, c.ID, func(r *store.Resource) error {
			obj, err := ObjectCache.Decode(r)
			if err != nil {
				return err
			}
			if n > 0 {
				obj.Status.HitRate = round(hit)
			}
			obj.Status.MemoryMB, obj.Status.Keys, obj.Status.Evictions = round(used), int64(keys), int64(evicted)
			return encodeStatus(r, obj.Status)
		}); err != nil {
			m.log().Warn("recording an object cache's use", "cache", c.ID, "error", err)
		}
	}
}

// tidy drops what is kept of targets that are gone and measurements older
// than the module keeps.
func (m *Module) tidy(ctx context.Context, w *world, settings Settings, now time.Time) error {
	data := m.store()
	live := map[store.ID]bool{}
	for _, s := range w.sites {
		live[s.res.ID] = true
	}
	for _, s := range w.servers {
		live[s.res.ID] = true
	}
	ids, err := data.Targets(ctx)
	if err != nil {
		return err
	}
	// What the module keeps about a target that is gone goes too, should
	// the hook that follows deletes not have got to it.
	gone := map[store.ID]bool{}
	about := []store.ID{}
	for id := range w.profiles {
		about = append(about, id)
	}
	for id := range w.presets {
		about = append(about, id)
	}
	for id := range w.caches {
		about = append(about, id)
	}
	for _, c := range w.comparisons {
		about = append(about, c.Spec.Target)
	}
	for _, img := range w.images {
		about = append(about, img.Spec.Site)
	}
	for _, id := range about {
		if live[id] || gone[id] {
			continue
		}
		if r, err := m.services().Store.Get(ctx, id); store.ErrNotFound.Is(err) || err == nil && r.Deleted() {
			gone[id] = true
		}
	}
	if err := m.removeLeftovers(ctx, gone); err != nil {
		return err
	}
	for _, id := range ids {
		if live[id] {
			continue
		}
		// A target that is gone from the store, rather than one of a module
		// that is off, is forgotten.
		if _, err := m.services().Store.Get(ctx, id); store.ErrNotFound.Is(err) {
			if err := data.Forget(ctx, id); err != nil {
				return err
			}
		}
	}
	return data.Prune(ctx, now.Add(-settings.retention()))
}

// edgeHTTPS is where the edge serves HTTPS on this machine's loopback
// address, which capacity tests send their requests to. Where the edge
// says it listens comes first: an address whose port is left to the
// system, as racksail dev's can be, has its port known only from there.
func (m *Module) edgeHTTPS(ctx context.Context) (string, error) {
	svc := m.services()
	addr := "[::]:443"
	if svc != nil && svc.Config.Edge.HTTPS != "" {
		addr = svc.Config.Edge.HTTPS
	}
	if svc != nil {
		if l, ok := svc.Edge.(edge.Listener); ok {
			if _, bound, err := l.Listening(ctx); err == nil && bound != "" {
				addr = bound
			}
		}
	}
	u, err := url.Parse("https://" + addr)
	if err != nil || u.Port() == "" {
		return "", fmt.Errorf("the edge's HTTPS address %q has no port", addr)
	}
	if u.Port() == "0" {
		return "", ErrEdgeNotListening.New("address", addr)
	}
	host := u.Hostname()
	switch host {
	case "", "::", "0.0.0.0", "127.0.0.1", "localhost":
		return "127.0.0.1:" + u.Port(), nil
	}
	if strings.HasPrefix(host, "127.") {
		return host + ":" + u.Port(), nil
	}
	return "", ErrEdgeNotLocal.New("address", addr)
}

var methodPattern = lazyregexp.New(`^[A-Z]{3,10}$`)

// facts and defaults the last round measured, which hooks read rather than
// ask the agent while a change is planned.
func (m *Module) setFacts(f system.MachineFacts) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.facts = &f
}

func (m *Module) setDefaults(d Defaults) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastDefaults = &d
}
