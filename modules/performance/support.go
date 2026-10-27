package performance

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// monitoring gives the monitoring module what the performance module
// measures. It runs nothing of its own that lasts: capacity tests and image
// runs are units that end, and an object cache's server is the databases
// module's to list.
type monitoring struct{ m *Module }

var _ capabilities.MonitoringTargets = (*monitoring)(nil)

// Targets implements capabilities.MonitoringTargets.
func (mo *monitoring) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	return nil, nil
}

// metricExports are the measurements given to monitoring, by the name it
// keeps them under and how they scale.
var metricExports = []struct {
	metric, name, help string
	scale              float64
}{
	{mTimeP95, "racksail_performance_response_time_p95_ms", "The 95th percentile time the application took to answer, in milliseconds", 1},
	{mWorkersActive, "racksail_performance_php_workers_busy", "PHP workers answering a request when last measured", 1},
	{mWorkersLimit, "racksail_performance_php_workers", "PHP workers a site may run", 1},
	{mSaturated, "racksail_performance_php_saturated", "Times every PHP worker was busy in the last round", 1},
	{mOPcacheHitRate, "racksail_performance_opcache_hit_ratio", "The share of the OPcache's lookups it answered", 0.01},
	{mPageHitRate, "racksail_performance_page_cache_hit_ratio", "The share of the page cache's lookups it answered", 0.01},
	{mBufferHitRate, "racksail_performance_db_buffer_hit_ratio", "The share of a SQL server's reads its buffer answered", 0.01},
	{mConnections, "racksail_performance_db_connections", "A database server's connections when last measured", 1},
	{mCacheHitRate, "racksail_performance_cache_hit_ratio", "The share of a key-value cache's lookups it answered", 0.01},
}

// Collect implements capabilities.MonitoringTargets: the latest
// measurements of each target, its suggestions, and the module's own
// counts.
func (mo *monitoring) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	m := mo.m
	rounds, failures, targetFailures, _, _, _ := m.stats.snapshot()
	out := []capabilities.MetricSample{
		{Name: "racksail_performance_rounds_total", Help: "Rounds of measuring sites and database servers", Counter: true, Value: float64(rounds)},
		{Name: "racksail_performance_round_failures_total", Help: "Rounds in which nothing could be measured", Counter: true, Value: float64(failures)},
		{Name: "racksail_performance_target_failures_total", Help: "Measurements of a site or a server that failed", Counter: true, Value: float64(targetFailures)},
	}
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return out, nil
	}
	data := m.store()
	all, err := data.AllFindings(ctx)
	if err != nil {
		return nil, err
	}
	since := m.now().Add(-2 * m.settings(ctx).interval())
	for _, id := range sortedKeys(all) {
		f := all[id]
		labels := map[string]string{"target": string(id)}
		counts := map[string]int{}
		for _, s := range f.Suggestions {
			counts[s.Severity]++
		}
		for _, sev := range []string{SeverityHigh, SeverityMedium, SeverityLow, SeverityInfo} {
			out = append(out, capabilities.MetricSample{
				Name: "racksail_performance_suggestions", Help: "Suggestions the rules make for a site or a server, by severity",
				Labels: map[string]string{"target": string(id), "severity": sev}, Value: float64(counts[sev]), Resource: id,
			})
		}
		series, err := data.Series(ctx, id, since)
		if err != nil {
			return nil, err
		}
		latest, ok := series.Latest()
		if !ok {
			continue
		}
		for _, e := range metricExports {
			if v, ok := latest.Values[e.metric]; ok {
				out = append(out, capabilities.MetricSample{Name: e.name, Help: e.help, Labels: labels, Value: round(v*e.scale*10000) / 10000, Resource: id})
			}
		}
	}
	return out, nil
}

// HealthChecks implements modules.HealthProvider: measuring keeps going.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{{
		Name: "measuring",
		Check: func(ctx context.Context, svc *modules.Services) error {
			_, _, _, last, lastOK, lastErr := m.stats.snapshot()
			if last.IsZero() {
				// Nothing was measured yet, as right after the module starts.
				return nil
			}
			every := m.settings(ctx).interval()
			now := m.now()
			switch {
			case lastErr != "" && now.Sub(lastOK) > 3*every:
				return fmt.Errorf("measuring sites and database servers has failed for %s: %s", now.Sub(lastOK).Round(time.Minute), lastErr)
			case now.Sub(last) > 3*every+m.firstWait:
				return fmt.Errorf("nothing was measured for %s", now.Sub(last).Round(time.Minute))
			}
			return nil
		},
	}}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Description: "Performance measures every site and database server every few minutes: PHP-FPM's pool, the OPcache, what the edge answered and how fast, " +
			"database statistics and cache hit rates. Rules turn the measurements into suggestions with their evidence and expected impact; " +
			"listPerformanceSuggestions lists them and applyPerformanceSuggestion applies one as a change set with a before-and-after comparison. " +
			"getPerformanceTarget shows a site's or a server's measurements and slow requests, and getPerformanceDefaults the measured defaults.",
			Examples: []string{"Why is example.com slow?", "What does performance suggest for the main database server?", "Apply the suggestion to raise PHP workers"}},
		{Kind: Profile.Name(), Description: "How one site or database server is treated: rules to leave out, when a request counts as slow, auto-tune with its bounds, and whether a change that measures worse is rolled back on its own or left to you.",
			Examples: []string{"Let auto-tune raise PHP workers of example.com up to 20", "Stop suggesting the page cache for the shop", "Ask me before rolling back changes to the main server"}},
		{Kind: Preset.Name(), Description: "Measured settings for WordPress, WooCommerce, Laravel or Magento applied to a site, within its account's plan. Install the module's presets through installCatalogItem with module performance; removing a preset puts back what it replaced.",
			Examples: []string{"Apply the WooCommerce preset to the shop", "Remove the preset from example.com"}},
		{Kind: Comparison.Name(), Description: "A change measured before and after. Once its window ends it is better, unchanged, worse or inconclusive; a worse one is rolled back on its own unless its rollback is left to you.",
			Examples: []string{"Did raising PHP workers help?", "What changed on the main server this week?"}},
		{Kind: Comparison.Name(), Action: "roll_back", Description: "Puts back the settings a change replaced, those that still hold its values, and removes what it made, such as an object cache.",
			Examples: []string{"Roll back the last change to example.com"}},
		{Kind: Comparison.Name(), Action: "keep", Description: "Keeps a change that measured worse, when its rollback is left to you.",
			Examples: []string{"Keep the change to the OPcache"}},
		{Kind: CapacityTest.Name(), Action: "run", Description: "Loads one of the account's own sites through the edge on this server, step by step, and reports the most requests a second it answers within the response time and error thresholds. Visitors share the site with the test.",
			Examples: []string{"How many visitors can example.com take?", "Run a capacity test of /shop with up to 100 requests at once"}},
		{Kind: ObjectCache.Name(), Description: "A Valkey or Memcached server of a site's own, which its app reaches on a socket. The account's plan must include the object cache.",
			Examples: []string{"Give example.com an object cache", "How well does the shop's object cache work?"}},
		{Kind: ImageOptimization.Name(), Action: "run", Description: "Makes a site's JPEG and PNG images smaller without changing them, unless lossy recompression is on, and can write WebP copies.",
			Examples: []string{"Optimize the images of example.com", "Optimize the shop's images every week"}},
	}
}

// InboxSources implements modules.InboxProvider: what measured high, and
// changes that made things worse and wait for a decision.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.use(svc)
	return []inbox.Registration{
		{Name: "performance.suggestions", Owner: moduleID, Source: inbox.SourceFunc(m.suggestionItems)},
		{Name: "performance.comparisons", Owner: moduleID, Source: inbox.SourceFunc(m.comparisonItems)},
	}
}

// suggestionItems are the targets with a high suggestion, one item each.
func (m *Module) suggestionItems(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
	svc := m.services()
	if svc == nil || svc.Store == nil || !q.All && len(q.Scopes) == 0 {
		return nil, nil
	}
	all, err := m.store().AllFindings(ctx)
	if err != nil {
		return nil, err
	}
	var out []inbox.Item
	for _, id := range sortedKeys(all) {
		f := all[id]
		var high []Suggestion
		for _, s := range f.Suggestions {
			if s.Severity == SeverityHigh {
				high = append(high, s)
			}
		}
		if len(high) == 0 {
			continue
		}
		r, err := svc.Store.Get(ctx, id)
		if err != nil || r.Deleted() || !q.All && !slices.Contains(q.Scopes, r.Scope) {
			continue
		}
		first := high[0]
		meta := r.Meta
		out = append(out, inbox.Item{
			ID: "performance.suggestions." + string(id), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
			Code: "performance_suggestions", Params: map[string]string{"target": first.TargetName, "title": first.Title, "count": strconv.Itoa(len(high))},
			Title:   first.Title + ", for " + first.TargetName,
			Message: "Performance found something that slows it down, with what to change and what to expect.",
			Time:    f.At, Subject: id, Kind: r.Kind, Scope: r.Scope,
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "See the suggestions", Target: string(id)}},
			Version: first.ID + "." + strconv.Itoa(len(high)), Access: inbox.Access{Resource: &meta},
		})
	}
	return out, nil
}

// comparisonItems are the changes that measured worse and wait for
// someone to keep them or roll them back.
func (m *Module) comparisonItems(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
	svc := m.services()
	if svc == nil || svc.Store == nil || !q.All && len(q.Scopes) == 0 {
		return nil, nil
	}
	query := store.Query{Scopes: scopesOf(q), Limit: store.MaxLimit}
	var out []inbox.Item
	for {
		list, next, err := Comparison.List(ctx, svc.Store, query)
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			if c.Deleted() || !c.Status.Waiting || c.Spec.RolledBack != nil || c.Spec.Kept {
				continue
			}
			meta := c.Meta
			when := c.CreatedAt
			if c.Status.Decided != nil {
				when = *c.Status.Decided
			}
			out = append(out, inbox.Item{
				ID: "performance.worse." + string(c.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
				Code: "performance_worse", Params: map[string]string{"title": c.Spec.Title},
				Title:   c.Spec.Title + " made things worse",
				Message: "Its comparison measured it worse than before. Keep it or roll it back.",
				Time:    when, Subject: c.ID, Kind: Comparison.Name(), Scope: c.Scope,
				Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "See the comparison", Target: string(c.ID)}},
				Version: "worse", Access: inbox.Access{Resource: &meta},
			})
		}
		if next == "" {
			return out, nil
		}
		query.Cursor = next
	}
}

// scopesOf lists what an inbox query covers; nil for everything.
func scopesOf(q inbox.Query) []store.Scope {
	if q.All {
		return nil
	}
	return q.Scopes
}

// PlanTransition implements modules.TransitionPlanner. Turning the module
// off leaves what its resources changed in place, as settings of the sites
// and servers they tuned, and stops measuring; removing it removes the
// script the OPcache's statistics are read with.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	if !req.Remove {
		return reconcile.Plan{}, nil
	}
	return reconcile.Plan{Steps: []agent.Step{
		agent.RemovePath.Titled("Remove the performance module's files", agent.RemovePathInput{Path: statusScriptDir, Recursive: true}),
	}}, nil
}
