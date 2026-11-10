package performance

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A comparison needs this many measurements on each side of the change
// before it says anything; with fewer, it is inconclusive.
const minCompareSamples = 3

// floors are the least a measurement must move, by its unit, before the
// move counts at all: a page a few milliseconds slower, or errors going
// from none to a fraction of a percent, is noise.
var floors = map[string]float64{"ms": 20, "percent": 1, "count": 1, "per_round": 1, "mb": 1, "rpm": 1, "qps": 1}

// compareMetric compares one measurement before and after a change.
func compareMetric(name string, before, after Series, tolerance float64) MetricResult {
	info, ok := metricInfo[name]
	r := MetricResult{Metric: name, Unit: info.Unit, Outcome: "unknown"}
	b, nb := before.Mean(name)
	a, na := after.Mean(name)
	r.Before = MetricWindow{Value: round(b), Samples: nb}
	r.After = MetricWindow{Value: round(a), Samples: na}
	if len(before) > 0 {
		r.Before.From, r.Before.To = before[0].At, before[len(before)-1].At
	}
	if len(after) > 0 {
		r.After.From, r.After.To = after[0].At, after[len(after)-1].At
	}
	if nb < minCompareSamples || na < minCompareSamples {
		return r
	}
	switch {
	case b != 0:
		r.ChangePercent = round((a - b) / math.Abs(b) * 100)
	case a > 0:
		r.ChangePercent = 100
	case a < 0:
		r.ChangePercent = -100
	}
	if !ok || info.better == Neither || math.Abs(a-b) < floors[info.Unit] || math.Abs(r.ChangePercent) <= tolerance {
		r.Outcome = VerdictUnchanged
		return r
	}
	up := a > b
	if up == (info.better == Higher) {
		r.Outcome = VerdictBetter
	} else {
		r.Outcome = VerdictWorse
	}
	return r
}

// compare judges a change by its measurements: worse when something got
// worse and nothing better, better the other way round, and by the
// measurement the change is about, the first, when both happened.
func compare(series Series, spec ComparisonSpec, started, ends time.Time) ([]MetricResult, string) {
	before := series.Between(started.Add(-spec.window()), started)
	after := series.Between(started, ends.Add(time.Nanosecond))
	var results []MetricResult
	for _, name := range spec.Metrics {
		results = append(results, compareMetric(name, before, after, spec.tolerance()))
	}
	worse := slices.ContainsFunc(results, func(r MetricResult) bool { return r.Outcome == VerdictWorse })
	better := slices.ContainsFunc(results, func(r MetricResult) bool { return r.Outcome == VerdictBetter })
	switch {
	case worse && !better:
		return results, VerdictWorse
	case better && !worse:
		return results, VerdictBetter
	case worse && better:
		for _, r := range results {
			if r.Outcome != "unknown" && r.Outcome != VerdictUnchanged {
				return results, r.Outcome
			}
		}
	}
	if !slices.ContainsFunc(results, func(r MetricResult) bool { return r.Outcome != "unknown" }) {
		return results, VerdictInconclusive
	}
	return results, VerdictUnchanged
}

// worstOf names the measurement that got worse the most, for the reason a
// change is rolled back.
func worstOf(results []MetricResult) (MetricResult, bool) {
	var worst MetricResult
	found := false
	for _, r := range results {
		if r.Outcome == VerdictWorse && (!found || math.Abs(r.ChangePercent) > math.Abs(worst.ChangePercent)) {
			worst, found = r, true
		}
	}
	return worst, found
}

// decideComparisons decides each comparison whose window ended, and rolls
// back on its own a change that made things worse unless its rollback is
// left to a person. The rollback acts for whoever made the change, with
// the access they have now; when that isn't known, or isn't enough, the
// change waits for a person too.
func (m *Module) decideComparisons(ctx context.Context, w *world, now time.Time) {
	svc := m.services()
	data := m.store()
	for _, c := range w.comparisons {
		st := c.Status
		if c.Spec.RolledBack != nil || st.Decided != nil || st.Started == nil || st.Ends == nil || now.Before(*st.Ends) {
			continue
		}
		series, err := data.Series(ctx, c.Spec.Target, st.Started.Add(-c.Spec.window()))
		if err != nil {
			m.log().Warn("reading the measurements of a comparison", "comparison", c.ID, "error", err)
			continue
		}
		results, verdict := compare(series, c.Spec, *st.Started, *st.Ends)
		worse := verdict == VerdictWorse && !c.Spec.Kept
		var actor *auth.Actor
		if worse && c.Spec.automatic() {
			actor = m.rollbackActor(ctx, c)
		}
		waiting := worse && actor == nil
		if err := m.updateStatus(ctx, c.ID, func(r *store.Resource) error {
			obj, err := Comparison.Decode(r)
			if err != nil {
				return err
			}
			decided := now
			obj.Status.Verdict, obj.Status.Results, obj.Status.Decided, obj.Status.Waiting = verdict, results, &decided, waiting
			return encodeStatus(r, obj.Status)
		}); err != nil {
			m.log().Warn("recording a comparison's verdict", "comparison", c.ID, "error", err)
			continue
		}
		severity := events.SeverityInfo
		if verdict == VerdictWorse {
			severity = events.SeverityWarning
		}
		m.publish(ctx, events.Event{
			Type: EventComparisonDecided, Severity: severity, Subject: c.ID, Kind: Comparison.Name(), Scope: c.Scope,
			Message: fmt.Sprintf("%s measured %s.", c.Spec.Title, verdict),
		}, ComparisonDecided{Target: c.Spec.Target, Title: c.Spec.Title, Verdict: verdict, Waiting: waiting})
		if actor == nil {
			continue
		}
		reason := "It made things worse."
		if r, ok := worstOf(results); ok {
			reason = fmt.Sprintf("It made %s worse by %s%%.", metricTitle(r.Metric), ftoa(math.Abs(r.ChangePercent)))
		}
		if _, err := svc.Pipeline.Submit(ctx, changeset.Request{
			Actor: actor, Title: "Roll back: " + c.Spec.Title,
			Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Comparison.Name(), ID: c.ID, Action: "roll_back", Input: mustJSON(RollBackInput{Reason: reason})}},
		}); err != nil {
			// Whoever made the change can't roll it back any more, or
			// something else stopped it: a person decides.
			m.log().Warn("rolling back a change that made things worse", "comparison", c.ID, "error", err)
			m.waitForPerson(ctx, c.ID)
		}
	}
}

// waitForPerson leaves a change that measured worse to a person.
func (m *Module) waitForPerson(ctx context.Context, id store.ID) {
	if err := m.updateStatus(ctx, id, func(r *store.Resource) error {
		obj, err := Comparison.Decode(r)
		if err != nil {
			return err
		}
		if obj.Spec.RolledBack != nil || obj.Spec.Kept {
			return nil
		}
		obj.Status.Waiting = true
		return encodeStatus(r, obj.Status)
	}); err != nil {
		m.log().Warn("leaving a change that made things worse to a person", "comparison", id, "error", err)
	}
}

// metricTitle says what a metric measures, in lowercase for sentences.
func metricTitle(name string) string {
	if info, ok := metricInfo[name]; ok && info.Title != "" {
		t := info.Title
		if len(t) > 1 && t[1] >= 'a' && t[1] <= 'z' {
			t = string(t[0]+'a'-'A') + t[1:]
		}
		return t
	}
	return name
}

// autoTune applies, for each target whose profile lets it, one suggestion
// that is safe to apply on its own, when nothing else of the target is
// being measured and its cooldown has passed. A rule whose change was
// rolled back in the last week is left alone for the target, so auto-tune
// never goes back and forth.
func (m *Module) autoTune(ctx context.Context, w *world, now time.Time) {
	svc := m.services()
	data := m.store()
	for _, target := range sortedKeys(w.profiles) {
		prof := w.profiles[target]
		at := prof.Spec.AutoTune
		if !at.Enabled || prof.Status.AutoTuned != nil && now.Sub(*prof.Status.AutoTuned) < at.cooldown() {
			continue
		}
		busy := false
		recent := map[string]bool{}
		for _, c := range w.comparisons {
			if c.Spec.Target != target {
				continue
			}
			if c.Spec.RolledBack == nil && c.Status.Decided == nil {
				busy = true
			}
			if c.Spec.Rule != "" && c.Status.RolledBackAt != nil && now.Sub(*c.Status.RolledBackAt) < 7*24*time.Hour {
				recent[c.Spec.Rule] = true
			}
		}
		if busy {
			continue
		}
		f, ok, err := data.Findings(ctx, target)
		if err != nil || !ok {
			continue
		}
		for _, s := range f.Suggestions {
			if !s.AutoTune || recent[s.Rule] || len(at.Rules) > 0 && !slices.Contains(at.Rules, s.Rule) {
				continue
			}
			req, err := suggestionRequest(ctx, svc.Store, s, SourceAutoTune)
			if err != nil {
				m.log().Warn("auto-tuning", "target", target, "rule", s.Rule, "error", err)
				continue
			}
			// Auto-tune changes nothing beyond the target's own scope.
			req.Actor, req.Title = withinScope(auth.System("performance auto-tune"), s.Scope), "Auto-tune: "+s.Title
			cs, err := svc.Pipeline.Submit(ctx, req)
			if err != nil {
				m.log().Warn("auto-tuning", "target", target, "rule", s.Rule, "error", err)
				continue
			}
			if err := m.updateStatus(ctx, prof.ID, func(r *store.Resource) error {
				obj, err := Profile.Decode(r)
				if err != nil {
					return err
				}
				tuned := now
				obj.Status.AutoTuned = &tuned
				return encodeStatus(r, obj.Status)
			}); err != nil {
				m.log().Warn("recording an auto-tune", "profile", prof.ID, "error", err)
			}
			m.publish(ctx, events.Event{
				Type: EventAutoTuned, Severity: events.SeverityNotice, Subject: target, Kind: s.TargetKind, Scope: s.Scope,
				ChangeSet: cs.ID, Message: "Auto-tune applied: " + s.Title + ".",
			}, AutoTuned{Rule: s.Rule, Title: s.Title, ChangeSet: cs.ID})
			break
		}
	}
}

// runDueImages runs the image optimizations whose schedule is due.
func (m *Module) runDueImages(ctx context.Context, w *world, now time.Time) {
	svc := m.services()
	for _, img := range w.images {
		if img.Spec.every() == 0 || img.Status.NextRun == nil || now.Before(*img.Status.NextRun) || img.Status.Phase == store.PhasePending {
			continue
		}
		if _, err := svc.Pipeline.Submit(ctx, changeset.Request{
			Actor: withinScope(auth.System("performance"), img.Scope), Title: "Optimize images on schedule",
			Changes: []changeset.Change{{Op: changeset.OpAction, Kind: ImageOptimization.Name(), ID: img.ID, Action: "run"}},
		}); err != nil {
			m.log().Warn("optimizing images on schedule", "images", img.ID, "error", err)
		}
	}
}

// announce publishes the high suggestions a round found for the first
// time.
func (m *Module) announce(ctx context.Context, t target, before, after []Suggestion) {
	seen := map[string]bool{}
	for _, s := range before {
		seen[s.ID] = true
	}
	res := t.res()
	for _, s := range after {
		if s.Severity != SeverityHigh || seen[s.ID] {
			continue
		}
		m.publish(ctx, events.Event{
			Type: EventSuggestionFound, Severity: events.SeverityNotice, Subject: res.ID, Kind: res.Kind, Scope: res.Scope,
			Message: s.Title + ", for " + t.name() + ".",
		}, SuggestionFound{Suggestion: s.ID, Rule: s.Rule, Title: s.Title, Severity: s.Severity})
	}
}

func sortedKeys[V any](m map[store.ID]V) []store.ID {
	keys := make([]store.ID, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
