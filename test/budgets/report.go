package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"
)

// Report is a run of the harness.
type Report struct {
	Started   time.Time        `json:"started"`
	Binary    string           `json:"binary"`
	System    string           `json:"system"`
	CPUs      int              `json:"cpus"`
	Scenarios []ScenarioResult `json:"scenarios"`
	// Stopped says why the run ended before it measured everything.
	Stopped string `json:"stopped,omitempty"`
}

func newReport(binary string) *Report {
	return &Report{
		Started: time.Now().UTC(), Binary: binary,
		System: runtime.GOOS + "/" + runtime.GOARCH, CPUs: runtime.NumCPU(),
	}
}

// Missed names the budgets the run missed.
func (r *Report) Missed() []string {
	var missed []string
	for _, s := range r.Scenarios {
		for _, c := range s.Checks {
			if c.Missed() {
				missed = append(missed, fmt.Sprintf("%s, %s: %s of a %s budget", s.Name, c.What, c.Measured, c.Budget))
			}
		}
	}
	return missed
}

// Text is the report as people read it: each scenario's checks, then what
// went over or wasn't measured.
func (r *Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Racksail's budgets, measured %s on %s with %d CPUs\n", r.Started.Format(time.RFC3339), r.System, r.CPUs)
	for _, s := range r.Scenarios {
		fmt.Fprintf(&b, "\n%s: %s\n  data: %s\n", s.Name, s.Title, s.Data)
		w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, c := range s.Checks {
			verdict := "ok"
			switch {
			case !c.Enforced:
				verdict = "reported"
			case !c.Passed:
				verdict = "OVER BUDGET"
			}
			fmt.Fprintf(w, "  %s\t%s\tbudget %s\t%s\n", c.What, c.Measured, c.Budget, verdict)
		}
		w.Flush()
		for _, c := range s.Checks {
			if c.Detail != "" {
				fmt.Fprintf(&b, "  %s: %s\n", c.What, c.Detail)
			}
		}
		if s.Latency != nil {
			for _, t := range s.Latency.Over(latencyBudget) {
				fmt.Fprintf(&b, "  over budget: %s (%s), %s at the 95th percentile, %s at most\n", t.ID, t.Path, millis(t.P95), millis(t.Max))
			}
			if len(s.Latency.Skipped) > 0 {
				fmt.Fprintf(&b, "  not timed, they need parameters: %s\n", strings.Join(s.Latency.Skipped, ", "))
			}
			if len(s.Latency.Empty) > 0 {
				fmt.Fprintf(&b, "  gets not timed, their kinds had nothing to get: %d\n", len(s.Latency.Empty))
			}
		}
	}
	missed := r.Missed()
	switch {
	case r.Stopped != "":
		fmt.Fprintf(&b, "\nThe run stopped before it measured everything: %s\n", r.Stopped)
	case len(missed) > 0:
		fmt.Fprintf(&b, "\n%d budgets missed.\n", len(missed))
	default:
		b.WriteString("\nEvery budget held.\n")
	}
	return b.String()
}

// Write saves the report to dir as report.txt and report.json.
func (r *Report) Write(dir string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "report.txt"), []byte(r.Text()), 0o644)
}
