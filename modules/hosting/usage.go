package hosting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The meters the hosting module records from an account's slice, beside
// those plans limit, for the charts of its usage.
const (
	MeterMemory    = "hosting.memory"
	MeterCPU       = "hosting.cpu_seconds"
	MeterProcesses = "hosting.processes"
	MeterIORead    = "hosting.io_read"
	MeterIOWrite   = "hosting.io_write"
)

// keepUsage is how long daily usage is kept.
const keepUsage = 400 * 24 * time.Hour

// loop measures every account's usage on the module's interval, acts on
// what it finds, removes terminated accounts whose retention ended and
// sends each month's usage once the month is over.
type loop struct {
	cancel context.CancelFunc
	done   chan struct{}
	// last is when the last round finished, in Unix nanoseconds.
	last atomic.Int64
	// wake asks for a round now.
	wake chan struct{}
}

// Start implements modules.Starter.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loop != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	l := &loop{cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1)}
	m.loop = l
	go m.run(ctx, l)
	return nil
}

// Stop implements modules.Stopper.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	l := m.loop
	m.loop = nil
	m.mu.Unlock()
	if l == nil {
		return nil
	}
	l.cancel()
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Measure asks the loop for a round now, as after a plan changed.
func (m *Module) Measure() {
	m.mu.Lock()
	l := m.loop
	m.mu.Unlock()
	if l == nil {
		return
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (m *Module) run(ctx context.Context, l *loop) {
	defer close(l.done)
	// The first round waits a little, so a panel that just started has its
	// reconciles under way first.
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
		case <-timer.C:
		}
		if err := m.Round(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
			m.log().Warn("measuring hosting usage", "error", err)
		}
		l.last.Store(time.Now().UnixNano())
		timer.Reset(time.Duration(m.settings(ctx).usageInterval()) * time.Minute)
	}
}

// lastRound is when the loop last finished a round, zero before its first.
func (m *Module) lastRound() time.Time {
	m.mu.Lock()
	l := m.loop
	m.mu.Unlock()
	if l == nil || l.last.Load() == 0 {
		return time.Time{}
	}
	return time.Unix(0, l.last.Load()).UTC()
}

// Round measures every account once and acts on what it finds: it warns
// and tells customers about their limits, slows down or suspends accounts
// that stay over a limit and lets them go once they are back under,
// removes terminated accounts whose retention ended, sends the month's
// usage once a month is over, and totals each reseller's customers.
func (m *Module) Round(ctx context.Context, now time.Time) error {
	m.rounds.Lock()
	defer m.rounds.Unlock()
	svc := m.services()
	if svc == nil {
		return nil
	}
	defer m.stats.done(time.Now())
	subs, err := allCustomers(ctx, svc.Store)
	if err != nil {
		return err
	}
	meters := m.meters()
	view := m.readEdge(ctx, now)
	var errs []error
	latest := map[store.ID]map[string]int64{}
	for _, sub := range subs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		values, err := m.measure(ctx, sub, view, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("account %s: %w", sub.Scope.ID, err))
			continue
		}
		latest[sub.Scope.ID] = values
		if err := m.evaluate(ctx, sub, values, meters, now); err != nil {
			errs = append(errs, fmt.Errorf("account %s: %w", sub.Scope.ID, err))
		}
		if err := m.removeIfDue(ctx, sub, now); err != nil {
			errs = append(errs, fmt.Errorf("removing account %s: %w", sub.Scope.ID, err))
		}
		if err := m.reportMonth(ctx, sub, now); err != nil {
			errs = append(errs, fmt.Errorf("the usage report of account %s: %w", sub.Scope.ID, err))
		}
	}
	if err := m.totalResellers(ctx, latest, meters, now); err != nil {
		errs = append(errs, err)
	}
	if err := m.retryBilling(ctx, now); err != nil {
		errs = append(errs, fmt.Errorf("telling billing systems again: %w", err))
	}
	if err := m.usageStore().Prune(ctx, now.Add(-keepUsage)); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// meters are what the panel measures now: the known meters and what the
// modules that are on declare.
func (m *Module) meters() meterSet {
	svc := m.services()
	var declared [][]capabilities.UsageMeter
	if svc != nil {
		for _, p := range capabilities.Usage.All(svc.Capabilities) {
			declared = append(declared, p.Impl.Meters())
		}
	}
	return newMeterSet(declared...)
}

// measure measures an account: its files and slice through the agent, what
// the edge served for it and the domains it answers on, and what every
// module whose resources plans limit says it uses. It records the result.
func (m *Module) measure(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], view edgeView, now time.Time) (map[string]int64, error) {
	svc := m.services()
	acct, err := account.Kind.Get(ctx, svc.Store, sub.Scope.ID)
	if err != nil {
		return nil, err
	}
	values := map[string]int64{}
	// The account's files and slice are on the server it runs on.
	client, err := m.agentOn(ctx, acct.Server)
	if err != nil {
		return nil, err
	}
	if client != nil {
		got, err := MeasureAccount.Call(ctx, client, MeasureAccountInput{Slug: acct.Spec.Slug}, agent.CallOptions{Owner: sub.ID})
		if err != nil {
			return nil, err
		}
		values[MeterDisk] = got.DiskBytes
		values[MeterMemory] = got.MemoryBytes
		values[MeterCPU] = int64(got.CPUUsage / time.Second)
		values[MeterProcesses] = int64(got.Tasks)
		values[MeterIORead] = got.IOReadBytes
		values[MeterIOWrite] = got.IOWriteBytes
	}
	if view.bandwidth {
		served, err := m.usageStore().Bandwidth(ctx, sub.Scope.ID, monthOf(now))
		if err != nil {
			return nil, err
		}
		values[MeterBandwidth] = served
	}
	if view.domains != nil && !view.unread.has(acct.Server) {
		values[MeterDomains] = int64(len(view.domains[sub.Scope.ID]))
	}
	for _, p := range capabilities.Usage.All(svc.Capabilities) {
		got, err := p.Impl.Usage(ctx, svc.Store, sub.Scope.ID)
		if err != nil {
			m.log().Warn("measuring usage", "module", p.Module, "account", sub.Scope.ID, "error", err)
			continue
		}
		for _, u := range got {
			// A module measures only its own meters.
			if strings.HasPrefix(u.Meter, p.Module+".") && u.Value >= 0 {
				values[u.Meter] = u.Value
			}
		}
	}
	if err := m.usageStore().Record(ctx, sub.Scope.ID, values, now); err != nil {
		return nil, err
	}
	if svc.Hooks != nil {
		measured := Measured{Account: acct.ID, Slug: acct.Spec.Slug, Values: values, At: now}
		if plan, err := Plan.Get(ctx, svc.Store, sub.Spec.Plan); err == nil {
			measured.Limits = sub.Spec.Limits(plan.Spec)
		}
		svc.Hooks.Notify(ctx, PointUsageMeasured, auth.System("hosting"), measured)
	}
	return values, nil
}

// levelOf is where a value stands against a limit.
func levelOf(value, limit int64, warnPercent int) (Level, int) {
	if limit <= 0 {
		if value > 0 {
			return LevelOver, 100
		}
		return LevelOK, 0
	}
	percent := int(min(value*100/limit, 1_000_000))
	switch {
	case value > limit:
		return LevelOver, percent
	case value*100 >= int64(warnPercent)*limit:
		return LevelWarning, percent
	}
	return LevelOK, percent
}

// standing is where an account stands against one of its limits in a
// round: its state, whether that is kept, and what the plan does once it
// stayed over long enough, when it has.
type standing struct {
	meter string
	st    meterState
	keep  bool
	due   OverLimitAction
	// changed says this round lifted or took what Racksail did about
	// the meter, which is saved again once it is done.
	changed bool
}

// holder finds another meter still over its limit that a slowdown or
// suspension holds the account for: one it was taken or kept for, or one
// whose plan takes it this round.
func holder(round []*standing, meter string, action OverLimitAction) string {
	for _, s := range round {
		if s.meter != meter && s.st.Level == LevelOver && (s.st.Acted == action || (s.st.Acted == "" && s.due == action)) {
			return s.meter
		}
	}
	return ""
}

// evaluate compares an account's usage with its limits: it publishes and
// tells the customer when a limit comes near or goes over, takes the
// plan's action once the account stays over for the grace period, and
// lifts what it took once the account is back under. Actions see the
// customer as the ones before them in the round left it.
func (m *Module) evaluate(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], values map[string]int64, meters meterSet, now time.Time) error {
	svc := m.services()
	plan, err := Plan.Get(ctx, svc.Store, sub.Spec.Plan)
	if err != nil {
		return err
	}
	acct, err := account.Kind.Get(ctx, svc.Store, sub.Scope.ID)
	if err != nil {
		return err
	}
	usage := m.usageStore()
	states, err := usage.States(ctx, sub.Scope.ID)
	if err != nil {
		return err
	}
	limits := sub.Spec.Limits(plan.Spec)
	policy := plan.Spec.OverLimit
	var errs []error
	var round []*standing
	for _, meter := range slices.Sorted(maps.Keys(limits)) {
		value, measured := values[meter]
		if !measured {
			continue
		}
		limit := limits[meter]
		level, percent := levelOf(value, limit, policy.warnPercent())
		st, known := states[meter]
		if !known {
			st = meterState{Level: LevelOK, Since: now}
		}
		ev := UsageEvent{
			Account: sub.Scope.ID, Slug: acct.Spec.Slug, Meter: meter, Unit: string(meters.unit(meter)), Value: value, Limit: limit,
			Percent: percent, Action: policy.actionFor(meter),
		}
		if level != st.Level {
			prev := st.Level
			st.Level, st.Since = level, now
			switch {
			case level == LevelOver:
				errs = append(errs, m.publishUsage(ctx, sub, EventUsageExceeded, ev))
			case level == LevelWarning && prev == LevelOK:
				errs = append(errs, m.publishUsage(ctx, sub, EventUsageWarning, ev))
			case level == LevelOK || prev == LevelOver:
				errs = append(errs, m.publishUsage(ctx, sub, EventUsageRecovered, ev))
			}
			// The customer hears of a limit getting nearer, not of every
			// step back.
			if level == LevelOK {
				st.Notified = ""
			}
		}
		if level != LevelOK && st.Notified != level && !(level == LevelWarning && st.Notified == LevelOver) {
			if err := m.tellCustomer(ctx, sub, meters, ev, level); err != nil {
				m.log().Warn("telling a customer about a limit", "account", sub.Scope.ID, "meter", meter, "error", err)
			} else {
				st.Notified = level
			}
		}
		s := &standing{meter: meter, st: st, keep: level != LevelOK || known}
		if level == LevelOver && now.Sub(st.Since) >= time.Duration(policy.GraceHours)*time.Hour {
			s.due = policy.actionFor(meter)
		}
		round = append(round, s)
	}
	// Meters the plan no longer limits have nothing to stand against, so
	// what Racksail did about them is lifted and their states go.
	var gone []*standing
	for _, meter := range slices.Sorted(maps.Keys(states)) {
		if _, limited := limits[meter]; !limited {
			gone = append(gone, &standing{meter: meter, st: states[meter]})
		}
	}
	// The levels are saved, and the states of meters the plan no longer
	// limits deleted, before anything is done about them: lifting or
	// taking a slowdown or suspension changes the customer, whose reconcile
	// puts these levels in its status, and one that read the last round's
	// would write them over this round's.
	save := func(s *standing) {
		if err := usage.SetState(ctx, sub.Scope.ID, s.meter, s.st); err != nil {
			errs = append(errs, err)
		}
	}
	for _, s := range round {
		if s.keep {
			save(s)
		}
	}
	for _, s := range gone {
		if err := usage.DeleteState(ctx, sub.Scope.ID, s.meter); err != nil {
			errs = append(errs, err)
		}
	}
	release := func(s *standing) {
		if err := m.lift(ctx, sub, s.meter, s.st.Acted, holder(round, s.meter, s.st.Acted)); err != nil {
			errs = append(errs, err)
			return
		}
		s.st.Acted, s.changed = "", true
	}
	for _, s := range round {
		if s.st.Acted != "" && s.st.Level != LevelOver {
			release(s)
		}
	}
	for _, s := range gone {
		if s.st.Acted != "" {
			release(s)
		}
	}
	for _, s := range round {
		if s.due == "" || s.st.Acted != "" {
			continue
		}
		acted, err := m.act(ctx, sub, s.meter, s.due)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s.st.Acted, s.changed = acted, true
	}
	for _, s := range round {
		if s.keep && s.changed {
			save(s)
		}
	}
	if err := m.writeUsage(ctx, sub, limits, now); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// writeUsage puts an account's latest usage in its customer's status.
func (m *Module) writeUsage(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], limits map[string]int64, now time.Time) error {
	lines, at, err := m.usageLines(ctx, sub, limits)
	if err != nil {
		return err
	}
	if at == nil {
		at = &now
	}
	return updateStatusOf(ctx, m.services().Store, sub.ID, func(st *CustomerStatus) {
		st.Usage, st.UsageAt = lines, at
	})
}

// usageLines are an account's usage of every meter it has a limit on or
// was measured on, as the screens show them.
func (m *Module) usageLines(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], limits map[string]int64) ([]UsageLine, *time.Time, error) {
	usage := m.usageStore()
	latest, err := usage.Latest(ctx, sub.Scope.ID)
	if err != nil {
		return nil, nil, err
	}
	states, err := usage.States(ctx, sub.Scope.ID)
	if err != nil {
		return nil, nil, err
	}
	meters := m.meters()
	var at *time.Time
	var out []UsageLine
	for _, meter := range meters.list() {
		sample, measured := latest[meter.Name]
		limit, limited := limits[meter.Name]
		if !measured && !limited {
			continue
		}
		line := UsageLine{Meter: meter.Name, Title: meter.Title, Unit: string(meter.Unit), Value: sample.Value, Level: LevelOK}
		if limited {
			l := limit
			line.Limit = &l
			line.Level, line.Percent = levelOf(sample.Value, limit, defaultWarnPercent)
		}
		if st, ok := states[meter.Name]; ok {
			line.Level = st.Level
			since := st.Since
			line.Since = &since
		}
		if measured && (at == nil || sample.At.After(*at)) {
			t := sample.At
			at = &t
		}
		out = append(out, line)
	}
	for _, name := range sortedLimits(limits) {
		if _, known := meters[name]; known {
			continue
		}
		l := limits[name]
		sample := latest[name]
		level, percent := levelOf(sample.Value, l, defaultWarnPercent)
		out = append(out, UsageLine{Meter: name, Title: name, Unit: string(meters.unit(name)), Value: sample.Value, Limit: &l, Level: level, Percent: percent})
	}
	return out, at, nil
}

// publishUsage publishes a usage event and tells the account's billing
// systems.
func (m *Module) publishUsage(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], typ string, ev UsageEvent) error {
	svc := m.services()
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	severity := events.SeverityInfo
	message := fmt.Sprintf("%s is back within its %s limit.", ev.Slug, ev.Meter)
	switch typ {
	case EventUsageWarning:
		severity, message = events.SeverityNotice, fmt.Sprintf("%s uses %d%% of its %s limit.", ev.Slug, ev.Percent, ev.Meter)
	case EventUsageExceeded:
		severity, message = events.SeverityWarning, fmt.Sprintf("%s went over its %s limit.", ev.Slug, ev.Meter)
	}
	// The event's ID is the notice's, so billing systems that follow both
	// can match them.
	e := events.Event{
		ID: store.NewID(events.EventPrefix), Type: typ, Severity: severity, Subject: sub.ID, Kind: Customer.Name(), Scope: sub.Scope,
		Actor: auth.System("hosting"), Message: message, Data: data,
	}
	if svc.Events != nil {
		if err := svc.Events.Publish(ctx, e); err != nil {
			return err
		}
	}
	return m.tellBilling(ctx, sub, hooks.BillingNotice{
		ID: string(e.ID), Event: typ, Time: time.Now().UTC(), Reason: string(ev.Action),
		Usage: []hooks.BillingUsage{{Meter: ev.Meter, Unit: ev.Unit, Value: ev.Value, Limit: ev.Limit}},
	})
}

// tellCustomer emails the customer that a limit is near or reached.
func (m *Module) tellCustomer(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], meters meterSet, ev UsageEvent, level Level) error {
	c, err := m.addresseeOf(ctx, m.services().Store, sub)
	if err != nil {
		return err
	}
	vars := map[string]any{
		"what": meterWords(ev.Meter, meters.title(ev.Meter)), "used": formatAmount(ev.Value, meters.unit(ev.Meter), c.locale),
		"limit": formatAmount(ev.Limit, meters.unit(ev.Meter), c.locale), "percent": ev.Percent,
		"action": wordsOf("hosting.overlimit."+string(ev.Action), nil),
	}
	template := TemplateUsageWarning
	severity := events.SeverityNotice
	if level == LevelOver {
		template, severity = TemplateUsageExceeded, events.SeverityWarning
	}
	_, err = m.sendEmail(ctx, m.services().Store, sub, template, vars, severity, fmt.Sprintf("%s/%s/%s/%s", sub.ID, template, ev.Meter, dayOf(time.Now())))
	return err
}

// act takes the plan's action on an account that stayed over a meter's
// limit, as Racksail, so it lifts the same once the account is back under.
// It answers with what is done about the meter now: the action, when
// Racksail took it or took it already for another of the account's limits,
// or nothing, when telling the customer is all the plan does, which
// happened already, or when someone slowed down or suspended the account
// by hand, which Racksail leaves to them.
func (m *Module) act(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], meter string, action OverLimitAction) (OverLimitAction, error) {
	var change changeset.Change
	var title string
	switch action {
	case ActionThrottle:
		if t := sub.Spec.Throttle; t != nil {
			if t.Automatic {
				return ActionThrottle, nil
			}
			return "", nil
		}
		input, _ := json.Marshal(ThrottleInput{Meter: meter})
		change = changeset.Change{Op: changeset.OpAction, Kind: Customer.Name(), ID: sub.ID, Action: ActionThrottleAccount, Input: input}
		title = "Slow down an account over its " + meter + " limit"
	case ActionSuspend:
		if sub.Spec.effectiveState() != StateActive {
			if s := sub.Spec.Suspension; s != nil && s.Automatic && sub.Spec.effectiveState() == StateSuspended {
				return ActionSuspend, nil
			}
			return "", nil
		}
		input, _ := json.Marshal(SuspendInput{Reason: ReasonOverLimit, Meter: meter})
		change = changeset.Change{Op: changeset.OpAction, Kind: Customer.Name(), ID: sub.ID, Action: ActionSuspendAccount, Input: input}
		title = "Suspend an account over its " + meter + " limit"
	default:
		return "", nil
	}
	if err := m.submitFor(ctx, sub, title, change); err != nil {
		return "", err
	}
	return action, nil
}

// lift takes back what Racksail did on its own about a meter once the
// account is back under its limit, or the plan no longer limits it. When
// next, another of the account's limits, is still over and the same
// slowdown or suspension holds for it, it is handed over to that one
// instead, so the account isn't let go and caught again.
func (m *Module) lift(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], meter string, acted OverLimitAction, next string) error {
	title := "Let an account back within its " + meter + " limit go"
	switch acted {
	case ActionThrottle:
		t := sub.Spec.Throttle
		if t == nil || !t.Automatic || t.Meter != meter {
			return nil
		}
		if next != "" {
			spec := sub.Spec
			throttle := *t
			throttle.Meter, throttle.Reason = next, ""
			spec.Throttle = &throttle
			return m.handOver(ctx, sub, spec, "Keep an account slowed down for its "+next+" limit")
		}
		return m.submitFor(ctx, sub, title, changeset.Change{Op: changeset.OpAction, Kind: Customer.Name(), ID: sub.ID, Action: ActionUnthrottle})
	case ActionSuspend:
		s := sub.Spec.Suspension
		if s == nil || !s.Automatic || s.Meter != meter || sub.Spec.effectiveState() != StateSuspended {
			return nil
		}
		if next != "" {
			spec := sub.Spec
			suspension := *s
			suspension.Meter = next
			spec.Suspension = &suspension
			return m.handOver(ctx, sub, spec, "Keep an account suspended for its "+next+" limit")
		}
		return m.submitFor(ctx, sub, title, changeset.Change{Op: changeset.OpAction, Kind: Customer.Name(), ID: sub.ID, Action: ActionUnsuspendAccount})
	}
	return nil
}

// handOver changes which meter a slowdown or suspension Racksail took is
// for, which tells nobody, since the account stays as it is.
func (m *Module) handOver(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], spec CustomerSpec, title string) error {
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	return m.submitFor(ctx, sub, title, changeset.Change{Op: changeset.OpUpdate, Kind: Customer.Name(), ID: sub.ID, Spec: raw})
}

// submitFor submits a change of a customer as Racksail, and reads the
// customer again, so what the round does next starts from what this one
// left: the change set's settings are written once it is submitted.
func (m *Module) submitFor(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], title string, change changeset.Change) error {
	svc := m.services()
	if _, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("hosting"), Title: title, Changes: []changeset.Change{change}}); err != nil {
		return err
	}
	fresh, err := Customer.Get(ctx, svc.Store, sub.ID)
	if err != nil {
		return err
	}
	*sub = *fresh
	return nil
}

// removeIfDue removes a terminated account whose data retention ended: the
// account, everything that belongs to it and its files, in one change set
// whose preview the change history keeps.
func (m *Module) removeIfDue(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], now time.Time) error {
	if sub.Spec.effectiveState() != StateTerminated || sub.Status.RemoveAt == nil || now.Before(*sub.Status.RemoveAt) {
		return nil
	}
	svc := m.services()
	acct, _ := account.Kind.Get(ctx, svc.Store, sub.Scope.ID)
	if svc.Hooks != nil && acct != nil {
		removal := Removal{Account: acct.ID, Slug: acct.Spec.Slug, Billing: sub.Spec.Billing, RemoveAt: *sub.Status.RemoveAt}
		if err := svc.Hooks.Check(ctx, PointAccountRemove, auth.System("hosting"), removal); err != nil {
			m.log().Info("a hook holds back removing a terminated account", "account", acct.ID, "reason", err)
			return nil
		}
	}
	req, err := removalRequest(ctx, svc.Store, svc.Kinds, sub.Scope.ID)
	if err != nil {
		return err
	}
	cs, err := svc.Pipeline.Submit(ctx, req)
	if err != nil {
		return err
	}
	if acct != nil && svc.Events != nil {
		data, _ := json.Marshal(AccountRemoved{Account: acct.ID, Slug: acct.Spec.Slug, Billing: sub.Spec.Billing})
		e := events.Event{
			ID: store.NewID(events.EventPrefix), Type: EventAccountRemoved, Severity: events.SeverityNotice, Subject: acct.ID, Kind: account.Kind.Name(), Scope: acct.Scope,
			Actor: auth.System("hosting"), ChangeSet: cs.ID, Message: fmt.Sprintf("%s's data retention ended, and it is being removed.", acct.Spec.Slug), Data: data,
		}
		if err := svc.Events.Publish(ctx, e); err != nil {
			return err
		}
		// The account is on its way out, so its billing systems hear of it
		// as it was read.
		return m.tellBillingOf(ctx, acct, sub, hooks.BillingNotice{ID: string(e.ID), Event: EventAccountRemoved, Time: now})
	}
	return nil
}

// removalRequest deletes an account with everything that belongs to it:
// the resources of every kind kept in accounts, newest first, then its
// customer and last the account itself.
func removalRequest(ctx context.Context, rd store.Reader, kinds *store.KindRegistry, acct store.ID) (changeset.Request, error) {
	scope := store.AccountScope(acct)
	var changes []changeset.Change
	var subs []changeset.Change
	for _, k := range kinds.All() {
		info := k.Info()
		if info.Name == account.Kind.Name() || !info.OwnedAt(store.ScopeAccount) {
			continue
		}
		list, err := listAll(ctx, rd, store.Query{Kind: info.Name, Scope: &scope})
		if err != nil {
			return changeset.Request{}, err
		}
		for i := len(list) - 1; i >= 0; i-- {
			c := changeset.Change{Op: changeset.OpDelete, Kind: info.Name, ID: list[i].ID}
			if info.Name == Customer.Name() {
				subs = append(subs, c)
				continue
			}
			changes = append(changes, c)
		}
	}
	changes = append(changes, subs...)
	changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: account.Kind.Name(), ID: acct})
	return changeset.Request{Actor: auth.System("hosting"), Title: "Remove a terminated account whose data retention ended", Changes: changes}, nil
}

// reportMonth sends an account's usage of the month that ended, once.
func (m *Module) reportMonth(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], now time.Time) error {
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	end := start.AddDate(0, 1, 0)
	period := start.Format("2006-01")
	usage := m.usageStore()
	done, err := usage.Reported(ctx, sub.Scope.ID, period)
	if err != nil || done {
		return err
	}
	peaks, err := usage.Peaks(ctx, sub.Scope.ID, start, end)
	if err != nil {
		return err
	}
	if len(peaks) == 0 {
		// Nothing was measured that month, as for an account opened since.
		return usage.MarkReported(ctx, sub.Scope.ID, period, now)
	}
	svc := m.services()
	acct, err := account.Kind.Get(ctx, svc.Store, sub.Scope.ID)
	if err != nil {
		return err
	}
	report := MonthlyUsage{Account: acct.ID, Slug: acct.Spec.Slug, Period: period, Peaks: peaks, Billing: sub.Spec.Billing}
	var limits map[string]int64
	if plan, err := Plan.Get(ctx, svc.Store, sub.Spec.Plan); err == nil {
		report.Plan, limits = plan.Spec.Code, sub.Spec.Limits(plan.Spec)
		report.Limits = limits
	}
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	e := events.Event{
		ID: store.NewID(events.EventPrefix), Type: EventUsageMonthly, Severity: events.SeverityInfo, Subject: sub.ID, Kind: Customer.Name(), Scope: sub.Scope,
		Actor: auth.System("hosting"), Message: fmt.Sprintf("%s's usage of %s.", acct.Spec.Slug, period), Data: data,
	}
	if svc.Events != nil {
		if err := svc.Events.Publish(ctx, e); err != nil {
			return err
		}
	}
	meters := m.meters()
	var lines []hooks.BillingUsage
	for _, meter := range slices.Sorted(maps.Keys(peaks)) {
		lines = append(lines, hooks.BillingUsage{Meter: meter, Unit: string(meters.unit(meter)), Value: peaks[meter], Limit: limits[meter]})
	}
	// The report of a month is one notice however often it is sent, and a
	// billing system that can't take it now is sent it again, so the month
	// counts as reported once every connection took it or holds it.
	if err := m.tellBilling(ctx, sub, hooks.BillingNotice{
		ID: string(EventUsageMonthly) + "/" + string(sub.Scope.ID) + "/" + period, Event: EventUsageMonthly, Time: now, Plan: report.Plan, Usage: lines,
		Period: &hooks.BillingPeriod{Start: start, End: end},
	}); err != nil {
		return err
	}
	return usage.MarkReported(ctx, sub.Scope.ID, period, now)
}

// totalResellers puts what each reseller's customers use together, against
// its allocation, in the reseller's status.
func (m *Module) totalResellers(ctx context.Context, latest map[store.ID]map[string]int64, meters meterSet, now time.Time) error {
	svc := m.services()
	resellers, err := listAll(ctx, svc.Store, store.Query{Kind: Reseller.Name()})
	if err != nil {
		return err
	}
	var errs []error
	for _, res := range resellers {
		r, err := Reseller.Decode(res)
		if err != nil {
			return err
		}
		subs, err := resellerCustomers(ctx, svc.Store, r.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		totals := map[string]int64{}
		for _, sub := range subs {
			for meter, v := range latest[sub.Scope.ID] {
				if meters.unit(meter) != "" {
					totals[meter] += v
				}
			}
		}
		var lines []UsageLine
		names := slices.Sorted(maps.Keys(r.Spec.Allocation.Limits))
		for meter := range totals {
			if _, ok := r.Spec.Allocation.Limits[meter]; !ok && knownMeter(meter) {
				names = append(names, meter)
			}
		}
		sort.Strings(names)
		names = slices.Compact(names)
		for _, meter := range names {
			line := UsageLine{Meter: meter, Title: meters.title(meter), Unit: string(meters.unit(meter)), Value: totals[meter], Level: LevelOK}
			if limit, ok := r.Spec.Allocation.Limits[meter]; ok {
				l := limit
				line.Limit = &l
				line.Level, line.Percent = levelOf(totals[meter], limit, defaultWarnPercent)
			}
			lines = append(lines, line)
		}
		allocated, err := allocatedLines(ctx, svc.Store, r, subs, meters)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		at := now
		count := len(subs)
		if err := updateStatusOf(ctx, svc.Store, r.ID, func(st *ResellerStatus) {
			st.Usage, st.UsageAt, st.Accounts, st.Allocated = lines, &at, count, allocated
		}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// tellBilling tells the billing systems connected for an account what
// happened to it. A billing system that can't be told now is told again
// later, and what happened never waits for it; the error is about keeping
// a notice to send again.
func (m *Module) tellBilling(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], n hooks.BillingNotice) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	acct, err := account.Kind.Get(ctx, svc.Store, sub.Scope.ID)
	if err != nil {
		return nil
	}
	return m.tellBillingOf(ctx, acct, sub, n)
}

// tellBillingOf tells an account's billing systems what happened to it,
// with the account as it was read, which may be on its way out.
func (m *Module) tellBillingOf(ctx context.Context, acct *store.Object[account.AccountSpec, account.AccountStatus], sub *store.Object[CustomerSpec, CustomerStatus], n hooks.BillingNotice) error {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return nil
	}
	scopes := []store.Scope{store.ServerScope()}
	if acct.Spec.Reseller != "" {
		scopes = append(scopes, store.ResellerScope(acct.Spec.Reseller))
	}
	conns, _, err := Billing.List(ctx, svc.Store, store.Query{Scopes: scopes, Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	n.Account = hooks.BillingAccount{ID: acct.ID, Slug: acct.Spec.Slug, Customer: sub.Spec.Billing.Customer, Service: sub.Spec.Billing.Service}
	if n.Plan == "" {
		if plan, err := Plan.Get(ctx, svc.Store, sub.Spec.Plan); err == nil {
			n.Plan = plan.Spec.Code
		}
	}
	if n.Time.IsZero() {
		n.Time = time.Now().UTC()
	}
	var errs []error
	for _, conn := range conns {
		if conn.Deleted() || !conn.Spec.wants(n.Event) || (n.Event == EventUsageMonthly && !conn.Spec.UsageReports) {
			continue
		}
		now := time.Now().UTC()
		sendErr := m.notify(ctx, conn, n)
		var holdErr error
		if sendErr != nil {
			m.log().Warn("telling a billing system", "billing", conn.ID, "event", n.Event, "error", sendErr)
			holdErr = m.usageStore().Hold(ctx, heldNotice{
				Connection: conn.ID, Account: acct.ID, Notice: n, Attempts: 1, First: now, Next: now.Add(billingBackoff(1)), Error: sendErr.Error(),
			})
			errs = append(errs, holdErr)
		}
		m.recordBilling(ctx, conn.ID, sendErr, false, now)
	}
	return errors.Join(errs...)
}

// How notices a billing system couldn't be told are sent again: after a
// pause that doubles each time up to its longest, for a week, after which
// they are given up.
const (
	billingRetryFirst   = 15 * time.Minute
	billingRetryLongest = 6 * time.Hour
	billingGiveUp       = 7 * 24 * time.Hour
	billingRetryBatch   = 500
)

// billingBackoff is the pause before a notice is sent again after it was
// sent attempts times.
func billingBackoff(attempts int) time.Duration {
	d := billingRetryFirst
	for i := 1; i < attempts && d < billingRetryLongest; i++ {
		d *= 2
	}
	return min(d, billingRetryLongest)
}

// notify sends a notice through a billing connection's provider.
func (m *Module) notify(ctx context.Context, conn *store.Object[BillingSpec, BillingStatus], n hooks.BillingNotice) error {
	svc := m.services()
	p, err := openBilling(ctx, svc.Hooks.Registry, svc.Secrets, conn)
	if err != nil {
		return err
	}
	return p.Notify(ctx, n)
}

// recordBilling keeps how telling a billing connection went in its status:
// a notice sent, one that failed, or, with gaveUp, one given up for good.
func (m *Module) recordBilling(ctx context.Context, conn store.ID, sendErr error, gaveUp bool, now time.Time) {
	held, err := m.usageStore().Held(ctx, conn)
	if err != nil {
		m.log().Warn("counting held billing notices", "billing", conn, "error", err)
	}
	err = updateStatusOf(ctx, m.services().Store, conn, func(st *BillingStatus) {
		st.Pending = int64(held)
		switch {
		case gaveUp:
			st.Failed++
		case sendErr != nil:
			st.LastError = sendErr.Error()
		default:
			st.Sent++
			st.LastSent, st.LastError = &now, ""
		}
	})
	if err != nil && !store.ErrNotFound.Is(err) {
		m.log().Warn("recording a billing notice", "billing", conn, "error", err)
	}
}

// retryBilling sends again the notices billing systems couldn't be told,
// whose time came, and gives up those held for a week. A connection that
// is gone takes its notices with it, and one that is disabled keeps them
// until it is enabled again or they are given up.
func (m *Module) retryBilling(ctx context.Context, now time.Time) error {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return nil
	}
	usage := m.usageStore()
	due, err := usage.Due(ctx, now, billingRetryBatch)
	if err != nil {
		return err
	}
	var errs []error
	for _, h := range due {
		conn, err := Billing.Get(ctx, svc.Store, h.Connection)
		switch {
		case store.ErrNotFound.Is(err) || (err == nil && conn.Deleted()):
			errs = append(errs, usage.Release(ctx, h.Connection, h.Notice.ID))
			continue
		case err != nil:
			errs = append(errs, err)
			continue
		}
		if now.Sub(h.First) >= billingGiveUp {
			m.log().Warn("giving up telling a billing system", "billing", conn.ID, "event", h.Notice.Event, "notice", h.Notice.ID, "error", h.Error)
			if err := usage.Release(ctx, h.Connection, h.Notice.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			m.recordBilling(ctx, conn.ID, nil, true, now)
			continue
		}
		if conn.Spec.Disabled {
			continue
		}
		sendErr := m.notify(ctx, conn, h.Notice)
		if sendErr == nil {
			if err := usage.Release(ctx, h.Connection, h.Notice.ID); err != nil {
				errs = append(errs, err)
			}
		} else {
			h.Attempts++
			h.Next, h.Error = now.Add(billingBackoff(h.Attempts)), sendErr.Error()
			errs = append(errs, usage.Hold(ctx, h))
		}
		m.recordBilling(ctx, conn.ID, sendErr, false, now)
	}
	return errors.Join(errs...)
}

// formatAmount writes a usage value as people read it in its unit, with
// its numbers written as the language the customer's emails are in writes
// them.
func formatAmount(v int64, unit capabilities.UsageUnit, locale string) string {
	return formatAmountIn(v, unit, textLocale(locale))
}

// formatAmountIn writes a usage value in its unit, with its numbers
// written as a language writes them.
func formatAmountIn(v int64, unit capabilities.UsageUnit, l i18n.Locale) string {
	switch unit {
	case capabilities.UsageBytes, capabilities.UsageBytesPerMonth:
		return formatBytesIn(v, l)
	case capabilities.UsagePerHour:
		return amountWords(l, "hosting.amount.per_hour", map[string]any{"count": v})
	}
	return amountWords(l, "hosting.amount.count", map[string]any{"count": v})
}

// formatBytes writes a size with binary units, as the panel shows sizes,
// in English.
func formatBytes(v int64) string { return formatBytesIn(v, i18n.English) }

// formatBytesIn writes a size with binary units, to a tenth, with its
// numbers written as a language writes them.
func formatBytesIn(v int64, l i18n.Locale) string {
	n, symbol := byteAmount(v)
	return amountWords(l, "hosting.amount.bytes", map[string]any{"count": n, "unit": symbol})
}

// byteAmount is a size in the binary unit that suits it, as the panel
// shows sizes: the number, to a tenth, and the unit's symbol, such as 1.5
// and GiB.
func byteAmount(v int64) (any, string) {
	const unit = 1024
	if v < unit {
		return v, "B"
	}
	div, exp := int64(unit), 0
	for n := v / unit; n >= unit && exp < 5; n /= unit {
		div *= unit
		exp++
	}
	return math.Round(float64(v)/float64(div)*10) / 10, string("KMGTPE"[exp]) + "iB"
}

// amountWords writes an amount's message with a language's numbers, even
// where the catalog has the message in English alone.
func amountWords(l i18n.Locale, key string, params map[string]any) string {
	return i18n.FormatIn(l, rawWords(string(l), key), params)
}

// textLocale is the language a customer's emails are written in: theirs,
// or its base language, when the catalog has it, and English otherwise,
// whose numbers they then take too.
func textLocale(locale string) i18n.Locale {
	c, err := Messages()
	l := i18n.Locale(locale)
	if err != nil || c == nil || l == "" {
		return i18n.English
	}
	have := c.Locales()
	for _, try := range []i18n.Locale{l, l.Base()} {
		if slices.Contains(have, try) {
			return try
		}
	}
	return i18n.English
}
