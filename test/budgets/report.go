package main

import (
	"cmp"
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
				fmt.Fprintf(&b, "  over budget: %s (%s), %s at the 95th percentile, %s at most", t.ID, t.Path, millis(t.P95), millis(t.Max))
				if t.First > 0 {
					fmt.Fprintf(&b, ", after %s the first time", millis(t.First))
				}
				b.WriteString("\n")
			}
			for _, t := range s.Latency.TimedAgain() {
				if t.P95 < latencyBudget {
					fmt.Fprintf(&b, "  timed again: %s (%s), %s at the 95th percentile the first time, %s the second\n", t.ID, t.Path, millis(t.First), millis(t.P95))
				}
			}
			writeUntimed(&b, *s.Latency)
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

// writeUntimed tells which reads the latency round didn't time, and why:
// those it should have first, then each reason the data allows.
func writeUntimed(b *strings.Builder, l LatencyResult) {
	list := func(us []Untimed, kinds bool) string {
		names := make([]string, len(us))
		for i, u := range us {
			names[i] = u.ID + " (" + u.Detail + ")"
			if kinds {
				names[i] = u.ID + " (" + u.Kind + ": " + u.Detail + ")"
			}
		}
		return strings.Join(names, ", ")
	}
	for _, u := range l.Missed() {
		fmt.Fprintf(b, "  MISSED: %s, of %s: %s\n", u.ID, cmp.Or(u.Kind, "no kind"), u.Detail)
	}
	if far := l.untimed(whyBeyond); len(far) > 0 {
		fmt.Fprintf(b, "  not timed, they ask beyond the server: %s\n", list(far, false))
	}
	if read := l.untimed(whyScraped); len(read) > 0 {
		fmt.Fprintf(b, "  not timed, programs read them rather than screens: %s\n", list(read, false))
	}
	if off := l.untimed(whyOff); len(off) > 0 {
		fmt.Fprintf(b, "  not timed, their modules are off: %d reads\n", len(off))
	}
	if excused := l.untimed(whyExcused); len(excused) > 0 {
		fmt.Fprintf(b, "  not timed, the data leaves their kinds empty: %s\n", list(excused, true))
	}
	if empty := l.untimed(whyEmpty); len(empty) > 0 {
		fmt.Fprintf(b, "  not timed, nothing to read: %s\n", list(empty, false))
	}
	if unresolved := l.untimed(whyUnresolved); len(unresolved) > 0 {
		fmt.Fprintf(b, "  not timed, they need parameters the data doesn't give: %s\n", list(unresolved, false))
	}
	if len(l.Outside) > 0 {
		fmt.Fprintf(b, "  not lists or gets, so not held to the budget: %d reads, %s\n", len(l.Outside), strings.Join(l.Outside, ", "))
	}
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
