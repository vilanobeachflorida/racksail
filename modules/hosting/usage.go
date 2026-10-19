package hosting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	if svc.Agent != nil {
		got, err := MeasureAccount.Call(ctx, svc.Agent, MeasureAccountInput{Slug: acct.Spec.Slug}, agent.CallOptions{Owner: sub.ID})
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
	if view.domains != nil {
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

// evaluate compares an account's usage with its limits: it publishes and
// tells the customer when a limit comes near or goes over, takes the
// plan's action once the account stays over for the grace period, and
// lifts what it took once the account is back under.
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
				if lifted, err := m.lift(ctx, sub, meter); err != nil {
					errs = append(errs, err)
				} else if lifted {
					st.Acted = ""
				}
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
		if level == LevelOver && st.Acted == "" && now.Sub(st.Since) >= time.Duration(policy.GraceHours)*time.Hour {
			acted, err := m.act(ctx, sub, meter, policy.actionFor(meter))
			if err != nil {
				errs = append(errs, err)
			} else {
				st.Acted = acted
			}
		}
		if level == LevelOK && !known {
			continue
		}
		if err := usage.SetState(ctx, sub.Scope.ID, meter, st); err != nil {
			errs = append(errs, err)
		}
	}
	// Meters the plan no longer limits have nothing to stand against.
	for meter, st := range states {
		if _, limited := limits[meter]; limited {
			continue
		}
		if st.Acted != "" {
			if _, err := m.lift(ctx, sub, meter); err != nil {
				errs = append(errs, err)
			}
		}
		if err := usage.DeleteState(ctx, sub.Scope.ID, meter); err != nil {
			errs = append(errs, err)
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
	e := events.Event{
		Type: typ, Severity: severity, Subject: sub.ID, Kind: Customer.Name(), Scope: sub.Scope,
		Actor: auth.System("hosting"), Message: message, Data: data,
	}
	if svc.Events != nil {
		if err := svc.Events.Publish(ctx, e); err != nil {
			return err
		}
	}
	m.tellBilling(ctx, sub, hooks.BillingNotice{
		ID: string(e.ID), Event: typ, Time: time.Now().UTC(), Reason: string(ev.Action),
		Usage: []hooks.BillingUsage{{Meter: ev.Meter, Unit: ev.Unit, Value: ev.Value, Limit: ev.Limit}},
	})
	return nil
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

// act takes the plan's action on an account that stayed over a limit: it
// slows the account down or suspends it, as Racksail, so it lifts the same
// once the account is back under. Telling the customer is all notify does,
// and that happened already.
func (m *Module) act(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], meter string, action OverLimitAction) (OverLimitAction, error) {
	var change changeset.Change
	var title string
	switch action {
	case ActionThrottle:
		if sub.Spec.Throttle != nil {
			return "", nil
		}
		input, _ := json.Marshal(ThrottleInput{Meter: meter, Reason: "over the " + meter + " limit"})
		change = changeset.Change{Op: changeset.OpAction, Kind: Customer.Name(), ID: sub.ID, Action: ActionThrottleAccount, Input: input}
		title = "Slow down an account over its " + meter + " limit"
	case ActionSuspend:
		if sub.Spec.effectiveState() != StateActive {
			return "", nil
		}
		input, _ := json.Marshal(SuspendInput{Reason: ReasonOverLimit, Meter: meter})
		change = changeset.Change{Op: changeset.OpAction, Kind: Customer.Name(), ID: sub.ID, Action: ActionSuspendAccount, Input: input}
		title = "Suspend an account over its " + meter + " limit"
	default:
		return "", nil
	}
	if _, err := m.services().Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("hosting"), Title: title, Changes: []changeset.Change{change}}); err != nil {
		return "", err
	}
	return action, nil
}

// lift takes back what Racksail did on its own about a meter once the
// account is back under its limit. It reports whether it did anything.
func (m *Module) lift(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], meter string) (bool, error) {
	var changes []changeset.Change
	if t := sub.Spec.Throttle; t != nil && t.Automatic && t.Meter == meter {
		changes = append(changes, changeset.Change{Op: changeset.OpAction, Kind: Customer.Name(), ID: sub.ID, Action: ActionUnthrottle})
	}
	if s := sub.Spec.Suspension; s != nil && s.Automatic && s.Meter == meter && sub.Spec.effectiveState() == StateSuspended {
		changes = append(changes, changeset.Change{Op: changeset.OpAction, Kind: Customer.Name(), ID: sub.ID, Action: ActionUnsuspendAccount})
	}
	if len(changes) == 0 {
		return false, nil
	}
	// One action at a time: each plans against the settings the one before
	// left.
	for _, c := range changes {
		req := changeset.Request{Actor: auth.System("hosting"), Title: "Let an account back within its " + meter + " limit go", Changes: []changeset.Change{c}}
		if _, err := m.services().Pipeline.Submit(ctx, req); err != nil {
			return false, err
		}
	}
	return true, nil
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
			Type: EventAccountRemoved, Severity: events.SeverityNotice, Subject: acct.ID, Kind: account.Kind.Name(), Scope: acct.Scope,
			Actor: auth.System("hosting"), ChangeSet: cs.ID, Message: fmt.Sprintf("%s's data retention ended, and it is being removed.", acct.Spec.Slug), Data: data,
		}
		if err := svc.Events.Publish(ctx, e); err != nil {
			return err
		}
		// The account is on its way out, so its billing systems hear of it
		// as it was read.
		m.tellBillingOf(ctx, acct, sub, hooks.BillingNotice{ID: string(e.ID), Event: EventAccountRemoved, Time: now})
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
		Type: EventUsageMonthly, Severity: events.SeverityInfo, Subject: sub.ID, Kind: Customer.Name(), Scope: sub.Scope,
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
	m.tellBilling(ctx, sub, hooks.BillingNotice{
		ID: string(e.ID), Event: EventUsageMonthly, Time: now, Plan: report.Plan, Usage: lines,
		Period: &hooks.BillingPeriod{Start: start, End: end},
	})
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
// happened to it. Failures are recorded on the connection, never stopping
// what happened.
func (m *Module) tellBilling(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], n hooks.BillingNotice) {
	svc := m.services()
	if svc == nil {
		return
	}
	acct, err := account.Kind.Get(ctx, svc.Store, sub.Scope.ID)
	if err != nil {
		return
	}
	m.tellBillingOf(ctx, acct, sub, n)
}

// tellBillingOf tells an account's billing systems what happened to it,
// with the account as it was read, which may be on its way out.
func (m *Module) tellBillingOf(ctx context.Context, acct *store.Object[account.AccountSpec, account.AccountStatus], sub *store.Object[CustomerSpec, CustomerStatus], n hooks.BillingNotice) {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return
	}
	scopes := []store.Scope{store.ServerScope()}
	if acct.Spec.Reseller != "" {
		scopes = append(scopes, store.ResellerScope(acct.Spec.Reseller))
	}
	conns, _, err := Billing.List(ctx, svc.Store, store.Query{Scopes: scopes, Limit: store.MaxLimit})
	if err != nil {
		return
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
	for _, conn := range conns {
		if conn.Deleted() || !conn.Spec.wants(n.Event) || (n.Event == EventUsageMonthly && !conn.Spec.UsageReports) {
			continue
		}
		var sendErr error
		p, err := openBilling(ctx, svc.Hooks.Registry, svc.Secrets, conn)
		if err == nil {
			sendErr = p.Notify(ctx, n)
		} else {
			sendErr = err
		}
		now := time.Now().UTC()
		if err := updateStatusOf(ctx, svc.Store, conn.ID, func(st *BillingStatus) {
			if sendErr != nil {
				st.Failed++
				st.LastError = sendErr.Error()
				return
			}
			st.Sent++
			st.LastSent, st.LastError = &now, ""
		}); err != nil {
			m.log().Warn("recording a billing notice", "billing", conn.ID, "error", err)
		}
		if sendErr != nil {
			m.log().Warn("telling a billing system", "billing", conn.ID, "event", n.Event, "error", sendErr)
		}
	}
}

// formatAmount writes a usage value as people read it in its unit.
func formatAmount(v int64, unit capabilities.UsageUnit, locale string) string {
	switch unit {
	case capabilities.UsageBytes, capabilities.UsageBytesPerMonth:
		return formatBytes(v)
	case capabilities.UsagePerHour:
		return fmt.Sprintf("%d/h", v)
	}
	return fmt.Sprint(v)
}

// formatBytes writes a size with binary units, as the panel shows sizes.
func formatBytes(v int64) string {
	const unit = 1024
	if v < unit {
		return fmt.Sprintf("%d B", v)
	}
	div, exp := int64(unit), 0
	for n := v / unit; n >= unit && exp < 5; n /= unit {
		div *= unit
		exp++
	}
	value := float64(v) / float64(div)
	text := fmt.Sprintf("%.1f", value)
	text = strings.TrimSuffix(text, ".0")
	return text + " " + string("KMGTPE"[exp]) + "iB"
}
