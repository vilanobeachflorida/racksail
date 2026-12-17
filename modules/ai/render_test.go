package ai

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to write it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

// The local model service's units: woken by its socket, stopped when
// idle, capped, at the lowest CPU and disk priority, and sandboxed.
func TestLlamaUnits(t *testing.T) {
	facts := system.MachineFacts{Arch: "amd64", MemoryBytes: 16 << 30, RacksailBinary: system.PackagedRacksail}
	facts.CPU.Cores = 8
	model := ModelSpec{Name: "qwen3-4b", Title: "Qwen3 4B", SizeBytes: 2_500_000_000, ContextLength: 32768, Size: "medium"}
	units, err := llamaUnitFiles(settingsFor(LocalSpec{}, model, facts))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(units))
	for name := range units {
		names = append(names, name)
	}
	sort.Strings(names)
	var b bytes.Buffer
	for _, name := range names {
		b.WriteString("# " + name + "\n")
		b.Write(units[name])
		b.WriteString("\n")
	}
	golden(t, "llama-units.golden", modulestest.AnyRelease(b.Bytes(), "llama-cpp", llamaRelease.Version))
	app := string(units[llamaUnits[2]])
	for _, want := range []string{"Nice=19", "IOSchedulingClass=idle", "CPUSchedulingPolicy=idle", "MemoryMax=", "CPUQuota=", "NoNewPrivileges=yes",
		"--host " + llamaUpstream, "--no-slots", "RuntimeDirectory=" + llamaRun, "UMask=0077", "SocketBindDeny=any"} {
		if !strings.Contains(app, want) {
			t.Errorf("the service lacks %s:\n%s", want, app)
		}
	}
	// No address on the server reaches the model.
	for _, unwanted := range []string{"--port", "127.0.0.1", "SocketBindAllow"} {
		if strings.Contains(app, unwanted) {
			t.Errorf("the service has %s:\n%s", unwanted, app)
		}
	}
	// Its user can't reach the panel's state directory, which the models
	// are in, so the sandbox hides the directory and binds them in.
	for _, want := range []string{"TemporaryFileSystem=" + system.StateDir + ":ro", "BindReadOnlyPaths=" + modelDir} {
		if !strings.Contains(app, want) {
			t.Errorf("the service can't reach the models without %s:\n%s", want, app)
		}
	}
	if proxy := string(units[llamaUnits[1]]); !strings.Contains(proxy, "--upstream "+llamaUpstream) || !strings.Contains(proxy, "BindPaths=/run/"+llamaRun) {
		t.Errorf("the proxy doesn't reach the service's socket:\n%s", proxy)
	}
}
