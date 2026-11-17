package marketplace

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// golden compares what the module works out with a file in
// testdata/golden, as JSON.
func golden(t *testing.T, name string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	file := filepath.Join("testdata", "golden", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test ./modules/marketplace -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from what is worked out now; run go test ./modules/marketplace -update after an intended change:\n%s", file, got)
	}
}

// fixture reads a file of the test catalog.
func fixture(t *testing.T, p string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "catalog", filepath.FromSlash(p)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func recipeOf(t *testing.T, p string) *recipes.Recipe {
	t.Helper()
	r, err := recipes.Parse(fixture(t, p))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A server's fit for an item is worked out check by check from its facts
// and how much of its memory and disk is free.
func TestFitGolden(t *testing.T) {
	facts := system.MachineFacts{Arch: "amd64", MemoryBytes: 4 << 30, KVM: true, CPU: system.CPUInfo{Flags: []string{"aes", "avx2"}, Virtualization: true}}
	metrics := system.SystemMetrics{
		Memory: system.MemoryStats{TotalBytes: 4 << 30, AvailableBytes: 1 << 30},
		Filesystems: []system.FSUsage{
			{Mount: "/", FreeBytes: 30 << 30},
			{Mount: "/srv/racksail", FreeBytes: 900 << 20},
		},
	}
	on := func(id string) bool { return id == "notes" }
	for name, req := range map[string]recipes.Requirements{
		"fit-notes.json":  recipeOf(t, "apps/notes/recipe.yaml").Requires,
		"fit-huge.json":   recipeOf(t, "apps/huge/recipe.yaml").Requires,
		"fit-tight.json":  {Modules: []string{"notes", "web"}, MemoryMB: 2048, DiskMB: 1024, Arch: []string{"amd64", "arm64"}, Features: []string{"aes"}},
		"fit-server.json": recipeOf(t, "services/notes-engine/recipe.yaml").Requires,
	} {
		path := dataPath(store.ScopeAccount)
		if name == "fit-server.json" {
			path = dataPath(store.ScopeServer)
		}
		golden(t, name, fitOf(fitInput{Requires: req, On: on, Facts: facts, Metrics: metrics, DataPath: path, Measured: true}))
	}
	// Without the server's facts only the modules are checked.
	f := fitOf(fitInput{Requires: recipeOf(t, "apps/huge/recipe.yaml").Requires, On: on})
	if !f.OK || len(f.Checks) != 1 {
		t.Errorf("unmeasured = %+v", f)
	}
}

// Hardware features are checked as the recipe engine checks them and said
// for people, and x86-64-v2, a level of Intel's and AMD's instruction set,
// only on servers with their processors.
func TestFitFeatures(t *testing.T) {
	v2 := []string{"cx16", "lahf_lm", "pni", "popcnt", "sse4_1", "sse4_2", "ssse3"}
	req := recipes.Requirements{Features: []string{"x86-64-v2", "tpm", "avx2"}}
	for _, tc := range []struct {
		name  string
		facts system.MachineFacts
		want  []string
	}{
		{"an Intel server with x86-64-v2", system.MachineFacts{Arch: "amd64", TPM: true, CPU: system.CPUInfo{Flags: append(v2, "avx2")}}, []string{
			"It needs a processor with x86-64-v2, which the server has.",
			"It needs a TPM, which the server has.",
			"It needs the CPU feature avx2, which the server has.",
		}},
		{"an older Intel server", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: []string{"cx16", "lahf_lm"}}}, []string{
			"It needs a processor with x86-64-v2, which the server doesn't have.",
			"It needs a TPM, which the server doesn't have.",
			"It needs the CPU feature avx2, which the server doesn't have.",
		}},
		{"an ARM server", system.MachineFacts{Arch: "arm64", TPM: true, CPU: system.CPUInfo{Flags: []string{"fp", "asimd"}}}, []string{
			"It needs a TPM, which the server has.",
			"It needs the CPU feature avx2, which the server doesn't have.",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fitOf(fitInput{Requires: req, Facts: tc.facts, Measured: true})
			var got []string
			for _, c := range f.Checks {
				if c.Check != CheckFeature || c.OK != recipes.HasFeature(tc.facts, c.Name) {
					t.Errorf("check %+v", c)
				}
				got = append(got, c.Message)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("checks say %q, want %q", got, tc.want)
			}
		})
	}
}

// What the permissions screen shows of an add-on comes from its manifest
// and the programs its recipe pins.
func TestAddonInfoGolden(t *testing.T) {
	for _, id := range []string{"site-notes", "note-mirror"} {
		it := &recipes.AddonItem{Recipe: recipeOf(t, "addons/"+id+"/recipe.yaml"), Manifest: fixture(t, "addons/"+id+"/addon.yaml")}
		for _, arch := range []string{"amd64", "arm64"} {
			info, err := addonInfo(it, arch)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, "addon-"+id+"-"+arch+".json", info)
		}
	}
}

// An add-on's program is the archive named for the server's architecture,
// or the one archive there is when its name says nothing of one.
func TestProgramFor(t *testing.T) {
	recipe := func(urls ...string) *recipes.Recipe {
		r := &recipes.Recipe{}
		for _, u := range urls {
			r.Downloads = append(r.Downloads, recipes.Download{URL: u, SHA256: "ab", Size: 1})
		}
		return r
	}
	for _, tc := range []struct {
		urls   []string
		arch   string
		want   string
		format string
	}{
		{[]string{"https://x.example/a-1-linux-amd64.tar.gz", "https://x.example/a-1-linux-arm64.tar.gz"}, "arm64", "https://x.example/a-1-linux-arm64.tar.gz", "tar.gz"},
		{[]string{"https://x.example/a-1-linux-x86_64.tar.zst"}, "amd64", "https://x.example/a-1-linux-x86_64.tar.zst", "tar.zst"},
		{[]string{"https://x.example/a-1.zip"}, "arm64", "https://x.example/a-1.zip", "zip"},
		{[]string{"https://x.example/a-1-linux-amd64.tgz"}, "arm64", "", ""},
		{[]string{"https://x.example/a-1.tar.gz.sig", "https://x.example/a-1-aarch64.txz"}, "arm64", "https://x.example/a-1-aarch64.txz", "tar.xz"},
		{[]string{"https://x.example/a-1.sig"}, "amd64", "", ""},
	} {
		pkg, ok := programFor(recipe(tc.urls...), tc.arch)
		if pkg.URL != tc.want || pkg.Format != tc.format || ok != (tc.want != "") {
			t.Errorf("%v on %s = %+v, %v", tc.urls, tc.arch, pkg, ok)
		}
	}
}

// A theme item sets the server's theme keeping the admin's brand name and
// custom CSS, and taking it off puts back Racksail's theme with them, or
// removes the server's theme when it has neither.
func TestThemeChangesGolden(t *testing.T) {
	files := map[string][]byte{
		theme.ThemeFile:  fixture(t, "themes/sunrise/theme.yaml"),
		"logos/mark.svg": fixture(t, "themes/sunrise/logos/mark.svg"),
	}
	pkg, err := theme.CheckPackage(files)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(pkg.Theme)
	up := &themes.ThemeUpload{Theme: doc, Files: map[string]string{"logos/mark.svg": themes.Hash(files["logos/mark.svg"])}}
	installation := store.ID("sinst_01k0000000000000000000000a")

	fresh, err := setThemeChange(nil, up, installation, "sunrise")
	if err != nil {
		t.Fatal(err)
	}
	fresh.ID = "theme_01k0000000000000000000000b"
	golden(t, "theme-set.json", fresh)

	current := &store.Object[themes.ThemeSpec, themes.ThemeStatus]{Spec: themes.ThemeSpec{Theme: doc, BrandName: "Acme hosting", CustomCSS: ".panel { letter-spacing: 0.01em; }"}}
	current.ID, current.Revision, current.Labels = "theme_01k0000000000000000000000b", 3, map[string]string{"team": "ops"}
	kept, err := setThemeChange(current, up, installation, "sunrise")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "theme-set-keeping.json", kept)
	reset, err := resetThemeChange(current)
	if err != nil {
		t.Fatal(err)
	}
	if reset.Op != "update" || reset.Labels["team"] != "ops" || reset.Labels[LabelInstallation] != "" {
		t.Errorf("reset = %+v", reset)
	}
	current.Spec.BrandName, current.Spec.CustomCSS = "", ""
	gone, _ := resetThemeChange(current)
	if gone.Op != "delete" {
		t.Errorf("reset without the admin's own = %+v", gone)
	}

	preview, err := previewOf(pkg)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "theme-preview.json", preview)
}

// What an add-on asks for that only a server admin may approve.
func TestAdminOnly(t *testing.T) {
	if got := adminOnly(hooks.Permissions{Hooks: []hooks.Kind{hooks.Observe}}); len(got) != 0 {
		t.Errorf("observe = %v", got)
	}
	got := adminOnly(hooks.Permissions{Hooks: []hooks.Kind{hooks.System}, Secrets: true, Override: true})
	if len(got) != 3 || got[0] != "core.override" || got[1] != "secrets.read" || got[2] != "system hooks" {
		t.Errorf("everything = %v", got)
	}
}
