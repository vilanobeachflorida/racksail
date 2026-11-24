package performance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Severities of suggestions, from the most pressing.
const (
	SeverityHigh   = "high"
	SeverityMedium = "medium"
	SeverityLow    = "low"
	SeverityInfo   = "info"
)

var severityRank = map[string]int{SeverityHigh: 0, SeverityMedium: 1, SeverityLow: 2, SeverityInfo: 3}

// Evidence is one measurement a suggestion rests on.
type Evidence struct {
	Metric string  `json:"metric" doc:"What was measured" example:"php.saturated"`
	Value  float64 `json:"value" doc:"What it measured"`
	// Threshold is where the rule draws the line.
	Threshold float64 `json:"threshold,omitempty" doc:"Where the rule draws the line"`
	Unit      string  `json:"unit" doc:"The value's unit, as the metric's"`
	// Window is what the value covers: now, the last day or the last week.
	Window string `json:"window" enum:"now,day,week" doc:"What the value covers: now, the last day or the last week"`
}

// Impact is what applying a suggestion is expected to do.
type Impact struct {
	Metric string `json:"metric" doc:"The measurement expected to move"`
	// From and To are where it is and where it is expected to go.
	From float64 `json:"from" doc:"Where it is now"`
	To   float64 `json:"to" doc:"Where it is expected to go"`
	// Text says it in words, for the assistant and the API's readers.
	Text string `json:"text" doc:"The expected impact, in words"`
}

// Creation is a resource applying a suggestion makes, such as an object
// cache.
type Creation struct {
	Kind string          `json:"kind" doc:"The kind of the resource made"`
	Spec json.RawMessage `json:"spec" doc:"Its settings"`
}

// Suggestion is what a rule suggests for a site or a database server, with
// the measurements behind it and what applying it is expected to do.
type Suggestion struct {
	// ID stands for the rule and the target, so it stays the same while the
	// suggestion does.
	ID         string      `json:"id" doc:"What tells the suggestion apart; the same for as long as the rule suggests it for the target"`
	Rule       string      `json:"rule" doc:"The rule that suggests it" example:"php-workers-saturated"`
	Target     store.ID    `json:"target" doc:"The site or database server it is for"`
	TargetKind string      `json:"targetKind" doc:"The target's kind"`
	TargetName string      `json:"targetName" doc:"How the target is called"`
	Scope      store.Scope `json:"scope" doc:"Who the target belongs to"`
	Severity   string      `json:"severity" enum:"high,medium,low,info" doc:"How much it matters: high and medium are worth doing soon, low is a tidy-up, info says what was found without a setting to change"`
	// Title says it in English; Params fill the rule's message in other
	// languages, as performance.rules.<rule>.title.
	Title    string            `json:"title" doc:"What the suggestion is, in English"`
	Params   map[string]string `json:"params,omitempty" doc:"The values the suggestion's message names"`
	Evidence []Evidence        `json:"evidence" doc:"The measurements it rests on"`
	Impact   Impact            `json:"impact" doc:"What applying it is expected to do"`
	// Changes are the settings applying it sets; Create a resource it
	// makes. A suggestion without either only reports what was found.
	Changes []FieldChange `json:"changes,omitempty" doc:"The settings applying it sets on the target"`
	Create  *Creation     `json:"create,omitempty" doc:"A resource applying it makes"`
	// Metrics are compared before and after it is applied.
	Metrics []string `json:"metrics,omitempty" doc:"The measurements its comparison compares"`
	// AutoTune says auto-tune may apply it on its own.
	AutoTune bool       `json:"autoTune,omitempty" doc:"Whether auto-tune may apply it on its own"`
	Risk     store.Risk `json:"risk" enum:"low,medium,high" doc:"How risky applying it is"`
	// FirstSeen is when the rule first suggested it, as long as it kept
	// suggesting it since.
	FirstSeen time.Time `json:"firstSeen" doc:"Since when the rule suggests it"`
}

// Actionable says applying the suggestion changes something.
func (s Suggestion) Actionable() bool { return len(s.Changes) > 0 || s.Create != nil }

// suggestionID is a suggestion's ID: its rule and target, hashed.
func suggestionID(rule string, target store.ID) string {
	sum := sha256.Sum256([]byte(rule + "\x00" + string(target)))
	return "sug_" + hex.EncodeToString(sum[:10])
}

// RuleInfo describes a rule.
type RuleInfo struct {
	ID          string `json:"id" doc:"The rule's name"`
	Kind        string `json:"kind" doc:"The kind of target it looks at"`
	Description string `json:"description" doc:"What it looks for and what it suggests"`
	AutoTune    bool   `json:"autoTune" doc:"Whether auto-tune may apply what it suggests"`
}

// rule looks at one target's measurements and settings and suggests, at
// most, one thing.
type rule struct {
	RuleInfo
	eval func(f *ruleFacts) *Suggestion
}

// ruleFacts are what rules look at.
type ruleFacts struct {
	now      time.Time
	t        target
	day      Series
	week     Series
	profile  *ProfileSpec
	limits   account.AccountLimits
	sites    int // the account's PHP sites, which share its limits
	defaults Defaults
	plan     *capabilities.AccountPlan
	// hasObjectCache says the site has an object cache of the module's.
	hasObjectCache bool
	// workers are the PHP workers of the sites whose databases a server
	// holds.
	workers int
	slow    []RequestDigest
}

// Enough measurements to go on: an hour of samples, so a rule never acts
// on one round.
const minSamples = 6

func (f *ruleFacts) enough() bool { return len(f.day) >= minSamples }

// autoTuning says the target's profile lets auto-tune act, whose bounds
// then hold every suggestion for the target, so what is suggested is what
// auto-tune would apply.
func (f *ruleFacts) autoTuning() bool { return f.profile != nil && f.profile.AutoTune.Enabled }

// planHas says the target's plan includes a feature; targets without a
// plan have everything.
func (f *ruleFacts) planHas(feature string) bool { return f.plan == nil || f.plan.Has(feature) }

// requestMB is what a request of the site was measured to use, or the
// server's estimate.
func (f *ruleFacts) requestMB() float64 {
	if v, ok := f.day.Max(mMemoryP95); ok && v > 0 {
		return math.Ceil(v)
	}
	return f.defaults.RequestMB
}

// maxSiteWorkers is the most PHP workers web hosting gives a site.
const maxSiteWorkers = 256

// maxWorkers is the most PHP workers the site may have: within the
// account's memory and processes shared among its PHP sites, the site's
// own memory limit, the server's PHP memory and processors, and auto-tune's
// own bound when auto-tune applies it. What isn't known, as the server's
// own figures before they could be measured, doesn't bound it.
func (f *ruleFacts) maxWorkers(autoTune bool) int {
	req := f.requestMB()
	if req <= 0 {
		req = estimatedRequestMB
	}
	bound := maxSiteWorkers
	if budget := f.defaults.PHPBudgetMB; budget > 0 {
		bound = min(bound, int(float64(budget)/req))
	}
	if cpus := f.defaults.CPUs; cpus > 0 {
		bound = min(bound, 8*cpus)
	}
	sites := max(f.sites, 1)
	if mem := f.limits.MemoryMax; mem > 0 {
		bound = min(bound, int(float64(mem>>20)*0.7/float64(sites)/req))
	}
	if tasks := f.limits.Tasks; tasks > 0 {
		bound = min(bound, (tasks-16)/sites/2)
	}
	if s := f.t.site; s != nil && s.spec.Limits.MemoryMB > 0 {
		bound = min(bound, int(float64(s.spec.Limits.MemoryMB)*0.8/req))
	}
	if autoTune && f.profile != nil {
		if ceiling := orDefault(f.profile.AutoTune.MaxWorkers, 2*f.defaults.Workers); ceiling > 0 {
			bound = min(bound, ceiling)
		}
	}
	return max(bound, 1)
}

// accountMemoryMB is what the target's account may use, or 0 for no
// limit.
func (f *ruleFacts) accountMemoryMB() int { return int(f.limits.MemoryMax >> 20) }

// rawJSON encodes a setting's value for a change.
func rawJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// change is a setting going from one value to another.
func change(path string, before, after any) FieldChange {
	c := FieldChange{Path: path, After: rawJSON(after)}
	if before != nil {
		c.Before = rawJSON(before)
	}
	return c
}

func itoa(n int) string { return strconv.Itoa(n) }

func ftoa(v float64) string { return strconv.FormatFloat(round(v), 'f', -1, 64) }

func slowTitle(count int64, method, path string) string {
	if count == 1 {
		return fmt.Sprintf("1 slow request in the last day, at %s %s", method, path)
	}
	return fmt.Sprintf("%d slow requests in the last day, the slowest at %s %s", count, method, path)
}

func indexTitle(count int, server string) string {
	if count == 1 {
		return "A kind of slow query on " + server + " would be helped by an index"
	}
	return fmt.Sprintf("%d kinds of slow query on %s would be helped by an index", count, server)
}

// rules are every rule, in the order their suggestions are listed when
// they matter as much.
var rules = []rule{
	{RuleInfo{ID: "php-workers-saturated", Kind: kindSite, AutoTune: true,
		Description: "Every PHP worker of a site was busy and requests waited for one: more workers, within the account's memory and the server's."}, phpWorkersSaturated},
	{RuleInfo{ID: "opcache-off", Kind: kindSite, AutoTune: true,
		Description: "A PHP site runs without the OPcache, so PHP compiles every script on every request: turn it on."}, opcacheOff},
	{RuleInfo{ID: "opcache-memory-full", Kind: kindSite, AutoTune: true,
		Description: "The OPcache ran out of memory and restarts or leaves scripts out: give it more."}, opcacheMemoryFull},
	{RuleInfo{ID: "opcache-keys-full", Kind: kindSite, AutoTune: true,
		Description: "The OPcache holds almost as many scripts as it may: let it hold more."}, opcacheKeysFull},
	{RuleInfo{ID: "php-memory-tight", Kind: kindSite,
		Description: "PHP requests use nearly all the memory one may: raise the limit before requests start failing."}, phpMemoryTight},
	{RuleInfo{ID: "page-cache", Kind: kindSite,
		Description: "A WordPress, WooCommerce or Magento site with steady traffic answers every visitor with PHP: turn on the page cache, which answers anonymous visitors from the edge."}, pageCacheOff},
	{RuleInfo{ID: "object-cache", Kind: kindSite,
		Description: "An app that can keep objects in a cache answers slowly from its database: give it an object cache."}, objectCacheMissing},
	{RuleInfo{ID: "opcache-revalidate", Kind: kindSite,
		Description: "A deployed site checks its scripts for changes on every request, which only edits in place need: stop checking."}, opcacheRevalidate},
	{RuleInfo{ID: "php-workers-idle", Kind: kindSite,
		Description: "A site keeps far more PHP workers than it has used in a week: fewer, which leaves the memory to others."}, phpWorkersIdle},
	{RuleInfo{ID: "slow-requests", Kind: kindSite,
		Description: "Some of a site's pages answer slowly: which, how often and how slowly."}, slowRequests},
	{RuleInfo{ID: "server-errors", Kind: kindSite,
		Description: "A site answers a share of its requests with server errors."}, serverErrors},
	{RuleInfo{ID: "db-buffer-small", Kind: kindServer, AutoTune: true,
		Description: "A SQL server reads from disk what its buffer can't hold: a bigger buffer, toward the data's size."}, dbBufferSmall},
	{RuleInfo{ID: "db-connections-near-limit", Kind: kindServer, AutoTune: true,
		Description: "A SQL server's connections came close to its limit, or the sites using it have more PHP workers than it takes connections: raise the limit."}, dbConnections},
	{RuleInfo{ID: "db-tmp-disk", Kind: kindServer, AutoTune: true,
		Description: "A MySQL-family server writes many temporary tables to disk: let them stay in memory longer."}, dbTmpDisk},
	{RuleInfo{ID: "db-slow-queries", Kind: kindServer,
		Description: "A SQL server runs some kinds of query slowly, which indexes would help: which, and the indexes."}, dbSlowQueries},
	{RuleInfo{ID: "db-buffer-oversized", Kind: kindServer,
		Description: "A SQL server's buffer is many times its data: a smaller one leaves the memory to others."}, dbBufferOversized},
	{RuleInfo{ID: "cache-evictions", Kind: kindServer, AutoTune: true,
		Description: "A cache server drops keys for want of memory while its hit rate suffers: give it more."}, cacheEvictions},
	{RuleInfo{ID: "db-memory-default", Kind: kindServer, AutoTune: true,
		Description: "A shared SQL server runs with the engine's small default memory on a server measured to have room for much more: the measured default."}, dbMemoryDefault},
}

// Rules lists every rule.
func Rules() []RuleInfo {
	out := make([]RuleInfo, len(rules))
	for i, r := range rules {
		out[i] = r.RuleInfo
	}
	return out
}

func ruleByID(id string) (rule, bool) {
	i := slices.IndexFunc(rules, func(r rule) bool { return r.ID == id })
	if i < 0 {
		return rule{}, false
	}
	return rules[i], true
}

// evaluate runs every rule for a target, leaving out those its profile
// ignores, and orders what they suggest by severity.
func evaluate(f *ruleFacts, before []Suggestion) []Suggestion {
	kind := kindSite
	if f.t.server != nil {
		kind = kindServer
	}
	var out []Suggestion
	for _, r := range rules {
		if r.Kind != kind || (f.profile != nil && slices.Contains(f.profile.Ignore, r.ID)) {
			continue
		}
		s := r.eval(f)
		if s == nil {
			continue
		}
		res := f.t.res()
		s.Rule, s.Target, s.TargetKind, s.TargetName, s.Scope = r.ID, res.ID, res.Kind, f.t.name(), res.Scope
		s.ID = suggestionID(r.ID, res.ID)
		s.AutoTune = s.AutoTune && r.AutoTune && s.Actionable()
		if s.Risk == "" {
			s.Risk = store.RiskLow
			if s.Actionable() {
				s.Risk = store.RiskMedium
			}
		}
		s.FirstSeen = f.now
		for _, b := range before {
			if b.ID == s.ID && !b.FirstSeen.IsZero() {
				s.FirstSeen = b.FirstSeen
			}
		}
		out = append(out, *s)
	}
	sort.SliceStable(out, func(i, j int) bool { return severityRank[out[i].Severity] < severityRank[out[j].Severity] })
	return out
}

func phpWorkersSaturated(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || !s.php() || !f.enough() {
		return nil
	}
	saturated := f.day.Sum(mSaturated)
	queued, _ := f.day.Max(mQueue)
	if saturated == 0 && queued == 0 {
		return nil
	}
	cur := s.workers()
	limit := f.maxWorkers(f.autoTuning())
	want := min(max(cur+2, int(math.Ceil(float64(cur)*1.5))), limit)
	ev := []Evidence{
		{Metric: mSaturated, Value: saturated, Unit: "count", Window: "day"},
		{Metric: mQueue, Value: queued, Unit: "count", Window: "day"},
	}
	if peak, ok := f.day.Max(mWorkersPeak); ok {
		ev = append(ev, Evidence{Metric: mWorkersPeak, Value: peak, Threshold: float64(cur), Unit: "count", Window: "day"})
	}
	p95, _ := f.day.Mean(mTimeP95)
	params := map[string]string{"from": itoa(cur), "to": itoa(want), "times": ftoa(saturated), "variant": "more",
		"more": itoa(want - cur), "requestMB": ftoa(f.requestMB())}
	if want <= cur {
		// The account's plan or the server holds the site back; say so
		// rather than suggest a setting that can't be.
		params["variant"], params["to"], params["more"] = "limited", itoa(cur), "0"
		return &Suggestion{Severity: SeverityInfo, Evidence: ev, Params: params,
			Title:  fmt.Sprintf("Every PHP worker of the site was busy %s times, and it can't have more than its %d within its account's memory", ftoa(saturated), cur),
			Impact: Impact{Metric: mSaturated, From: saturated, To: saturated, Text: "More memory for the account would let the site answer more requests at once."}}
	}
	return &Suggestion{Severity: SeverityHigh, Evidence: ev, Params: params, AutoTune: true,
		Title:   fmt.Sprintf("Raise PHP workers from %d to %d", cur, want),
		Changes: []FieldChange{change("php.workers", s.spec.PHP.Workers, want)},
		Metrics: []string{mTimeP95, mSaturated, mQueue},
		Impact: Impact{Metric: mTimeP95, From: p95, To: round(p95 * 0.7),
			Text: fmt.Sprintf("Up to %d more requests answered at once, so fewer wait for a worker; each takes about %s MB more while it runs.", want-cur, ftoa(f.requestMB()))}}
}

func opcacheOff(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || !s.php() || !s.spec.PHP.OPcache.Disabled {
		return nil
	}
	p95, _ := f.day.Mean(mTimeP95)
	return &Suggestion{Severity: SeverityHigh, AutoTune: true, Title: "Turn the OPcache on",
		Evidence: []Evidence{{Metric: mOPcacheEnabled, Value: 0, Threshold: 1, Unit: "count", Window: "now"}},
		Changes:  []FieldChange{change("php.opcache.disabled", true, false)},
		Metrics:  []string{mTimeP95, mCPUAvg},
		Impact:   Impact{Metric: mTimeP95, From: p95, To: round(p95 * 0.5), Text: "PHP keeps compiled scripts in memory, which usually halves the time a request takes."}}
}

// OPcache keys: PHP rounds max_accelerated_files up to the first of these
// primes, so these are the steps worth setting.
var opcacheKeySteps = []int{3907, 7963, 16229, 32531, 65407, 130987, 262237, 524521, 1048793}

func nextKeyStep(n int) int {
	for _, s := range opcacheKeySteps {
		if s >= n {
			return min(s, 1000000)
		}
	}
	return 1000000
}

func opcacheMemoryFull(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || !s.php() || s.spec.PHP.OPcache.Disabled || !f.enough() {
		return nil
	}
	limit, ok := f.day.Last(mOPcacheLimit)
	if !ok || limit <= 0 {
		return nil
	}
	free, _ := f.day.Last(mOPcacheFree)
	wasted, _ := f.day.Last(mOPcacheWasted)
	restarts := f.day.Sum(mOPcacheRestarts)
	if free/limit > 0.05 && restarts == 0 {
		return nil
	}
	cur := s.opcacheMB()
	ceiling := 1024
	if f.profile != nil && f.profile.AutoTune.Enabled {
		ceiling = orDefault(f.profile.AutoTune.MaxOPcacheMB, autoTuneOPcacheMB)
	}
	if m := f.accountMemoryMB(); m > 0 {
		ceiling = min(ceiling, max(m/(4*max(f.sites, 1)), 64))
	}
	want := min(cur*2, ceiling)
	if want <= cur {
		return nil
	}
	hit, _ := f.day.Mean(mOPcacheHitRate)
	return &Suggestion{Severity: SeverityMedium, AutoTune: true,
		Title:  fmt.Sprintf("Give the OPcache %d MB instead of %d", want, cur),
		Params: map[string]string{"from": itoa(cur), "to": itoa(want)},
		Evidence: []Evidence{
			{Metric: mOPcacheFree, Value: free, Threshold: round(limit * 0.05), Unit: "mb", Window: "now"},
			{Metric: mOPcacheWasted, Value: wasted, Unit: "mb", Window: "now"},
			{Metric: mOPcacheRestarts, Value: restarts, Unit: "count", Window: "day"},
		},
		Changes: []FieldChange{change("php.opcache.memoryMB", s.spec.PHP.OPcache.MemoryMB, want)},
		Metrics: []string{mOPcacheHitRate, mOPcacheRestarts, mTimeP95},
		Impact:  Impact{Metric: mOPcacheHitRate, From: hit, To: max(hit, 99), Text: "Every script stays compiled in memory, and the cache stops restarting, which empties it."}}
}

func opcacheKeysFull(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || !s.php() || s.spec.PHP.OPcache.Disabled || !f.enough() {
		return nil
	}
	keys, ok1 := f.day.Last(mOPcacheKeys)
	limit, ok2 := f.day.Last(mOPcacheKeyLimit)
	if !ok1 || !ok2 || limit <= 0 || keys < 0.9*limit {
		return nil
	}
	cur := s.maxFiles()
	want := nextKeyStep(int(keys*1.5) + 1)
	if want <= cur {
		return nil
	}
	hit, _ := f.day.Mean(mOPcacheHitRate)
	return &Suggestion{Severity: SeverityMedium, AutoTune: true,
		Title:    fmt.Sprintf("Let the OPcache hold %d scripts instead of %d", want, cur),
		Params:   map[string]string{"from": itoa(cur), "to": itoa(want)},
		Evidence: []Evidence{{Metric: mOPcacheKeys, Value: keys, Threshold: round(0.9 * limit), Unit: "count", Window: "now"}},
		Changes:  []FieldChange{change("php.opcache.maxFiles", s.spec.PHP.OPcache.MaxFiles, want)},
		Metrics:  []string{mOPcacheHitRate, mTimeP95},
		Impact:   Impact{Metric: mOPcacheHitRate, From: hit, To: max(hit, 99), Text: "Scripts the cache had no room for stay compiled too."}}
}

func phpMemoryTight(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || !s.php() || !f.enough() {
		return nil
	}
	used, ok := f.day.Max(mMemoryP95)
	cur := s.memoryLimitMB()
	if !ok || used < 0.9*float64(cur) {
		return nil
	}
	want := int(math.Ceil(float64(cur)*1.5/64)) * 64
	if m := f.accountMemoryMB(); m > 0 && want*s.workers() > m {
		return nil
	}
	return &Suggestion{Severity: SeverityMedium,
		Title:    fmt.Sprintf("Raise PHP's memory limit from %d MB to %d MB", cur, want),
		Params:   map[string]string{"from": itoa(cur), "to": itoa(want), "used": ftoa(used)},
		Evidence: []Evidence{{Metric: mMemoryP95, Value: used, Threshold: round(0.9 * float64(cur)), Unit: "mb", Window: "day"}},
		Changes:  []FieldChange{change("php.memoryLimitMB", s.spec.PHP.MemoryLimitMB, want)},
		Metrics:  []string{mErrors, mTimeP95},
		Impact:   Impact{Metric: mErrors, From: 0, To: 0, Text: "Requests that need a little more memory finish rather than fail."}}
}

// cacheableApps are the apps whose pages the page cache keeps well, with
// the cookies and paths their presets give it.
var cacheableApps = []string{"wordpress", "magento"}

func pageCacheOff(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || s.pageCache() || !slices.Contains(cacheableApps, s.app()) || !f.enough() || !f.planHas(capabilities.FeaturePageCache) {
		return nil
	}
	rpm, _ := f.day.Mean(mRPM)
	p95, _ := f.day.Mean(mTimeP95)
	if rpm < 10 && p95 < 400 {
		return nil
	}
	offload, _ := f.day.Mean(mEdgeOffload)
	return &Suggestion{Severity: SeverityMedium, Title: "Turn on the page cache",
		Params: map[string]string{"rpm": ftoa(rpm), "p95": ftoa(p95)},
		Evidence: []Evidence{
			{Metric: mRPM, Value: rpm, Threshold: 10, Unit: "rpm", Window: "day"},
			{Metric: mTimeP95, Value: p95, Threshold: 400, Unit: "ms", Window: "day"},
			{Metric: mEdgeOffload, Value: offload, Unit: "percent", Window: "day"},
		},
		Changes: []FieldChange{change("rules.cache.enabled", false, true)},
		Metrics: []string{mTimeP95, mPageHitRate, mEdgeOffload},
		Impact: Impact{Metric: mEdgeOffload, From: offload, To: min(round(offload+40), 95),
			Text: "Visitors who aren't signed in get pages from the edge's memory in a few milliseconds, and PHP only answers the rest."}}
}

// objectCacheApps are the apps that keep objects in a cache once given
// one.
var objectCacheApps = []string{"wordpress", "magento", "laravel"}

func objectCacheMissing(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || !s.php() || f.hasObjectCache || s.spec.Database == "" || !slices.Contains(objectCacheApps, s.app()) || !f.enough() ||
		!f.planHas(capabilities.FeatureObjectCache) {
		return nil
	}
	p95, _ := f.day.Mean(mTimeP95)
	rpm, _ := f.day.Mean(mRPM)
	if p95 < 300 || rpm < 2 {
		return nil
	}
	spec := rawJSON(ObjectCacheSpec{Site: s.res.ID, Engine: engineValkey, MemoryMB: f.defaults.CacheMemoryMB})
	return &Suggestion{Severity: SeverityMedium, Title: "Give the site an object cache",
		Params:   map[string]string{"p95": ftoa(p95), "memory": itoa(f.defaults.CacheMemoryMB)},
		Evidence: []Evidence{{Metric: mTimeP95, Value: p95, Threshold: 300, Unit: "ms", Window: "day"}, {Metric: mRPM, Value: rpm, Unit: "rpm", Window: "day"}},
		Create:   &Creation{Kind: ObjectCache.Name(), Spec: spec},
		Metrics:  []string{mTimeP95, mTimeP50},
		Impact: Impact{Metric: mTimeP95, From: p95, To: round(p95 * 0.75),
			Text: fmt.Sprintf("A Valkey cache of %d MB keeps the results of the app's database queries, so pages make fewer of them.", f.defaults.CacheMemoryMB)}}
}

func opcacheRevalidate(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || !s.php() || !s.spec.PHP.OPcache.CheckFiles || s.spec.PHP.OPcache.Disabled {
		return nil
	}
	if t := s.spec.Source.Type; t != "git" && t != "upload" && t != "archive" {
		return nil
	}
	return &Suggestion{Severity: SeverityLow, Title: "Stop checking scripts for changes on every request",
		Evidence: []Evidence{{Metric: mOPcacheEnabled, Value: 1, Unit: "count", Window: "now"}},
		Changes:  []FieldChange{change("php.opcache.checkFiles", true, false)},
		Metrics:  []string{mTimeP50, mTimeP95},
		Impact:   Impact{Metric: mTimeP50, Text: "PHP stops looking at every script's file before it runs it; deploys clear the cache, so new releases still take effect."}}
}

func phpWorkersIdle(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || !s.php() || len(f.week) < 3*24*12 {
		return nil
	}
	peak, ok := f.week.Max(mWorkersPeak)
	cur := s.workers()
	if !ok || cur <= f.defaults.Workers || peak > 0.25*float64(cur) || f.week.Sum(mSaturated) > 0 {
		return nil
	}
	want := max(int(peak)*2, f.defaults.Workers, 2)
	if want >= cur {
		return nil
	}
	freed := float64(cur-want) * f.requestMB()
	return &Suggestion{Severity: SeverityLow,
		Title:    fmt.Sprintf("Lower PHP workers from %d to %d", cur, want),
		Params:   map[string]string{"from": itoa(cur), "to": itoa(want), "peak": ftoa(peak), "freed": ftoa(freed)},
		Evidence: []Evidence{{Metric: mWorkersPeak, Value: peak, Threshold: round(0.25 * float64(cur)), Unit: "count", Window: "week"}},
		Changes:  []FieldChange{change("php.workers", s.spec.PHP.Workers, want)},
		Metrics:  []string{mTimeP95, mSaturated},
		Impact:   Impact{Metric: mWorkersLimit, From: float64(cur), To: float64(want), Text: fmt.Sprintf("Up to %s MB left for others when the site is busy, with room for twice the most it used.", ftoa(freed))}}
}

func slowRequests(f *ruleFacts) *Suggestion {
	s := f.t.site
	if s == nil || len(f.slow) == 0 {
		return nil
	}
	var count int64
	for _, d := range f.slow {
		count += d.Count
	}
	if count < 10 {
		return nil
	}
	top := f.slow[0]
	return &Suggestion{Severity: SeverityInfo,
		Title:    slowTitle(count, top.Method, top.Path),
		Params:   map[string]string{"count": strconv.FormatInt(count, 10), "method": top.Method, "path": top.Path, "max": ftoa(top.MaxMS)},
		Evidence: []Evidence{{Metric: mSlow, Value: float64(count), Unit: "count", Window: "day"}, {Metric: mTimeMax, Value: top.MaxMS, Unit: "ms", Window: "day"}},
		Impact:   Impact{Metric: mSlow, From: float64(count), Text: "The site's slow requests list which pages to look at first; the app's own code or queries make them slow."}}
}

func serverErrors(f *ruleFacts) *Suggestion {
	if f.t.site == nil || !f.enough() {
		return nil
	}
	share, _ := f.day.Mean(mErrors)
	requests := f.day.Sum(mRequests)
	if share < 5 || requests < 50 {
		return nil
	}
	return &Suggestion{Severity: SeverityHigh,
		Title:    fmt.Sprintf("%s%% of the site's requests in the last day were server errors", ftoa(share)),
		Params:   map[string]string{"share": ftoa(share)},
		Evidence: []Evidence{{Metric: mErrors, Value: share, Threshold: 5, Unit: "percent", Window: "day"}},
		Impact:   Impact{Metric: mErrors, From: share, Text: "The site's logs say what fails; a deploy or a setting that changed around when they started is a likely cause."}}
}

// bufferShare is the part of a SQL server's memory its main buffer gets,
// as the databases module sizes it.
func bufferShare(s *server) float64 {
	if s.spec.Engine == enginePostgreSQL {
		return 0.25
	}
	return 0.6
}

// maxServerMemory is the most memory a server may be given: half the
// machine for a shared one, the account's memory for a dedicated one, and
// auto-tune's own bound when auto-tune applies it.
func (f *ruleFacts) maxServerMemory(autoTune bool) int {
	bound := f.defaults.MemoryMB / 2
	if m := f.accountMemoryMB(); m > 0 {
		bound = min(bound, m/2)
	}
	if lim := f.t.server.spec.Limits.MemoryMaxMB; lim > 0 {
		bound = min(bound, lim*8/10)
	}
	if autoTune && f.profile != nil {
		bound = min(bound, orDefault(f.profile.AutoTune.MaxMemoryMB, f.defaults.DatabaseMemoryMB))
	}
	return bound
}

func dbBufferSmall(f *ruleFacts) *Suggestion {
	s := f.t.server
	if s == nil || s.cache() || !f.enough() {
		return nil
	}
	hit, n := f.day.Mean(mBufferHitRate)
	data, _ := f.day.Last(mDataSize)
	buffer, _ := f.day.Last(mBufferSize)
	if n < minSamples || hit >= 99 || data <= 0 || buffer >= data*1.2 {
		return nil
	}
	cur := s.memoryMB()
	want := int(math.Ceil(data*1.3/bufferShare(s)/64)) * 64
	want = min(max(want, cur*2), f.maxServerMemory(f.autoTuning()), max(f.defaults.DatabaseMemoryMB, cur*2))
	if want <= cur {
		return nil
	}
	return &Suggestion{Severity: SeverityHigh, AutoTune: true,
		Title:  fmt.Sprintf("Give %s %d MB for its buffers instead of %d", s.spec.Name, want, cur),
		Params: map[string]string{"from": itoa(cur), "to": itoa(want), "hit": ftoa(hit), "server": s.spec.Name},
		Evidence: []Evidence{
			{Metric: mBufferHitRate, Value: round(hit), Threshold: 99, Unit: "percent", Window: "day"},
			{Metric: mDataSize, Value: data, Unit: "mb", Window: "now"},
			{Metric: mBufferSize, Value: buffer, Unit: "mb", Window: "now"},
		},
		Changes: []FieldChange{change("memoryMB", s.spec.MemoryMB, want)},
		Metrics: []string{mBufferHitRate, mQPS},
		Impact:  Impact{Metric: mBufferHitRate, From: round(hit), To: 99.5, Text: "More of the data stays in memory, so queries wait on the disk less; restarting the server to apply it ends its connections for a moment."}}
}

func dbBufferOversized(f *ruleFacts) *Suggestion {
	s := f.t.server
	if s == nil || s.cache() || len(f.week) < 3*24*12 {
		return nil
	}
	data, ok := f.day.Last(mDataSize)
	buffer, _ := f.day.Last(mBufferSize)
	cur := s.memoryMB()
	if !ok || data <= 0 || buffer < 3*data || cur <= serverDefaultMemory {
		return nil
	}
	want := max(int(math.Ceil(data*2/bufferShare(s)/64))*64, serverDefaultMemory)
	if want >= cur {
		return nil
	}
	return &Suggestion{Severity: SeverityLow,
		Title:    fmt.Sprintf("Give %s %d MB rather than %d, which is many times what its data takes", s.spec.Name, want, cur),
		Params:   map[string]string{"from": itoa(cur), "to": itoa(want), "freed": itoa(cur - want), "server": s.spec.Name},
		Evidence: []Evidence{{Metric: mBufferSize, Value: buffer, Threshold: round(3 * data), Unit: "mb", Window: "now"}, {Metric: mDataSize, Value: data, Unit: "mb", Window: "now"}},
		Changes:  []FieldChange{change("memoryMB", s.spec.MemoryMB, want)},
		Metrics:  []string{mBufferHitRate, mQPS},
		Impact:   Impact{Metric: mBufferSize, From: buffer, To: round(float64(want) * bufferShare(s)), Text: fmt.Sprintf("%d MB left for sites and other servers, with room for the data to double.", cur-want)}}
}

func dbConnections(f *ruleFacts) *Suggestion {
	s := f.t.server
	if s == nil || s.cache() || !f.enough() {
		return nil
	}
	peak, _ := f.day.Max(mConnectionsPeak)
	refused := f.day.Sum(mRefused)
	cur := s.maxConnections()
	near := peak >= 0.85*float64(cur) || refused > 0
	under := f.workers > cur
	if !near && !under {
		return nil
	}
	ceiling := 1000
	if f.profile != nil && f.profile.AutoTune.Enabled {
		ceiling = orDefault(f.profile.AutoTune.MaxConnections, autoTuneConnections)
	}
	want := min(max(int(math.Ceil(peak*1.5)), f.workers+f.workers/5+10, cur+20), ceiling)
	if want <= cur {
		return nil
	}
	return &Suggestion{Severity: SeverityHigh, AutoTune: true,
		Title:  fmt.Sprintf("Let %s take %d connections instead of %d", s.spec.Name, want, cur),
		Params: map[string]string{"from": itoa(cur), "to": itoa(want), "peak": ftoa(peak), "workers": itoa(f.workers), "server": s.spec.Name},
		Evidence: []Evidence{
			{Metric: mConnectionsPeak, Value: peak, Threshold: round(0.85 * float64(cur)), Unit: "count", Window: "day"},
			{Metric: mRefused, Value: refused, Unit: "count", Window: "day"},
			{Metric: mWorkersLimit, Value: float64(f.workers), Threshold: float64(cur), Unit: "count", Window: "now"},
		},
		Changes: []FieldChange{change("maxConnections", s.spec.MaxConnections, want)},
		Metrics: []string{mRefused, mConnectionsPeak},
		Impact:  Impact{Metric: mRefused, From: refused, To: 0, Text: "No site is turned away with too many connections when it is busy."}}
}

func dbTmpDisk(f *ruleFacts) *Suggestion {
	s := f.t.server
	if s == nil || !s.mysqlFamily() || !f.enough() {
		return nil
	}
	share, n := f.day.Mean(mTmpDiskRate)
	if n < minSamples || share < 25 {
		return nil
	}
	cur := 16
	if v, ok := parseMB(s.spec.Settings["tmp_table_size"]); ok {
		cur = v
	}
	want := min(max(cur*2, 64), 256)
	if want <= cur {
		return nil
	}
	size := itoa(want) + "M"
	return &Suggestion{Severity: SeverityMedium, AutoTune: true,
		Title:    fmt.Sprintf("Let %s keep temporary tables of up to %d MB in memory", s.spec.Name, want),
		Params:   map[string]string{"share": ftoa(share), "to": itoa(want), "server": s.spec.Name},
		Evidence: []Evidence{{Metric: mTmpDiskRate, Value: round(share), Threshold: 25, Unit: "percent", Window: "day"}},
		Changes: []FieldChange{
			change("settings.tmp_table_size", nilIfEmpty(s.spec.Settings["tmp_table_size"]), size),
			change("settings.max_heap_table_size", nilIfEmpty(s.spec.Settings["max_heap_table_size"]), size),
		},
		Metrics: []string{mTmpDiskRate, mQPS},
		Impact:  Impact{Metric: mTmpDiskRate, From: round(share), To: round(share / 2), Text: "Queries that sort or group a lot stop writing to disk on the way."}}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// parseMB reads a size setting such as 64M, 1G or 16777216 in MB.
func parseMB(v string) (int, bool) {
	if v == "" {
		return 0, false
	}
	mult := 1.0 / (1 << 20)
	switch v[len(v)-1] {
	case 'K', 'k':
		mult, v = 1.0/1024, v[:len(v)-1]
	case 'M', 'm':
		mult, v = 1, v[:len(v)-1]
	case 'G', 'g':
		mult, v = 1024, v[:len(v)-1]
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, false
	}
	return int(n * mult), true
}

func dbSlowQueries(f *ruleFacts) *Suggestion {
	s := f.t.server
	if s == nil || s.cache() {
		return nil
	}
	var withIndex []slowQuery
	for _, q := range s.status.SlowQueries {
		if len(q.Suggestions) > 0 {
			withIndex = append(withIndex, q)
		}
	}
	if len(withIndex) == 0 {
		return nil
	}
	sort.Slice(withIndex, func(i, j int) bool { return withIndex[i].TotalMS > withIndex[j].TotalMS })
	q := withIndex[0]
	return &Suggestion{Severity: SeverityInfo,
		Title:    indexTitle(len(withIndex), s.spec.Name),
		Params:   map[string]string{"count": itoa(len(withIndex)), "database": q.Database, "index": q.Suggestions[0], "server": s.spec.Name},
		Evidence: []Evidence{{Metric: mSlowQueries, Value: float64(q.Count), Unit: "count", Window: "week"}, {Metric: mTimeMax, Value: q.MaxMS, Unit: "ms", Window: "week"}},
		Impact:   Impact{Metric: mSlowQueries, From: float64(q.Count), Text: "The server's slow queries list the indexes; the app that owns the database adds them, as a migration of its own."}}
}

func cacheEvictions(f *ruleFacts) *Suggestion {
	s := f.t.server
	if s == nil || !s.cache() || !f.enough() {
		return nil
	}
	evicted := f.day.Sum(mCacheEvictions)
	hit, n := f.day.Mean(mCacheHitRate)
	if evicted == 0 || n < minSamples || hit >= 90 {
		return nil
	}
	cur := s.memoryMB()
	ceiling := 4096
	if m := f.accountMemoryMB(); m > 0 {
		ceiling = min(ceiling, m/4)
	}
	if f.profile != nil && f.profile.AutoTune.Enabled {
		ceiling = min(ceiling, orDefault(f.profile.AutoTune.MaxMemoryMB, 4*f.defaults.CacheMemoryMB))
	}
	want := min(cur*2, ceiling)
	if want <= cur {
		return nil
	}
	return &Suggestion{Severity: SeverityMedium, AutoTune: true,
		Title:    fmt.Sprintf("Give the cache %s %d MB instead of %d", s.spec.Name, want, cur),
		Params:   map[string]string{"from": itoa(cur), "to": itoa(want), "evicted": ftoa(evicted), "server": s.spec.Name},
		Evidence: []Evidence{{Metric: mCacheEvictions, Value: evicted, Unit: "count", Window: "day"}, {Metric: mCacheHitRate, Value: round(hit), Threshold: 90, Unit: "percent", Window: "day"}},
		Changes:  []FieldChange{change("memoryMB", s.spec.MemoryMB, want)},
		Metrics:  []string{mCacheHitRate, mCacheEvictions},
		Impact:   Impact{Metric: mCacheHitRate, From: round(hit), To: min(round(hit+10), 99), Text: "The cache keeps what it now drops, so the app asks its database less."}}
}

func dbMemoryDefault(f *ruleFacts) *Suggestion {
	s := f.t.server
	if s == nil || s.cache() || s.spec.MemoryMB > 0 || s.res.Scope.Level != store.ScopeServer {
		return nil
	}
	want := min(f.defaults.DatabaseMemoryMB, f.maxServerMemory(f.autoTuning()))
	if want < 2*serverDefaultMemory {
		return nil
	}
	if hit, n := f.day.Mean(mBufferHitRate); n >= minSamples && hit < 99 {
		// Its buffer misses already: the buffer rule sizes it from the data.
		return nil
	}
	cur := s.memoryMB()
	return &Suggestion{Severity: SeverityLow, AutoTune: true,
		Title:    fmt.Sprintf("Give %s the %d MB measured for it instead of the engine's %d", s.spec.Name, want, cur),
		Params:   map[string]string{"from": itoa(cur), "to": itoa(want), "server": s.spec.Name},
		Evidence: []Evidence{{Metric: mBufferSize, Value: float64(cur), Threshold: float64(want), Unit: "mb", Window: "now"}},
		Changes:  []FieldChange{change("memoryMB", nil, want)},
		Metrics:  []string{mBufferHitRate, mQPS},
		Impact: Impact{Metric: mBufferHitRate, From: 0, To: 99.5,
			Text: fmt.Sprintf("The server's buffers use the %d MB this machine has for its database servers, so its data stays in memory as it grows.", want)}}
}
