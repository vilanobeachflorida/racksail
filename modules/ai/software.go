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

// llamaRelease is the llama.cpp release the local model service runs, its
// official Linux builds. The project builds one several times a day, which
// it names by a number such as b12078, and picks one of those for a release
// every other week or so; newer ones here are of those it picked.
var llamaRelease = modules.Release{
	Version: "b13368",
	Files: map[string]modules.Download{
		"amd64": {URL: "https://github.com/ggml-org/llama.cpp/releases/download/b13368/llama-b13368-bin-ubuntu-x64.tar.gz", SHA256: "20bc773e5520fd593df1cd7f51d9845f4b7e565296fbda940db739727358ba83", Size: 24501903},
		"arm64": {URL: "https://github.com/ggml-org/llama.cpp/releases/download/b13368/llama-b13368-bin-ubuntu-arm64.tar.gz", SHA256: "d8d87879ea308f4f3e6bfcd2ed2b913e39da20d1da890958607be6aa51494580", Size: 19904357},
	},
}

// The local model service's names and places.
const (
	llamaBase   = "racksail-ai-llama"
	llamaUser   = "racksail-ai"
	llamaSocket = "/run/racksail-ai/llama.sock"
	// llamaRun is the runtime directory llama.cpp's server listens in,
	// which only the service's user may enter, and llamaUpstream the
	// socket there: no address on the server reaches the model, so sites
	// and other users can't use it around the panel's authorization,
	// plans and budgets.
	llamaRun      = "racksail-ai-llama"
	llamaUpstream = "/run/" + llamaRun + "/server.sock"
	// panelGroup may connect to the socket: the panel's own.
	panelGroup = "racksail"
)

// llamaUnits are the service's units, in the order they start.
var llamaUnits = system.WakeUnitNames(llamaBase)

// llamaDir is where the release is installed.
func llamaDir() string { return modules.RuntimeDir("llama-cpp", llamaRelease.Version) }

// llamaArchive is the release's build for an architecture.
func llamaArchive(arch string) (*system.Archive, error) {
	f, ok := llamaRelease.Files[arch]
	if !ok {
		return nil, ErrArchitecture.New("arch", arch)
	}
	return &system.Archive{URL: f.URL, SHA256: f.SHA256, Size: f.Size, Format: string(system.FormatTarGz), StripComponents: 1}, nil
}

// Downloads are the release's builds.
func Downloads() []modules.Download { return llamaRelease.Downloads() }

// openMP is Debian's package of the OpenMP runtime that llama.cpp's builds
// share their work between the cores with. Debian installs it only with a
// compiler, which needs it as well, so it stays when the module is removed.
const openMP = "libgomp1"

// installSteps install the release, unless it is there already, and the
// OpenMP runtime.
func (m *Module) installSteps(ctx context.Context, rd store.Reader, facts system.MachineFacts) ([]agent.Step, error) {
	a, err := llamaArchive(facts.Arch)
	if err != nil {
		return nil, err
	}
	steps, err := modules.InstallSteps(ctx, rd, m.Manifest(), "llama-cpp", modules.Install{Version: llamaRelease.Version, Archive: a})
	if err != nil {
		return nil, err
	}
	openmp := agent.InstallPackages.Titled("Install the OpenMP runtime llama.cpp runs with", agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: openMP}}})
	return append([]agent.Step{openmp}, steps...), nil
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
	// Binary is the server's racksail executable, which the wake proxy
	// runs.
	Binary string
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
	s := serviceSettings{ModelPath: modelPath(model.Name), CPUPercent: spec.CPUPercent, Threads: spec.Threads, ContextLength: contextLength(spec, model), Binary: facts.Racksail()}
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
// connects to, the wake proxy, and llama.cpp's server listening on a Unix
// socket only its own user reaches, with no network port, no slot
// endpoints and no web page, sandboxed as its own user, reading only its
// release and the models, capped and at the lowest CPU and disk priority.
// The models are in the panel's state directory, which that user can't
// reach, so the sandbox hides the directory and binds the models in.
func llamaUnitFiles(s serviceSettings) (map[string][]byte, error) {
	dir := llamaDir()
	app := system.ServiceSpec{
		Description: "llama.cpp serving the assistant's local model",
		// A host ending in .sock makes llama.cpp's server listen on that
		// Unix socket rather than a port.
		ExecStart: []string{dir + "/llama-server", "--model", s.ModelPath, "--host", llamaUpstream,
			"--ctx-size", strconv.Itoa(s.ContextLength), "--threads", strconv.Itoa(s.Threads), "--parallel", "1", "--no-webui", "--no-slots"},
		Environment:      map[string]string{"LD_LIBRARY_PATH": dir},
		WorkingDirectory: dir,
		RuntimeDirectory: llamaRun,
		UMask:            "0077",
		Restart:          "on-failure",
		RestartDelay:     5 * time.Second,
		SyslogIdentifier: llamaBase,
		Background:       true,
		Limits: system.ResourceLimits{
			MemoryHighBytes: s.MemoryMax - s.MemoryMax/10, MemoryMaxBytes: s.MemoryMax, MemorySwapMaxBytes: 0,
			CPUQuotaPercent: s.CPUPercent, CPUWeight: 1, IOWeight: 1, TasksMax: 256,
		},
		// The sandbox denies binding any network port.
		Sandbox: &system.Sandbox{
			User: llamaUser, Group: llamaUser,
			BindReadOnlyPaths: []string{dir, modelDir},
			Hidden:            []string{system.StateDir},
		},
	}
	return system.WakeSpec{
		Name: llamaBase, Description: app.Description, Socket: llamaSocket, SocketGroup: panelGroup,
		Upstream: llamaUpstream, IdleTimeout: s.Idle, StartTimeout: 2 * time.Minute,
		Binary: s.Binary, App: app,
	}.Units()
}
