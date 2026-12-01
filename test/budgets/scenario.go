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
// that data, times the reads, lets it settle and measures its memory.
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
	description, err := prepare(ctx, p, s)
	p.stop()
	if err != nil {
		return result, err
	}
	result.Data = description

	p, took, err = startPanel(ctx, binary, dataDir, logPath, false)
	if err != nil {
		return result, err
	}
	defer p.stop()
	result.Checks = append(result.Checks, startCheck("start-up, with its data", took, p.failing))
	log.Printf("  answered %s after starting again with its data", seconds(took))
	if err := p.waitIdle(ctx, workTimeout); err != nil {
		return result, err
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

// prepare turns the scenario's modules on and puts its data in, and says
// what went in.
func prepare(ctx context.Context, p *panel, s Scenario) (string, error) {
	started := time.Now()
	if err := p.waitIdle(ctx, workTimeout); err != nil {
		return "", err
	}
	if err := turnOn(ctx, p, s.Modules, s.All); err != nil {
		return "", err
	}
	description, err := seed(ctx, p, s.Data)
	if err != nil {
		return "", err
	}
	log.Printf("  ready to measure after %s", seconds(time.Since(started)))
	return description, nil
}
