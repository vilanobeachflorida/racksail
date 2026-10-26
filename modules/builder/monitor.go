package builder

import (
	"context"
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func errorDef(code i18n.Code, message string) *i18n.Def {
	return i18n.Define(code, http.StatusServiceUnavailable, message)
}

// monitor gives monitoring what the builder runs: the builds compiling
// now, each a transient unit, and the builder's own numbers.
type monitor struct{ m *Module }

var _ capabilities.MonitoringTargets = monitor{}

// Targets implements capabilities.MonitoringTargets.
func (mo monitor) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	var out []capabilities.MonitoringTarget
	// Recipes that share a build share its unit, which is watched once.
	seen := map[string]bool{}
	q := store.Query{Kind: Recipe.Name(), Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			obj, err := Recipe.Decode(r)
			if err != nil {
				return nil, err
			}
			b := obj.Status.Build
			if b == nil || b.State != BuildRunning || !ValidHash(b.Hash) || seen[b.Hash] {
				continue
			}
			seen[b.Hash] = true
			out = append(out, capabilities.MonitoringTarget{
				Name: "Build of " + recipeTitle(obj.Spec.Content()), Resource: obj.ID, Kind: Recipe.Name(), Scope: obj.Scope,
				Units: []string{buildUnit(b.Hash)},
			})
		}
		if page.Next == "" {
			return out, nil
		}
		q.Cursor = page.Next
	}
}

// Collect implements capabilities.MonitoringTargets: how many builds ran
// and failed since the panel started, and what the cache holds.
func (mo monitor) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	m := mo.m
	out := []capabilities.MetricSample{
		{Name: "racksail_builder_builds_started_total", Help: "Builds started on this server since the panel started.", Counter: true, Value: float64(m.counters.started.Load())},
		{Name: "racksail_builder_builds_succeeded_total", Help: "Builds that succeeded since the panel started.", Counter: true, Value: float64(m.counters.succeeded.Load())},
		{Name: "racksail_builder_builds_failed_total", Help: "Builds that failed since the panel started.", Counter: true, Value: float64(m.counters.failed.Load())},
		{Name: "racksail_builder_cleanups_total", Help: "Cleanups of the build cache since the panel started.", Counter: true, Value: float64(m.counters.cleanups.Load())},
	}
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return out, nil
	}
	inv, err := CacheInventory.Call(ctx, svc.Agent, CacheInput{}, agent.CallOptions{})
	if err != nil {
		return out, err
	}
	perRuntime := map[string]float64{}
	for _, b := range inv.Bundles {
		perRuntime[b.Runtime]++
	}
	out = append(out,
		capabilities.MetricSample{Name: "racksail_builder_cache_bytes", Help: "What the build cache takes on disk.", Value: float64(inv.Bytes)},
		capabilities.MetricSample{Name: "racksail_builder_roots", Help: "Build roots on this server.", Value: float64(len(inv.Roots))},
	)
	for _, rt := range runtimeNames {
		out = append(out, capabilities.MetricSample{Name: "racksail_builder_bundles", Help: "Builds in the cache, by runtime.",
			Labels: map[string]string{"runtime": rt}, Value: perRuntime[rt]})
	}
	return out, nil
}
