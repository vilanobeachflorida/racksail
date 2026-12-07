package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"
)

// ScenarioResult is what a scenario measured, as checks against the
// budgets.
type ScenarioResult struct {
	Name    string         `json:"name"`
	Title   string         `json:"title"`
	Data    string         `json:"data"`
	Checks  []Check        `json:"checks"`
	Latency *LatencyResult `json:"latency,omitempty"`
	Memory  *MemoryResult  `json:"memory,omitempty"`
}

// runScenario starts the panel on a fresh data directory, turns the
// scenario's modules on and puts its data in, starts the panel again with
// that data, lets it record its metrics, times the reads, lets it settle
// and measures its memory.
func runScenario(ctx context.Context, cfg Config, binary string, s Scenario) (ScenarioResult, error) {
	result := ScenarioResult{Name: s.Name, Title: s.Title, Data: s.Data.String()}
	dataDir, err := os.MkdirTemp("", "racksail-budgets-"+s.Name+"-")
	if err != nil {
		return result, err
	}
	if cfg.Keep {
		log.Printf("  data directory: %s", dataDir)
	} else {
		defer os.RemoveAll(dataDir)
	}
	logPath := filepath.Join(cfg.Out, s.Name+".log")
	if err := os.Remove(logPath); err != nil && !os.IsNotExist(err) {
		return result, err
	}

	p, took, err := startPanel(ctx, binary, dataDir, logPath, true)
	if err != nil {
		return result, err
	}
	result.Checks = append(result.Checks, startCheck("start-up, fresh", took, p.failing))
	log.Printf("  answered %s after starting on a fresh data directory", seconds(took))
	prepared, err := prepare(ctx, p, s)
	p.stop()
	if err != nil {
		return result, err
	}
	// The panel has stopped, so everything it logged is in the file.
	if err := explain(prepared.failed, logPath); err != nil {
		return result, err
	}
	result.Data = prepared.description
	jobs := jobsCheck(prepared.failed, faults)
	if jobs.Detail != "" {
		log.Printf("  %s", jobs.Detail)
	}

	p, took, err = startPanel(ctx, binary, dataDir, logPath, false)
	if err != nil {
		return result, err
	}
	defer p.stop()
	started := time.Now().Add(-took)
	result.Checks = append(result.Checks, jobs, startCheck("start-up, with its data", took, p.failing))
	log.Printf("  answered %s after starting again with its data", seconds(took))
	if err := p.waitIdle(ctx, workTimeout); err != nil {
		return result, err
	}
	// How many series of metrics there are to read grows with the minutes
	// the monitoring module records, so the reads wait for the same number
	// of them in every run.
	waited, err := p.waitRecorded(ctx, recordedMinutes)
	if err != nil {
		return result, err
	}
	if waited {
		log.Printf("  the monitoring module recorded %d minutes' metrics %s after the panel started", recordedMinutes, seconds(time.Since(started)))
		if err := p.waitIdle(ctx, workTimeout); err != nil {
			return result, err
		}
	}

	latency, err := measureLatency(ctx, p, cfg.Requests)
	if err != nil {
		return result, err
	}
	result.Latency = &latency
	result.Checks = append(result.Checks, latencyCheck(latency), coverageCheck(latency))

	memory, err := measureMemory(ctx, p.pid(), cfg.Settle, cfg.Samples, cfg.Every)
	if err != nil {
		return result, err
	}
	result.Memory = &memory
	result.Checks = append(result.Checks, memoryCheck(memory, s.Memory))
	return result, nil
}

// prepared is what went into a scenario: its description, and the jobs
// that failed meanwhile.
type prepared struct {
	description string
	failed      []failedJob
}

// prepare turns the scenario's modules on and puts its data in, and says
// what went in and which jobs failed.
func prepare(ctx context.Context, p *panel, s Scenario) (prepared, error) {
	started := time.Now()
	if err := p.waitIdle(ctx, workTimeout); err != nil {
		return prepared{}, err
	}
	if err := turnOn(ctx, p, s.Modules, s.All); err != nil {
		return prepared{}, err
	}
	description, err := seed(ctx, p, s.Data)
	if err != nil {
		return prepared{}, err
	}
	failed, err := failedJobs(ctx, p)
	if err != nil {
		return prepared{}, err
	}
	log.Printf("  ready to measure after %s", seconds(time.Since(started)))
	return prepared{description: description, failed: failed}, nil
}
