package ai

import (
	"context"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// LlamaVersion is the llama.cpp release the local model service runs.
const LlamaVersion = "b12078"

const llamaRelease = "https://github.com/ggml-org/llama.cpp/releases/download/" + LlamaVersion + "/"

// llamaBuild is one architecture's official build of the release.
type llamaBuild struct {
	File   string
	SHA256 string
	Size   int64
}

// llamaBuilds are the release's Linux builds, pinned by checksum and
// size as GitHub published them.
var llamaBuilds = map[string]llamaBuild{
	"amd64": {File: "llama-" + LlamaVersion + "-bin-ubuntu-x64.tar.gz", SHA256: "600059b6d20ece89e19a20c4e9ab8d23c54cc33e9132a692dffbcc10ed226003", Size: 22935062},
	"arm64": {File: "llama-" + LlamaVersion + "-bin-ubuntu-arm64.tar.gz", SHA256: "fe02a5adce56ec3b33206bd3c53d18c0c5ec32420effa498ae1e24b03a91e51d", Size: 18622266},
}

// The local model service's names and places.
const (
	llamaBase   = "racksail-ai-llama"
	llamaUser   = "racksail-ai"
	llamaSocket = "/run/racksail-ai/llama.sock"
	llamaPort   = 7390
	// panelGroup may connect to the socket: the panel's own.
	panelGroup     = "racksail"
	racksailBinary = "/usr/bin/racksail"
)

// llamaUnits are the service's units, in the order they start.
var llamaUnits = system.WakeUnitNames(llamaBase)

// llamaDir is where the release is installed.
func llamaDir() string { return modules.RuntimeDir("llama-cpp", LlamaVersion) }

// llamaArchive is the release's build for an architecture.
func llamaArchive(arch string) (*system.Archive, error) {
	b, ok := llamaBuilds[arch]
	if !ok {
		return nil, ErrArchitecture.New("arch", arch)
	}
	return &system.Archive{URL: llamaRelease + b.File, SHA256: b.SHA256, Size: b.Size, Format: string(system.FormatTarGz), StripComponents: 1}, nil
}

// installSteps install the release, unless it is there already.
func (m *Module) installSteps(ctx context.Context, rd store.Reader, facts system.MachineFacts) ([]agent.Step, error) {
	a, err := llamaArchive(facts.Arch)
	if err != nil {
		return nil, err
	}
	return modules.InstallSteps(ctx, rd, m.Manifest(), "llama-cpp", modules.Install{Version: LlamaVersion, Archive: a})
}

// serviceSettings are what the local service runs with, the defaults
// filled in from the model and the machine.
type serviceSettings struct {
	ModelPath     string
	MemoryMax     int64
	CPUPercent    int
	Threads       int
	ContextLength int
	Idle          time.Duration
}

// What a local model needs past its file when no memory cap is set:
// llama.cpp's compute buffers, and its context's cache, which takes up to
// about 144 KiB a token for the catalog's models. A cap below that would
// push the model's own pages out of memory and read them back from disk
// for every token.
const (
	computeBytes    = 512 << 20
	contextPerToken = 160 << 10
)

// contextLength is how many tokens of context the local model service
// keeps: its settings', or 8192, or the model's own when that is shorter.
func contextLength(spec LocalSpec, model ModelSpec) int {
	if spec.ContextLength > 0 {
		return spec.ContextLength
	}
	if model.ContextLength > 0 && model.ContextLength < 8192 {
		return model.ContextLength
	}
	return 8192
}

// settingsFor fills in a service's settings.
func settingsFor(spec LocalSpec, model ModelSpec, facts system.MachineFacts) serviceSettings {
	s := serviceSettings{ModelPath: modelPath(model.Name), CPUPercent: spec.CPUPercent, Threads: spec.Threads, ContextLength: contextLength(spec, model)}
	if spec.MemoryMaxMB > 0 {
		s.MemoryMax = int64(spec.MemoryMaxMB) << 20
	} else {
		s.MemoryMax = model.SizeBytes + computeBytes + int64(s.ContextLength)*contextPerToken
	}
	cores := facts.CPU.Cores
	if cores < 1 {
		cores = 1
	}
	if s.CPUPercent <= 0 {
		s.CPUPercent = max(100, cores*50)
	}
	if s.Threads <= 0 {
		s.Threads = max(1, s.CPUPercent/100)
	}
	s.Idle = 10 * time.Minute
	if spec.IdleMinutes > 0 {
		s.Idle = time.Duration(spec.IdleMinutes) * time.Minute
	}
	return s
}

// llamaUnitFiles renders the service's units: the socket the panel
// connects to, the wake proxy, and llama.cpp's server listening on the
// loopback, sandboxed as its own user, reading only its release and the
// models, capped and at the lowest CPU and disk priority.
func llamaUnitFiles(s serviceSettings) (map[string][]byte, error) {
	dir := llamaDir()
	app := system.ServiceSpec{
		Description: "llama.cpp serving the assistant's local model",
		ExecStart: []string{dir + "/llama-server", "--model", s.ModelPath, "--host", "127.0.0.1", "--port", strconv.Itoa(llamaPort),
			"--ctx-size", strconv.Itoa(s.ContextLength), "--threads", strconv.Itoa(s.Threads), "--parallel", "1", "--no-webui"},
		Environment:      map[string]string{"LD_LIBRARY_PATH": dir},
		WorkingDirectory: dir,
		Restart:          "on-failure",
		RestartDelay:     5 * time.Second,
		SyslogIdentifier: llamaBase,
		Background:       true,
		Limits: system.ResourceLimits{
			MemoryHighBytes: s.MemoryMax - s.MemoryMax/10, MemoryMaxBytes: s.MemoryMax, MemorySwapMaxBytes: 0,
			CPUQuotaPercent: s.CPUPercent, CPUWeight: 1, IOWeight: 1, TasksMax: 256,
		},
		Sandbox: &system.Sandbox{
			User: llamaUser, Group: llamaUser,
			BindReadOnlyPaths: []string{dir, modelDir},
			SocketBindAllow:   []string{"tcp:" + strconv.Itoa(llamaPort)},
		},
	}
	return system.WakeSpec{
		Name: llamaBase, Description: app.Description, Socket: llamaSocket, SocketGroup: panelGroup,
		Upstream: "127.0.0.1:" + strconv.Itoa(llamaPort), IdleTimeout: s.Idle, StartTimeout: 2 * time.Minute,
		Binary: racksailBinary, App: app,
	}.Units()
}

// modelSizeClasses are the memory a server needs for each size class of
// model, in MB, which the model picker recommends by.
var modelSizeClasses = map[string]int64{"small": 4096, "medium": 8192, "large": 16384}

// recommendedSize is the largest size class a server's memory fits, with
// room for what else it runs.
func recommendedSize(memoryMB int64) string {
	switch {
	case memoryMB >= 2*modelSizeClasses["large"]:
		return "large"
	case memoryMB >= 2*modelSizeClasses["medium"]:
		return "medium"
	case memoryMB >= modelSizeClasses["small"]:
		return "small"
	}
	return ""
}
