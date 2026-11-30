package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
)

// operation is an entry of the operations catalog, GET /api/v1/operations.
type operation struct {
	ID        string `json:"id"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Operation string `json:"operation"`
	Stream    bool   `json:"stream"`
}

// reads picks the operations the latency budget covers: every kind's list
// and get, and the other reads the catalog names list or get that take no
// path parameters, such as the jobs and the audit log. Streams never end,
// so they're left out.
func reads(ops []operation) (lists, gets []operation) {
	for _, op := range ops {
		if op.Method != http.MethodGet || op.Stream {
			continue
		}
		params := strings.Count(op.Path, "{")
		switch {
		case op.Operation == "get" && op.Kind != "" && params == 1 && strings.HasSuffix(op.Path, "/{id}"):
			gets = append(gets, op)
		case params > 0:
		case op.Operation == "list", strings.HasPrefix(op.ID, "list"), strings.HasPrefix(op.ID, "get"):
			lists = append(lists, op)
		}
	}
	return lists, gets
}

// Timing is how long one operation took to answer, over every time it was
// called.
type Timing struct {
	ID      string        `json:"id"`
	Path    string        `json:"path"`
	Samples int           `json:"samples"`
	P50     time.Duration `json:"p50"`
	P95     time.Duration `json:"p95"`
	Max     time.Duration `json:"max"`
}

func timingOf(op operation, path string, took []time.Duration) Timing {
	sorted := slices.Clone(took)
	slices.Sort(sorted)
	return Timing{
		ID: op.ID, Path: path, Samples: len(sorted),
		P50: percentile(sorted, 50), P95: percentile(sorted, 95), Max: sorted[len(sorted)-1],
	}
}

// percentile is the nearest-rank percentile of sorted durations.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

// LatencyResult is the latency round of a scenario.
type LatencyResult struct {
	Operations []Timing `json:"operations"`
	Slowest    Timing   `json:"slowest"`
	// Skipped are the reads that can't be called without parameters, with
	// what they answered; Empty, the kinds' gets with nothing to get.
	Skipped []string `json:"skipped,omitempty"`
	Empty   []string `json:"empty,omitempty"`
}

// Over lists the operations over the budget, slowest first.
func (l LatencyResult) Over(budget time.Duration) []Timing {
	var over []Timing
	for _, t := range l.Operations {
		if t.P95 >= budget {
			over = append(over, t)
		}
	}
	slices.SortFunc(over, func(a, b Timing) int { return cmp.Compare(b.P95, a.P95) })
	return over
}

// samplesPerKind is how many resources of each kind are got, each the
// number of times a list is called.
const samplesPerKind = 3

// measureLatency times every read the budget covers, one request at a
// time, after two that warm it up. A kind's get is timed on the first
// resources its list answered with.
func measureLatency(ctx context.Context, p *panel, requests int) (LatencyResult, error) {
	var catalog struct {
		Operations []operation `json:"operations"`
	}
	if err := p.getJSON(ctx, "/api/v1/operations", &catalog); err != nil {
		return LatencyResult{}, err
	}
	lists, gets := reads(catalog.Operations)
	var result LatencyResult
	ids := map[string][]string{}
	for _, op := range lists {
		status, body, err := p.call(ctx, http.MethodGet, op.Path, nil)
		if err != nil {
			return result, err
		}
		switch {
		case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
			result.Skipped = append(result.Skipped, fmt.Sprintf("%s (%d without parameters)", op.ID, status))
			continue
		case status != http.StatusOK:
			return result, fmt.Errorf("GET %s (%s): %d %s", op.Path, op.ID, status, snippet(body))
		}
		if op.Operation == "list" && op.Kind != "" {
			ids[op.Kind] = firstIDs(body, samplesPerKind)
		}
		took, err := timeRequests(ctx, p, op.Path, requests)
		if err != nil {
			return result, fmt.Errorf("%s: %w", op.ID, err)
		}
		result.Operations = append(result.Operations, timingOf(op, op.Path, took))
	}
	for _, op := range gets {
		if len(ids[op.Kind]) == 0 {
			result.Empty = append(result.Empty, op.ID)
			continue
		}
		var took []time.Duration
		for _, id := range ids[op.Kind] {
			path := strings.TrimSuffix(op.Path, "{id}") + id
			t, err := timeRequests(ctx, p, path, requests)
			if err != nil {
				return result, fmt.Errorf("%s: %w", op.ID, err)
			}
			took = append(took, t...)
		}
		result.Operations = append(result.Operations, timingOf(op, op.Path, took))
	}
	for _, t := range result.Operations {
		if t.P95 > result.Slowest.P95 || result.Slowest.ID == "" {
			result.Slowest = t
		}
	}
	log.Printf("  timed %d operations, %d times each; the slowest at the 95th percentile, %s, took %s",
		len(result.Operations), requests, result.Slowest.ID, millis(result.Slowest.P95))
	return result, nil
}

// firstIDs reads the IDs of the first n items of a list.
func firstIDs(body []byte, n int) []string {
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &page) != nil {
		return nil
	}
	var ids []string
	for _, item := range page.Items {
		if item.ID != "" && len(ids) < n {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

// timeRequests calls path twice to warm it up, then n times, timing each
// call until its whole answer is read.
func timeRequests(ctx context.Context, p *panel, path string, n int) ([]time.Duration, error) {
	took := make([]time.Duration, 0, n)
	for i := range n + 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+path, nil)
		if err != nil {
			return nil, err
		}
		start := time.Now()
		resp, err := p.client.Do(req)
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		elapsed := time.Since(start)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET %s: %d", path, resp.StatusCode)
		}
		if i >= 2 {
			took = append(took, elapsed)
		}
	}
	return took, nil
}
