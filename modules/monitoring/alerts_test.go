package monitoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// rule makes an alert rule of the server's and returns its ID.
func (e *testEnv) rule(t *testing.T, spec AlertRuleSpec) store.ID {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Add " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: AlertRule.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}})
	return cs.Changes[0].ID
}

func (e *testEnv) ruleStatus(t *testing.T, id store.ID) AlertRuleStatus {
	t.Helper()
	obj, err := AlertRule.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj.Status
}

// channel puts a notification channel in the store, as adding one would.
func (e *testEnv) channel(t *testing.T) store.ID {
	t.Helper()
	ctx := context.Background()
	id := store.NewID(notify.ChannelKind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: notify.ChannelKind.Name(), Scope: store.ServerScope()}, Spec: json.RawMessage(`{}`)})
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMetricAlertsFireAndResolve(t *testing.T) {
	e := newTestEnvWith(t, notify.ChannelKind)
	ctx := context.Background()
	ops := e.channel(t)
	id := e.rule(t, AlertRuleSpec{
		Name: "Memory in use", Severity: events.SeverityError, ForMinutes: 2, RepeatMinutes: 5, Channels: []store.ID{ops},
		Note:      "Look at what takes it on the services screen.",
		Condition: AlertCondition{Type: CondMetric, Metric: MetricMemoryPercent, Operator: "above", Threshold: 0.001, WindowMinutes: 1},
	})

	// It holds from the first minute and fires once it held for two.
	e.minutes(t, 2)
	if st := e.ruleStatus(t, id); st.Firing {
		t.Fatalf("the alert fired before its minutes: %+v", st)
	}
	e.minutes(t, 1)
	st := e.ruleStatus(t, id)
	if !st.Firing || st.Value == nil || st.Fired != 1 || st.Notified == nil || !strings.Contains(st.Detail, "above the threshold") {
		t.Fatalf("status = %+v", st)
	}
	fired := e.eventsOf(t, EventAlertFired)
	if len(fired) != 1 || fired[0].Subject != id || fired[0].Severity != events.SeverityError {
		t.Fatalf("fired events = %+v", fired)
	}
	sent := e.sent.messages()
	if len(sent) != 1 || sent[0].To.Channel != ops || !strings.HasPrefix(sent[0].Msg.Title, "Alert: Memory in use") || !strings.Contains(sent[0].Msg.Body, "services screen") {
		t.Fatalf("sent = %+v", sent)
	}

	// It reminds its channels on its schedule while it keeps firing.
	e.minutes(t, 5)
	if sent := e.sent.messages(); len(sent) != 2 || !strings.HasPrefix(sent[1].Msg.Title, "Still firing") {
		t.Errorf("reminders = %+v", sent)
	}

	// Raising the threshold resolves it.
	obj, err := AlertRule.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := obj.Spec
	spec.Condition.Threshold = 101
	e.MustApply(t, changeset.Request{Title: "Raise", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: AlertRule.Name(), ID: id, Spec: modulestest.JSON(t, spec)}}})
	e.minutes(t, 1)
	if st := e.ruleStatus(t, id); st.Firing || st.LastResolved == nil {
		t.Errorf("after raising the threshold = %+v", st)
	}
	if got := e.eventsOf(t, EventAlertResolved); len(got) != 1 {
		t.Errorf("resolved events = %+v", got)
	}
	if sent := e.sent.messages(); len(sent) != 3 || !strings.HasPrefix(sent[2].Msg.Title, "Resolved") {
		t.Errorf("the resolution sent = %+v", sent)
	}

	// The alerts view has its history.
	resp := e.api(t, e.Admin).Get("/api/v1/monitoring/alerts")
	view := decode[AlertsView](t, resp.Body.Bytes())
	if resp.Code != http.StatusOK || len(view.Firing) != 0 || len(view.History) != 1 || view.History[0].Resolved == nil {
		t.Errorf("alerts = %d %s", resp.Code, resp.Body)
	}
	// Someone who may see no rule gets no alerts at all.
	if resp := e.api(t, nobody()).Get("/api/v1/monitoring/alerts"); resp.Code != http.StatusForbidden {
		t.Errorf("alerts without a grant = %d %s", resp.Code, resp.Body)
	}
}

// While a rule is muted, or a hook holds its notifications back, its alert
// fires in the panel alone: nobody hears of it, through its channels or
// through the people and channels that follow monitoring.alert.*, until
// nothing holds it back any more, when it is announced if it still fires.
func TestAlertsCanBeHeldBack(t *testing.T) {
	e := newTestEnvWith(t, notify.ChannelKind)
	ops := e.channel(t)
	muted := e.clock().Add(2*time.Minute + 30*time.Second)
	quiet := e.rule(t, AlertRuleSpec{
		Name: "Muted", Channels: []store.ID{ops}, MutedUntil: &muted, RepeatMinutes: 5,
		Condition: AlertCondition{Type: CondMetric, Metric: MetricLoad, Operator: "above", Threshold: -1},
	})
	e.minutes(t, 2)
	if st := e.ruleStatus(t, quiet); !st.Firing || !st.Held || st.Notified != nil || st.Fired != 1 {
		t.Errorf("a muted rule = %+v", st)
	}
	if sent, fired := e.sent.messages(), e.eventsOf(t, EventAlertFired); len(sent) != 0 || len(fired) != 0 {
		t.Errorf("a muted rule told someone: sent %+v, events %+v", sent, fired)
	}
	resp := e.api(t, e.Admin).Get("/api/v1/monitoring/alerts")
	if view := decode[AlertsView](t, resp.Body.Bytes()); len(view.Firing) != 1 || !view.Firing[0].Held || view.Firing[0].Reason == nil ||
		view.Firing[0].Reason.Code != ReasonAbove || view.Firing[0].Reason.Metric != MetricLoad {
		t.Errorf("a muted alert in the panel = %s", resp.Body)
	}

	// Once the mute is over, the alert that still fires is announced, as
	// fired when it did.
	e.minutes(t, 1)
	st := e.ruleStatus(t, quiet)
	if !st.Firing || st.Held || st.Notified == nil || !st.Notified.Equal(e.clock()) {
		t.Fatalf("after the mute = %+v", st)
	}
	fired := e.eventsOf(t, EventAlertFired)
	if len(fired) != 1 {
		t.Fatalf("fired events = %+v", fired)
	}
	var data AlertData
	if err := json.Unmarshal(fired[0].Data, &data); err != nil || !data.Since.Equal(*st.Since) || data.Reason == nil {
		t.Errorf("the event's data = %+v, %v", data, err)
	}
	if sent := e.sent.messages(); len(sent) != 1 || !strings.HasPrefix(sent[0].Msg.Title, "Alert: Muted") {
		t.Errorf("sent after the mute = %+v", sent)
	}
	// Its reminders count from when it was announced.
	e.minutes(t, 4)
	if sent := e.sent.messages(); len(sent) != 1 {
		t.Errorf("a reminder before its minutes = %+v", sent)
	}
	e.minutes(t, 1)
	if sent := e.sent.messages(); len(sent) != 2 || !strings.HasPrefix(sent[1].Msg.Title, "Still firing") {
		t.Errorf("the reminder = %+v", sent)
	}

	// A hook at monitoring.alert.notify holds notifications back, as for a
	// maintenance window; the alert still fires, and what fired and
	// resolved within the window is in the panel's history alone.
	var mu sync.Mutex
	maintenance := true
	if err := e.Hooks.Registry.Register(hooks.Registration{
		Point: pointAlertNotify, Kind: hooks.Validate, Owner: "addon:maintenance",
		OnValidate: func(ctx context.Context, c *hooks.Context) error {
			mu.Lock()
			defer mu.Unlock()
			if maintenance {
				return i18n.ErrForbidden.New()
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	before := len(e.sent.messages())
	brief := e.rule(t, AlertRuleSpec{
		Name: "Brief", Channels: []store.ID{ops},
		Condition: AlertCondition{Type: CondMetric, Metric: MetricLoad, Operator: "above", Threshold: -1},
	})
	e.minutes(t, 1)
	if st := e.ruleStatus(t, brief); !st.Firing || !st.Held {
		t.Errorf("a held rule = %+v", st)
	}
	obj, err := AlertRule.Get(context.Background(), e.Store, brief)
	if err != nil {
		t.Fatal(err)
	}
	spec := obj.Spec
	spec.Condition.Threshold = 1e9
	e.MustApply(t, changeset.Request{Title: "Raise", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: AlertRule.Name(), ID: brief, Spec: modulestest.JSON(t, spec)}}})
	e.minutes(t, 1)
	if st := e.ruleStatus(t, brief); st.Firing || st.Held || st.LastResolved == nil {
		t.Errorf("a held alert that resolved = %+v", st)
	}
	for _, ev := range append(e.eventsOf(t, EventAlertFired), e.eventsOf(t, EventAlertResolved)...) {
		if ev.Subject == brief {
			t.Errorf("an alert held back the whole time was published: %+v", ev)
		}
	}
	if sent := e.sent.messages(); len(sent) != before {
		t.Errorf("an alert held back the whole time was sent: %+v", sent[before:])
	}
	resp = e.api(t, e.Admin).Get("/api/v1/monitoring/alerts")
	view := decode[AlertsView](t, resp.Body.Bytes())
	if !slices.ContainsFunc(view.History, func(r AlertRecord) bool { return r.Rule == brief && r.Resolved != nil && r.Reason != nil }) {
		t.Errorf("the history = %s", resp.Body)
	}

	// Once the window ends, an alert that still fires is announced.
	held := e.rule(t, AlertRuleSpec{
		Name: "In maintenance", Channels: []store.ID{ops},
		Condition: AlertCondition{Type: CondMetric, Metric: MetricLoad, Operator: "above", Threshold: -1},
	})
	e.minutes(t, 1)
	if st := e.ruleStatus(t, held); !st.Firing || !st.Held {
		t.Errorf("a held rule = %+v", st)
	}
	mu.Lock()
	maintenance = false
	mu.Unlock()
	e.minutes(t, 1)
	if st := e.ruleStatus(t, held); st.Held || st.Notified == nil {
		t.Errorf("after the window = %+v", st)
	}
	if !slices.ContainsFunc(e.eventsOf(t, EventAlertFired), func(ev events.Event) bool { return ev.Subject == held }) {
		t.Error("the alert wasn't announced after the window")
	}
}

func TestAlertRulesWatchChecksEventsAndWarnings(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	failed := e.rule(t, AlertRuleSpec{
		Name: "Backups fail", Condition: AlertCondition{Type: CondEvent, Events: []string{"backups.run.failed"}, WindowMinutes: 30},
	})
	if err := e.Events.Publish(ctx, events.Event{Type: "backups.run.failed", Severity: events.SeverityError, Scope: store.ServerScope(), Message: "The nightly backup failed."}); err != nil {
		t.Fatal(err)
	}
	e.minutes(t, 1)
	if st := e.ruleStatus(t, failed); !st.Firing || !strings.Contains(st.Detail, "nightly backup") {
		t.Errorf("an event rule = %+v", st)
	}
	// Alerts never feed rules, so a rule that watches everything that
	// fails doesn't fire on its own alerts.
	all := e.rule(t, AlertRuleSpec{Name: "Anything", Condition: AlertCondition{Type: CondEvent, Events: []string{"monitoring.alert.*"}}})
	e.minutes(t, 1)
	if st := e.ruleStatus(t, all); st.Firing {
		t.Errorf("a rule fired on alerts: %+v", st)
	}

	// The test of a rule without channels has nowhere to go.
	_, err := e.Submit(t, changeset.Request{Title: "Test", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: AlertRule.Name(), ID: failed, Action: ActionTest}}})
	if !ErrNoChannels.Is(err) {
		t.Errorf("testing a rule without channels = %v", err)
	}
}

func TestAlertRulesAreValidated(t *testing.T) {
	e := newTestEnv(t)
	shop := e.site(t, "shop", "shop.example.com")
	other := e.Account(t)
	cases := []struct {
		name  string
		scope store.Scope
		spec  AlertRuleSpec
		field string
	}{
		{"a metric nobody records", store.ServerScope(), AlertRuleSpec{Name: "x", Condition: AlertCondition{Type: CondMetric, Metric: "system.fun"}}, "spec.condition.metric"},
		{"an account watching the server", e.scope, AlertRuleSpec{Name: "x", Condition: AlertCondition{Type: CondMetric, Metric: MetricCPU, Target: string(shop.ID)}}, "spec.condition.metric"},
		{"an account's rule without a target", e.scope, AlertRuleSpec{Name: "x", Condition: AlertCondition{Type: CondMetric, Metric: MetricResCPU}}, "spec.condition.target"},
		{"someone else's resource", other, AlertRuleSpec{Name: "x", Condition: AlertCondition{Type: CondMetric, Metric: MetricResCPU, Target: string(shop.ID)}}, "spec.condition.target"},
		{"no events", store.ServerScope(), AlertRuleSpec{Name: "x", Condition: AlertCondition{Type: CondEvent}}, "spec.condition.events"},
		{"a bad pattern", store.ServerScope(), AlertRuleSpec{Name: "x", Condition: AlertCondition{Type: CondEvent, Events: []string{"Not A Type"}}}, "spec.condition.events[0]"},
		{"an account's security rule", e.scope, AlertRuleSpec{Name: "x", Condition: AlertCondition{Type: CondSecurity, Security: "updates"}}, "spec.condition.type"},
		{"an account naming channels", e.scope, AlertRuleSpec{Name: "x", Channels: []store.ID{store.NewID("chan")}, Condition: AlertCondition{Type: CondWarning}}, "spec.channels"},
		{"a channel that isn't one", store.ServerScope(), AlertRuleSpec{Name: "x", Channels: []store.ID{shop.ID}, Condition: AlertCondition{Type: CondWarning}}, "spec.channels[0]"},
		{"info", store.ServerScope(), AlertRuleSpec{Name: "x", Severity: events.SeverityInfo, Condition: AlertCondition{Type: CondWarning}}, "spec.severity"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := e.Submit(t, changeset.Request{Title: c.name, DryRun: true, Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: AlertRule.Name(), Scope: c.scope, Spec: modulestest.JSON(t, c.spec),
			}}})
			if !slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return strings.HasSuffix(f.Path, c.field) }) {
				t.Errorf("%v %+v", err, i18n.From(err).Fields)
			}
		})
	}
	// An account's rule on its own site's metric is fine.
	if _, err := e.Submit(t, changeset.Request{Title: "Own", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: AlertRule.Name(), Scope: e.scope,
		Spec: modulestest.JSON(t, AlertRuleSpec{Name: "Slow shop", Condition: AlertCondition{Type: CondMetric, Metric: MetricLatency, Target: string(shop.ID), Threshold: 500}}),
	}}}); err != nil {
		t.Errorf("an account's own rule = %v", err)
	}
}

// Every check and rule counts, however many there are: they are read page
// after page.
func TestEveryCheckAndRuleCounts(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	const n = store.MaxLimit + 1
	down := modulestest.JSON(t, CheckStatus{State: StateDown})
	firing := modulestest.JSON(t, AlertRuleStatus{Firing: true})
	err := e.Store.Write(ctx, store.WriteMeta{Actor: "test"}, func(tx store.Tx) error {
		for i := range n {
			chk := &store.Resource{Kind: Check.Name(), Scope: store.ServerScope(), Status: down,
				Spec: modulestest.JSON(t, CheckSpec{Name: fmt.Sprintf("Check %d", i), Type: "tcp", Target: "localhost:22"})}
			rule := &store.Resource{Kind: AlertRule.Name(), Scope: store.ServerScope(), Status: firing,
				Spec: modulestest.JSON(t, AlertRuleSpec{Name: fmt.Sprintf("Rule %d", i), Condition: AlertCondition{Type: CondCheck}})}
			if err := errors.Join(tx.Create(ctx, chk), tx.Create(ctx, rule)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	rule := &store.Object[AlertRuleSpec, AlertRuleStatus]{Scope: store.ServerScope(), Spec: AlertRuleSpec{Condition: AlertCondition{Type: CondCheck}}}
	if ev, err := e.m.alerts.evaluateChecks(ctx, rule); err != nil || ev.Reason.Count != n {
		t.Errorf("a rule on every check found %d down, %v", ev.Reason.Count, err)
	}
	admin := e.api(t, e.Admin)
	resp := admin.Get("/api/v1/monitoring/overview")
	if o := decode[Overview](t, resp.Body.Bytes()); resp.Code != http.StatusOK || o.Checks != n || o.ChecksDown != n || o.AlertsFiring != n {
		t.Errorf("overview = %d checks, %d down, %d alerts firing", o.Checks, o.ChecksDown, o.AlertsFiring)
	}
	resp = admin.Get("/api/v1/monitoring/alerts")
	if view := decode[AlertsView](t, resp.Body.Bytes()); resp.Code != http.StatusOK || len(view.Firing) != n {
		t.Errorf("alerts = %d firing", len(view.Firing))
	}
}
