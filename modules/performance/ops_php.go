package performance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Where a PHP site's pool listens, as web hosting runs it: its requests on
// php.sock and, from PHP 8.0, PHP-FPM's status page on status.sock, in the
// site's own runtime directory. Both are there only while the site's PHP
// runs, so reading them never wakes a site that sleeps.
const (
	sitesRunDir = "/run/racksail-sites"
	statusPath  = "/fpm-status"
)

// statusScriptDir holds the script the module asks each PHP site's pool to
// run for OPcache's statistics. Sandboxes see it read-only, as they see
// every directory the system has, and no route of the edge reaches it.
const (
	statusScriptDir  = system.ModulesDir + "/performance"
	statusScriptName = "opcache-status.php"
	statusScriptPath = statusScriptDir + "/" + statusScriptName
)

// statusScript answers with OPcache's statistics, without the list of
// scripts, and nothing else.
var statusScript = []byte(`<?php
// Written by Racksail's performance module, which reads the OPcache's
// statistics of each PHP site through it. It shows nothing else.
header('Content-Type: application/json');
header('Cache-Control: no-store');
$status = function_exists('opcache_get_status') ? @opcache_get_status(false) : false;
$config = function_exists('opcache_get_configuration') ? @opcache_get_configuration() : false;
$directives = null;
if (is_array($config) && isset($config['directives'])) {
	$d = $config['directives'];
	$directives = array(
		'memory_consumption' => isset($d['opcache.memory_consumption']) ? $d['opcache.memory_consumption'] : null,
		'max_accelerated_files' => isset($d['opcache.max_accelerated_files']) ? $d['opcache.max_accelerated_files'] : null,
		'validate_timestamps' => isset($d['opcache.validate_timestamps']) ? $d['opcache.validate_timestamps'] : null,
	);
}
echo json_encode(array('status' => $status ? $status : null, 'directives' => $directives));
`)

// The pool's access log, which PHP-FPM writes a line to as each request
// finishes, in the site's logs beside PHP's errors: when it finished, how
// long PHP took in milliseconds, the most memory it used in KiB, the
// processor time it took in percent, its status, its method and the page
// asked for. The module has web hosting give every PHP site's pool one
// while the module is on; PHP-FPM's slow log, which traces the worker
// that runs late, is no use in the sandbox sites run in.
const (
	accessLogName    = "php-access.log"
	accessFormat     = `%{%Y-%m-%dT%H:%M:%S%z}T %{milli}d %{kilo}M %{total}C %s %m %{REQUEST_URI}e`
	accessTimeLayout = "2006-01-02T15:04:05-0700"
	// accessReadMax is the most of a log one reading takes, its newest
	// part, and accessKeepMax how big a log grows before a reading empties
	// it.
	accessReadMax = 4 << 20
	accessKeepMax = 1 << 20
	// maxAccessSlow is the most slow requests one reading returns, the
	// slowest.
	maxAccessSlow = 200
	progTruncate  = "/usr/bin/truncate"
)

var (
	slugPattern     = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)
	siteNamePattern = lazyregexp.New(`^[a-z]([a-z0-9-]{0,30}[a-z0-9])?$`)
)

// PHPInput names a PHP site whose pool is read.
type PHPInput struct {
	Account string `json:"account" doc:"The slug of the site's account, whose user the pool runs as"`
	Site    string `json:"site" doc:"The site's name within its account"`
	// AccessFrom is where the last reading of the pool's access log
	// stopped, and SlowMS when a request in it counts as slow.
	AccessFrom int64 `json:"accessFrom,omitempty" doc:"Where in the pool's access log the last reading stopped, in bytes"`
	SlowMS     int   `json:"slowMs,omitempty" doc:"When a request in the pool's access log counts as slow, in milliseconds; 1000 when left out"`
}

// Validate implements agent.Input.
func (in PHPInput) Validate() error {
	if !slugPattern.MatchString(in.Account) || agent.ReservedName(in.Account) {
		return fmt.Errorf("account %q: %w", in.Account, system.ErrInvalid)
	}
	if !siteNamePattern.MatchString(in.Site) {
		return fmt.Errorf("site %q: %w", in.Site, system.ErrInvalid)
	}
	if in.AccessFrom < 0 || in.SlowMS < 0 || in.SlowMS > 3_600_000 {
		return fmt.Errorf("access log position or slow request line out of range: %w", system.ErrInvalid)
	}
	return nil
}

func (in PHPInput) runDir() string { return path.Join(sitesRunDir, in.Account+"-"+in.Site) }

func (in PHPInput) slowMS() int { return orDefault(in.SlowMS, defaultSlowRequestMS) }

// PoolProcess is one PHP-FPM worker, as the status page lists it.
type PoolProcess struct {
	PID            int64   `json:"pid" doc:"The worker's process ID"`
	State          string  `json:"state" doc:"What the worker does: Idle, Running and so on"`
	Requests       int64   `json:"requests" doc:"How many requests the worker answered"`
	DurationUS     int64   `json:"request duration" doc:"How long its current or last request took, in microseconds"`
	LastRequestCPU float64 `json:"last request cpu" doc:"The CPU its last request used, in percent"`
	LastRequestMem int64   `json:"last request memory" doc:"The memory its last request used, in bytes"`
	RequestURI     string  `json:"request uri" doc:"Its current or last request"`
	RequestMethod  string  `json:"request method" doc:"Its current or last request's method"`
	StartSince     int64   `json:"start since" doc:"How long the worker has run, in seconds"`
}

// PoolStatus is what PHP-FPM's status page says of a pool.
type PoolStatus struct {
	Pool               string        `json:"pool" doc:"The pool's name"`
	ProcessManager     string        `json:"process manager" doc:"How the pool starts workers"`
	StartTime          int64         `json:"start time" doc:"When the pool started, in seconds since 1970"`
	AcceptedConn       int64         `json:"accepted conn" doc:"How many requests the pool took since it started"`
	ListenQueue        int64         `json:"listen queue" doc:"How many requests wait for a worker now"`
	MaxListenQueue     int64         `json:"max listen queue" doc:"The most requests that waited at once since the pool started"`
	IdleProcesses      int64         `json:"idle processes" doc:"Workers waiting for a request"`
	ActiveProcesses    int64         `json:"active processes" doc:"Workers answering a request"`
	TotalProcesses     int64         `json:"total processes" doc:"Workers running"`
	MaxActiveProcesses int64         `json:"max active processes" doc:"The most workers busy at once since the pool started"`
	MaxChildrenReached int64         `json:"max children reached" doc:"How many times every worker was busy since the pool started"`
	Processes          []PoolProcess `json:"processes,omitempty" doc:"Each worker"`
}

// OPcacheMemory is how the OPcache uses its memory.
type OPcacheMemory struct {
	Used   int64 `json:"used_memory" doc:"Memory holding scripts, in bytes"`
	Free   int64 `json:"free_memory" doc:"Memory left, in bytes"`
	Wasted int64 `json:"wasted_memory" doc:"Memory of scripts that changed since, in bytes"`
}

// OPcacheStatistics are the OPcache's counts.
type OPcacheStatistics struct {
	Scripts      int64   `json:"num_cached_scripts" doc:"Scripts in the cache"`
	Keys         int64   `json:"num_cached_keys" doc:"Keys in the cache, scripts with their other names"`
	MaxKeys      int64   `json:"max_cached_keys" doc:"Keys the cache can hold"`
	Hits         int64   `json:"hits" doc:"Lookups the cache answered"`
	Misses       int64   `json:"misses" doc:"Lookups it didn't"`
	StartTime    int64   `json:"start_time" doc:"When the cache started, in seconds since 1970"`
	OOMRestarts  int64   `json:"oom_restarts" doc:"Restarts for want of memory"`
	HashRestarts int64   `json:"hash_restarts" doc:"Restarts for want of keys"`
	HitRate      float64 `json:"opcache_hit_rate" doc:"Lookups the cache answered, in percent"`
}

// OPcacheStatus is what the OPcache says of itself.
type OPcacheStatus struct {
	Enabled    bool              `json:"opcache_enabled" doc:"Whether the OPcache is on"`
	CacheFull  bool              `json:"cache_full" doc:"Whether it ran out of memory or keys"`
	Memory     OPcacheMemory     `json:"memory_usage" doc:"How it uses its memory"`
	Statistics OPcacheStatistics `json:"opcache_statistics" doc:"Its counts"`
	// The pool's settings of it.
	MemoryMB           float64 `json:"memoryMB,omitempty" doc:"The memory it was given, in MiB"`
	MaxFiles           int64   `json:"maxFiles,omitempty" doc:"The scripts it was set to hold"`
	ValidateTimestamps bool    `json:"validateTimestamps,omitempty" doc:"Whether it checks scripts for changes"`
}

// PHPReading is what reading a site's pool found.
type PHPReading struct {
	// Running says the site's PHP answered; a site that sleeps has no pool
	// until a visitor wakes it.
	Running bool `json:"running" doc:"Whether the site's PHP ran and answered"`
	// Pool is PHP-FPM's status page, which PHP before 8.0 doesn't serve on
	// a socket of its own.
	Pool    *PoolStatus    `json:"pool,omitempty" doc:"What PHP-FPM's status page said, from PHP 8.0 on"`
	OPcache *OPcacheStatus `json:"opcache,omitempty" doc:"What the OPcache said, when the pool answered for it"`
	// OPcacheError says why the OPcache couldn't be read.
	OPcacheError string `json:"opcacheError,omitempty" doc:"Why the OPcache couldn't be read"`
	// Access is what the pool's access log held since the last reading,
	// when the pool writes one, and AccessError why it couldn't be read.
	Access      *PHPAccess `json:"access,omitempty" doc:"What the pool's access log held since the last reading, when the pool writes one"`
	AccessError string     `json:"accessError,omitempty" doc:"Why the pool's access log couldn't be read"`
}

// PHPAccess is what a pool's access log held since the last reading.
type PHPAccess struct {
	// Next is where the next reading starts: past the last whole line, or
	// the start of the log once this reading emptied it.
	Next     int64 `json:"next" doc:"Where in the log the next reading starts, in bytes"`
	Requests int64 `json:"requests" doc:"The requests the log held, leaving out Racksail's own"`
	// SlowRequests counts those slower than the line asked for.
	SlowRequests int64 `json:"slowRequests" doc:"How many of them were slower than the slow request line"`
	// MemoryP95MB and CPUAvg are what those requests used.
	MemoryP95MB float64 `json:"memoryP95MB,omitempty" doc:"The 95th percentile of the most memory each request used, in MiB"`
	CPUAvg      float64 `json:"cpuAvg,omitempty" doc:"The processor time the requests took on average, in percent"`
	// Slow are the requests slower than the line, the slowest first.
	Slow []AccessRequest `json:"slow,omitempty" doc:"The requests slower than the slow request line, the slowest first"`
}

// AccessRequest is one request a pool's access log holds.
type AccessRequest struct {
	Finished   time.Time `json:"finished" doc:"When it finished"`
	DurationMS float64   `json:"durationMs" doc:"How long PHP took, in milliseconds"`
	MemoryMB   float64   `json:"memoryMB" doc:"The most memory it used, in MiB"`
	CPU        float64   `json:"cpu" doc:"The processor time it took, in percent"`
	Status     int       `json:"status" doc:"The status PHP answered with"`
	Method     string    `json:"method" doc:"Its method"`
	// Path leaves out the query, which can carry what isn't Racksail's to
	// keep.
	Path string `json:"path" doc:"The page asked for, without its query"`
}

// ReadPHP reads a PHP site's pool: PHP-FPM's status page and the OPcache's
// statistics, which the site's own PHP answers with through a fixed script
// the operation keeps in place.
var ReadPHP = agent.Register(agent.Def[PHPInput, PHPReading]{
	Name:    "performance.ReadPHP",
	Summary: "Read a PHP site's pool and OPcache",
	Description: "Asks a PHP site's PHP-FPM pool for its status page and its OPcache's statistics over the pool's own sockets, which " +
		"must belong to the site's account. A site whose PHP isn't running, as when it sleeps, is reported as not running and isn't " +
		"woken. The script the OPcache's statistics come from is kept in " + statusScriptDir + ".",
	Run: func(ctx context.Context, env *agent.Env, in PHPInput) (PHPReading, error) {
		var out PHPReading
		resp, err := env.System.Probe.FastCGI(ctx, system.FastCGIRequest{
			Socket: path.Join(in.runDir(), "status.sock"), Owner: in.Account,
			Params: map[string]string{
				"SCRIPT_NAME": statusPath, "SCRIPT_FILENAME": statusPath, "QUERY_STRING": "json&full",
				"REQUEST_URI": statusPath + "?json&full", "DOCUMENT_URI": statusPath,
			},
		})
		switch {
		case errors.Is(err, system.ErrNotFound):
			// Asleep, or PHP before 8.0, whose status page has no socket
			// of its own; its requests' socket tells which.
		case err != nil:
			return out, err
		default:
			pool, err := parsePoolStatus(resp)
			if err != nil {
				return out, err
			}
			out.Running, out.Pool = true, &pool
		}
		if env.Check {
			return out, nil
		}
		access, err := readAccessLog(ctx, env, in)
		out.Access = access
		if err != nil {
			out.AccessError = err.Error()
		}
		if err := ensureStatusScript(ctx, env); err != nil {
			return out, err
		}
		resp, err = env.System.Probe.FastCGI(ctx, system.FastCGIRequest{
			Socket: path.Join(in.runDir(), "php.sock"), Owner: in.Account,
			Params: map[string]string{
				"SCRIPT_NAME": "/" + statusScriptName, "SCRIPT_FILENAME": statusScriptPath, "DOCUMENT_ROOT": statusScriptDir,
				"REQUEST_URI": "/" + statusScriptName, "DOCUMENT_URI": "/" + statusScriptName,
			},
		})
		switch {
		case errors.Is(err, system.ErrNotFound):
			return out, nil
		case err != nil:
			out.OPcacheError = err.Error()
			return out, nil
		}
		out.Running = true
		op, err := parseOPcache(resp)
		if err != nil {
			out.OPcacheError = err.Error()
			return out, nil
		}
		out.OPcache = op
		return out, nil
	},
})

// readAccessLog reads what a pool's access log gained since the last
// reading stopped. A log shorter than that was emptied since, and is read
// from its start; one that isn't there yet, before web hosting gives the
// pool one, is nil. Once the log holds more than accessKeepMax it is
// emptied, which loses only what PHP-FPM writes between the reading and
// that.
func readAccessLog(ctx context.Context, env *agent.Env, in PHPInput) (*PHPAccess, error) {
	dir := siteDirOf(in.Account, in.Site)
	files := env.System.Files.Beneath(dir)
	name := path.Join(dir, "logs", accessLogName)
	info, err := files.Stat(ctx, name)
	if errors.Is(err, system.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode.IsRegular() {
		return nil, fmt.Errorf("%s isn't a file: %w", accessLogName, system.ErrInvalid)
	}
	from := in.AccessFrom
	if from > info.Size {
		from = 0
	}
	out := &PHPAccess{Next: from}
	if info.Size > from {
		lines, next, err := readLines(ctx, files, name, from)
		if err != nil {
			return nil, err
		}
		out.Next = next
		summarizeAccess(out, lines, in.slowMS())
	}
	if out.Next > accessKeepMax {
		if err := emptyAccessLog(ctx, env, in.Account, name); err != nil {
			return out, err
		}
		out.Next = 0
	}
	return out, nil
}

// readLines reads the whole lines a log holds from an offset at the start
// of one, at most its newest accessReadMax, and returns where the next
// reading starts: past the last whole line, as PHP-FPM may be writing the
// next.
func readLines(ctx context.Context, files system.Files, name string, from int64) ([]byte, int64, error) {
	r, err := files.OpenRandom(ctx, name)
	if err != nil {
		return nil, from, err
	}
	defer r.Close()
	start := max(from, r.Size()-accessReadMax)
	buf := make([]byte, max(r.Size()-start, 0))
	n, err := r.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, from, err
	}
	buf = buf[:n]
	if start > from {
		// What the reading skipped ends in the middle of a line.
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return nil, from, nil
		}
		buf, start = buf[i+1:], start+int64(i+1)
	}
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		return nil, start, nil
	}
	return buf[:end+1], start + int64(end+1), nil
}

// summarizeAccess adds the requests of a log's lines to what a reading
// found, leaving out Racksail's own: the status page and the OPcache's
// script.
func summarizeAccess(out *PHPAccess, lines []byte, slowMS int) {
	var memory []float64
	var cpu float64
	for line := range strings.SplitSeq(string(lines), "\n") {
		r, ok := parseAccessLine(line)
		if !ok || r.Path == statusPath || r.Path == "/"+statusScriptName {
			continue
		}
		out.Requests++
		memory = append(memory, r.MemoryMB)
		cpu += r.CPU
		if r.DurationMS > float64(slowMS) {
			out.SlowRequests++
			out.Slow = append(out.Slow, r)
		}
	}
	if out.Requests == 0 {
		return
	}
	out.MemoryP95MB = round(percentile(memory, 95))
	out.CPUAvg = round(cpu / float64(out.Requests))
	slices.SortStableFunc(out.Slow, func(a, b AccessRequest) int {
		switch {
		case a.DurationMS > b.DurationMS:
			return -1
		case a.DurationMS < b.DurationMS:
			return 1
		}
		return 0
	})
	if len(out.Slow) > maxAccessSlow {
		out.Slow = out.Slow[:maxAccessSlow]
	}
}

// parseAccessLine reads one line of a pool's access log, as accessFormat
// writes it, leaving the query out of the page asked for.
func parseAccessLine(line string) (AccessRequest, bool) {
	f := strings.SplitN(line, " ", 7)
	if len(f) != 7 {
		return AccessRequest{}, false
	}
	at, err := time.Parse(accessTimeLayout, f[0])
	if err != nil {
		return AccessRequest{}, false
	}
	ms, okMS := accessNumber(f[1])
	kb, okKB := accessNumber(f[2])
	cpu, okCPU := accessNumber(f[3])
	if !okMS || !okKB || !okCPU {
		return AccessRequest{}, false
	}
	status, _ := strconv.Atoi(f[4])
	page, _, _ := strings.Cut(f[6], "?")
	return AccessRequest{
		Finished: at.UTC(), DurationMS: round(ms), MemoryMB: round(kb / 1024), CPU: round(cpu), Status: status, Method: f[5], Path: page,
	}, true
}

// accessNumber reads a number PHP-FPM wrote, whatever decimal separator
// the locale a request left behind gave it.
func accessNumber(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.Replace(s, ",", ".", 1), 64)
	return v, err == nil && v >= 0 && !math.IsInf(v, 0)
}

// emptyAccessLog empties a pool's access log where it is, as the site's own
// user: PHP-FPM goes on appending to the file it opened, which a new file
// in its place wouldn't be.
func emptyAccessLog(ctx context.Context, env *agent.Env, account, name string) error {
	_, err := env.System.Exec.Run(ctx, system.Command{
		Path: progTruncate, Args: []string{"--no-create", "--size=0", "--", name}, User: account, Timeout: time.Minute,
	})
	return err
}

// ensureStatusScript writes the OPcache's script when it isn't there as it
// should be.
func ensureStatusScript(ctx context.Context, env *agent.Env) error {
	files := env.System.Files.Beneath("/opt")
	if have, err := files.ReadFile(ctx, statusScriptPath, int64(len(statusScript))+1); err == nil && bytes.Equal(have, statusScript) {
		return nil
	}
	for _, dir := range []string{path.Dir(system.ModulesDir), system.ModulesDir, statusScriptDir} {
		if _, err := files.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return files.WriteFile(ctx, statusScriptPath, statusScript, 0o644, system.Owner{})
}

// parsePoolStatus reads PHP-FPM's status page in its JSON form.
func parsePoolStatus(resp system.FastCGIResponse) (PoolStatus, error) {
	var p PoolStatus
	if resp.Status != 200 {
		return p, fmt.Errorf("PHP-FPM's status page answered %d", resp.Status)
	}
	if err := json.Unmarshal(resp.Body, &p); err != nil {
		return p, fmt.Errorf("PHP-FPM's status page isn't what it should be: %w", err)
	}
	if p.AcceptedConn < 0 || p.MaxChildrenReached < 0 || p.ActiveProcesses < 0 || len(p.Processes) > 4096 {
		return PoolStatus{}, errors.New("PHP-FPM's status page holds numbers it can't have")
	}
	return p, nil
}

// parseOPcache reads what the status script printed.
func parseOPcache(resp system.FastCGIResponse) (*OPcacheStatus, error) {
	if resp.Status != 200 {
		return nil, fmt.Errorf("the OPcache's script answered %d", resp.Status)
	}
	var out struct {
		Status     *OPcacheStatus `json:"status"`
		Directives *struct {
			MemoryConsumption   json.Number `json:"memory_consumption"`
			MaxAcceleratedFiles json.Number `json:"max_accelerated_files"`
			ValidateTimestamps  any         `json:"validate_timestamps"`
		} `json:"directives"`
	}
	dec := json.NewDecoder(bytes.NewReader(resp.Body))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("the OPcache's statistics aren't what they should be: %w", err)
	}
	if out.Status == nil {
		// The OPcache is off, or its statistics are restricted.
		return &OPcacheStatus{}, nil
	}
	op := out.Status
	if d := out.Directives; d != nil {
		if n, err := d.MemoryConsumption.Float64(); err == nil {
			op.MemoryMB = n / (1 << 20)
		}
		if n, err := d.MaxAcceleratedFiles.Int64(); err == nil {
			op.MaxFiles = n
		}
		switch v := d.ValidateTimestamps.(type) {
		case bool:
			op.ValidateTimestamps = v
		case json.Number:
			op.ValidateTimestamps = v.String() != "0"
		}
	}
	return op, nil
}
