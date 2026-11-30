package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseFlags(t *testing.T) {
	cfg, err := parseFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range cfg.Scenarios {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"core", "web", "everything"}) || cfg.Settle != time.Minute || cfg.Samples != 5 || cfg.Binary != "bin/racksail" {
		t.Errorf("defaults = %+v", cfg)
	}
	cfg, err = parseFlags([]string{"-scenarios", "web, core", "-settle", "5s", "-samples", "3"})
	if err != nil || len(cfg.Scenarios) != 2 || cfg.Scenarios[0].Name != "web" || cfg.Settle != 5*time.Second || cfg.Samples != 3 {
		t.Errorf("cfg = %+v, %v", cfg, err)
	}
	for _, args := range [][]string{
		{"-scenarios", "everything,mail"},
		{"-samples", "0"},
		{"-every", "0s"},
		{"leftover"},
	} {
		if _, err := parseFlags(args); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
}

func TestScenariosHoldDecisionR5sTargets(t *testing.T) {
	want := map[string]int64{"core": 100 << 20, "web": 250 << 20, "everything": 500 << 20}
	for _, s := range scenarios {
		if s.Memory != want[s.Name] {
			t.Errorf("%s: budget %d, want %d", s.Name, s.Memory, want[s.Name])
		}
	}
	if s, _ := scenarioNamed("core"); s.All || len(s.Modules) > 0 || s.Data.SitesPerAccount > 0 {
		t.Errorf("the core scenario turns modules on: %+v", s)
	}
}

func sampleReport() *Report {
	r := newReport("/repo/bin/racksail")
	r.Scenarios = []ScenarioResult{
		{
			Name: "core", Title: "every module off", Data: "25 accounts",
			Checks: []Check{
				startCheck("start-up, fresh", 900*time.Millisecond),
				startCheck("start-up, with its data", 6*time.Second),
				memoryCheck(MemoryResult{Samples: []int64{90 << 20}, Median: 90 << 20, Method: "physical footprint", Why: "not Linux"}, 80<<20),
			},
			Latency: &LatencyResult{
				Operations: []Timing{{ID: "listJobs", Path: "/api/v1/jobs", P95: 120 * time.Millisecond, Max: 130 * time.Millisecond}},
				Skipped:    []string{"getHomeAccess (422 without parameters)"},
				Empty:      []string{"getCoreUser"},
			},
		},
	}
	return r
}

func TestReportSaysWhatWasMissed(t *testing.T) {
	r := sampleReport()
	missed := r.Missed()
	if len(missed) != 1 || !strings.Contains(missed[0], "core, start-up, with its data: 6.00 s of a 5.00 s budget") {
		t.Errorf("missed = %v", missed)
	}
	text := r.Text()
	for _, want := range []string{
		"core: every module off",
		"OVER BUDGET",
		"reported",
		"not held to the budget: not Linux",
		"over budget: listJobs (/api/v1/jobs), 120.0 ms",
		"need parameters: getHomeAccess",
		"1 budgets missed.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report doesn't say %q:\n%s", want, text)
		}
	}
	r.Stopped = "scenario web: racksail dev exited"
	if text := r.Text(); !strings.Contains(text, "The run stopped before it measured everything: scenario web") {
		t.Errorf("a stopped run reads as finished:\n%s", text)
	}
}

func TestReportWritesTextAndJSON(t *testing.T) {
	dir := t.TempDir()
	r := sampleReport()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var back Report
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Scenarios) != 1 || back.Scenarios[0].Latency.Operations[0].P95 != 120*time.Millisecond || back.Binary != r.Binary {
		t.Errorf("report.json = %s", data)
	}
	text, err := os.ReadFile(filepath.Join(dir, "report.txt"))
	if err != nil || string(text) != r.Text() {
		t.Errorf("report.txt = %q, %v", text, err)
	}
}
