package performance

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test ./modules/performance -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from what is rendered now; run go test ./modules/performance -update after an intended change:\n%s", file, got)
	}
}

// commandLine writes a command as its program and its arguments, one a
// line, as a golden file keeps it, with whichever release of oha.
func commandLine(cmd system.Command) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\n", cmd.Path)
	for _, e := range cmd.Env {
		fmt.Fprintf(&b, "  env %s\n", e)
	}
	for _, a := range cmd.Args {
		fmt.Fprintf(&b, "  %s\n", a)
	}
	if len(cmd.Stdin) > 0 {
		fmt.Fprintf(&b, "stdin:\n%s", cmd.Stdin)
	}
	return modulestest.AnyRelease(b.Bytes(), ohaUpstream, ohaRelease.Version)
}

// The programs that read each engine's statistics, with what they are
// given, never a shell.
func TestDatabaseCommands(t *testing.T) {
	for _, in := range []DatabaseInput{
		{Engine: engineMariaDB, Version: "11.8", Server: "main"},
		{Engine: engineMySQL, Version: "8.4", Server: "legacy", Port: 3307},
		{Engine: enginePercona, Version: "8.0", Server: "shop-db", Account: "acme"},
		{Engine: enginePostgreSQL, Version: "17", Server: "reports", Port: 5433},
		{Engine: engineValkey, Version: "8.1", Server: "cache-1a2b", Account: "acme"},
		{Engine: engineMemcached, Version: "1.6", Server: "sessions"},
	} {
		if err := in.Validate(); err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		golden(t, "command-"+in.Engine+".txt", commandLine(databaseCommand(in)))
	}
	// A Valkey server's password goes in its client's environment, never
	// in its arguments, where every user could see it.
	cmd := databaseCommand(DatabaseInput{Engine: engineValkey, Version: "8.1", Server: "shared", Password: "s3cret"})
	if strings.Contains(strings.Join(cmd.Args, " "), "s3cret") || len(cmd.Env) != 1 || cmd.Env[0] != "REDISCLI_AUTH=s3cret" {
		t.Errorf("valkey-cli: %+v", cmd)
	}
}

func TestDatabaseInputValidation(t *testing.T) {
	for _, in := range []DatabaseInput{
		{Engine: "oracle", Version: "23", Server: "main"},
		{Engine: engineMariaDB, Version: "11.8;rm", Server: "main"},
		{Engine: engineMariaDB, Version: "11.8", Server: "../etc"},
		{Engine: engineMariaDB, Version: "11.8", Server: "main", Account: "Root"},
		{Engine: engineValkey, Version: "8.1", Server: "main", Password: "a\nb"},
		{Engine: engineMariaDB, Version: "11.8", Server: "main", Port: 70000},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%+v passed", in)
		}
	}
}

// What each engine's client prints is read into the same counters and
// gauges.
func TestParseDatabase(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		engine, out string
		counters    map[string]float64
		gauges      map[string]float64
		started     int64
	}{
		{
			engine: engineMariaDB,
			out: "+-------------------+-------+\n| Variable_name | Value |\n+---+---+\n| Uptime | 3600 |\n| Questions | 7200 |\n" +
				"| Innodb_buffer_pool_read_requests | 100000 |\n| Innodb_buffer_pool_reads | 250 |\n| Created_tmp_tables | 80 |\n" +
				"| Created_tmp_disk_tables | 20 |\n| Slow_queries | 3 |\n| Connection_errors_max_connections | 1 |\n| Threads_connected | 4 |\n" +
				"| Max_used_connections | 19 |\n| max_connections | 151 |\n| innodb_buffer_pool_size | 134217728 |\n",
			counters: map[string]float64{cQueries: 7200, cBufferRequests: 100000, cBufferReads: 250, cTmpTables: 80, cTmpDiskTables: 20, cSlowQueries: 3, cRefused: 1},
			gauges:   map[string]float64{gConnections: 4, gConnectionsPeak: 19, gConnectionsLimit: 151, gBufferMB: 128},
			started:  now.Add(-time.Hour).Unix(),
		},
		{
			engine:   enginePostgreSQL,
			out:      "buffer_requests\t5000\nbuffer_reads\t50\nqueries\t900\ntmp_disk_tables\t2\nconnections\t3\nconnections_limit\t100\nbuffer_mb\t64\nstarted\t1761480000\n",
			counters: map[string]float64{cBufferRequests: 5000, cBufferReads: 50, cQueries: 900, cTmpDiskTables: 2},
			gauges:   map[string]float64{gConnections: 3, gConnectionsLimit: 100, gBufferMB: 64},
			started:  1761480000,
		},
		{
			engine: engineValkey,
			out: "# Server\r\nuptime_in_seconds:600\r\n# Clients\r\nconnected_clients:2\r\nused_memory:2097152\r\nmaxmemory:67108864\r\n" +
				"total_commands_processed:4000\r\nkeyspace_hits:900\r\nkeyspace_misses:100\r\nevicted_keys:5\r\n# Keyspace\r\ndb0:keys=12,expires=0,avg_ttl=0\r\ndb1:keys=3,expires=1,avg_ttl=10\r\n",
			counters: map[string]float64{cHits: 900, cMisses: 100, cEvictions: 5, cQueries: 4000},
			gauges:   map[string]float64{gConnections: 2, gUsedMB: 2, gLimitMB: 64, gKeys: 15},
			started:  now.Add(-10 * time.Minute).Unix(),
		},
		{
			engine:   engineMemcached,
			out:      "#/run/racksail-db/sessions/memcached.sock   Field       Value\n  uptime  120\n  curr_connections 2\n  cmd_get 500\n  get_hits 400\n  get_misses 100\n  evictions 0\n  bytes 1048576\n  limit_maxbytes 67108864\n  curr_items 30\n",
			counters: map[string]float64{cHits: 400, cMisses: 100, cEvictions: 0, cQueries: 500},
			gauges:   map[string]float64{gConnections: 2, gUsedMB: 1, gLimitMB: 64, gKeys: 30},
			started:  now.Add(-2 * time.Minute).Unix(),
		},
	} {
		t.Run(c.engine, func(t *testing.T) {
			r, err := parseDatabase(c.engine, c.out, now)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range c.counters {
				if r.Counters[k] != v {
					t.Errorf("counter %s = %v, not %v", k, r.Counters[k], v)
				}
			}
			for k, v := range c.gauges {
				if r.Gauges[k] != v {
					t.Errorf("gauge %s = %v, not %v", k, r.Gauges[k], v)
				}
			}
			if r.Started/60 != c.started/60 {
				t.Errorf("started %d, not %d", r.Started, c.started)
			}
		})
	}
	if _, err := parseDatabase(engineMariaDB, "", now); err == nil {
		t.Error("nothing printed passed")
	}
}

func TestParsePoolAndOPcache(t *testing.T) {
	pool, err := parsePoolStatus(system.FastCGIResponse{Status: 200, Body: []byte(`{"pool":"www","process manager":"ondemand","start time":1761480000,` +
		`"accepted conn":1200,"listen queue":0,"max listen queue":3,"idle processes":1,"active processes":2,"total processes":3,` +
		`"max active processes":5,"max children reached":4,"slow requests":0,"processes":[{"pid":10,"state":"Idle","requests":400,` +
		`"request duration":1520000,"request method":"POST","request uri":"/checkout?step=2","last request cpu":12.5,"last request memory":41943040}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if pool.AcceptedConn != 1200 || pool.MaxChildrenReached != 4 || len(pool.Processes) != 1 || pool.Processes[0].LastRequestMem != 40<<20 {
		t.Errorf("pool: %+v", pool)
	}
	if _, err := parsePoolStatus(system.FastCGIResponse{Status: 404, Body: []byte("File not found.")}); err == nil {
		t.Error("a 404 passed")
	}
	if _, err := parsePoolStatus(system.FastCGIResponse{Status: 200, Body: []byte(`{"accepted conn":-1}`)}); err == nil {
		t.Error("numbers a pool can't have passed")
	}
	op, err := parseOPcache(system.FastCGIResponse{Status: 200, Body: []byte(`{"status":{"opcache_enabled":true,"cache_full":false,` +
		`"memory_usage":{"used_memory":50331648,"free_memory":83886080,"wasted_memory":1048576},"opcache_statistics":{"num_cached_scripts":900,` +
		`"num_cached_keys":1100,"max_cached_keys":16229,"hits":50000,"misses":900,"start_time":1761480000,"oom_restarts":1,"hash_restarts":0,` +
		`"opcache_hit_rate":98.2}},"directives":{"memory_consumption":134217728,"max_accelerated_files":16000,"validate_timestamps":false}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !op.Enabled || op.MemoryMB != 128 || op.MaxFiles != 16000 || op.ValidateTimestamps || op.Statistics.OOMRestarts != 1 {
		t.Errorf("opcache: %+v", op)
	}
	off, err := parseOPcache(system.FastCGIResponse{Status: 200, Body: []byte(`{"status":null,"directives":null}`)})
	if err != nil || off.Enabled {
		t.Errorf("an OPcache that is off: %+v, %v", off, err)
	}
}

// A pool's access log is read as accessFormat writes it: when a request
// finished, how long PHP took, its memory in KiB and processor time, its
// status, method and page, whose query is left out. Numbers a request's
// locale wrote with a comma are read too; anything else isn't a request.
func TestParseAccessLine(t *testing.T) {
	r, ok := parseAccessLine("2026-11-09T22:58:29-0500 2534.120 81920 47.50 200 POST /checkout?token=secret&step=2")
	want := AccessRequest{Finished: time.Date(2026, 11, 10, 3, 58, 29, 0, time.UTC), DurationMS: 2534.12, MemoryMB: 80, CPU: 47.5, Status: 200, Method: "POST", Path: "/checkout"}
	if !ok || r != want {
		t.Errorf("parsed %+v, %v; want %+v", r, ok, want)
	}
	if r, ok := parseAccessLine("2026-11-09T22:58:29+0100 12,5 2048 3,25 404 GET /missing page"); !ok || r.DurationMS != 12.5 || r.CPU != 3.25 || r.Path != "/missing page" || r.Status != 404 {
		t.Errorf("with commas: %+v, %v", r, ok)
	}
	if r, ok := parseAccessLine("2026-11-09T22:58:29+0000 1.000 2048 0.00 - GET -"); !ok || r.Status != 0 || r.Path != "-" {
		t.Errorf("without a status or a page: %+v, %v", r, ok)
	}
	for _, bad := range []string{
		"",
		"2026-11-09T22:58:29-0500 12.0 2048 3.2 200 GET",
		"09/Nov/2026:22:58:29 -0500 12.0 2048 3.2 200 GET /",
		"2026-11-09T22:58:29-0500 slow 2048 3.2 200 GET /",
		"2026-11-09T22:58:29-0500 12.0 -1 3.2 200 GET /",
	} {
		if r, ok := parseAccessLine(bad); ok {
			t.Errorf("%q was read as %+v", bad, r)
		}
	}
}

// A reading of the access log counts the site's requests, leaving out
// Racksail's own, samples what they used from all of them, and keeps the
// slow ones, the slowest first and no more than it may.
func TestSummarizeAccess(t *testing.T) {
	var log strings.Builder
	at := "2026-11-09T22:58:29+0000"
	fmt.Fprintf(&log, "%s 3.000 4096 1.00 200 GET %s\n", at, statusPath)
	fmt.Fprintf(&log, "%s 3.000 4096 1.00 200 GET /%s\n", at, statusScriptName)
	for i := range 19 {
		fmt.Fprintf(&log, "%s 120.000 %d 10.00 200 GET /fast\n", at, (20+i)<<10)
	}
	fmt.Fprintf(&log, "%s 1500.000 102400 50.00 200 GET /report\n", at)
	fmt.Fprintf(&log, "%s 2500.000 51200 30.00 500 POST /checkout?x=1\n", at)
	fmt.Fprintf(&log, "not a request\n")
	out := &PHPAccess{}
	summarizeAccess(out, []byte(log.String()), 1000)
	if out.Requests != 21 || out.SlowRequests != 2 || len(out.Slow) != 2 {
		t.Fatalf("summary: %+v", out)
	}
	if out.Slow[0].Path != "/checkout" || out.Slow[1].Path != "/report" {
		t.Errorf("slow requests out of order: %+v", out.Slow)
	}
	if out.MemoryP95MB != 50 || out.CPUAvg != 12.86 {
		t.Errorf("memory %v and processor time %v", out.MemoryP95MB, out.CPUAvg)
	}

	log.Reset()
	for i := range maxAccessSlow + 10 {
		fmt.Fprintf(&log, "%s %d.000 4096 1.00 200 GET /slow\n", at, 2000+i)
	}
	out = &PHPAccess{}
	summarizeAccess(out, []byte(log.String()), 1000)
	if out.SlowRequests != maxAccessSlow+10 || len(out.Slow) != maxAccessSlow || out.Slow[0].DurationMS != float64(2000+maxAccessSlow+9) {
		t.Errorf("a log with more slow requests than a reading keeps: %d, %d, %v", out.SlowRequests, len(out.Slow), out.Slow[0])
	}
}

// A reading of a pool is what changed since the last one: requests and
// saturation are counted from the counters, and a pool that started again
// counts from nothing.
func TestRecordPHP(t *testing.T) {
	s := testPHPSite(`{"name":"shop","stack":"php","php":{"workers":5}}`).site
	at := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	reading := func(accepted, reached int64, start int64) PHPReading {
		return PHPReading{Running: true, Pool: &PoolStatus{StartTime: start, AcceptedConn: accepted, MaxChildrenReached: reached, ActiveProcesses: 2, MaxActiveProcesses: 5,
			Processes: []PoolProcess{{State: "Idle", DurationUS: 2_500_000, RequestMethod: "GET", RequestURI: "/report?x=1", LastRequestMem: 64 << 20, LastRequestCPU: 40}}}}
	}
	st := newState(collectorState{}, at)
	first := Sample{At: at, Values: map[string]float64{}}
	_, slow := recordPHP(&first, &st, collectorState{}, reading(1000, 2, 100), s, 1000, 5*time.Minute)
	if _, ok := first.Values[mRequests]; !ok || first.Values[mSaturated] != 2 {
		t.Errorf("first reading: %v", first.Values)
	}
	if len(slow) != 1 || slow[0].Path != "/report" || slow[0].MaxMS != 2500 || slow[0].MemoryMB != 64 {
		t.Errorf("slow: %+v", slow)
	}
	second := Sample{At: at.Add(5 * time.Minute), Values: map[string]float64{}}
	prev := st
	st = newState(prev, second.At)
	_, slow = recordPHP(&second, &st, prev, reading(1600, 5, 100), s, 1000, 5*time.Minute)
	if second.Values[mRequests] != 600 || second.Values[mRPM] != 120 || second.Values[mSaturated] != 3 || second.Values[mMemoryP95] != 64 {
		t.Errorf("second reading: %v", second.Values)
	}
	if len(slow) != 0 {
		t.Errorf("a worker's last request the first reading saw was counted again: %+v", slow)
	}
	third := Sample{At: at.Add(10 * time.Minute), Values: map[string]float64{}}
	prev = st
	st = newState(prev, third.At)
	recordPHP(&third, &st, prev, reading(30, 0, 200), s, 1000, 5*time.Minute)
	if third.Values[mRequests] != 30 || third.Values[mSaturated] != 0 {
		t.Errorf("after a restart: %v", third.Values)
	}
}

// A slow request is counted once: by the edge, which logs every request,
// with the memory PHP-FPM says it used, and by PHP-FPM's workers only when
// the edge's log couldn't be read; a worker's last request counts once,
// however many readings see it.
func TestSlowRequestsCountedOnce(t *testing.T) {
	s := testPHPSite(`{"name":"shop","stack":"php"}`).site
	at := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	worker := func(pid, requests, us int64) PoolProcess {
		return PoolProcess{PID: pid, State: "Idle", Requests: requests, DurationUS: us, RequestMethod: "POST", RequestURI: "/checkout", LastRequestMem: 80 << 20}
	}
	read := func(prev collectorState, at time.Time, procs ...PoolProcess) (collectorState, []RequestDigest) {
		st := newState(prev, at)
		sample := Sample{At: at, Values: map[string]float64{}}
		_, slow := recordPHP(&sample, &st, prev, PHPReading{Running: true, Pool: &PoolStatus{StartTime: 100, Processes: procs}}, s, 1000, 5*time.Minute)
		return st, slow
	}
	st, slow := read(collectorState{}, at, worker(11, 7, 2_000_000), worker(12, 3, 1_500_000))
	if len(slow) != 1 || slow[0].Count != 2 || slow[0].MemoryMB != 80 {
		t.Fatalf("two workers' slow last requests: %+v", slow)
	}
	// One worker answered another slow request since; the other didn't.
	st, slow = read(st, at.Add(5*time.Minute), worker(11, 8, 3_000_000), worker(12, 3, 1_500_000))
	if len(slow) != 1 || slow[0].Count != 1 || slow[0].MaxMS != 3000 {
		t.Fatalf("the next reading: %+v", slow)
	}
	// A worker with the same process ID later is another request.
	if _, slow = read(st, at.Add(10*time.Minute), worker(12, 1, 1_200_000)); len(slow) != 1 || slow[0].Count != 1 {
		t.Fatalf("a new worker's slow request: %+v", slow)
	}

	edgeSlow := []RequestDigest{{Method: "POST", Path: "/checkout", Count: 1, TotalMS: 3000, MaxMS: 3000, LastSeen: at}}
	php := []RequestDigest{
		{Method: "POST", Path: "/checkout", Count: 1, TotalMS: 3000, MaxMS: 3000, MemoryMB: 80, LastSeen: at},
		{Method: "GET", Path: "/report", Count: 1, TotalMS: 1500, MaxMS: 1500, MemoryMB: 40, LastSeen: at},
	}
	got := withPHPSlow(edgeSlow, php, true)
	if len(got) != 1 || got[0].Count != 1 || got[0].MemoryMB != 80 {
		t.Errorf("with the edge's log: %+v", got)
	}
	if edgeSlow[0].MemoryMB != 0 {
		t.Error("the edge's digests were changed in place")
	}
	if got := withPHPSlow(nil, php, false); len(got) != 2 {
		t.Errorf("without the edge's log: %+v", got)
	}
}

// What the edge answered is split into what it answered itself and what
// the site's application did, with the slow pages by path.
func TestSummarizeEdge(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	since := now.Add(-5 * time.Minute)
	entries := []edge.AccessEntry{
		{Time: now.Add(-time.Minute), Method: "GET", Path: "/", Status: 200, DurationMS: 1500, Cache: "miss"},
		{Time: now.Add(-2 * time.Minute), Method: "GET", Path: "/", Status: 200, DurationMS: 3, Cache: "hit"},
		{Time: now.Add(-3 * time.Minute), Method: "GET", Path: "/app.js", Status: 200, DurationMS: 2},
		{Time: now.Add(-3 * time.Minute), Method: "GET", Path: "/about", Status: 304, DurationMS: 4},
		{Time: now.Add(-4 * time.Minute), Method: "GET", Path: "/", Status: 500, DurationMS: 2500},
		{Time: now.Add(-10 * time.Minute), Method: "GET", Path: "/old", Status: 200, DurationMS: 9000},
	}
	s := summarizeEdge(entries, since, now, 1000)
	if s.total != 5 || s.hits != 1 || s.lookups != 2 || s.dynamic != 2 || s.errors != 1 || s.slow != 2 {
		t.Errorf("summary: %+v", s)
	}
	if len(s.slowPages) != 1 || s.slowPages[0].Path != "/" || s.slowPages[0].Count != 2 || s.slowPages[0].MaxMS != 2500 {
		t.Errorf("slow pages: %+v", s.slowPages)
	}
}

func TestParseOha(t *testing.T) {
	raw := []byte(`{"summary":{"successRate":0.98,"total":10.0,"requestsPerSec":98.5},"latencyPercentiles":{"p50":0.04,"p95":0.12,"p99":0.3},` +
		`"statusCodeDistribution":{"200":960,"502":20},"errorDistribution":{"connection refused":5}}`)
	step, err := parseOha(raw, 20)
	if err != nil {
		t.Fatal(err)
	}
	if step.Concurrency != 20 || step.Requests != 980 || step.RPS != 98 || step.P50MS != 40 || step.P95MS != 120 || step.ErrorPercent != 2.54 {
		t.Errorf("step: %+v", step)
	}
	if _, err := parseOha([]byte("not json"), 1); err == nil {
		t.Error("garbage passed")
	}
	if rps, conc := capacityOf([]LoadStep{{Concurrency: 10, RPS: 90, P95MS: 100}, {Concurrency: 20, RPS: 150, P95MS: 800}, {Concurrency: 40, RPS: 170, P95MS: 1900}}, 1000, 2); rps != 150 || conc != 20 {
		t.Errorf("capacity %v at %d", rps, conc)
	}
	if got := rampOf(50, 5); fmt.Sprint(got) != "[10 20 30 40 50]" {
		t.Errorf("ramp %v", got)
	}
	if got := rampOf(3, 5); fmt.Sprint(got) != "[1 2 3]" {
		t.Errorf("a ramp of three requests: %v", got)
	}
}

// A capacity test only ever reaches the edge on this machine, at a site's
// name over HTTPS, and runs each step as nobody in a unit of its own within
// the slice of the site's account.
func TestLoadTestInput(t *testing.T) {
	good := LoadTestInput{Version: ohaRelease.Version, Account: "acme", URL: "https://shop.example.com/shop", Address: "127.0.0.1:443", Steps: []int{10, 20}, StepSeconds: 15, LatencyMS: 1000, ErrorPercent: 2}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	golden(t, "oha-args.txt", commandLine(system.Command{Path: ohaPath(good.Version), Args: ohaArgs(good, 20)}))
	unit, err := loadUnitArgs(good, "racksail-perf-load-acme-0a1b2c3d.service", 20)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "load-unit.txt", commandLine(system.Command{Path: progSystemdRun, Args: unit}))
	if i := slices.Index(unit, "--"); i < 0 || !slices.Equal(unit[i+1:], append([]string{ohaPath(good.Version)}, ohaArgs(good, 20)...)) {
		t.Errorf("the unit doesn't run oha with its arguments after --: %v", unit)
	}
	for name, mutate := range map[string]func(*LoadTestInput){
		"no account":            func(in *LoadTestInput) { in.Account = "" },
		"root's account":        func(in *LoadTestInput) { in.Account = "root" },
		"a path for an account": func(in *LoadTestInput) { in.Account = "../acme" },
		"plain http":            func(in *LoadTestInput) { in.URL = "http://shop.example.com/" },
		"an address elsewhere":  func(in *LoadTestInput) { in.Address = "203.0.113.5:443" },
		"a port in the URL":     func(in *LoadTestInput) { in.URL = "https://shop.example.com:8443/" },
		"credentials":           func(in *LoadTestInput) { in.URL = "https://a:b@shop.example.com/" },
		"too many at once":      func(in *LoadTestInput) { in.Steps = []int{1000} },
		"steps too short":       func(in *LoadTestInput) { in.StepSeconds = 1 },
		"an unknown release":    func(in *LoadTestInput) { in.Version = "0.1" },
	} {
		in := good
		in.Steps = []int{10, 20}
		mutate(&in)
		if err := in.Validate(); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	// A panel older than the agent sends no account, and hears why it was
	// refused, as in a cluster part way through an upgrade.
	older := good
	older.Account = ""
	if err := older.Validate(); err == nil || !strings.Contains(err.Error(), "upgrade it") || !strings.Contains(err.Error(), agent.ProtocolVersion) {
		t.Errorf("a test from an older panel: %v", err)
	}
}

// Image tools run as the account's user in its sandbox and slice, and get
// file names only after --, so a name can't be read as an option.
func TestImageCommands(t *testing.T) {
	args, err := imageUnitArgs("acme", siteDirOf("acme", "shop"), "racksail-perf-images-acme-shop-0a1b2c3d.service",
		toolArgs("jpeg", true, 80, []string{"/srv/racksail/accounts/acme/sites/shop/files/a.jpg", "/srv/racksail/accounts/acme/sites/shop/files/-b.jpg"}))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "images-jpegoptim.txt", commandLine(system.Command{Path: progSystemdRun, Args: args}))
	golden(t, "images-optipng.txt", commandLine(system.Command{Path: progOptipng, Args: toolArgs("png", false, 0, []string{"/x/a.png"})[1:]}))
	golden(t, "images-cwebp.txt", commandLine(system.Command{Path: progCwebp, Args: webpArgs(82, "/x/a.png")[1:]}))
	// What says which way up an image is, and its colors, stays: the tools
	// drop neither a JPEG's Exif data nor any color profile.
	for _, argv := range [][]string{toolArgs("jpeg", true, 80, nil), toolArgs("png", false, 0, nil), webpArgs(82, "/x/a.jpg")} {
		for _, a := range argv {
			if a == "--strip-all" || a == "--strip-exif" || a == "--strip-icc" || a == "-strip" || a == "none" {
				t.Errorf("%s is given %s", argv[0], a)
			}
		}
	}
	for _, bad := range []ImagesInput{
		{Account: "acme", Site: "shop"},
		{Account: "acme", Site: "shop", Paths: []string{"../../etc"}},
		{Account: "acme", Site: "shop", Paths: []string{"/etc"}},
		{Account: "root", Site: "shop", Paths: []string{"files"}},
		{Account: "acme", Site: "shop", Paths: []string{"files"}, Quality: 101},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v passed", bad)
		}
	}
	if got := imageFolders(true, "wordpress", nil); fmt.Sprint(got) != "[files/wp-content/uploads]" {
		t.Errorf("a WordPress site edited in place: %v", got)
	}
	if got := imageFolders(false, "laravel", []string{"public/img", "public/img/"}); fmt.Sprint(got) != "[shared/public/img]" {
		t.Errorf("a deployed site: %v", got)
	}
}

// The status script shows the OPcache's statistics and nothing else.
func TestStatusScript(t *testing.T) {
	golden(t, "opcache-status.php", statusScript)
	if bytes.Contains(statusScript, []byte("opcache_get_status(true")) {
		t.Error("the script lists the scripts the OPcache holds")
	}
}

// What a round of measuring keeps as its defaults for a few machines.
func TestDefaultsGolden(t *testing.T) {
	var b bytes.Buffer
	for _, m := range []struct {
		name  string
		facts system.MachineFacts
		w     workload
	}{
		{"1 GB, 1 CPU, 1 site", system.MachineFacts{MemoryBytes: 1 << 30, CPU: system.CPUInfo{Cores: 1}}, workload{phpSites: 1, sqlServers: 1}},
		{"4 GB, 2 CPUs, 10 sites", system.MachineFacts{MemoryBytes: 4 << 30, CPU: system.CPUInfo{Cores: 2, Threads: 4}}, workload{phpSites: 10, sqlServers: 1, cacheMB: 128}},
		{"64 GB, 32 CPUs, 200 sites", system.MachineFacts{MemoryBytes: 64 << 30, CPU: system.CPUInfo{Cores: 16, Threads: 32}}, workload{phpSites: 200, sqlServers: 2, sqlMemoryMB: 16384, requestMB: []float64{32, 48, 64, 128}}},
	} {
		raw, err := json.Marshal(measureDefaults(m.facts, m.w))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s\n%s\n", m.name, raw)
	}
	golden(t, "defaults.txt", b.Bytes())
}

func FuzzParsePoolStatus(f *testing.F) {
	f.Add([]byte(`{"pool":"www","accepted conn":12,"processes":[{"state":"Idle","request uri":"/a","last request memory":1024}]}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		p, err := parsePoolStatus(system.FastCGIResponse{Status: 200, Body: body})
		if err != nil {
			return
		}
		s := Sample{At: time.Now(), Values: map[string]float64{}}
		st := newState(collectorState{}, s.At)
		recordPHP(&s, &st, collectorState{}, PHPReading{Running: true, Pool: &p}, testPHPSite(`{"name":"x","stack":"php"}`).site, 1000, time.Minute)
	})
}

func FuzzParseOPcache(f *testing.F) {
	f.Add([]byte(`{"status":{"opcache_enabled":true,"memory_usage":{"used_memory":1},"opcache_statistics":{"hits":1}},"directives":{"memory_consumption":1}}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		op, err := parseOPcache(system.FastCGIResponse{Status: 200, Body: body})
		if err != nil {
			return
		}
		v := map[string]float64{}
		var st collectorState
		st.Counters = map[string]float64{}
		recordOPcache(v, &st, collectorState{}, op)
	})
}

func FuzzParseDatabase(f *testing.F) {
	f.Add(engineMariaDB, "| Uptime | 10 |\n| Questions | 5 |\n")
	f.Add(enginePostgreSQL, "queries\t5\nstarted\t100\n")
	f.Add(engineValkey, "uptime_in_seconds:5\r\ndb0:keys=1,expires=0\r\n")
	f.Add(engineMemcached, "  uptime 5\n")
	f.Fuzz(func(t *testing.T, engine, out string) {
		_, _ = parseDatabase(engine, out, time.Unix(1761480000, 0))
	})
}

func FuzzParseOha(f *testing.F) {
	f.Add([]byte(`{"summary":{"total":1},"latencyPercentiles":{"p95":0.1},"statusCodeDistribution":{"200":1}}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		step, err := parseOha(raw, 10)
		if err == nil && (step.ErrorPercent < 0 || step.ErrorPercent > 100) {
			t.Errorf("error share %v", step.ErrorPercent)
		}
	})
}
