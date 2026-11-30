package main

import (
	"fmt"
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

// Data is what a scenario is filled with before it is measured: admins at
// the server's level, and accounts, each with its owner and its sites.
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

var scenarios = []Scenario{
	{
		Name:   "core",
		Title:  "a fresh install, every module off but the network, which is always on",
		Data:   Data{Admins: 3, Accounts: 25},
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

func startCheck(what string, took time.Duration) Check {
	return Check{
		What: what, Measured: seconds(took), Budget: seconds(startBudget),
		Passed: took < startBudget, Enforced: true,
	}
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

func seconds(d time.Duration) string { return fmt.Sprintf("%.2f s", d.Seconds()) }

func millis(d time.Duration) string {
	return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
}

func mib(n int64) string { return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20)) }
