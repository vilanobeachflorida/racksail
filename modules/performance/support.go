package performance

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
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

// Hints implements modules.HintProvider. The assistant's brief holds the
// hints of the kinds of the tools it offers, so each names the operations
// of its kind, the one-click page cache's under the sites it is for.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Profile.Name(), Description: "Performance measures every site and database server every few minutes: PHP-FPM's pool, the OPcache, what the edge answered and how fast, " +
			"database statistics and cache hit rates. Rules turn the measurements into suggestions with their evidence and expected impact; " +
			"listPerformanceSuggestions lists them and applyPerformanceSuggestion applies one as a change set with a before-and-after comparison. " +
			"getPerformanceTarget shows a site's or a server's measurements and slow requests, measurePerformanceTarget measures one now rather than " +
			"at the next round, at most once a minute each, and getPerformanceDefaults shows the measured defaults new sites and servers get.",
			Examples: []string{"Why is example.com slow?", "What does performance suggest for the main database server?", "Measure the shop again now"}},
		{Kind: Profile.Name(), Description: "How one site or database server is treated: rules to leave out, when a request counts as slow, auto-tune with its bounds, and whether a change that measures worse is rolled back on its own or left to you.",
			Examples: []string{"Let auto-tune raise PHP workers of example.com up to 20", "Stop suggesting the page cache for the shop", "Ask me before rolling back changes to the main server"}},
		{Kind: Preset.Name(), Description: "Measured settings for WordPress, WooCommerce, Laravel or Magento applied to a site, within its account's plan. listPerformanceAppPresets lists the presets " +
			"the module ships with the settings each gives; install one through installCatalogItem with module performance, and removing a preset puts back what it replaced.",
			Examples: []string{"Apply the WooCommerce preset to the shop", "Which settings does the Laravel preset give?", "Remove the preset from example.com"}},
		{Kind: Comparison.Name(), Description: "A change measured before and after, which applyPerformanceSuggestion makes with each suggestion it applies. Once its window ends it is better, " +
			"unchanged, worse or inconclusive; a worse one is rolled back on its own unless its rollback is left to you.",
			Examples: []string{"Apply the suggestion to raise PHP workers", "Did raising PHP workers help?", "What changed on the main server this week?"}},
		{Kind: Comparison.Name(), Action: "roll_back", Description: "Puts back the settings a change replaced, those that still hold its values, and removes what it made, such as an object cache.",
			Examples: []string{"Roll back the last change to example.com"}},
		{Kind: Comparison.Name(), Action: "keep", Description: "Keeps a change that measured worse, when its rollback is left to you.",
			Examples: []string{"Keep the change to the OPcache"}},
		{Kind: CapacityTest.Name(), Action: "run", Description: "Loads one of the account's own sites through the edge on this server, step by step, and reports the most requests a second it answers within the response time and error thresholds. Visitors share the site with the test.",
			Examples: []string{"How many visitors can example.com take?", "Run a capacity test of /shop with up to 100 requests at once"}},
		{Kind: ObjectCache.Name(), Description: "A Valkey or Memcached server of a site's own, which its app reaches on a socket; addPerformanceObjectCache gives a site one in a single step. " +
			"The account's plan must include the object cache.",
			Examples: []string{"Give example.com an object cache", "How well does the shop's object cache work?"}},
		{Kind: ImageOptimization.Name(), Action: "run", Description: "Makes a site's JPEG and PNG images smaller without changing them, unless lossy recompression is on, and can write WebP copies. " +
			"optimizePerformanceImages sets it up for a site, or changes how it runs, and runs it now.",
			Examples: []string{"Optimize the images of example.com", "Optimize the shop's images every week"}},
		{Kind: kindSite, Description: "While performance is on, turnOnPerformancePageCache turns on the edge's page cache for a PHP site with the settings its app wants: " +
			"the cookies of visitors who are signed in or have a cart, who always reach the site, and the pages never cached. The account's plan must " +
			"include the page cache, and the change is measured before and after like any other.",
			Examples: []string{"Turn on the page cache for example.com", "Cache the shop's pages for visitors who aren't signed in"}},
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
		// The item's message says each rule in the person's language, so it
		// gets every value any of them names; the English title is for
		// rules the panel doesn't know yet.
		params := map[string]string{"rule": selector(first.Rule), "target": first.TargetName, "title": first.Title, "count": strconv.Itoa(len(high))}
		for _, k := range []string{"from", "to", "share", "server"} {
			params[k] = first.Params[k]
		}
		out = append(out, inbox.Item{
			ID: "performance.suggestions." + string(id), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
			Code: "suggestions", Params: params,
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
			target := c.Spec.Params["site"]
			if t, err := readTarget(ctx, svc.Store, c.Spec.Target); err == nil {
				target = t.name()
			}
			params := worseParams(c, target)
			out = append(out, inbox.Item{
				ID: "performance.worse." + string(c.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
				Code: "worse", Params: params,
				Title:   worseTitle(params),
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

// worseParams are the values a change that made things worse is said
// with: what kind of change it was and the values its title names, so the
// panel says it in the person's language, and the title itself for a
// change a person named.
func worseParams(c *comparisonObj, target string) map[string]string {
	p := c.Spec.Params
	what := "change"
	switch {
	case c.Spec.Source == SourcePreset && p["app"] != "":
		what = "preset"
	case c.Spec.Source == SourceOneClick && (c.Spec.Rule == "page-cache" || c.Spec.Rule == "object-cache"):
		what = selector(c.Spec.Rule)
	case c.Spec.Rule != "" && c.Spec.Source != SourceManual:
		what = "rule"
		for _, k := range worseValues[c.Spec.Rule] {
			if p[k] == "" {
				what = "change"
			}
		}
	case c.Spec.Source == SourceManual:
		what = "manual"
	}
	if target == "" {
		target = string(c.Spec.Target)
	}
	return map[string]string{"what": what, "rule": selector(c.Spec.Rule), "target": target, "title": c.Spec.Title,
		"app": appTitle(p["app"]), "from": p["from"], "to": p["to"], "server": p["server"]}
}

// worseValues are the values a rule's words for a change that made things
// worse name; a comparison that lacks them is said as a change to its
// target.
var worseValues = map[string][]string{
	"php-workers-saturated": {"from", "to"}, "php-workers-idle": {"from", "to"},
	"opcache-memory-full": {"to"}, "opcache-keys-full": {"to"}, "php-memory-tight": {"to"},
	"db-buffer-small": {"server", "to"}, "db-buffer-oversized": {"server", "to"}, "db-memory-default": {"server", "to"},
	"db-connections-near-limit": {"server", "to"}, "db-tmp-disk": {"server", "to"}, "cache-evictions": {"server", "to"},
}

// selector is a rule's name as a message chooses by it, which can't hold
// a hyphen.
func selector(rule string) string { return strings.ReplaceAll(rule, "-", "_") }

// worseTitle says in English that a change made things worse, as the
// panel's message for it does.
func worseTitle(p map[string]string) string {
	target, to, server := p["target"], p["to"], p["server"]
	switch p["what"] {
	case "preset":
		return "The " + p["app"] + " preset on " + target + " made things worse"
	case "page_cache":
		return "Turning on the page cache of " + target + " made things worse"
	case "object_cache":
		return "The object cache of " + target + " made things worse"
	case "manual":
		return p["title"] + " made things worse"
	case "rule":
		switch p["rule"] {
		case "php_workers_saturated":
			return "Raising the PHP workers of " + target + " from " + p["from"] + " to " + to + " made things worse"
		case "php_workers_idle":
			return "Lowering the PHP workers of " + target + " from " + p["from"] + " to " + to + " made things worse"
		case "opcache_off":
			return "Turning on the OPcache of " + target + " made things worse"
		case "opcache_memory_full":
			return "Giving the OPcache of " + target + " " + to + " MB made things worse"
		case "opcache_keys_full":
			return "Letting the OPcache of " + target + " hold " + to + " scripts made things worse"
		case "opcache_revalidate":
			return "No longer checking the scripts of " + target + " for changes made things worse"
		case "php_memory_tight":
			return "Raising the PHP memory limit of " + target + " to " + to + " MB made things worse"
		case "page_cache":
			return "Turning on the page cache of " + target + " made things worse"
		case "object_cache":
			return "The object cache of " + target + " made things worse"
		case "db_buffer_small", "db_buffer_oversized", "db_memory_default":
			return "Giving " + server + " " + to + " MB made things worse"
		case "db_connections_near_limit":
			return "Letting " + server + " take " + to + " connections made things worse"
		case "db_tmp_disk":
			return "Letting " + server + " keep temporary tables of up to " + to + " MB in memory made things worse"
		case "cache_evictions":
			return "Giving the cache " + server + " " + to + " MB made things worse"
		}
	}
	return "A change to " + target + " made things worse"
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
