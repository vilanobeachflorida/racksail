package performance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// testDefaults are the defaults of a server with 8 GB and 4 processors
// running a few sites and one SQL server.
var testDefaults = measureDefaults(system.MachineFacts{MemoryBytes: 8 << 30, CPU: system.CPUInfo{Cores: 4, Threads: 4}},
	workload{phpSites: 4, sqlServers: 1, sqlMemoryMB: 2048, workers: map[store.ID]int{}})

func testPHPSite(spec string) target {
	s := &site{res: &store.Resource{Meta: store.Meta{ID: "site_01h455vb4pex5vsknk084sn02q", Kind: kindSite, Scope: store.AccountScope("acct_01h455vb4pex5vsknk084sn02q")}}, account: "acme"}
	if err := json.Unmarshal([]byte(spec), &s.spec); err != nil {
		panic(err)
	}
	return target{site: s}
}

func testDBServer(spec string, scope store.Scope) target {
	s := &server{res: &store.Resource{Meta: store.Meta{ID: "dbserver_01h455vb4pex5vsknk084sn02q", Kind: kindServer, Scope: scope}}}
	if err := json.Unmarshal([]byte(spec), &s.spec); err != nil {
		panic(err)
	}
	return target{server: s}
}

// series makes a day of samples, every five minutes, with the values fn
// gives.
func series(now time.Time, n int, fn func(i int) map[string]float64) Series {
	var out Series
	for i := range n {
		out = append(out, Sample{At: now.Add(-time.Duration(n-i) * 5 * time.Minute), Values: fn(i)})
	}
	return out
}

func constant(values map[string]float64) func(int) map[string]float64 {
	return func(int) map[string]float64 { return values }
}

func TestRules(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	// The values each rule's suggestions carry, which the panel's
	// messages for the rule may name.
	params := map[string]map[string]bool{}
	php := `{"name":"shop","stack":"php","framework":"wordpress","database":"db_01h455vb4pex5vsknk084sn02q","php":{"workers":4}}`
	for _, c := range []struct {
		name    string
		facts   ruleFacts
		rule    string
		change  string
		absent  bool
		inspect func(t *testing.T, s Suggestion)
	}{
		{
			name:   "saturated workers are raised by half",
			facts:  ruleFacts{t: testPHPSite(php), day: series(now, 24, constant(map[string]float64{mSaturated: 2, mQueue: 3, mWorkersPeak: 4, mTimeP95: 900}))},
			rule:   "php-workers-saturated",
			change: "php.workers=6",
		},
		{
			name: "an account's memory holds the workers back",
			facts: ruleFacts{t: testPHPSite(php), limits: account.AccountLimits{MemoryMax: 256 << 20}, sites: 1,
				day: series(now, 24, constant(map[string]float64{mSaturated: 2, mMemoryP95: 48}))},
			rule: "php-workers-saturated",
			inspect: func(t *testing.T, s Suggestion) {
				if s.Severity != SeverityInfo || s.Actionable() || s.Params["variant"] != "limited" {
					t.Errorf("a site its account can't give more workers got %+v", s)
				}
			},
		},
		{
			name:   "too few measurements suggest nothing",
			facts:  ruleFacts{t: testPHPSite(php), day: series(now, 3, constant(map[string]float64{mSaturated: 5}))},
			rule:   "php-workers-saturated",
			absent: true,
		},
		{
			name:   "an OPcache that is off is turned on",
			facts:  ruleFacts{t: testPHPSite(`{"name":"shop","stack":"php","php":{"opcache":{"disabled":true}}}`)},
			rule:   "opcache-off",
			change: "php.opcache.disabled=false",
		},
		{
			name: "a full OPcache gets twice the memory",
			facts: ruleFacts{t: testPHPSite(php), day: series(now, 24, constant(map[string]float64{
				mOPcacheLimit: 128, mOPcacheFree: 2, mOPcacheWasted: 10, mOPcacheRestarts: 1, mOPcacheHitRate: 92,
			}))},
			rule:   "opcache-memory-full",
			change: "php.opcache.memoryMB=256",
		},
		{
			name: "an OPcache short of keys holds more scripts",
			facts: ruleFacts{t: testPHPSite(php), day: series(now, 24, constant(map[string]float64{
				mOPcacheKeys: 19000, mOPcacheKeyLimit: 20000,
			}))},
			rule:   "opcache-keys-full",
			change: "php.opcache.maxFiles=32531",
		},
		{
			name:   "requests near the memory limit raise it",
			facts:  ruleFacts{t: testPHPSite(php), day: series(now, 24, constant(map[string]float64{mMemoryP95: 240}))},
			rule:   "php-memory-tight",
			change: "php.memoryLimitMB=384",
		},
		{
			name:   "a busy WordPress site without the page cache gets it",
			facts:  ruleFacts{t: testPHPSite(php), day: series(now, 24, constant(map[string]float64{mRPM: 60, mTimeP95: 300, mEdgeOffload: 40}))},
			rule:   "page-cache",
			change: "rules.cache.enabled=true",
		},
		{
			name: "a plan without the page cache gets no page cache suggestion",
			facts: ruleFacts{t: testPHPSite(php), plan: &capabilities.AccountPlan{Name: "Small"},
				day: series(now, 24, constant(map[string]float64{mRPM: 60, mTimeP95: 300}))},
			rule:   "page-cache",
			absent: true,
		},
		{
			name:  "a slow WordPress site with a database gets an object cache",
			facts: ruleFacts{t: testPHPSite(php), day: series(now, 24, constant(map[string]float64{mRPM: 10, mTimeP95: 700}))},
			rule:  "object-cache",
			inspect: func(t *testing.T, s Suggestion) {
				if s.Create == nil || s.Create.Kind != ObjectCache.Name() {
					t.Errorf("it makes %+v", s.Create)
				}
			},
		},
		{
			name: "a plan without the object cache gets no object cache suggestion",
			facts: ruleFacts{t: testPHPSite(php), plan: &capabilities.AccountPlan{Name: "Small", Features: []string{capabilities.FeaturePageCache}},
				day: series(now, 24, constant(map[string]float64{mRPM: 10, mTimeP95: 700}))},
			rule:   "object-cache",
			absent: true,
		},
		{
			name:   "a deployed site stops checking its scripts",
			facts:  ruleFacts{t: testPHPSite(`{"name":"app","stack":"php","source":{"type":"git"},"php":{"opcache":{"checkFiles":true}}}`)},
			rule:   "opcache-revalidate",
			change: "php.opcache.checkFiles=false",
		},
		{
			name: "a site that never uses its workers keeps fewer",
			facts: ruleFacts{t: testPHPSite(`{"name":"quiet","stack":"php","php":{"workers":30}}`),
				week: series(now, 3*24*12+1, constant(map[string]float64{mWorkersPeak: 2})), day: series(now, 24, constant(map[string]float64{mWorkersPeak: 2}))},
			rule: "php-workers-idle",
			inspect: func(t *testing.T, s Suggestion) {
				if len(s.Changes) != 1 || s.Changes[0].Path != "php.workers" || string(s.Changes[0].After) != itoa(testDefaults.Workers) {
					t.Errorf("it changes %+v", s.Changes)
				}
			},
		},
		{
			name: "errors are reported",
			facts: ruleFacts{t: testPHPSite(php),
				day: series(now, 24, constant(map[string]float64{mErrors: 12, mRequests: 100}))},
			rule: "server-errors",
			inspect: func(t *testing.T, s Suggestion) {
				if s.Severity != SeverityHigh || s.Actionable() {
					t.Errorf("errors: %+v", s)
				}
			},
		},
		{
			name: "slow pages are listed",
			facts: ruleFacts{t: testPHPSite(php), slow: []RequestDigest{
				{Method: "GET", Path: "/shop", Count: 30, TotalMS: 90000, MaxMS: 5200},
			}},
			rule: "slow-requests",
			inspect: func(t *testing.T, s Suggestion) {
				if s.Params["path"] != "/shop" || s.Params["count"] != "30" {
					t.Errorf("slow: %+v", s.Params)
				}
			},
		},
		{
			name: "a buffer that misses grows toward the data",
			facts: ruleFacts{t: testDBServer(`{"name":"main","engine":"mariadb","memoryMB":256}`, store.ServerScope()),
				day: series(now, 24, constant(map[string]float64{mBufferHitRate: 91, mDataSize: 600, mBufferSize: 150}))},
			rule:   "db-buffer-small",
			change: "memoryMB=1344",
		},
		{
			name: "a server near its connections takes more",
			facts: ruleFacts{t: testDBServer(`{"name":"main","engine":"mariadb","maxConnections":100}`, store.ServerScope()), workers: 40,
				day: series(now, 24, constant(map[string]float64{mConnectionsPeak: 95, mRefused: 1}))},
			rule:   "db-connections-near-limit",
			change: "maxConnections=143",
		},
		{
			name: "temporary tables on disk stay in memory longer",
			facts: ruleFacts{t: testDBServer(`{"name":"main","engine":"mariadb"}`, store.ServerScope()),
				day: series(now, 24, constant(map[string]float64{mTmpDiskRate: 40}))},
			rule:   "db-tmp-disk",
			change: `settings.tmp_table_size="64M"`,
		},
		{
			name:  "slow queries with indexes are reported",
			facts: ruleFacts{t: testDBServer(`{"name":"main","engine":"mariadb"}`, store.ServerScope())},
			rule:  "db-slow-queries",
			inspect: func(t *testing.T, s Suggestion) {
				if s.Params["index"] == "" {
					t.Errorf("slow queries: %+v", s.Params)
				}
			},
		},
		{
			name: "a cache that evicts gets more memory",
			facts: ruleFacts{t: testDBServer(`{"name":"cache","engine":"valkey","memoryMB":64}`, store.AccountScope("acct_01h455vb4pex5vsknk084sn02q")),
				day: series(now, 24, constant(map[string]float64{mCacheEvictions: 40, mCacheHitRate: 70}))},
			rule:   "cache-evictions",
			change: "memoryMB=128",
		},
		{
			name: "a buffer many times its data shrinks, leaving room for it to double",
			facts: ruleFacts{t: testDBServer(`{"name":"main","engine":"mariadb","memoryMB":4096}`, store.ServerScope()),
				day: series(now, 3*24*12, constant(map[string]float64{mDataSize: 100, mBufferSize: 2400, mBufferHitRate: 99.9}))},
			rule:   "db-buffer-oversized",
			change: "memoryMB=384",
			inspect: func(t *testing.T, s Suggestion) {
				if s.Params["freed"] != "3712" {
					t.Errorf("it leaves %s MB to others, not 3712", s.Params["freed"])
				}
			},
		},
		{
			name:   "a shared server on the engine's default memory gets the measured default",
			facts:  ruleFacts{t: testDBServer(`{"name":"main","engine":"mariadb"}`, store.ServerScope())},
			rule:   "db-memory-default",
			change: "memoryMB=" + itoa(testDefaults.DatabaseMemoryMB),
		},
		{
			name: "an ignored rule suggests nothing",
			facts: ruleFacts{t: testPHPSite(`{"name":"shop","stack":"php","php":{"opcache":{"disabled":true}}}`),
				profile: &ProfileSpec{Ignore: []string{"opcache-off"}}},
			rule:   "opcache-off",
			absent: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := c.facts
			f.now, f.defaults = now, testDefaults
			if f.week == nil {
				f.week = f.day
			}
			if f.t.server != nil && c.rule == "db-slow-queries" {
				f.t.server.status.SlowQueries = []slowQuery{{ID: "q1", Database: "shop", Count: 12, TotalMS: 40000, MaxMS: 6000,
					Suggestions: []string{"CREATE INDEX idx_orders_customer ON orders (customer_id)"}}}
			}
			found := evaluate(&f, nil)
			i := slices.IndexFunc(found, func(s Suggestion) bool { return s.Rule == c.rule })
			if c.absent {
				if i >= 0 {
					t.Fatalf("%s suggests %+v", c.rule, found[i])
				}
				return
			}
			if i < 0 {
				t.Fatalf("%s suggests nothing; the rules found %+v", c.rule, found)
			}
			s := found[i]
			if params[c.rule] == nil {
				params[c.rule] = map[string]bool{}
			}
			for k := range s.Params {
				params[c.rule][k] = true
			}
			if s.ID != suggestionID(c.rule, f.t.res().ID) || s.Title == "" || s.Impact.Text == "" || s.FirstSeen != now {
				t.Errorf("suggestion: %+v", s)
			}
			if c.change != "" {
				want, value, _ := cut(c.change)
				if len(s.Changes) == 0 || s.Changes[0].Path != want || string(s.Changes[0].After) != value {
					t.Errorf("it changes %+v, not %s", s.Changes, c.change)
				}
			}
			if c.inspect != nil {
				c.inspect(t, s)
			}
		})
	}
	checkRuleMessages(t, params)
}

// argument finds the values an ICU message names: {name} and {name, ...}.
var argument = regexp.MustCompile(`\{\s*([A-Za-z][A-Za-z0-9]*)\s*[,}]`)

// checkRuleMessages holds the panel's words for the rules and metrics to
// the rules: every rule and metric has them, and a rule's messages name
// only values its suggestions carry, as a value they don't carry fails the
// message.
func checkRuleMessages(t *testing.T, params map[string]map[string]bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "ui", "src", "modules", "performance", "messages", "screens", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]string
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		seen, ok := params[r.ID]
		if !ok {
			t.Errorf("no case makes a suggestion of %s", r.ID)
			continue
		}
		for _, id := range []string{"performance.rule." + r.ID, "performance.rule." + r.ID + ".impact"} {
			msg, ok := catalog[id]
			if !ok {
				t.Errorf("the panel has no message %s", id)
				continue
			}
			for _, m := range argument.FindAllStringSubmatch(msg, -1) {
				if !seen[m[1]] {
					t.Errorf("%s names %s, which %s's suggestions don't carry", id, m[1], r.ID)
				}
			}
		}
	}
	for _, info := range Metrics() {
		if _, ok := catalog["performance.metric."+info.Name]; !ok {
			t.Errorf("the panel has no name for the metric %s", info.Name)
		}
	}
}

func cut(s string) (string, string, bool) {
	for i := range s {
		if s[i] == '=' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

// A suggestion keeps when it was first made for as long as the rule keeps
// making it, and the most pressing come first.
func TestEvaluateKeepsFirstSeenAndOrder(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	f := &ruleFacts{now: now, defaults: testDefaults,
		t:   testPHPSite(`{"name":"shop","stack":"php","source":{"type":"git"},"php":{"workers":4,"opcache":{"checkFiles":true}}}`),
		day: series(now, 24, constant(map[string]float64{mSaturated: 2, mQueue: 1}))}
	f.week = f.day
	first := evaluate(f, nil)
	if len(first) < 2 || first[0].Severity != SeverityHigh || first[len(first)-1].Severity != SeverityLow {
		t.Fatalf("order: %+v", first)
	}
	f.now = now.Add(time.Hour)
	again := evaluate(f, first)
	for _, s := range again {
		if !s.FirstSeen.Equal(now) {
			t.Errorf("%s first seen %s", s.Rule, s.FirstSeen)
		}
	}
}

func TestMeasuredDefaults(t *testing.T) {
	for _, c := range []struct {
		name     string
		facts    system.MachineFacts
		w        workload
		check    func(t *testing.T, d Defaults)
		requests []float64
	}{
		{
			name:  "a small server",
			facts: system.MachineFacts{MemoryBytes: 1 << 30, CPU: system.CPUInfo{Cores: 1, Threads: 1}},
			w:     workload{phpSites: 2, sqlServers: 1, workers: map[store.ID]int{}},
			check: func(t *testing.T, d Defaults) {
				if d.Workers < 2 || d.Workers > 4 || d.OPcacheMB != 64 || d.DatabaseMemoryMB != 256 || d.Measured {
					t.Errorf("%+v", d)
				}
			},
		},
		{
			name:  "a large server with requests measured",
			facts: system.MachineFacts{MemoryBytes: 32 << 30, CPU: system.CPUInfo{Cores: 16, Threads: 32}},
			w:     workload{phpSites: 10, sqlServers: 1, sqlMemoryMB: 8192, workers: map[store.ID]int{"dbserver_x": 300}, requestMB: []float64{30, 60, 90}},
			check: func(t *testing.T, d Defaults) {
				if !d.Measured || d.RequestMB < 85 || d.Workers > maxDefaultWorkers || d.OPcacheMB != 256 || d.DatabaseConnections != 370 {
					t.Errorf("%+v", d)
				}
			},
		},
		{
			name:  "a database server alone gives databases half",
			facts: system.MachineFacts{MemoryBytes: 8 << 30, CPU: system.CPUInfo{Cores: 4}},
			w:     workload{sqlServers: 1, workers: map[store.ID]int{}},
			check: func(t *testing.T, d Defaults) {
				if d.DatabaseMemoryMB != 4096 {
					t.Errorf("%+v", d)
				}
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) { c.check(t, measureDefaults(c.facts, c.w)) })
	}
}

func TestCompare(t *testing.T) {
	started := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	ends := started.Add(time.Hour)
	spec := ComparisonSpec{Metrics: []string{mTimeP95, mErrors}}
	before := func(p95 float64) Series {
		return series(started, 12, constant(map[string]float64{mTimeP95: p95, mErrors: 0}))
	}
	after := func(p95, errors float64) Series {
		var s Series
		for i := 1; i <= 12; i++ {
			s = append(s, Sample{At: started.Add(time.Duration(i) * 5 * time.Minute), Values: map[string]float64{mTimeP95: p95, mErrors: errors}})
		}
		return s
	}
	for _, c := range []struct {
		name string
		s    Series
		want string
	}{
		{"faster", append(before(900), after(500, 0)...), VerdictBetter},
		{"slower", append(before(900), after(1400, 0)...), VerdictWorse},
		{"within the tolerance", append(before(900), after(950, 0)...), VerdictUnchanged},
		{"faster but failing", append(before(900), after(500, 8)...), VerdictBetter},
		{"too little measured", append(before(900)[:2], after(500, 0)[:2]...), VerdictInconclusive},
	} {
		t.Run(c.name, func(t *testing.T) {
			results, verdict := compare(c.s, spec, started, ends)
			if verdict != c.want {
				t.Errorf("verdict %s, not %s: %+v", verdict, c.want, results)
			}
		})
	}
}
