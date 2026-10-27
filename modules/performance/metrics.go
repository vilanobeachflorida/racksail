package performance

import (
	"math"
	"slices"
	"sort"
	"time"
)

// Metric names. A sample holds the values one round of collection found
// for a target; counters are kept as what changed since the round before.
const (
	// PHP-FPM's pool.
	mWorkersLimit  = "php.workers.limit"
	mWorkersActive = "php.workers.active"
	mWorkersPeak   = "php.workers.peak"
	mQueue         = "php.queue"
	mSaturated     = "php.saturated"
	// What PHP's workers last used for a request.
	mMemoryP95 = "php.memory.p95"
	mCPUAvg    = "php.cpu.avg"
	// Requests the site itself answered, rather than the edge from its
	// files or its page cache: PHP's own request log for PHP sites, the
	// edge's access log for the rest.
	mRequests = "app.requests"
	mRPM      = "app.rpm"
	mTimeP50  = "app.time.p50"
	mTimeP95  = "app.time.p95"
	mTimeMax  = "app.time.max"
	mSlow     = "app.slow"
	mErrors   = "app.errors"
	// The OPcache.
	mOPcacheEnabled  = "opcache.enabled"
	mOPcacheLimit    = "opcache.memory.limit"
	mOPcacheUsed     = "opcache.memory.used"
	mOPcacheFree     = "opcache.memory.free"
	mOPcacheWasted   = "opcache.memory.wasted"
	mOPcacheHitRate  = "opcache.hit_rate"
	mOPcacheKeys     = "opcache.keys"
	mOPcacheKeyLimit = "opcache.keys.limit"
	mOPcacheRestarts = "opcache.restarts"
	// The edge in front of the site.
	mEdgeRequests = "edge.requests"
	mEdgeOffload  = "edge.offload"
	mPageHitRate  = "page.hit_rate"
	// SQL servers.
	mConnections      = "db.connections"
	mConnectionsPeak  = "db.connections.peak"
	mConnectionsLimit = "db.connections.limit"
	mBufferHitRate    = "db.buffer.hit_rate"
	mBufferSize       = "db.buffer.size"
	mDataSize         = "db.data.size"
	mQPS              = "db.qps"
	mTmpDiskRate      = "db.tmp_disk_rate"
	mSlowQueries      = "db.slow"
	mRefused          = "db.refused"
	// Key-value caches.
	mCacheHitRate   = "cache.hit_rate"
	mCacheUsed      = "cache.memory.used"
	mCacheLimit     = "cache.memory.limit"
	mCacheEvictions = "cache.evictions"
	mCacheKeys      = "cache.keys"
)

// Better says which way a metric is better.
type Better int

const (
	// Neither is a metric that only describes, such as a limit.
	Neither Better = iota
	Higher
	Lower
)

// MetricInfo describes a metric.
type MetricInfo struct {
	Name   string `json:"name" doc:"The metric's name" example:"php.time.p95"`
	Title  string `json:"title" doc:"What it measures"`
	Unit   string `json:"unit" enum:"count,percent,ms,mb,rpm,qps,per_round" doc:"Its unit"`
	Better string `json:"better" enum:"higher,lower,neither" doc:"Which way is better"`
	better Better
}

var metricInfo = map[string]MetricInfo{}

func metric(name, title, unit string, better Better) {
	b := map[Better]string{Neither: "neither", Higher: "higher", Lower: "lower"}[better]
	metricInfo[name] = MetricInfo{Name: name, Title: title, Unit: unit, Better: b, better: better}
}

func init() {
	metric(mWorkersLimit, "PHP workers", "count", Neither)
	metric(mWorkersActive, "PHP workers busy", "count", Neither)
	metric(mWorkersPeak, "Most PHP workers busy at once", "count", Neither)
	metric(mQueue, "Requests waiting for a PHP worker", "count", Lower)
	metric(mSaturated, "Times every PHP worker was busy", "per_round", Lower)
	metric(mMemoryP95, "Memory of a PHP request, 95th percentile", "mb", Neither)
	metric(mCPUAvg, "CPU of a PHP request", "percent", Lower)
	metric(mRequests, "Requests the site answered", "count", Neither)
	metric(mRPM, "Requests the site answered a minute", "rpm", Neither)
	metric(mTimeP50, "Median response time", "ms", Lower)
	metric(mTimeP95, "95th percentile response time", "ms", Lower)
	metric(mTimeMax, "Slowest response", "ms", Lower)
	metric(mSlow, "Slow requests", "count", Lower)
	metric(mErrors, "Server errors", "percent", Lower)
	metric(mOPcacheEnabled, "OPcache on", "count", Neither)
	metric(mOPcacheLimit, "OPcache memory", "mb", Neither)
	metric(mOPcacheUsed, "OPcache memory used", "mb", Neither)
	metric(mOPcacheFree, "OPcache memory free", "mb", Higher)
	metric(mOPcacheWasted, "OPcache memory wasted", "mb", Lower)
	metric(mOPcacheHitRate, "OPcache hit rate", "percent", Higher)
	metric(mOPcacheKeys, "Scripts in the OPcache", "count", Neither)
	metric(mOPcacheKeyLimit, "Scripts the OPcache can hold", "count", Neither)
	metric(mOPcacheRestarts, "OPcache restarts for want of memory", "per_round", Lower)
	metric(mEdgeRequests, "Requests the edge answered", "count", Neither)
	metric(mEdgeOffload, "Requests the edge answered itself", "percent", Higher)
	metric(mPageHitRate, "Page cache hit rate", "percent", Higher)
	metric(mConnections, "Connections", "count", Neither)
	metric(mConnectionsPeak, "Most connections at once", "count", Neither)
	metric(mConnectionsLimit, "Connections allowed", "count", Neither)
	metric(mBufferHitRate, "Buffer hit rate", "percent", Higher)
	metric(mBufferSize, "Buffer size", "mb", Neither)
	metric(mDataSize, "Data size", "mb", Neither)
	metric(mQPS, "Queries a second", "qps", Neither)
	metric(mTmpDiskRate, "Temporary tables written to disk", "percent", Lower)
	metric(mSlowQueries, "Slow queries", "per_round", Lower)
	metric(mRefused, "Connections refused for the limit", "per_round", Lower)
	metric(mCacheHitRate, "Cache hit rate", "percent", Higher)
	metric(mCacheUsed, "Cache memory used", "mb", Neither)
	metric(mCacheLimit, "Cache memory", "mb", Neither)
	metric(mCacheEvictions, "Keys evicted for want of memory", "per_round", Lower)
	metric(mCacheKeys, "Keys in the cache", "count", Neither)
}

// Metrics lists every metric, by name.
func Metrics() []MetricInfo {
	out := make([]MetricInfo, 0, len(metricInfo))
	for _, m := range metricInfo {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Sample is what one round of collection found for a target.
type Sample struct {
	At     time.Time          `json:"at" doc:"When the target was measured"`
	Values map[string]float64 `json:"values" doc:"What was measured, by metric"`
	// Slow are the round's slow PHP requests, by page.
	Slow []RequestDigest `json:"slow,omitempty" doc:"The round's slow requests, by page"`
}

// RequestDigest is one page's slow requests: those that took longer than
// the target's threshold.
type RequestDigest struct {
	Method   string    `json:"method" doc:"The requests' method" example:"GET"`
	Path     string    `json:"path" doc:"The page asked for, without its query" example:"/shop"`
	Count    int64     `json:"count" doc:"How many requests to it were slow"`
	TotalMS  float64   `json:"totalMs" doc:"How long they took in all, in milliseconds"`
	MaxMS    float64   `json:"maxMs" doc:"The slowest of them, in milliseconds"`
	MemoryMB float64   `json:"memoryMB,omitempty" doc:"The most memory one of them used, in MB"`
	LastSeen time.Time `json:"lastSeen" doc:"When the latest of them finished"`
}

// AvgMS is how long the page's slow requests took on average.
func (d RequestDigest) AvgMS() float64 {
	if d.Count == 0 {
		return 0
	}
	return d.TotalMS / float64(d.Count)
}

// maxDigests is how many pages' slow requests are kept, the slowest in all.
const maxDigests = 20

// mergeDigests adds up the slow requests of several rounds by page and
// keeps the pages that took longest in all.
func mergeDigests(lists ...[]RequestDigest) []RequestDigest {
	by := map[string]*RequestDigest{}
	for _, list := range lists {
		for _, d := range list {
			key := d.Method + " " + d.Path
			cur, ok := by[key]
			if !ok {
				c := d
				by[key] = &c
				continue
			}
			cur.Count += d.Count
			cur.TotalMS += d.TotalMS
			cur.MaxMS = max(cur.MaxMS, d.MaxMS)
			cur.MemoryMB = max(cur.MemoryMB, d.MemoryMB)
			if d.LastSeen.After(cur.LastSeen) {
				cur.LastSeen = d.LastSeen
			}
		}
	}
	out := make([]RequestDigest, 0, len(by))
	for _, d := range by {
		d.TotalMS = round(d.TotalMS)
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalMS != out[j].TotalMS {
			return out[i].TotalMS > out[j].TotalMS
		}
		return out[i].Method+" "+out[i].Path < out[j].Method+" "+out[j].Path
	})
	if len(out) > maxDigests {
		out = out[:maxDigests]
	}
	return out
}

// Slow returns the series' slow requests, by page.
func (s Series) Slow() []RequestDigest {
	lists := make([][]RequestDigest, 0, len(s))
	for _, x := range s {
		lists = append(lists, x.Slow)
	}
	return mergeDigests(lists...)
}

// Series is a target's samples, oldest first.
type Series []Sample

// Between returns the samples from from, included, to to, excluded.
func (s Series) Between(from, to time.Time) Series {
	var out Series
	for _, x := range s {
		if !x.At.Before(from) && x.At.Before(to) {
			out = append(out, x)
		}
	}
	return out
}

// Since returns the samples of the last d before now.
func (s Series) Since(now time.Time, d time.Duration) Series {
	return s.Between(now.Add(-d), now.Add(time.Nanosecond))
}

// Latest returns the newest sample, if any.
func (s Series) Latest() (Sample, bool) {
	if len(s) == 0 {
		return Sample{}, false
	}
	return s[len(s)-1], true
}

// Values returns a metric's values over the series, leaving out samples
// without it.
func (s Series) Values(name string) []float64 {
	var out []float64
	for _, x := range s {
		if v, ok := x.Values[name]; ok && !math.IsNaN(v) {
			out = append(out, v)
		}
	}
	return out
}

// Mean returns a metric's average, and how many samples it is of.
func (s Series) Mean(name string) (float64, int) {
	vals := s.Values(name)
	if len(vals) == 0 {
		return 0, 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals)), len(vals)
}

// Max returns a metric's highest value.
func (s Series) Max(name string) (float64, bool) {
	vals := s.Values(name)
	if len(vals) == 0 {
		return 0, false
	}
	return slices.Max(vals), true
}

// Sum returns the total of a metric over the series, for those kept per
// round.
func (s Series) Sum(name string) float64 {
	var sum float64
	for _, v := range s.Values(name) {
		sum += v
	}
	return sum
}

// Last returns a metric's newest value.
func (s Series) Last(name string) (float64, bool) {
	for i := len(s) - 1; i >= 0; i-- {
		if v, ok := s[i].Values[name]; ok {
			return v, true
		}
	}
	return 0, false
}

// percentile returns the p-th percentile of values, which it sorts.
func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sort.Float64s(values)
	rank := p / 100 * float64(len(values)-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	if lo == hi {
		return values[lo]
	}
	return values[lo] + (values[hi]-values[lo])*(rank-float64(lo))
}

// round keeps a value to two decimals, so samples stay small.
func round(v float64) float64 { return math.Round(v*100) / 100 }

// rate is part of whole in percent, or NaN when whole is zero.
func rate(part, whole float64) float64 {
	if whole <= 0 {
		return math.NaN()
	}
	return round(part / whole * 100)
}
