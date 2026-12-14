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
	if !slices.Equal(names, []string{"core", "web", "everything"}) || cfg.Settle != time.Minute || cfg.Samples != 5 || cfg.Binary != "bin/racksail" || cfg.Requests != 20 {
		t.Errorf("defaults = %+v", cfg)
	}
	cfg, err = parseFlags([]string{"-scenarios", "web, core", "-settle", "5s", "-samples", "3", "-requests", "4"})
	if err != nil || len(cfg.Scenarios) != 2 || cfg.Scenarios[0].Name != "web" || cfg.Settle != 5*time.Second || cfg.Samples != 3 || cfg.Requests != 4 {
		t.Errorf("cfg = %+v, %v", cfg, err)
	}
	for _, args := range [][]string{
		{"-scenarios", "everything,mail"},
		{"-samples", "0"},
		{"-requests", "0"},
		{"-every", "0s"},
		{"-settle", "-1s"},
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

func sampleReport(t *testing.T) *Report {
	t.Helper()
	latency := LatencyResult{
		Operations: []Timing{
			{ID: "listJobs", Path: "/api/v1/jobs", P95: 120 * time.Millisecond, Max: 130 * time.Millisecond, First: 125 * time.Millisecond},
			{ID: "getCoreAccount", Path: "/api/v1/core/accounts/{id}", P95: 4 * time.Millisecond, Max: 5 * time.Millisecond, First: 140 * time.Millisecond},
		},
		Untimed: []Untimed{
			{ID: "getCoreUser", Kind: "core.user", Reason: whyMissing, Detail: "it had nothing to get, though its module is on"},
			{ID: "getWebSiteDns", Kind: "web.site", Reason: whyBeyond, Detail: beyond["getWebSiteDns"]},
			{ID: "getMonitoringPrometheus", Reason: whyScraped, Detail: scraped["getMonitoringPrometheus"]},
			{ID: "getMailDomain", Kind: "mail.domain", Reason: whyOff, Detail: "the mail module is off"},
			{ID: "listMailDomains", Kind: "mail.domain", Reason: whyOff, Detail: "the mail module is off"},
			{ID: "getCoreAddon", Kind: "core.addon", Reason: whyExcused, Detail: unfilled["core.addon"]},
			{ID: "getJob", Reason: whyEmpty, Detail: "/api/v1/jobs is empty"},
			{ID: "getUpload", Reason: whyUnresolved, Detail: "no list gives {upload}"},
		},
		Outside: []string{"exportAudit"},
	}
	latency.Slowest = latency.Operations[0]
	r := newReport("/repo/bin/racksail")
	r.Scenarios = []ScenarioResult{
		{
			Name: "core", Title: "every module off", Data: "3 admins and 25 accounts",
			Checks: []Check{
				startCheck("start-up, fresh", 900*time.Millisecond, []string{"network.firewall"}),
				jobsCheck([]failedJob{archiveJob(archiveError(t, "data/web/cust001.example.com.tar.zst", "data/mail/box0@cust001.example.com.tar"))}, sampleFaults),
				startCheck("start-up, with its data", 6*time.Second, nil),
				latencyCheck(latency),
				coverageCheck(latency),
				memoryCheck(MemoryResult{Samples: []int64{90 << 20}, Median: 90 << 20, Method: "physical footprint", Why: "not Linux"}, 80<<20),
			},
			Latency: &latency,
		},
	}
	return r
}

func TestReportSaysWhatWasMissedAndWhatWasntTimed(t *testing.T) {
	r := sampleReport(t)
	missed := r.Missed()
	if len(missed) != 3 || !strings.Contains(missed[0], "core, start-up, with its data: 6.00 s of a 5.00 s budget") ||
		!strings.Contains(missed[1], "core, list and get, 95th percentile: 120.0 ms") || !strings.Contains(missed[2], "core, list and get, coverage: 1 missed") {
		t.Errorf("missed = %v", missed)
	}
	text := r.Text()
	for _, want := range []string{
		"core: every module off\n  data: 3 admins and 25 accounts\n",
		"OVER BUDGET",
		"reported",
		"start-up, fresh: it answered that these health checks failed: network.firewall",
		"0 failed, 1 through known faults",
		"data, jobs: failed through known faults, which don't fail the run: Make an archive of the account (backups.archive, job_1)",
		"not held to the budget: not Linux",
		"list and get, coverage: timed 2 of the 10 lists and gets in the catalog; missed getCoreUser",
		"over budget: listJobs (/api/v1/jobs), 120.0 ms at the 95th percentile, 130.0 ms at most, after 125.0 ms the first time\n",
		"timed again: getCoreAccount (/api/v1/core/accounts/{id}), 140.0 ms at the 95th percentile the first time, 4.0 ms the second\n",
		"MISSED: getCoreUser, of core.user: it had nothing to get, though its module is on",
		"not timed, they ask beyond the server: getWebSiteDns (it asks outside name servers)",
		"not timed, programs read them rather than screens: getMonitoringPrometheus (a Prometheus server scrapes it; no screen reads it)",
		"not timed, their modules are off: 2 reads",
		"not timed, the data leaves their kinds empty: getCoreAddon (core.addon: " + unfilled["core.addon"] + ")",
		"not timed, nothing to read: getJob (/api/v1/jobs is empty)",
		"not timed, they need parameters the data doesn't give: getUpload (no list gives {upload})",
		"not lists or gets, so not held to the budget: 1 reads, exportAudit",
		"3 budgets missed.",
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
	r := sampleReport(t)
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
	l := back.Scenarios[0].Latency
	if len(back.Scenarios) != 1 || l.Operations[0].P95 != 120*time.Millisecond || l.Operations[1].First != 140*time.Millisecond || back.Binary != r.Binary ||
		len(l.Untimed) != 8 || l.Untimed[0].Reason != whyMissing || !l.Untimed[0].Missed() {
		t.Errorf("report.json = %s", data)
	}
	text, err := os.ReadFile(filepath.Join(dir, "report.txt"))
	if err != nil || string(text) != r.Text() {
		t.Errorf("report.txt = %q, %v", text, err)
	}
}
