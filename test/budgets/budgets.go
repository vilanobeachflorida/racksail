package main

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The budgets every scenario is held to. Decision R5 sets the idle memory
// targets, in MiB as the QEMU harness reads them, and principle 8 has every
// screen answer in under 100 ms, which the operations behind it can only do
// in less. The start-up budget is the harness's own: the panel answers
// within it, on a fresh data directory and again with the data it keeps.
const (
	latencyBudget = 100 * time.Millisecond
	startBudget   = 5 * time.Second
)

// Data is how much a scenario is filled with before it is measured: admins
// at the server's level, and accounts, each with its owner, its sites and
// what it has in the other modules that are on (seed.go).
type Data struct {
	Admins          int
	Accounts        int
	SitesPerAccount int
}

func (d Data) String() string {
	s := fmt.Sprintf("%d accounts with an owner each, %d admins", d.Accounts, d.Admins)
	if d.SitesPerAccount > 0 {
		s += fmt.Sprintf(", %d sites", d.Accounts*d.SitesPerAccount)
	}
	return s
}

// Scenario is a state of the panel the budgets are measured in.
type Scenario struct {
	Name  string
	Title string
	// Modules are turned on before the data goes in; All turns every module
	// on.
	Modules []string
	All     bool
	Data    Data
	// Memory is the idle memory budget, in bytes.
	Memory int64
}

// scenarios all have the same admins and accounts, so what sets them apart
// is what the modules that are on add to them.
var scenarios = []Scenario{
	{
		Name:   "core",
		Title:  "a fresh install, every module off but the network, which is always on",
		Data:   Data{Admins: 3, Accounts: 100},
		Memory: 100 << 20,
	},
	{
		Name:    "web",
		Title:   "web hosting on, the other modules off",
		Modules: []string{"web"},
		Data:    Data{Admins: 3, Accounts: 100, SitesPerAccount: 3},
		Memory:  250 << 20,
	},
	{
		Name:   "everything",
		Title:  "every module on",
		All:    true,
		Data:   Data{Admins: 3, Accounts: 100, SitesPerAccount: 3},
		Memory: 500 << 20,
	},
}

func scenarioNamed(name string) (Scenario, bool) {
	for _, s := range scenarios {
		if s.Name == name {
			return s, true
		}
	}
	return Scenario{}, false
}

func scenarioNames() []string {
	names := make([]string, len(scenarios))
	for i, s := range scenarios {
		names[i] = s.Name
	}
	return names
}

// Check is one budget and what was measured against it. A check that isn't
// enforced is reported without failing the run, as memory measured on a
// system other than Linux is.
type Check struct {
	What     string `json:"what"`
	Measured string `json:"measured"`
	Budget   string `json:"budget"`
	Passed   bool   `json:"passed"`
	Enforced bool   `json:"enforced"`
	Detail   string `json:"detail,omitempty"`
}

// Missed says whether the check fails the run.
func (c Check) Missed() bool { return c.Enforced && !c.Passed }

// startCheck holds a start to its budget, and says which health checks
// failed when the panel first answered, which don't fail the budget.
func startCheck(what string, took time.Duration, failing []string) Check {
	c := Check{
		What: what, Measured: seconds(took), Budget: seconds(startBudget),
		Passed: took < startBudget, Enforced: true,
	}
	if len(failing) > 0 {
		c.Detail = "it answered that these health checks failed: " + strings.Join(failing, ", ")
	}
	return c
}

func memoryCheck(m MemoryResult, budget int64) Check {
	c := Check{
		What: "memory, idle", Measured: mib(m.Median), Budget: mib(budget),
		Passed: m.Median < budget, Enforced: m.Enforced,
		Detail: m.Method + ", median of " + m.samples(),
	}
	if !m.Enforced {
		c.Detail += "; not held to the budget: " + m.Why
	}
	return c
}

func latencyCheck(l LatencyResult) Check {
	c := Check{
		What: "list and get, 95th percentile", Budget: millis(latencyBudget), Enforced: true,
		Passed: l.Slowest.P95 < latencyBudget,
	}
	c.Measured = millis(l.Slowest.P95)
	c.Detail = fmt.Sprintf("the slowest of %d operations, %s", len(l.Operations), l.Slowest.ID)
	if l.Slowest.ID == "" {
		c.Detail = "no operations were measured"
		c.Passed = false
	}
	return c
}

// coverageCheck holds the latency round to every list and get with
// something to read: a kind's get or history that couldn't be timed though
// its module is on, unless the data leaves the kind empty on purpose, and
// a read that answered with an error, fail the run.
func coverageCheck(l LatencyResult) Check {
	missed := l.Missed()
	c := Check{
		What: "list and get, coverage", Measured: fmt.Sprintf("%d missed", len(missed)), Budget: "0 missed",
		Passed: len(missed) == 0, Enforced: true,
		Detail: fmt.Sprintf("timed %d of the %d lists and gets in the catalog", len(l.Operations), len(l.Operations)+len(l.Untimed)),
	}
	if len(missed) > 0 {
		names := make([]string, len(missed))
		for i, u := range missed {
			names[i] = u.ID + " (" + u.Detail + ")"
		}
		c.Detail += "; missed " + strings.Join(names, ", ")
	}
	return c
}

// fault is a fault of the product's own, not fixed yet, that jobs the data
// starts fail through: a job of Type whose error, as racksail dev logs it,
// is Error from start to end. A job only says that something went wrong on
// the server, so the type alone would excuse any failure of such a job,
// and an error that also holds another problem isn't excused either.
type fault struct {
	Type  string
	Error *regexp.Regexp
	Why   string
}

// faults are the faults the run reports the jobs of without failing on
// them; any other job that fails fails it, since the data is then short of
// what the report says it holds.
var faults = []fault{{
	Type: "backups.archive",
	// The archive job's check of its manifest, which finds nothing wrong
	// but mailboxes' data named with an @.
	Error: regexp.MustCompile(`^the archive's manifest: the document doesn't match the archive schema: jsonschema validation failed with '[^'\n]*'` +
		`(\n- at '/contents/[0-9]+/path': 'data/mail/[^'/@\n]+@[^'/\n]+\.tar' does not match pattern '[^'\n]*')+$`),
	Why: "the mail module names each mailbox's data in an account's archive by the mailbox's address, " +
		"and the archive schema's paths can't have an @, so archiving an account with mailboxes fails",
}}

// knownFault returns the fault a failed job failed through, if any.
func knownFault(j failedJob) (fault, bool) {
	for _, f := range faults {
		if f.Type == j.Type && j.Logged != "" && f.Error.MatchString(j.Logged) {
			return f, true
		}
	}
	return fault{}, false
}

// jobsCheck holds the data to every job it started succeeding, but those
// that failed through one of the faults.
func jobsCheck(failed []failedJob) Check {
	var unknown, known []string
	for _, j := range failed {
		f, ok := knownFault(j)
		switch {
		case ok:
			known = append(known, j.String()+", through a known fault: "+f.Why)
		case j.Logged != "":
			unknown = append(unknown, j.String()+" (racksail dev logged: "+strings.ReplaceAll(j.Logged, "\n", " ")+")")
		default:
			unknown = append(unknown, j.String())
		}
	}
	c := Check{
		What: "data, jobs", Measured: fmt.Sprintf("%d failed", len(unknown)), Budget: "0 failed",
		Passed: len(unknown) == 0, Enforced: true,
	}
	var details []string
	if len(unknown) > 0 {
		details = append(details, "failed: "+strings.Join(unknown, "; "))
	}
	if len(known) > 0 {
		c.Measured += fmt.Sprintf(", %d through known faults", len(known))
		details = append(details, "failed through known faults, which don't fail the run: "+strings.Join(known, "; "))
	}
	if len(details) > 0 {
		c.Detail = strings.Join(details, "; ") + "; racksail dev's log says more"
	}
	return c
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.2f s", d.Seconds()) }

func millis(d time.Duration) string {
	return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
}

func mib(n int64) string { return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20)) }
