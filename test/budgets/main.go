// Command budgets holds Racksail to its resource and performance budgets.
// It runs racksail dev, the panel with the simulated agent and the edge in
// one process, on a data directory of its own, in three scenarios: the
// core, a fresh install with every module off but the network, which is
// always on; web hosting, with the web module on and the others off; and
// everything, with every module on. Each scenario is filled with realistic
// data through change sets (seed.go): admins, each module's server-wide
// resources, and accounts with their owners and what they have in each
// module that is on. The harness measures
//
//   - whether every job the data started succeeded, but those that failed
//     through a fault it names until it's fixed, by the job's type and the
//     error racksail dev logged for it (budgets.go, joblog.go),
//   - how long the panel takes to answer, started on a fresh data directory
//     and started again with the scenario's data,
//   - how long every list and get operation takes to answer with that data,
//     at the 95th percentile, with the values of their parameters from the
//     panel's own lists, and whether every one the data gives something to
//     read was timed (latency.go),
//   - how much memory the panel holds once it has settled, the median of
//     five samples.
//
// The budgets are decision R5's resource targets in
// docs/architecture/decisions.md, principle 8's screens that answer in
// under 100 ms in docs/architecture/overview.md, and a start-up budget of
// its own (budgets.go). The UI's bundle budgets are held by its build
// (ui/scripts/bundle-budget.mjs and ui/scripts/module-budgets.mjs).
//
//	go run ./test/budgets -binary bin/racksail
//	go run ./test/budgets -binary bin/racksail -scenarios core -settle 30s
//
// The report goes to standard output and, as report.txt and report.json,
// to -out, beside each scenario's log of racksail dev. It exits with 1 when
// a budget is missed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Config is one run of the harness.
type Config struct {
	Binary    string
	Out       string
	Scenarios []Scenario
	// Settle is how long the panel idles before its memory is measured,
	// Samples how many times it is measured, and Every how long each sample
	// takes.
	Settle  time.Duration
	Samples int
	Every   time.Duration
	// Requests is how many times each operation is timed.
	Requests int
	// Keep leaves the data directories in place.
	Keep bool
}

func main() {
	log.SetFlags(log.Ltime)
	log.SetPrefix("budgets: ")
	cfg, err := parseFlags(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, err := run(ctx, cfg)
	if report != nil {
		fmt.Print(report.Text())
		if werr := report.Write(cfg.Out); werr != nil {
			log.Print(werr)
		}
	}
	if err != nil {
		log.Fatal(err)
	}
	if missed := report.Missed(); len(missed) > 0 {
		log.Printf("%d budgets missed: %s", len(missed), strings.Join(missed, "; "))
		os.Exit(1)
	}
}

func parseFlags(args []string) (Config, error) {
	fs := flag.NewFlagSet("budgets", flag.ContinueOnError)
	cfg := Config{}
	var names string
	fs.StringVar(&cfg.Binary, "binary", "bin/racksail", "the racksail binary to measure, built with the UI")
	fs.StringVar(&cfg.Out, "out", "build/budgets", "where the report and racksail dev's logs go")
	fs.StringVar(&names, "scenarios", "core,web,everything", "the scenarios to run, separated by commas")
	fs.DurationVar(&cfg.Settle, "settle", time.Minute, "how long the panel idles before its memory is measured")
	fs.IntVar(&cfg.Samples, "samples", 5, "how many times memory is measured; the median counts")
	fs.DurationVar(&cfg.Every, "every", 10*time.Second, "how long each memory sample takes")
	fs.IntVar(&cfg.Requests, "requests", 20, "how many times each list and get operation is timed")
	fs.BoolVar(&cfg.Keep, "keep", false, "leave the scenarios' data directories in place")
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	if fs.NArg() > 0 {
		return cfg, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if cfg.Samples < 1 || cfg.Requests < 1 || cfg.Every <= 0 || cfg.Settle < 0 {
		return cfg, errors.New("-samples, -requests and -every must be positive, and -settle can't be negative")
	}
	for _, name := range strings.Split(names, ",") {
		s, ok := scenarioNamed(strings.TrimSpace(name))
		if !ok {
			return cfg, fmt.Errorf("no scenario is called %q; there are %s", name, strings.Join(scenarioNames(), ", "))
		}
		cfg.Scenarios = append(cfg.Scenarios, s)
	}
	return cfg, nil
}

// run measures every scenario in turn. A scenario that can't be measured
// ends the run, with what was measured so far in the report.
func run(ctx context.Context, cfg Config) (*Report, error) {
	binary, err := filepath.Abs(cfg.Binary)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(binary); err != nil {
		return nil, fmt.Errorf("%w; make build builds it with the UI", err)
	}
	if err := os.MkdirAll(cfg.Out, 0o755); err != nil {
		return nil, err
	}
	report := newReport(binary)
	for _, s := range cfg.Scenarios {
		log.Printf("scenario %s: %s", s.Name, s.Title)
		result, err := runScenario(ctx, cfg, binary, s)
		report.Scenarios = append(report.Scenarios, result)
		if err != nil {
			err = fmt.Errorf("scenario %s: %w (racksail dev's log: %s)", s.Name, err, filepath.Join(cfg.Out, s.Name+".log"))
			report.Stopped = err.Error()
			return report, err
		}
	}
	return report, nil
}
