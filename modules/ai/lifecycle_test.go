package ai

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var testWeights = []byte(strings.Repeat("GGUF test weights ", 4096))

// testModel is a small model file the simulated server downloads.
func testModel(e *modulestest.Env) ModelSpec {
	sum := sha256.Sum256(testWeights)
	spec := ModelSpec{Name: "tiny-1b", Title: "Tiny 1B", URL: "https://models.example.com/tiny-1b-q4_k_m.gguf",
		SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(testWeights)), License: "Apache-2.0", Size: "small", ContextLength: 4096}
	e.Machine.SetDownload(spec.URL, testWeights)
	return spec
}

func mustRaw(v any) []byte { return mustJSON(v) }

// lifecycleUse downloads a model and has the local model service answer
// with it, which installs llama.cpp and its socket-activated units, and
// sets up the admin's assistant terminal, which installs its program.
func lifecycleUse() modulestest.Use {
	var model store.ID
	return modulestest.Use{
		Setup: func(t *testing.T, e *modulestest.Env) {
			if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
				return tx.Create(ctx, &store.Resource{
					Meta: store.Meta{ID: e.Admin.ID, Kind: identity.UserKind.Name(), Scope: store.ServerScope()},
					Spec: modulestest.JSON(t, identity.UserSpec{Username: e.Admin.Name, Grants: e.Admin.Grants}),
				})
			}); err != nil {
				t.Fatal(err)
			}
		},
		Changes: func(e *modulestest.Env) []changeset.Change {
			spec := testModel(e)
			model = store.NewID(Model.Info().Prefix)
			return []changeset.Change{
				{Op: changeset.OpCreate, Kind: Model.Name(), ID: model, Scope: store.ServerScope(), Spec: mustRaw(spec)},
				{Op: changeset.OpCreate, Kind: Local.Name(), Scope: store.ServerScope(), Spec: mustRaw(LocalSpec{Model: model, MemoryMaxMB: 2048})},
				{Op: changeset.OpCreate, Kind: Terminal.Name(), Scope: store.ServerScope(), Spec: mustRaw(TerminalSpec{AcceptTerms: true})},
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			m, err := Model.Get(ctx, e.Store, model)
			if err != nil || !m.Status.Verified || m.Status.Phase != store.PhaseReady {
				t.Fatalf("the model = %+v, %v", m, err)
			}
			if _, err := e.Machine.Backend().Files.Stat(ctx, modelPath("tiny-1b")); err != nil {
				t.Errorf("the model file isn't there: %v", err)
			}
			local, err := singleLocal(ctx, e.Store)
			if err != nil || local == nil || local.Status.Phase != store.PhaseReady || local.Status.Model != "tiny-1b" || local.Status.Version != llamaRelease.Version {
				t.Fatalf("the local service = %+v, %v", local, err)
			}
			e.RequireUnit(t, llamaUnits[0], "active")
			// llama.cpp's builds don't start without the OpenMP runtime.
			if installed, err := e.Machine.Backend().Packages.Installed(ctx, openMP); err != nil || len(installed) != 1 {
				t.Errorf("%s = %+v, %v; want it installed", openMP, installed, err)
			}
			terminal, err := terminalOf(ctx, e.Store, e.Admin.ID)
			if err != nil || terminal == nil || terminal.Status.Phase != store.PhaseReady || terminal.Status.Version == "" {
				t.Fatalf("the assistant terminal = %+v, %v", terminal, err)
			}
			e.RequireUnit(t, system.ProgramSocketUnit(terminalUser(terminal.ID)), "active")
		},
	}
}

// TestLifecycle turns the module on, which installs nothing; downloads a
// model and turns the local model service on, which installs llama.cpp and
// the OpenMP runtime, and sets up an assistant terminal, which installs its
// program; and removes the module: nothing it installed, wrote or started is
// left but the runtime, which a compiler needs too.
func TestLifecycle(t *testing.T) {
	modulestest.LifecycleWith(t, modulestest.Options{Kinds: []store.Kind{identity.UserKind}}, New(), lifecycleUse(), standIns(capabilitiestest.NewPlans())...)
}

// A context too short for the assistant's instructions and tools is
// refused; left empty, it is the service's default.
func TestLocalContextLength(t *testing.T) {
	te := newTestEnv(t)
	local := func(n int) error {
		_, err := te.e.Submit(t, changeset.Request{Title: "Answer with a local model", DryRun: true, Changes: []changeset.Change{
			{Op: changeset.OpCreate, Kind: Local.Name(), Scope: store.ServerScope(), Spec: mustRaw(LocalSpec{ContextLength: n})},
		}})
		return err
	}
	if err := local(1000); !ErrContextShort.Is(err) {
		t.Errorf("a context of 1000 tokens: %v", err)
	}
	for _, n := range []int{0, minContext} {
		if err := local(n); err != nil {
			t.Errorf("a context of %d tokens: %v", n, err)
		}
	}
}

// A download that broke picks up where it stopped, and one that doesn't
// match its checksum is thrown away.
func TestModelDownloadResumesAndVerifies(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{}, append(standIns(capabilitiestest.NewPlans()), New())...)
	spec := testModel(e)
	files := e.Machine.Backend().Files
	if err := ensureModelDir(ctx, files); err != nil {
		t.Fatal(err)
	}
	in := DownloadInput{URL: spec.URL, SHA256: spec.SHA256, Size: spec.SizeBytes, Path: modelPath(spec.Name)}
	if err := files.WriteFile(ctx, in.Path+partSuffix, testWeights[:1000], 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := DownloadModel.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if !verified(ctx, files, in.Path, in.SHA256, in.Size) {
		t.Fatal("the download wasn't verified")
	}
	progress, err := StatModel.Call(ctx, e.Agent, ModelFile{Path: in.Path}, agent.CallOptions{})
	if err != nil || !progress.Done || progress.Bytes != spec.SizeBytes {
		t.Errorf("progress = %+v, %v", progress, err)
	}
	if res, err := DownloadModel.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("downloading it again = %+v, %v", res, err)
	}

	// A part file whose start went bad is picked up, not started over, so
	// the whole fails its checksum and is thrown away.
	resumed := in
	resumed.Path = modelPath("resumed")
	if err := files.WriteFile(ctx, resumed.Path+partSuffix, []byte(strings.Repeat("x", 1000)), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := DownloadModel.Call(ctx, e.Agent, resumed, agent.CallOptions{}); err == nil {
		t.Fatal("a download with a bad start was kept")
	}
	for _, p := range []string{resumed.Path, resumed.Path + partSuffix} {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s was kept", p)
		}
	}

	if _, err := agent.EnsureUser.Call(ctx, e.Agent, agent.EnsureUserInput{Name: llamaUser, System: true, Locked: true, Home: "/nonexistent"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	speed, err := SpeedTest.Call(ctx, e.Agent, SpeedInput{Path: in.Path, Threads: 4, MemoryMax: 2 << 30, CPUPercent: 400}, agent.CallOptions{})
	if err != nil || speed.TokensPerSecond <= 0 || speed.PromptPerSecond <= speed.TokensPerSecond {
		t.Errorf("speed = %+v, %v", speed, err)
	}
	// The benchmark ran as a unit of its own, within the service's caps and
	// at the lowest priority.
	cmd := benchCommand(SpeedInput{Path: in.Path, Threads: 4, MemoryMax: 2 << 30, CPUPercent: 400}, benchUnit+"-1")
	args := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--uid=" + llamaUser, "--property=Nice=19", "--property=CPUSchedulingPolicy=idle", "--property=IOSchedulingClass=idle",
		"--property=CPUQuota=400%", "--property=MemoryMax=2147483648", "--property=MemorySwapMax=0", "--pipe", "--wait"} {
		if !strings.Contains(args, want) {
			t.Errorf("the speed test runs without %s: %s", want, args)
		}
	}
	// It has the models where the service has them, whose user can't reach
	// the panel's directory they are in.
	units, err := llamaUnitFiles(serviceSettings{ModelPath: in.Path, ContextLength: 4096, Threads: 4, MemoryMax: 2 << 30, CPUPercent: 400, Idle: time.Minute, Binary: "/usr/bin/racksail"})
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	for line := range strings.Lines(string(units[llamaBase+".service"])) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "TemporaryFileSystem=") || strings.HasPrefix(line, "BindReadOnlyPaths=") && strings.Contains(line, system.StateDir) {
			shown = append(shown, line)
			if !slices.Contains(cmd.Args, "--property="+line) {
				t.Errorf("the speed test runs without the service's %s: %s", line, args)
			}
		}
	}
	if len(shown) != 2 {
		t.Errorf("the service has the models through %q", shown)
	}
	if _, err := SpeedTest.Call(ctx, e.Agent, SpeedInput{Path: in.Path, Threads: 4}, agent.CallOptions{}); err == nil {
		t.Error("a speed test without the service's caps ran")
	}
	if _, err := RemoveModel.Call(ctx, e.Agent, ModelFile{Path: in.Path}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, in.Path); err == nil {
		t.Error("the model file outlived its removal")
	}
}
