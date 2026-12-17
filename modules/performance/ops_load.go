package performance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// oha is the load generator capacity tests run, a single static binary
// for each architecture from its releases on GitHub, pinned by checksum
// and size. A new release waits a few weeks before it is pinned here.
const (
	ohaUpstream = "oha"
	ohaVersion  = "1.16.0"
)

type pinnedFile struct {
	URL    string
	SHA256 string
	Size   int64
}

var ohaFiles = map[string]map[string]pinnedFile{
	"1.16.0": {
		"amd64": {URL: "https://github.com/hatoo/oha/releases/download/v1.16.0/oha-linux-amd64", SHA256: "620bb9e16fb53eabc9a3fc45f88bdb41fefa3fee5c05e75892011ce320391716", Size: 13429032},
		"arm64": {URL: "https://github.com/hatoo/oha/releases/download/v1.16.0/oha-linux-arm64", SHA256: "99a790eb8c3e0feaca974bd6b32f0f8d4426a0c5b289f39e833e5b2c7529cd39", Size: 11516216},
	},
}

// Downloads are oha's builds.
func Downloads() []modules.Download {
	var out []modules.Download
	for _, archs := range ohaFiles {
		for _, f := range archs {
			out = append(out, modules.Download{URL: f.URL, SHA256: f.SHA256, Size: f.Size})
		}
	}
	return out
}

// ohaPath is where a version's binary is installed.
func ohaPath(version string) string {
	return path.Join(modules.RuntimeDir(ohaUpstream, version), "oha")
}

// LoadTesterInput names the version of the load generator to install.
type LoadTesterInput struct {
	Version string `json:"version" doc:"The release of oha to install, one Racksail pins"`
}

// Validate implements agent.Input.
func (in LoadTesterInput) Validate() error {
	if _, ok := ohaFiles[in.Version]; !ok {
		return fmt.Errorf("oha %q isn't a release Racksail pins: %w", in.Version, system.ErrInvalid)
	}
	return nil
}

func loadTesterEffects(in LoadTesterInput) []system.Effect {
	f := ohaFiles[in.Version]["amd64"]
	return []system.Effect{
		{Type: system.EffectDownload, Action: "download", Target: modules.RuntimeDir(ohaUpstream, in.Version), Source: f.URL, DownloadBytes: f.Size},
		{Type: system.EffectFile, Action: "write", Target: ohaPath(in.Version), DiskBytes: f.Size},
	}
}

// InstallLoadTester installs oha, checked against the checksum and size
// Racksail pins for the machine's architecture, into a versioned directory
// of its own.
var InstallLoadTester = agent.Register(agent.Def[LoadTesterInput, agent.Result]{
	Name:    "performance.InstallLoadTester",
	Summary: "Install the load generator capacity tests run",
	Description: "Downloads the release of oha Racksail pins for the machine's architecture, checks it against its pinned SHA-256 " +
		"and size, and installs it as a program in a versioned directory under /opt/racksail/runtimes/oha. An installed release is left " +
		"as it is; a release's directory without its program is installed again.",
	Effects: loadTesterEffects,
	Run: func(ctx context.Context, env *agent.Env, in LoadTesterInput) (agent.Result, error) {
		files := env.System.Files.Beneath(system.RuntimesDir)
		bin := ohaPath(in.Version)
		dest := modules.RuntimeDir(ohaUpstream, in.Version)
		_, err := files.Stat(ctx, dest)
		installed := err == nil
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		// An installed release whose program can run is left as it is, and
		// one downloaded without its mode gets it. A release's directory
		// without the program, as one emptied by hand, is replaced, since
		// installing leaves a versioned directory that is there alone.
		st, err := files.Stat(ctx, bin)
		program := err == nil && st.Mode.IsRegular()
		switch {
		case err == nil && st.IsSymlink():
			return agent.Result{}, fmt.Errorf("%s is a link: %w", bin, system.ErrInvalid)
		case program && st.Mode&0o111 != 0:
			return agent.Unchanged(), nil
		case err != nil && !errors.Is(err, system.ErrNotFound):
			return agent.Result{}, err
		}
		facts, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return agent.Result{}, err
		}
		f, ok := ohaFiles[in.Version][facts.Arch]
		if !ok {
			return agent.Result{}, fmt.Errorf("oha %s has no build for %s: %w", in.Version, facts.Arch, system.ErrInvalid)
		}
		effects := loadTesterEffects(in)
		effects[0].Source, effects[0].DownloadBytes = f.URL, f.Size
		if program {
			effects = []system.Effect{{Type: system.EffectFile, Action: "chmod", Target: bin}}
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if !program {
			if installed {
				if err := files.RemoveAll(ctx, dest); err != nil {
					return agent.Result{}, err
				}
			}
			if err := env.System.Packages.InstallArchive(ctx, system.Archive{
				URL: f.URL, SHA256: f.SHA256, Size: f.Size, Format: system.FormatFile, File: "oha", Dest: dest,
			}); err != nil {
				return agent.Result{}, err
			}
		}
		// The program is moved in as it was downloaded, without its mode.
		if _, err := files.Stat(ctx, bin); err == nil {
			if err := files.Chmod(ctx, bin, 0o755); err != nil {
				return agent.Result{}, err
			}
		} else if !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		return agent.Changed(effects...), nil
	},
})

// The limits of a capacity test, which keep a test from becoming an
// attack on the server it runs on: it only ever reaches the edge on this
// machine, and only a site's own names.
const (
	maxLoadSteps       = 12
	maxLoadConcurrency = 500
	maxStepSeconds     = 120
	minStepSeconds     = 5
	loadUserAgent      = "Racksail capacity test"
)

// Each step of a test runs oha in a unit of its own, as nobody, within the
// slice of the site's account: what the account may use bounds the load
// it sends too, besides the unit's own limits.
const (
	loadUnitPrefix = "racksail-perf-load-"
	loadUser       = "nobody"
	loadMemoryMB   = 512
	loadCPUPercent = 200
	loadTasks      = 256
)

var loadHostPattern = lazyregexp.New(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9-]{2,63}$`)

// LoadTestInput is a capacity test to run.
type LoadTestInput struct {
	Version string `json:"version" doc:"The release of oha to run"`
	// Account is the slug of the site's account, within whose slice the
	// test runs.
	Account string `json:"account" doc:"The slug of the site's account, within whose slice and limits the test runs"`
	// URL is what is requested, over HTTPS at the edge.
	URL string `json:"url" doc:"The page requested, an https URL of one of the site's names"`
	// Address is where the edge listens on this machine; the requests go
	// there whatever the name resolves to, so a test never leaves the
	// machine.
	Address      string `json:"address" doc:"The loopback address and port the edge serves HTTPS on, which every request goes to"`
	Steps        []int  `json:"steps" doc:"How many requests are in flight at each step, growing"`
	StepSeconds  int    `json:"stepSeconds" doc:"How long each step lasts, in seconds"`
	LatencyMS    int    `json:"latencyMs" doc:"The 95th percentile response time past which the ramp stops, in milliseconds"`
	ErrorPercent int    `json:"errorPercent" doc:"The share of failed requests past which the ramp stops, in percent"`
}

// Validate implements agent.Input.
func (in LoadTestInput) Validate() error {
	if _, ok := ohaFiles[in.Version]; !ok {
		return fmt.Errorf("oha %q isn't a release Racksail pins: %w", in.Version, system.ErrInvalid)
	}
	if in.Account == "" {
		// Panels before agent protocol 2 send none.
		return fmt.Errorf("the test names no account, whose slice and limits it runs within; a panel older than this agent's protocol %s asked, so upgrade it: %w", agent.ProtocolVersion, system.ErrInvalid)
	}
	if !slugPattern.MatchString(in.Account) || agent.ReservedName(in.Account) {
		return fmt.Errorf("account %q: %w", in.Account, system.ErrInvalid)
	}
	u, err := url.Parse(in.URL)
	if err != nil || u.Scheme != "https" || u.Port() != "" || u.User != nil || !loadHostPattern.MatchString(u.Hostname()) ||
		strings.ContainsAny(in.URL, " \t\r\n\x00") || len(in.URL) > 1000 {
		return fmt.Errorf("URL %q must be https at one of the site's names: %w", in.URL, system.ErrInvalid)
	}
	ap, err := netip.ParseAddrPort(in.Address)
	if err != nil || !ap.Addr().Is4() || !ap.Addr().IsLoopback() || ap.Port() == 0 {
		return fmt.Errorf("address %q must be an IPv4 loopback address and port: %w", in.Address, system.ErrInvalid)
	}
	if len(in.Steps) == 0 || len(in.Steps) > maxLoadSteps {
		return fmt.Errorf("a test has 1 to %d steps: %w", maxLoadSteps, system.ErrInvalid)
	}
	for _, c := range in.Steps {
		if c < 1 || c > maxLoadConcurrency {
			return fmt.Errorf("a step has 1 to %d requests in flight: %w", maxLoadConcurrency, system.ErrInvalid)
		}
	}
	if in.StepSeconds < minStepSeconds || in.StepSeconds > maxStepSeconds {
		return fmt.Errorf("a step lasts %d to %d seconds: %w", minStepSeconds, maxStepSeconds, system.ErrInvalid)
	}
	if in.LatencyMS < 1 || in.ErrorPercent < 0 || in.ErrorPercent > 100 {
		return fmt.Errorf("thresholds: %w", system.ErrInvalid)
	}
	return nil
}

// LoadResult is what a capacity test measured.
type LoadResult struct {
	Steps []LoadStep `json:"steps" doc:"Each step that ran"`
	// LimitedBy says what stopped the ramp.
	LimitedBy string `json:"limitedBy" doc:"What stopped the ramp: latency, errors or maximum"`
	Tool      string `json:"tool" doc:"The load generator and its version"`
}

// loadTests holds a lock for each machine, so a capacity test runs alone
// on its server: two at once would each measure the other's load as well
// as their site's, and together send more than either was asked to.
var loadTests sync.Map

// loadTestLock is the lock of the capacity tests of a machine.
func loadTestLock(b *system.Backend) *sync.Mutex {
	l, _ := loadTests.LoadOrStore(b, new(sync.Mutex))
	return l.(*sync.Mutex)
}

// RunLoadTest runs a capacity test: oha at each step's concurrency in
// turn, against the edge on this machine, until a step passes a threshold.
var RunLoadTest = agent.Register(agent.Def[LoadTestInput, LoadResult]{
	Name:    "performance.RunLoadTest",
	Summary: "Run a capacity test",
	Description: "Runs oha against one page of a site, sending every request to the edge on this machine's loopback address, at " +
		"growing numbers of requests in flight, a step at a time, and stops at the first step whose 95th percentile response time " +
		"or share of errors passes its threshold. Each step runs as nobody in a sandboxed unit of its own within the slice of the " +
		"site's account, with limits of its own, reaching no address but the machine's loopback ones. A test runs alone: one asked " +
		"for while another runs on the machine is refused.",
	Run: func(ctx context.Context, env *agent.Env, in LoadTestInput) (LoadResult, error) {
		res := LoadResult{LimitedBy: "maximum", Tool: "oha " + in.Version}
		if env.Check {
			return res, nil
		}
		lock := loadTestLock(env.System)
		if !lock.TryLock() {
			return res, ErrLoadTestRunning.New()
		}
		defer lock.Unlock()
		// A step the agent started before it last restarted may still run,
		// until its unit's time is up.
		units, err := env.System.Units.List(ctx, loadUnitPrefix+"*")
		if err != nil {
			return res, err
		}
		for _, u := range units {
			if u.Active() || u.ActiveState == "activating" || u.ActiveState == "deactivating" {
				return res, ErrLoadTestRunning.New()
			}
		}
		for _, c := range in.Steps {
			args, err := loadUnitArgs(in, loadUnit(in.Account), c)
			if err != nil {
				return res, err
			}
			// systemd-run is waited for a while past the unit's time, so
			// systemd ends a step that runs over rather than the wait.
			out, err := env.System.Exec.Run(ctx, system.Command{
				Path: progSystemdRun, Args: args, Timeout: loadStepTime(in) + 30*time.Second, MaxOutput: 8 << 20,
			})
			if err != nil {
				return res, ErrToolFailed.Wrap(err, "tool", "oha", "reason", err.Error())
			}
			step, err := parseOha(out.Stdout, c)
			if err != nil {
				return res, ErrToolFailed.Wrap(err, "tool", "oha", "reason", err.Error())
			}
			res.Steps = append(res.Steps, step)
			if step.ErrorPercent > float64(in.ErrorPercent) {
				res.LimitedBy = "errors"
				break
			}
			if step.P95MS > float64(in.LatencyMS) {
				res.LimitedBy = "latency"
				break
			}
		}
		return res, nil
	},
})

// loadStepTime is the most one step of a test runs: its seconds, and a
// minute for the requests in flight at its end and oha's own start.
func loadStepTime(in LoadTestInput) time.Duration {
	return time.Duration(in.StepSeconds+60) * time.Second
}

// loadUnitArgs is systemd-run's argument vector for one step of a test:
// oha as nobody, in a unit of its own within the slice of the site's
// account, with the sandbox of the account's sites and limits of its own,
// able to reach this machine's loopback addresses and no others, so a
// redirect elsewhere can't take the load off the machine either.
// systemd-run waits for it and hands back what it prints.
func loadUnitArgs(in LoadTestInput, unit string, concurrency int) ([]string, error) {
	entries, err := system.Sandbox{User: loadUser}.Entries()
	if err != nil {
		return nil, err
	}
	args := []string{
		"--wait", "--pipe", "--collect", "--quiet", "--expand-environment=no", "--service-type=exec", "--unit=" + unit,
		"--uid=" + loadUser, "--slice=" + system.AccountSlice(in.Account),
	}
	for _, e := range entries {
		if e.Key == "User" || e.Key == "Group" {
			continue
		}
		args = append(args, "--property="+e.Key+"="+e.Value)
	}
	args = append(args,
		"--property=MemoryMax="+strconv.Itoa(loadMemoryMB)+"M", "--property=CPUQuota="+strconv.Itoa(loadCPUPercent)+"%",
		"--property=TasksMax="+strconv.Itoa(loadTasks), "--property=RuntimeMaxSec="+system.Seconds(loadStepTime(in)),
		"--property=IPAddressDeny=any", "--property=IPAddressAllow=localhost", "--", ohaPath(in.Version),
	)
	return append(args, ohaArgs(in, concurrency)...), nil
}

// loadUnit names the unit of a step of a test.
func loadUnit(account string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return loadUnitPrefix + account + "-" + hex.EncodeToString(b[:]) + ".service"
}

// ohaArgs are oha's arguments for one step: its summary as JSON, the step's
// requests in flight for its seconds, and every request sent to the edge on
// this machine whatever the name resolves to. The edge's certificate may
// be one its own CA issued for the name, so it isn't checked.
func ohaArgs(in LoadTestInput, concurrency int) []string {
	u, _ := url.Parse(in.URL)
	ip, port, _ := net.SplitHostPort(in.Address)
	return []string{
		"--no-tui", "--output-format", "json", "-z", strconv.Itoa(in.StepSeconds) + "s", "-c", strconv.Itoa(concurrency),
		"-t", "30s", "--insecure", "--connect-to", u.Hostname() + ":443:" + ip + ":" + port, "-H", "User-Agent: " + loadUserAgent, in.URL,
	}
}

// ohaOutput is the part of oha's JSON summary a test reads.
type ohaOutput struct {
	Summary struct {
		SuccessRate    float64 `json:"successRate"`
		Total          float64 `json:"total"`
		RequestsPerSec float64 `json:"requestsPerSec"`
	} `json:"summary"`
	LatencyPercentiles map[string]float64 `json:"latencyPercentiles"`
	StatusCodes        map[string]int     `json:"statusCodeDistribution"`
	Errors             map[string]int     `json:"errorDistribution"`
}

// parseOha reads one step's JSON summary.
func parseOha(raw []byte, concurrency int) (LoadStep, error) {
	var o ohaOutput
	if err := json.Unmarshal(raw, &o); err != nil {
		return LoadStep{}, fmt.Errorf("oha's summary isn't JSON: %w", err)
	}
	step := LoadStep{Concurrency: concurrency, Statuses: o.StatusCodes, Errors: o.Errors}
	var answered, failed int64
	for code, n := range o.StatusCodes {
		answered += int64(n)
		if c, err := strconv.Atoi(code); err == nil && c >= 500 {
			failed += int64(n)
		}
	}
	for _, n := range o.Errors {
		failed += int64(n)
	}
	step.Requests = answered
	total := answered
	for _, n := range o.Errors {
		total += int64(n)
	}
	if total > 0 {
		step.ErrorPercent = round(float64(failed) / float64(total) * 100)
	}
	if o.Summary.Total > 0 {
		// Answers that weren't errors, per second.
		step.RPS = round(float64(answered) / o.Summary.Total)
	} else {
		step.RPS = round(o.Summary.RequestsPerSec)
	}
	ms := func(key string) float64 {
		v := o.LatencyPercentiles[key]
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0
		}
		return round(v * 1000)
	}
	step.P50MS, step.P95MS, step.P99MS = ms("p50"), ms("p95"), ms("p99")
	if len(step.Errors) > 10 {
		// Keep the most frequent errors only.
		keys := make([]string, 0, len(step.Errors))
		for k := range step.Errors {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return step.Errors[keys[i]] > step.Errors[keys[j]] })
		kept := map[string]int{}
		for _, k := range keys[:10] {
			kept[k] = step.Errors[k]
		}
		step.Errors = kept
	}
	return step, nil
}

// rampOf spreads a test's concurrency over its steps, growing to its
// maximum.
func rampOf(maxConcurrency, steps int) []int {
	var out []int
	for i := 1; i <= steps; i++ {
		c := max(1, int(math.Round(float64(maxConcurrency)*float64(i)/float64(steps))))
		if len(out) == 0 || c > out[len(out)-1] {
			out = append(out, c)
		}
	}
	return slices.Clip(out)
}

// capacityOf is the best step within the thresholds.
func capacityOf(steps []LoadStep, latencyMS, errorPercent int) (float64, int) {
	var rps float64
	var conc int
	for _, s := range steps {
		if s.ErrorPercent > float64(errorPercent) || s.P95MS > float64(latencyMS) {
			continue
		}
		if s.RPS > rps {
			rps, conc = s.RPS, s.Concurrency
		}
	}
	return rps, conc
}
