package monitoring

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Alert rules are evaluated every minute, once the minute's metrics are
// in. An alert fires once its condition held for the rule's minutes, which
// publishes monitoring.alert.fired: people and notification channels get
// it by their own settings, quiet hours included, and the channels the
// rule names get it directly, unless a monitoring.alert.notify hook holds
// it back.

// pointAlertNotify is the module's hook point before an alert notifies.
const pointAlertNotify = hooks.Point("monitoring.alert.notify")

// sender sends notifications; the panel's notification service.
type sender interface {
	Send(ctx context.Context, to notify.Recipient, msg notify.Message) (*notify.Notification, error)
}

// alerter evaluates alert rules.
type alerter struct {
	m *Module

	mu sync.Mutex
	// holding is when each rule's metric condition started holding.
	holding map[store.ID]time.Time
	// send replaces the notification service, for tests.
	send sender
}

func newAlerter(m *Module) *alerter {
	return &alerter{m: m, holding: map[store.ID]time.Time{}}
}

// sender returns where notifications go, or nil without a notification
// service.
func (a *alerter) sender() sender {
	if a.send != nil {
		return a.send
	}
	if svc := a.m.services(); svc != nil && svc.Notify != nil {
		return svc.Notify
	}
	return nil
}

// evaluation is what a rule's condition came to.
type evaluation struct {
	Holds  bool
	Value  *float64
	Detail string
}

// round evaluates every rule.
func (a *alerter) round(ctx context.Context, now time.Time) error {
	svc := a.m.services()
	if svc == nil {
		return errNoServices
	}
	var errs []error
	q := store.Query{Limit: store.MaxLimit}
	seen := map[store.ID]bool{}
	for {
		page, next, err := AlertRule.List(ctx, svc.Store, q)
		if err != nil {
			return err
		}
		for _, rule := range page {
			seen[rule.ID] = true
			if rule.Deleted() {
				continue
			}
			if err := a.evaluateRule(ctx, rule, now); err != nil {
				errs = append(errs, fmt.Errorf("alert rule %s: %w", rule.ID, err))
			}
		}
		if next == "" {
			break
		}
		q.Cursor = next
	}
	a.mu.Lock()
	for id := range a.holding {
		if !seen[id] {
			delete(a.holding, id)
		}
	}
	a.mu.Unlock()
	return errors.Join(errs...)
}

// evaluateRule evaluates one rule and fires or resolves its alert.
func (a *alerter) evaluateRule(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus], now time.Time) error {
	if rule.Spec.Disabled {
		if rule.Status.Firing {
			return a.resolve(ctx, rule, now, evaluation{Detail: "The rule was turned off."})
		}
		return nil
	}
	ev, err := a.evaluate(ctx, rule, now)
	if err != nil {
		return err
	}
	a.mu.Lock()
	if !ev.Holds {
		delete(a.holding, rule.ID)
		a.mu.Unlock()
		if rule.Status.Firing {
			return a.resolve(ctx, rule, now, ev)
		}
		return nil
	}
	start, ok := a.holding[rule.ID]
	if !ok {
		start = now
		a.holding[rule.ID] = start
	}
	a.mu.Unlock()
	if rule.Spec.Condition.Type == CondMetric && now.Sub(start) < time.Duration(rule.Spec.ForMinutes)*time.Minute {
		return nil
	}
	if !rule.Status.Firing {
		return a.fire(ctx, rule, now, ev)
	}
	// A rule that keeps firing reminds its channels on its schedule.
	if r := rule.Spec.RepeatMinutes; r > 0 && rule.Status.Notified != nil && now.Sub(*rule.Status.Notified) >= time.Duration(r)*time.Minute {
		msg := a.message(rule, ev, true, now)
		st := rule.Status
		st.Value, st.Detail = ev.Value, ev.Detail
		st.Held = !a.deliver(ctx, rule, msg, now)
		if !st.Held {
			st.Notified = &now
		}
		return a.writeStatus(ctx, rule.ID, st)
	}
	// The value moves on while it fires.
	if !sameValue(rule.Status.Value, ev.Value) || rule.Status.Detail != ev.Detail {
		st := rule.Status
		st.Value, st.Detail = ev.Value, ev.Detail
		return a.writeStatus(ctx, rule.ID, st)
	}
	return nil
}

func sameValue(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return math.Abs(*a-*b) < 1e-9
}

// severity is how urgent the rule says its alert is.
func severity(rule *store.Object[AlertRuleSpec, AlertRuleStatus]) events.Severity {
	if rule.Spec.Severity == "" {
		return events.SeverityWarning
	}
	return rule.Spec.Severity
}

// fire records the alert, publishes it and sends it.
func (a *alerter) fire(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus], now time.Time, ev evaluation) error {
	ds, err := a.m.store(ctx)
	if err != nil {
		return err
	}
	sev := severity(rule)
	if err := recordFiring(ctx, ds.db, rule.ID, rule.Scope, sev, now, ev.Value, ev.Detail); err != nil {
		return err
	}
	st := rule.Status
	st.Firing, st.Since, st.LastFired, st.Value, st.Detail = true, &now, &now, ev.Value, ev.Detail
	st.Fired++
	a.m.publish(ctx, events.Event{
		Type: EventAlertFired, Severity: sev, Subject: rule.ID, Kind: AlertRule.Name(), Scope: rule.Scope,
		Message: fmt.Sprintf("Alert %s: %s", rule.Spec.Name, ev.Detail),
		Data:    eventData(AlertData{Rule: rule.ID, Name: rule.Spec.Name, Condition: rule.Spec.Condition.Type, Severity: sev, Value: ev.Value, Detail: ev.Detail, Since: now, Note: rule.Spec.Note}),
	})
	st.Held = !a.deliver(ctx, rule, a.message(rule, ev, false, now), now)
	if !st.Held {
		st.Notified = &now
	}
	return a.writeStatus(ctx, rule.ID, st)
}

// resolve records that the alert stopped, publishes it and tells the
// channels unless the rule keeps quiet about it.
func (a *alerter) resolve(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus], now time.Time, ev evaluation) error {
	ds, err := a.m.store(ctx)
	if err != nil {
		return err
	}
	if err := recordResolved(ctx, ds.db, rule.ID, now); err != nil {
		return err
	}
	st := rule.Status
	since := now
	if st.Since != nil {
		since = *st.Since
	}
	st.Firing, st.Since, st.LastResolved, st.Value, st.Detail = false, &now, &now, ev.Value, ev.Detail
	a.m.publish(ctx, events.Event{
		Type: EventAlertResolved, Severity: events.SeverityInfo, Subject: rule.ID, Kind: AlertRule.Name(), Scope: rule.Scope,
		Message: fmt.Sprintf("Alert %s resolved after %s.", rule.Spec.Name, roughDuration(now.Sub(since))),
		Data:    eventData(AlertData{Rule: rule.ID, Name: rule.Spec.Name, Condition: rule.Spec.Condition.Type, Severity: severity(rule), Value: ev.Value, Detail: ev.Detail, Since: since}),
	})
	if !rule.Spec.QuietResolve {
		msg := notify.Message{
			Title:    "Resolved: " + rule.Spec.Name,
			Body:     fmt.Sprintf("The alert %s stopped firing after %s.", rule.Spec.Name, roughDuration(now.Sub(since))),
			Severity: events.SeverityInfo,
		}
		a.deliver(ctx, rule, msg, now)
	}
	return a.writeStatus(ctx, rule.ID, st)
}

// message is what an alert's channels are sent.
func (a *alerter) message(rule *store.Object[AlertRuleSpec, AlertRuleStatus], ev evaluation, again bool, now time.Time) notify.Message {
	title := "Alert: " + rule.Spec.Name
	if again {
		title = "Still firing: " + rule.Spec.Name
	}
	var body strings.Builder
	body.WriteString(ev.Detail)
	if rule.Spec.Note != "" {
		body.WriteString("\n\n" + rule.Spec.Note)
	}
	return notify.Message{Title: title, Body: strings.TrimSpace(body.String()), Severity: severity(rule)}
}

// deliver sends a message to the rule's channels, unless the rule is muted
// or a hook holds it back. It reports whether nothing held it back.
func (a *alerter) deliver(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus], msg notify.Message, now time.Time) bool {
	if rule.Spec.MutedUntil != nil && now.Before(*rule.Spec.MutedUntil) {
		return false
	}
	svc := a.m.services()
	if svc != nil && svc.Hooks != nil {
		data := map[string]any{"rule": rule.ID, "name": rule.Spec.Name, "severity": msg.Severity, "title": msg.Title, "scope": rule.Scope.String()}
		if err := svc.Hooks.Check(ctx, pointAlertNotify, systemActor, data); err != nil {
			if svc.Log != nil {
				svc.Log.Info("a hook held an alert's notifications back", "rule", rule.ID, "reason", err)
			}
			return false
		}
	}
	s := a.sender()
	if s == nil {
		return true
	}
	for _, ch := range rule.Spec.Channels {
		if _, err := s.Send(ctx, notify.Recipient{Channel: ch}, msg); err != nil && svc != nil && svc.Log != nil {
			svc.Log.Warn("sending an alert", "rule", rule.ID, "channel", ch, "error", err)
		}
	}
	return true
}

// writeStatus writes a rule's status as the store has it now, with what
// the evaluation changed.
func (a *alerter) writeStatus(ctx context.Context, id store.ID, st AlertRuleStatus) error {
	svc := a.m.services()
	cur, err := AlertRule.Get(ctx, svc.Store, id)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return nil
		}
		return err
	}
	// The common status is the reconciler's.
	st.Status = cur.Status.Status
	return store.SetStatus(ctx, svc.Store, id, st)
}

// evaluate works out a rule's condition.
func (a *alerter) evaluate(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus], now time.Time) (evaluation, error) {
	c := rule.Spec.Condition
	switch c.Type {
	case CondMetric:
		return a.evaluateMetric(ctx, rule, now)
	case CondCheck:
		return a.evaluateChecks(ctx, rule)
	case CondService:
		return a.evaluateServices(rule), nil
	case CondWarning:
		return a.evaluateWarnings(ctx, rule)
	case CondEvent:
		return a.evaluateEvents(ctx, rule, now)
	case CondSecurity:
		return a.evaluateSecurity(ctx, rule)
	}
	return evaluation{}, fmt.Errorf("%q isn't a type of condition", c.Type)
}

func windowOf(c AlertCondition) time.Duration {
	return time.Duration(orDefault(c.WindowMinutes, 5)) * time.Minute
}

// aggregate sums up a window's values as a rule asks.
func aggregate(how string, values []float64) float64 {
	switch how {
	case "max":
		return slices.Max(values)
	case "min":
		return slices.Min(values)
	case "last":
		return values[len(values)-1]
	}
	var sum float64
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

func (a *alerter) evaluateMetric(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus], now time.Time) (evaluation, error) {
	c := rule.Spec.Condition
	ds, err := a.m.store(ctx)
	if err != nil {
		return evaluation{}, err
	}
	target := c.Target
	series, err := ds.metrics.Series(ctx, seriesFilter{Names: []string{c.Metric}, Target: &target})
	if err != nil {
		return evaluation{}, err
	}
	below := c.Operator == "below"
	var worst *float64
	for _, s := range series {
		// An account's rule only sees its own series.
		if rule.Scope.Level != store.ScopeServer && s.Scope != rule.Scope {
			continue
		}
		values, err := ds.metrics.Recent(ctx, seriesKey{Name: s.Name, Target: s.Target, Labels: labelString(s.Labels)}, now.Add(-windowOf(c)))
		if err != nil {
			return evaluation{}, err
		}
		if len(values) == 0 {
			continue
		}
		v := aggregate(c.Aggregate, values)
		if worst == nil || (below && v < *worst) || (!below && v > *worst) {
			worst = &v
		}
	}
	if worst == nil {
		return evaluation{Detail: "There is no recent value of " + c.Metric + "."}, nil
	}
	holds := *worst > c.Threshold
	op := "above"
	if below {
		holds, op = *worst < c.Threshold, "below"
	}
	info, _ := metricInfo(c.Metric)
	what := c.Metric
	if c.Target != "" {
		what += " of " + c.Target
	}
	detail := fmt.Sprintf("%s is %s, %s the threshold of %s.", what, formatValue(*worst, info.Unit), op, formatValue(c.Threshold, info.Unit))
	if !holds {
		detail = fmt.Sprintf("%s is %s.", what, formatValue(*worst, info.Unit))
	}
	return evaluation{Holds: holds, Value: worst, Detail: detail}, nil
}

// formatValue writes a value in its unit, for messages.
func formatValue(v float64, unit string) string {
	switch unit {
	case UnitPercent:
		return fmt.Sprintf("%.1f%%", v)
	case UnitBytes:
		return formatBytes(v)
	case UnitBytesSec:
		return formatBytes(v) + "/s"
	case UnitMillis:
		return fmt.Sprintf("%.0f ms", v)
	case UnitPerSec:
		return fmt.Sprintf("%.2f/s", v)
	}
	return fmt.Sprintf("%.2f", v)
}

func formatBytes(v float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	i := 0
	for math.Abs(v) >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// roughDuration writes a duration in the largest unit that fits.
func roughDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute")
	case d < 48*time.Hour:
		return plural(int(d/time.Hour), "hour")
	}
	return plural(int(d/(24*time.Hour)), "day")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	if strings.HasSuffix(word, "y") && !strings.ContainsAny(word[len(word)-2:len(word)-1], "aeiou") {
		return fmt.Sprintf("%d %sies", n, strings.TrimSuffix(word, "y"))
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func (a *alerter) evaluateChecks(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus]) (evaluation, error) {
	svc := a.m.services()
	c := rule.Spec.Condition
	var names []string
	consider := func(chk *store.Object[CheckSpec, CheckStatus]) {
		if chk.Deleted() || chk.Spec.Paused {
			return
		}
		state := chk.Status.State
		if st, ok := a.m.checks.stateOf(string(chk.ID)); ok {
			state = st.State
		}
		if state == StateDown {
			names = append(names, chk.Spec.Name)
		}
	}
	if c.Check != "" {
		chk, err := Check.Get(ctx, svc.Store, c.Check)
		if err != nil {
			if store.ErrNotFound.Is(err) {
				return evaluation{Detail: "The check is gone."}, nil
			}
			return evaluation{}, err
		}
		if rule.Scope.Level == store.ScopeServer || chk.Scope == rule.Scope {
			consider(chk)
		}
	} else {
		q := store.Query{Limit: store.MaxLimit}
		if rule.Scope.Level != store.ScopeServer {
			sc := rule.Scope
			q.Scope = &sc
		}
		page, _, err := Check.List(ctx, svc.Store, q)
		if err != nil {
			return evaluation{}, err
		}
		for _, chk := range page {
			consider(chk)
		}
	}
	n := float64(len(names))
	if len(names) == 0 {
		return evaluation{Value: &n, Detail: "Every check passes."}, nil
	}
	slices.Sort(names)
	return evaluation{Holds: true, Value: &n, Detail: "Down: " + strings.Join(names, ", ") + "."}, nil
}

func (a *alerter) evaluateServices(rule *store.Object[AlertRuleSpec, AlertRuleStatus]) evaluation {
	c := rule.Spec.Condition
	_, down := a.m.checks.downIDs()
	var names []string
	for _, t := range a.m.col.lastTargets() {
		if !slices.Contains(down, t.Key) {
			continue
		}
		if c.Resource != "" && t.Resource != c.Resource {
			continue
		}
		if rule.Scope.Level != store.ScopeServer && t.Scope != rule.Scope {
			continue
		}
		names = append(names, t.Name)
	}
	n := float64(len(names))
	if len(names) == 0 {
		return evaluation{Value: &n, Detail: "Every service works."}
	}
	slices.Sort(names)
	return evaluation{Holds: true, Value: &n, Detail: "Down: " + strings.Join(names, ", ") + "."}
}

func (a *alerter) evaluateWarnings(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus]) (evaluation, error) {
	ds, err := a.m.store(ctx)
	if err != nil {
		return evaluation{}, err
	}
	list, err := activeWarnings(ctx, ds.db)
	if err != nil {
		return evaluation{}, err
	}
	var titles []string
	for _, w := range list {
		if rule.Spec.Condition.Warning != "" && w.Kind != rule.Spec.Condition.Warning {
			continue
		}
		if rule.Scope.Level != store.ScopeServer && w.Scope != rule.Scope {
			continue
		}
		titles = append(titles, w.Title)
	}
	n := float64(len(titles))
	if len(titles) == 0 {
		return evaluation{Value: &n, Detail: "No early warning holds."}, nil
	}
	return evaluation{Holds: true, Value: &n, Detail: strings.Join(titles, "; ") + "."}, nil
}

func (a *alerter) evaluateEvents(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus], now time.Time) (evaluation, error) {
	svc := a.m.services()
	log, ok := svc.Events.(events.Timeline)
	if !ok {
		return evaluation{}, nil
	}
	c := rule.Spec.Condition
	q := events.Query{Since: now.Add(-windowOf(c)), Types: c.Events, MinSeverity: c.MinSeverity, Limit: store.MaxLimit}
	if rule.Scope.Level != store.ScopeServer {
		sc := rule.Scope
		q.Scope = &sc
	}
	list, _, err := log.QueryEvents(ctx, q)
	if err != nil {
		return evaluation{}, err
	}
	n := 0
	var last string
	for _, e := range list {
		// Alerts never count towards alerts, so a rule can't feed itself.
		if strings.HasPrefix(e.Type, "monitoring.alert.") {
			continue
		}
		if n == 0 {
			last = e.Message
		}
		n++
	}
	v := float64(n)
	need := orDefault(c.Count, 1)
	if n < need {
		return evaluation{Value: &v, Detail: fmt.Sprintf("%s in the last %s.", plural(n, "matching event"), roughDuration(windowOf(c)))}, nil
	}
	detail := fmt.Sprintf("%s in the last %s", plural(n, "matching event"), roughDuration(windowOf(c)))
	if last != "" {
		detail += "; the latest: " + strings.TrimSuffix(last, ".")
	}
	return evaluation{Holds: true, Value: &v, Detail: detail + "."}, nil
}

func (a *alerter) evaluateSecurity(ctx context.Context, rule *store.Object[AlertRuleSpec, AlertRuleStatus]) (evaluation, error) {
	ds, err := a.m.store(ctx)
	if err != nil {
		return evaluation{}, err
	}
	switch rule.Spec.Condition.Security {
	case "vulnerabilities":
		vulns, err := listVulnerabilities(ctx, ds.db)
		if err != nil {
			return evaluation{}, err
		}
		n := float64(len(vulns))
		if len(vulns) == 0 {
			return evaluation{Value: &n, Detail: "No known vulnerability in the runtimes sites use."}, nil
		}
		return evaluation{Holds: true, Value: &n, Detail: fmt.Sprintf("osv.dev knows %s in the runtimes sites use.", plural(len(vulns), "vulnerability"))}, nil
	}
	updates, err := listUpdates(ctx, ds.db)
	if err != nil {
		return evaluation{}, err
	}
	var names []string
	for _, u := range updates {
		if u.Security {
			names = append(names, u.Name)
		}
	}
	n := float64(len(names))
	if len(names) == 0 {
		return evaluation{Value: &n, Detail: "No security update is waiting."}, nil
	}
	return evaluation{Holds: true, Value: &n, Detail: fmt.Sprintf("%s waiting: %s.", plural(len(names), "security update"), strings.Join(names, ", "))}, nil
}

// alertRuleReconciler keeps an alert rule's status; rules are evaluated in
// the panel, so there is nothing to put on the server.
type alertRuleReconciler struct{ m *Module }

// Plan implements reconcile.TypedReconciler.
func (r *alertRuleReconciler) Plan(ctx context.Context, obj *store.Object[AlertRuleSpec, AlertRuleStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

// Apply implements reconcile.TypedReconciler.
func (r *alertRuleReconciler) Apply(ctx context.Context, obj *store.Object[AlertRuleSpec, AlertRuleStatus], plan reconcile.Plan, ex reconcile.Executor) (AlertRuleStatus, error) {
	st := obj.Status
	svc := r.m.services()
	if svc != nil {
		if cur, err := AlertRule.Get(ctx, svc.Store, obj.ID); err == nil {
			st = cur.Status
		}
	}
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.now())
	if obj.Deleted() {
		if ds, derr := r.m.store(ctx); derr == nil {
			_ = forgetRule(ctx, ds.db, obj.ID)
		}
	}
	return st, err
}

// PlanAction implements reconcile.ActionPlanner: a test changes nothing on
// the server.
func (r *alertRuleReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != ActionTest {
		return reconcile.ActionPlan{}, fmt.Errorf("monitoring: an alert rule has no action called %q", req.Action)
	}
	rule, err := AlertRule.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if len(rule.Spec.Channels) == 0 {
		return reconcile.ActionPlan{}, ErrNoChannels.New()
	}
	return reconcile.ActionPlan{}, nil
}

// ApplyAction implements reconcile.ActionApplier: it sends the rule's
// channels a test of its alert.
func (r *alertRuleReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	rule, err := AlertRule.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	s := r.m.alerts.sender()
	if s == nil {
		return nil, ErrNotifyUnavailable.New()
	}
	msg := notify.Message{
		Title:    "Test: " + rule.Spec.Name,
		Body:     "This is a test of the alert " + rule.Spec.Name + ". When it fires, its notifications look like this one.",
		Severity: severity(rule),
	}
	if rule.Spec.Note != "" {
		msg.Body += "\n\n" + rule.Spec.Note
	}
	out := TestOutput{Channels: []store.ID{}}
	for _, ch := range rule.Spec.Channels {
		if _, err := s.Send(ctx, notify.Recipient{Channel: ch}, msg); err != nil {
			return nil, err
		}
		out.Channels = append(out.Channels, ch)
	}
	return out, nil
}
