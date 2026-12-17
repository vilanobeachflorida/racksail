package performance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// What the module's sources do on a simulated server, which runs no PHP,
// databases or load generator of its own: a site's pool answers its status
// page and the OPcache's script as PHP-FPM would for a site its settings
// describe, and writes the requests it answered to its access log, the
// engines' administration clients answer with statistics of a server whose
// unit runs, oha answers as a site would under load, and the image tools
// make images smaller. What they answer follows from what the machine runs
// and how long it has run, so measuring works end to end in development
// and in tests.

func init() {
	sim.RegisterFastCGI(sitesRunDir+"/*/status.sock", simPoolStatus)
	sim.RegisterFastCGI(sitesRunDir+"/*/php.sock", simOPcacheScript)
	sim.RegisterProgram(progMariaDBAdmin, simMySQLAdmin)
	for up := range vendorUpstreamNames() {
		for _, v := range []string{"8.0", "8.4"} {
			sim.RegisterProgram(modules.RuntimeDir(up, v)+"/bin/mysqladmin", simMySQLAdmin)
		}
	}
	sim.RegisterProgram(progPsql, simPsql)
	sim.RegisterProgram(progValkeyCLI, simValkeyCLI)
	sim.RegisterProgram(progMemcachedCLI, simMemcachedTool)
	sim.RegisterProgram(ohaPath(ohaRelease.Version), simOha)
	sim.RegisterTransient(imageUnitPrefix, simImageTool)
	sim.RegisterTransient(loadUnitPrefix, simLoadUnit)
	sim.RegisterProgram(progTruncate, simTruncate)
}

// vendorUpstreamNames are the runtime directories MySQL's and Percona's
// versions run from.
func vendorUpstreamNames() map[string]bool {
	out := map[string]bool{}
	for _, up := range vendorUpstream {
		out[up] = true
	}
	return out
}

// simSeed is a number of a name, the same every time, so a simulated
// site's or server's load is its own.
func simSeed(name string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(name))
	return h.Sum32()
}

// simActive returns when a unit of the simulated machine became active,
// and false when it doesn't run.
func simActive(ctx context.Context, m *sim.Machine, unit string) (time.Time, bool) {
	st, err := m.Backend().Units.Status(ctx, unit)
	if err != nil || !st.Active() {
		return time.Time{}, false
	}
	since := st.ActiveSince
	if since.IsZero() {
		since = time.Now().Add(-time.Hour)
	}
	return since, true
}

// simFile reads a file of the simulated machine, empty when it isn't there.
func simFile(ctx context.Context, m *sim.Machine, p string) string {
	data, err := m.Backend().Files.ReadFile(ctx, p, 1<<20)
	if err != nil {
		return ""
	}
	return string(data)
}

var (
	fpmConfigPattern = lazyregexp.New(`--fpm-config[= ](\S+)`)
	iniLinePattern   = lazyregexp.New(`(?m)^\s*([A-Za-z0-9_.\[\]]+)\s*=\s*"?([^"\n]*)"?\s*$`)
)

// simIni reads the settings of a configuration file of key = value lines.
func simIni(content string) map[string]string {
	out := map[string]string{}
	for _, m := range iniLinePattern.FindAllStringSubmatch(content, -1) {
		out[m[1]] = strings.TrimSpace(m[2])
	}
	return out
}

// simPool is a simulated site's pool: its unit and settings.
type simPool struct {
	stem    string
	started time.Time
	workers int
	ini     map[string]string
	// accessLog is where the pool writes the requests it answered, when
	// its settings say.
	accessLog string
}

// simPoolOf finds the pool behind a socket of a site's runtime directory,
// from the unit web hosting wrote for it, or false when it doesn't run.
func simPoolOf(ctx context.Context, m *sim.Machine, socket string) (simPool, bool) {
	stem := path.Base(path.Dir(socket))
	unit := "racksail-site-" + stem + ".service"
	started, ok := simActive(ctx, m, unit)
	if !ok {
		return simPool{}, false
	}
	p := simPool{stem: stem, started: started, workers: 5}
	if match := fpmConfigPattern.FindStringSubmatch(simFile(ctx, m, path.Join(system.UnitDir, unit))); match != nil {
		conf := simIni(simFile(ctx, m, match[1]))
		if n, err := strconv.Atoi(conf["pm.max_children"]); err == nil && n > 0 {
			p.workers = n
		}
		if log := conf["access.log"]; path.IsAbs(log) {
			p.accessLog = log
		}
		p.ini = simIni(simFile(ctx, m, path.Join(path.Dir(match[1]), "php.ini")))
	}
	return p, true
}

// rps is how many requests a second the simulated site answers.
func (p simPool) rps() float64 { return float64(simSeed(p.stem)%40+5) / 10 }

func (p simPool) uptime() float64 { return max(time.Since(p.started).Seconds(), 1) }

// simPoolStatus answers a pool's status page as PHP-FPM does in its JSON
// form.
func simPoolStatus(ctx context.Context, m *sim.Machine, req system.FastCGIRequest) (system.FastCGIResponse, error) {
	p, ok := simPoolOf(ctx, m, req.Socket)
	if !ok {
		return system.FastCGIResponse{}, fmt.Errorf("nothing listens on %s: %w", req.Socket, system.ErrNotFound)
	}
	if req.Params["SCRIPT_NAME"] != statusPath {
		return system.FastCGIResponse{Status: 404, Body: []byte("File not found.\n")}, nil
	}
	simAccess(ctx, m, p)
	seed := simSeed(p.stem)
	accepted := int64(p.uptime() * p.rps())
	active := min(int64(seed%3)+1, int64(p.workers))
	status := PoolStatus{
		Pool: "www", ProcessManager: "ondemand", StartTime: p.started.Unix(), AcceptedConn: accepted,
		ActiveProcesses: active, IdleProcesses: min(2, int64(p.workers)-active), TotalProcesses: min(active+2, int64(p.workers)),
		MaxActiveProcesses: min(active+int64(seed%4), int64(p.workers)),
	}
	for i := range status.TotalProcesses {
		state := "Idle"
		if i < active {
			state = "Running"
		}
		status.Processes = append(status.Processes, PoolProcess{
			PID: 2000 + int64(seed%1000)*8 + i, State: state, Requests: accepted / max(status.TotalProcesses, 1), DurationUS: int64(40_000 + (seed>>uint(i))%160_000),
			LastRequestCPU: float64(5 + (seed>>uint(i+3))%30), LastRequestMem: int64(24+(seed>>uint(i+5))%40) << 20,
			RequestURI: "/index.php", RequestMethod: "GET", StartSince: int64(p.uptime()),
		})
	}
	body, err := json.Marshal(status)
	if err != nil {
		return system.FastCGIResponse{}, err
	}
	return system.FastCGIResponse{Status: 200, Headers: map[string]string{"Content-Type": "application/json"}, Body: body}, nil
}

// simAccessMax is the most requests a simulated pool writes to its access
// log at a time, and simAccessPages the pages its requests ask for.
const simAccessMax = 120

var simAccessPages = []string{"/", "/shop", "/blog/hello-world", "/search?q=chairs", "/cart", "/wp-admin/admin-ajax.php"}

// simAccess writes to a simulated pool's access log, as PHP-FPM does with
// accessFormat, the requests it answered since the log was last written: a
// minute's worth for a new log. A request in forty is slow.
func simAccess(ctx context.Context, m *sim.Machine, p simPool) {
	if p.accessLog == "" {
		return
	}
	files := m.Backend().Files
	now := time.Now()
	account, _, _ := strings.Cut(p.stem, "-")
	owner := system.Owner{User: account, Group: account}
	since := now.Add(-time.Minute)
	var log []byte
	if info, err := files.Stat(ctx, p.accessLog); err == nil {
		since, owner = info.ModTime, system.Owner{User: info.Owner, Group: info.Group}
		if log, err = files.ReadFile(ctx, p.accessLog, 8<<20); err != nil {
			return
		}
	}
	n := min(int(now.Sub(since).Seconds()*p.rps()), simAccessMax)
	if n <= 0 {
		return
	}
	step := now.Sub(since) / time.Duration(n)
	for i := range n {
		at := since.Add(step * time.Duration(i+1))
		seed := simSeed(p.stem + at.Format(time.RFC3339Nano))
		ms := float64(40+seed%180) + float64(seed%1000)/1000
		if seed%40 == 0 {
			ms += 1200 + float64(seed%2000)
		}
		page := simAccessPages[seed%uint32(len(simAccessPages))]
		log = fmt.Appendf(log, "%s %.3f %d %.2f 200 GET %s\n", at.Format(accessTimeLayout), ms, 24<<10+seed%(40<<10), float64(5+seed%30), page)
	}
	_ = files.WriteFile(ctx, p.accessLog, log, 0o640, owner)
}

// simTruncate empties a file where it is, as truncate --size=0 does for a
// user who may write to it, the file's owner.
func simTruncate(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) == 0 {
		return system.Output{ExitCode: 1, Stderr: []byte("truncate: missing file operand\n")}, nil
	}
	name := cmd.Args[len(cmd.Args)-1]
	files := m.Backend().Files
	info, err := files.Stat(ctx, name)
	switch {
	case err != nil:
		return system.Output{ExitCode: 1, Stderr: []byte("truncate: cannot open '" + name + "' for writing: No such file or directory\n")}, nil
	case cmd.User != "" && info.Owner != cmd.User:
		return system.Output{ExitCode: 1, Stderr: []byte("truncate: cannot open '" + name + "' for writing: Permission denied\n")}, nil
	}
	if err := files.WriteFile(ctx, name, nil, info.Perm(), system.Owner{User: info.Owner, Group: info.Group}); err != nil {
		return system.Output{}, err
	}
	return system.Output{}, nil
}

// simOPcacheScript runs the OPcache's script in a site's pool.
func simOPcacheScript(ctx context.Context, m *sim.Machine, req system.FastCGIRequest) (system.FastCGIResponse, error) {
	p, ok := simPoolOf(ctx, m, req.Socket)
	if !ok {
		return system.FastCGIResponse{}, fmt.Errorf("nothing listens on %s: %w", req.Socket, system.ErrNotFound)
	}
	if req.Params["SCRIPT_FILENAME"] != statusScriptPath {
		return system.FastCGIResponse{Status: 404, Body: []byte("File not found.\n")}, nil
	}
	if _, err := m.Backend().Files.Stat(ctx, statusScriptPath); err != nil {
		return system.FastCGIResponse{Status: 404, Body: []byte("No input file specified.\n")}, nil
	}
	enabled := p.ini["opcache.enable"] != "0"
	memoryMB, _ := strconv.Atoi(p.ini["opcache.memory_consumption"])
	memoryMB = orDefault(memoryMB, 128)
	maxFiles, _ := strconv.Atoi(p.ini["opcache.max_accelerated_files"])
	maxFiles = nextKeyStep(orDefault(maxFiles, 20000))
	out := map[string]any{"status": nil, "directives": map[string]any{
		"memory_consumption": memoryMB << 20, "max_accelerated_files": maxFiles,
		"validate_timestamps": p.ini["opcache.validate_timestamps"] != "0",
	}}
	if enabled {
		seed := simSeed(p.stem)
		scripts := int64(800 + seed%4000)
		used := min(int64(memoryMB)<<20, scripts*12<<10+8<<20)
		requests := int64(p.uptime() * p.rps())
		out["status"] = OPcacheStatus{
			Enabled: true, CacheFull: used >= int64(memoryMB)<<20,
			Memory: OPcacheMemory{Used: used, Free: int64(memoryMB)<<20 - used, Wasted: used / 50},
			Statistics: OPcacheStatistics{
				Scripts: scripts, Keys: scripts + scripts/4, MaxKeys: int64(maxFiles), Hits: requests * 60, Misses: scripts,
				StartTime: p.started.Unix(), HitRate: round(float64(requests*60) / float64(requests*60+scripts) * 100),
			},
		}
	}
	body, err := json.Marshal(out)
	if err != nil {
		return system.FastCGIResponse{}, err
	}
	return system.FastCGIResponse{Status: 200, Headers: map[string]string{"Content-Type": "application/json"}, Body: body}, nil
}

// simServerOf finds a database server by the socket a client names, and
// when its unit started, or false when it doesn't run.
func simServerOf(ctx context.Context, m *sim.Machine, socket string) (string, time.Time, bool) {
	rest, ok := strings.CutPrefix(socket, dbRunDir+"/")
	if !ok {
		return "", time.Time{}, false
	}
	name, _, _ := strings.Cut(rest, "/")
	started, running := simActive(ctx, m, "racksail-db-"+name+".service")
	return name, started, running
}

// simNotRunning is what a client says when its server doesn't answer.
func simNotRunning(client, socket string) (system.Output, error) {
	return system.Output{ExitCode: 1, Stderr: []byte(client + ": Can't connect to local server through socket '" + socket + "' (2)\n")}, nil
}

// argValue returns the value of a --name=value argument.
func argValue(args []string, name string) string {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
	}
	return ""
}

// simLoad is a simulated server's work since it started.
func simLoad(name string, started time.Time) (uptime, queries float64) {
	uptime = max(time.Since(started).Seconds(), 1)
	qps := float64(simSeed(name)%50 + 5)
	return uptime, math.Round(uptime * qps)
}

// simMySQLAdmin answers mariadb-admin's and mysqladmin's extended-status
// and variables.
func simMySQLAdmin(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	socket := argValue(cmd.Args, "--socket")
	name, started, ok := simServerOf(ctx, m, socket)
	if !ok {
		return simNotRunning(path.Base(cmd.Path), socket)
	}
	conf := simIni(simFile(ctx, m, "/etc/racksail/databases/"+name+"/my.cnf"))
	if cmd.Path == progMariaDBAdmin && path.Base(conf["basedir"]) == "10.11" && !slices.Contains(cmd.Args, "--skip-ssl") {
		// MariaDB's client insists on TLS, and before version 11.4 its
		// servers have no certificate they weren't given.
		return system.Output{ExitCode: 1, Stderr: []byte("mariadb-admin: connect to server at 'localhost' failed\n" +
			"error: 'TLS/SSL error: SSL is required, but the server does not support it'\n")}, nil
	}
	bufferMB := 128
	if v, ok := parseMB(conf["innodb_buffer_pool_size"]); ok && v > 0 {
		bufferMB = v
	}
	maxConns := 150
	if v, err := strconv.Atoi(conf["max_connections"]); err == nil && v > 0 {
		maxConns = v
	}
	uptime, queries := simLoad(name, started)
	seed := simSeed(name)
	requests := queries * 20
	tmp := math.Round(queries / 100)
	values := [][2]string{
		{"Uptime", strconv.FormatFloat(uptime, 'f', 0, 64)},
		{"Questions", strconv.FormatFloat(queries, 'f', 0, 64)},
		{"Innodb_buffer_pool_read_requests", strconv.FormatFloat(requests, 'f', 0, 64)},
		{"Innodb_buffer_pool_reads", strconv.FormatFloat(math.Round(requests/500), 'f', 0, 64)},
		{"Created_tmp_tables", strconv.FormatFloat(tmp, 'f', 0, 64)},
		{"Created_tmp_disk_tables", strconv.FormatFloat(math.Round(tmp/20), 'f', 0, 64)},
		{"Slow_queries", "0"},
		{"Connection_errors_max_connections", "0"},
		{"Threads_connected", strconv.Itoa(int(seed%5) + 1)},
		{"Max_used_connections", strconv.Itoa(min(int(seed%20)+5, maxConns))},
		{"max_connections", strconv.Itoa(maxConns)},
		{"innodb_buffer_pool_size", strconv.Itoa(bufferMB << 20)},
	}
	var b bytes.Buffer
	b.WriteString("+-----------------------------------+------------+\n| Variable_name | Value |\n+-----------------------------------+------------+\n")
	for _, v := range values {
		fmt.Fprintf(&b, "| %s | %s |\n", v[0], v[1])
	}
	b.WriteString("+-----------------------------------+------------+\n")
	return system.Output{Stdout: b.Bytes()}, nil
}

// simPsql answers the statistics PostgreSQL is asked for.
func simPsql(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	socket := argValue(cmd.Args, "--host")
	name, started, ok := simServerOf(ctx, m, socket+"/.s.PGSQL")
	if !ok {
		return system.Output{ExitCode: 2, Stderr: []byte("psql: error: connection to server on socket \"" + socket + "/.s.PGSQL\" failed: No such file or directory\n")}, nil
	}
	if !bytes.Equal(cmd.Stdin, []byte(postgresStatistics)) {
		return system.Output{ExitCode: 3, Stderr: []byte("ERROR:  the simulated server answers only Racksail's statistics\n")}, nil
	}
	conf := simIni(simFile(ctx, m, "/etc/racksail/databases/"+name+"/postgresql.conf"))
	bufferMB := 64
	if v, ok := parseMB(strings.TrimSuffix(conf["shared_buffers"], "B")); ok && v > 0 {
		bufferMB = v
	}
	maxConns := orDefault(atoi(conf["max_connections"]), 100)
	uptime, queries := simLoad(name, started)
	requests := queries * 30
	lines := []string{
		"buffer_requests\t" + strconv.FormatFloat(requests, 'f', 0, 64),
		"buffer_reads\t" + strconv.FormatFloat(math.Round(requests/400), 'f', 0, 64),
		"queries\t" + strconv.FormatFloat(queries, 'f', 0, 64),
		"tmp_disk_tables\t0",
		"connections\t" + strconv.Itoa(int(simSeed(name)%4)+1),
		"connections_limit\t" + strconv.Itoa(maxConns),
		"buffer_mb\t" + strconv.Itoa(bufferMB),
		"started\t" + strconv.FormatInt(time.Now().Add(-time.Duration(uptime)*time.Second).Unix(), 10),
	}
	return system.Output{Stdout: []byte(strings.Join(lines, "\n") + "\n")}, nil
}

// simValkeyCLI answers valkey-cli's INFO.
func simValkeyCLI(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	socket := ""
	for i, a := range cmd.Args {
		if a == "-s" && i+1 < len(cmd.Args) {
			socket = cmd.Args[i+1]
		}
	}
	name, started, ok := simServerOf(ctx, m, socket)
	if !ok {
		return system.Output{ExitCode: 1, Stderr: []byte("Could not connect to Valkey at " + socket + ": No such file or directory\n")}, nil
	}
	conf := simFile(ctx, m, "/etc/racksail/databases/"+name+"/valkey.conf")
	limitMB := 64
	if match := regexp.MustCompile(`(?m)^maxmemory (\d+)mb`).FindStringSubmatch(conf); match != nil {
		limitMB = atoi(match[1])
	}
	uptime, commands := simLoad(name, started)
	hits := math.Round(commands * 0.9)
	keys := int(simSeed(name)%5000) + 200
	used := min(int64(limitMB)<<20, int64(keys)*2<<10+1<<20)
	info := fmt.Sprintf("# Server\r\nuptime_in_seconds:%d\r\n# Clients\r\nconnected_clients:%d\r\n# Memory\r\nused_memory:%d\r\nmaxmemory:%d\r\n"+
		"# Stats\r\ntotal_commands_processed:%d\r\nkeyspace_hits:%d\r\nkeyspace_misses:%d\r\nevicted_keys:0\r\n# Keyspace\r\ndb0:keys=%d,expires=0,avg_ttl=0\r\n",
		int64(uptime), simSeed(name)%6+1, used, int64(limitMB)<<20, int64(commands), int64(hits), int64(commands-hits), keys)
	return system.Output{Stdout: []byte(info)}, nil
}

// simMemcachedTool answers memcached-tool's stats.
func simMemcachedTool(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) == 0 {
		return system.Output{ExitCode: 1, Stderr: []byte("memcached-tool: no server given\n")}, nil
	}
	socket := cmd.Args[0]
	name, started, ok := simServerOf(ctx, m, socket)
	if !ok {
		return system.Output{ExitCode: 1, Stderr: []byte("Couldn't connect to " + socket + "\n")}, nil
	}
	uptime, gets := simLoad(name, started)
	hits := math.Round(gets * 0.85)
	items := int(simSeed(name)%3000) + 100
	stats := [][2]string{
		{"uptime", strconv.FormatFloat(uptime, 'f', 0, 64)}, {"curr_connections", "2"}, {"cmd_get", strconv.FormatFloat(gets, 'f', 0, 64)},
		{"get_hits", strconv.FormatFloat(hits, 'f', 0, 64)}, {"get_misses", strconv.FormatFloat(gets-hits, 'f', 0, 64)},
		{"evictions", "0"}, {"bytes", strconv.Itoa(items * 1500)}, {"limit_maxbytes", strconv.Itoa(64 << 20)}, {"curr_items", strconv.Itoa(items)},
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "#%s   Field       Value\n", socket)
	for _, s := range stats {
		fmt.Fprintf(&b, "%24s %12s\n", s[0], s[1])
	}
	return system.Output{Stdout: b.Bytes()}, nil
}

// simCapacity is how many requests a second a simulated site answers at
// most, and its response time when idle.
const (
	simCapacity  = 240.0
	simIdleMS    = 35.0
	simSaturated = 120
)

// simOha answers as oha would for one step of a capacity test: a site that
// keeps up until its workers are all busy, and slows down and fails after.
func simOha(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	conc, seconds := 1, 5.0
	for i, a := range cmd.Args {
		if i+1 >= len(cmd.Args) {
			break
		}
		switch a {
		case "-c":
			conc = max(atoi(cmd.Args[i+1]), 1)
		case "-z":
			if d, err := time.ParseDuration(cmd.Args[i+1]); err == nil {
				seconds = d.Seconds()
			}
		}
	}
	latency := simIdleMS / 1000 * (1 + math.Pow(float64(conc)/float64(simSaturated/2), 2))
	rps := min(float64(conc)/latency, simCapacity)
	total := math.Round(rps * seconds)
	failed := 0.0
	if conc > simSaturated {
		failed = math.Round(total * min(float64(conc-simSaturated)/float64(conc), 0.5))
	}
	out := map[string]any{
		"summary": map[string]any{"successRate": (total - failed) / max(total, 1), "total": seconds, "requestsPerSec": rps},
		"latencyPercentiles": map[string]float64{
			"p50": latency, "p95": latency * 1.8, "p99": latency * 2.6,
		},
		"statusCodeDistribution": map[string]int{"200": int(total - failed)},
		"errorDistribution":      map[string]int{},
	}
	if failed > 0 {
		out["statusCodeDistribution"].(map[string]int)["502"] = int(failed)
	}
	body, err := json.Marshal(out)
	if err != nil {
		return system.Output{}, err
	}
	return system.Output{Stdout: body}, nil
}

// simLoadUnit runs a step of a capacity test in its unit: oha answers as
// it does when run on its own, and what it prints comes back through
// systemd-run, as --pipe has it.
func simLoadUnit(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
	if len(u.Command) == 0 {
		return system.Output{ExitCode: 1, Stderr: []byte("no command\n")}, nil
	}
	return m.Backend().Exec.Run(ctx, system.Command{Path: u.Command[0], Args: u.Command[1:], User: u.UID, MaxOutput: 8 << 20})
}

// simImageTool runs an image unit: jpegoptim and optipng make each image a
// sixth smaller, as they do for images that were never optimized, and
// cwebp writes a WebP copy a third smaller than the image.
func simImageTool(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
	if len(u.Command) == 0 {
		return system.Output{ExitCode: 1, Stderr: []byte("no command\n")}, nil
	}
	files := m.Backend().Files
	owner := system.Owner{User: u.UID, Group: u.GID}
	shrink := func(p string, keep float64, to string) error {
		data, err := files.ReadFile(ctx, p, maxImageBytes)
		if err != nil {
			return err
		}
		st, err := files.Stat(ctx, p)
		if err != nil {
			return err
		}
		n := max(int(float64(len(data))*keep), 1)
		if err := files.WriteFile(ctx, to, data[:n], st.Mode.Perm(), owner); err != nil {
			return err
		}
		if to == p {
			// The tools are told to keep each image's time.
			return m.SetModTime(p, st.ModTime)
		}
		return nil
	}
	switch path.Base(u.Command[0]) {
	case "jpegoptim", "optipng":
		args := u.Command[1:]
		i := 0
		for ; i < len(args) && args[i] != "--"; i++ {
		}
		var failed error
		for _, p := range args[min(i+1, len(args)):] {
			if err := shrink(p, 5.0/6, p); err != nil {
				failed = errors.Join(failed, err)
			}
		}
		if failed != nil {
			return system.Output{ExitCode: 1, Stderr: []byte(failed.Error() + "\n")}, nil
		}
		return system.Output{}, nil
	case "cwebp":
		var in, out string
		for i, a := range u.Command {
			if a == "-o" && i+1 < len(u.Command) {
				out, in = u.Command[i+1], u.Command[i-1]
			}
		}
		if in == "" || out == "" {
			return system.Output{ExitCode: 1, Stderr: []byte("cwebp: no input or output\n")}, nil
		}
		if err := shrink(in, 2.0/3, out); err != nil {
			return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
		}
		return system.Output{}, nil
	}
	return system.Output{ExitCode: 127, Stderr: []byte(u.Command[0] + ": not found\n")}, nil
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}
