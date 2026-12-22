package monitoring

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The checker runs every check on its schedule: the checks people add, and
// the health checks of what modules run, which the services view shows.
// A check is down once it failed as many times in a row as it allows, and
// up again with its first pass.

// Limits of the checker.
const (
	checkTick       = 5 * time.Second
	checkWorkers    = 16
	statusEvery     = 5 * time.Minute
	serviceFailures = 2
)

// checkState is where one check stands.
type checkState struct {
	// ID is the check resource's, or svc:<target>:<check> for a service's.
	ID       string
	State    string
	Since    time.Time
	Failures int
	Last     CheckResult
	Next     time.Time
	// Written is when a check resource's status was last written.
	Written time.Time
}

// checker runs checks.
type checker struct {
	m *Module

	mu      sync.Mutex
	states  map[string]*checkState
	running map[string]bool
	// down are the services' checks that are down and since when, as the
	// module's tables keep them across restarts.
	down map[string]time.Time
	sem  chan struct{}
	wg   sync.WaitGroup

	// loadMu is held while down is read from the tables, which happens
	// once, the first time a service's check runs.
	loadMu sync.Mutex
	loaded bool
}

func newChecker(m *Module) *checker {
	return &checker{m: m, states: map[string]*checkState{}, running: map[string]bool{}, down: map[string]time.Time{}, sem: make(chan struct{}, checkWorkers)}
}

// run runs due checks until ctx ends, and waits for those under way.
func (c *checker) run(ctx context.Context) {
	defer c.wg.Wait()
	t := time.NewTicker(checkTick)
	defer t.Stop()
	for {
		c.tick(ctx, c.m.now(), true)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// dueCheck is a check to run now.
type dueCheck struct {
	id       string
	probe    probe
	every    time.Duration
	failures int
	check    *store.Object[CheckSpec, CheckStatus]
	service  *watched
	name     string
}

// tick starts the checks that are due; with async false it runs them and
// waits, as tests do.
func (c *checker) tick(ctx context.Context, now time.Time, async bool) {
	for _, d := range c.due(ctx, now) {
		c.mu.Lock()
		if c.running[d.id] {
			c.mu.Unlock()
			continue
		}
		c.running[d.id] = true
		c.mu.Unlock()
		if !async {
			c.runOne(ctx, d)
			continue
		}
		select {
		case c.sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			defer func() { <-c.sem }()
			c.runOne(ctx, d)
		}()
	}
}

// due lists the checks whose time has come.
func (c *checker) due(ctx context.Context, now time.Time) []dueCheck {
	svc := c.m.services()
	if svc == nil || svc.Store == nil {
		return nil
	}
	var out []dueCheck
	live := map[string]bool{}
	q := store.Query{Limit: store.MaxLimit}
	for {
		page, next, err := Check.List(ctx, svc.Store, q)
		if err != nil {
			break
		}
		for _, chk := range page {
			id := string(chk.ID)
			live[id] = true
			if chk.Deleted() || chk.Spec.Paused {
				continue
			}
			every := time.Duration(orDefault(chk.Spec.IntervalSeconds, int(defaultCheckInterval/time.Second))) * time.Second
			every = max(every, minCheckInterval*time.Second)
			if !c.isDue(id, now) {
				continue
			}
			out = append(out, dueCheck{
				id: id, probe: probeOf(chk.Spec, chk.Scope.Level != store.ScopeServer), every: every,
				failures: orDefault(chk.Spec.Failures, defaultFailures), check: chk, name: chk.Spec.Name,
			})
		}
		if next == "" {
			break
		}
		q.Cursor = next
	}
	for _, t := range c.m.col.lastTargets() {
		for _, hc := range t.Checks {
			id := serviceCheckID(t.Key, hc.Name)
			live[id] = true
			if !c.isDue(id, now) {
				continue
			}
			timeout := hc.Timeout
			if timeout <= 0 || timeout > defaultCheckTimeout {
				timeout = defaultCheckTimeout
			}
			w := t
			out = append(out, dueCheck{
				id: id, probe: probe{Type: hc.Type, Target: hc.Target, Expect: hc.Expect, Timeout: timeout},
				every: defaultCheckInterval, failures: serviceFailures, service: &w, name: hc.Name,
			})
		}
	}
	// What isn't checked any more is forgotten.
	c.mu.Lock()
	for id := range c.states {
		if !live[id] {
			delete(c.states, id)
		}
	}
	c.mu.Unlock()
	return out
}

// serviceCheckID names a service's health check.
func serviceCheckID(target, check string) string { return "svc:" + target + ":" + check }

func (c *checker) isDue(id string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.states[id]
	return !ok || !now.Before(st.Next)
}

// runOne runs a check and records how it went.
func (c *checker) runOne(ctx context.Context, d dueCheck) {
	defer func() {
		c.mu.Lock()
		delete(c.running, d.id)
		c.mu.Unlock()
	}()
	res := c.m.runProbe(ctx, d.probe)
	if ctx.Err() != nil {
		return
	}
	c.record(ctx, d, res)
}

// record keeps a run's result, moves the check's state on and says so.
func (c *checker) record(ctx context.Context, d dueCheck, res CheckResult) {
	m := c.m
	now := res.At
	if d.service != nil {
		c.loadDown(ctx)
	}
	c.mu.Lock()
	st, ok := c.states[d.id]
	if !ok {
		st = &checkState{ID: d.id, State: StateUnknown}
		switch {
		case d.check != nil && d.check.Status.State != "":
			st.State = d.check.Status.State
			if d.check.Status.Since != nil {
				st.Since = *d.check.Status.Since
			}
		case d.service != nil:
			// A service's check that was down when the panel stopped is
			// down until it passes, which then says the service works
			// again.
			if since, down := c.down[d.id]; down {
				st.State, st.Since = StateDown, since
			}
		}
		c.states[d.id] = st
	}
	st.Last, st.Next = res, now.Add(d.every)
	from, since := st.State, st.Since
	switch {
	case res.Up:
		st.Failures = 0
		if st.State != StateUp {
			st.State, st.Since = StateUp, now
		}
	default:
		st.Failures++
		if st.Failures >= d.failures && st.State != StateDown {
			st.State, st.Since = StateDown, now
		}
	}
	changed := st.State != from
	writeStatus := d.check != nil && (changed || now.Sub(st.Written) >= statusEvery)
	if writeStatus {
		st.Written = now
	}
	snapshot := *st
	c.mu.Unlock()

	target := d.id
	scope, resource := store.ServerScope(), store.ID("")
	if d.check != nil {
		scope, resource = d.check.Scope, d.check.ID
	} else if d.service != nil {
		scope, resource = d.service.Scope, d.service.Resource
	}
	up := 0.0
	if res.Up {
		up = 100
	}
	if ds, err := m.store(ctx); err == nil {
		_ = ds.metrics.Write(ctx, now, []sample{
			{Key: seriesKey{Name: MetricCheckUp, Target: target}, Scope: scope, Resource: resource, Value: up},
			{Key: seriesKey{Name: MetricCheckLatency, Target: target}, Scope: scope, Resource: resource, Value: res.LatencyMS},
		})
	}
	if changed && (snapshot.State == StateDown || from == StateDown) {
		if d.service != nil {
			c.keepDown(ctx, d.id, snapshot)
		}
		c.announce(ctx, d, snapshot, res, since)
		m.pulse.beat(now)
	}
	if writeStatus {
		c.writeStatus(ctx, d.check.ID, snapshot)
	}
}

// announce publishes a check going down or coming back up.
func (c *checker) announce(ctx context.Context, d dueCheck, st checkState, res CheckResult, since time.Time) {
	if d.check != nil {
		e := events.Event{
			Subject: d.check.ID, Kind: Check.Name(), Scope: d.check.Scope,
			Data: eventData(CheckData{Name: d.check.Spec.Name, Type: d.check.Spec.Type, Target: d.check.Spec.Target, Error: res.Error, Since: since}),
		}
		if st.State == StateDown {
			e.Type, e.Severity = EventCheckDown, events.SeverityError
			e.Message = fmt.Sprintf("The check %s is down: %s.", d.check.Spec.Name, strings.TrimSuffix(res.Error, "."))
		} else {
			e.Type, e.Severity = EventCheckUp, events.SeverityInfo
			e.Message = fmt.Sprintf("The check %s is up again.", d.check.Spec.Name)
		}
		c.m.publish(ctx, e)
		return
	}
	if d.service == nil {
		return
	}
	t := d.service
	e := events.Event{
		Subject: t.Resource, Kind: t.Kind, Scope: t.Scope,
		Data: eventData(ServiceData{Service: t.Name, Module: t.Module, Check: d.name, Error: res.Error}),
	}
	if st.State == StateDown {
		e.Type, e.Severity = EventServiceDown, events.SeverityError
		e.Message = fmt.Sprintf("%s is down: its %s check fails: %s.", t.Name, d.name, strings.TrimSuffix(res.Error, "."))
	} else {
		e.Type, e.Severity = EventServiceUp, events.SeverityInfo
		e.Message = fmt.Sprintf("%s works again.", t.Name)
	}
	c.m.publish(ctx, e)
}

// loadDown reads which services' checks were down when the panel
// stopped, the first time it is called. What can't be read is logged and
// left out: those checks start again as checks that never ran do.
func (c *checker) loadDown(ctx context.Context) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	if c.loaded {
		return
	}
	ds, err := c.m.store(ctx)
	if err != nil {
		return
	}
	c.loaded = true
	down, err := downChecks(ctx, ds.db)
	if err != nil {
		c.m.logWarn("reading which services were down", err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, since := range down {
		if _, known := c.down[id]; !known {
			c.down[id] = since
		}
	}
}

// keepDown records that a service's check went down, or passes again, so
// a restart in between doesn't forget it. The tables are written only
// then, never on the rounds in between.
func (c *checker) keepDown(ctx context.Context, id string, st checkState) {
	c.mu.Lock()
	if st.State == StateDown {
		c.down[id] = st.Since
	} else {
		delete(c.down, id)
	}
	c.mu.Unlock()
	ds, err := c.m.store(ctx)
	if err == nil {
		if st.State == StateDown {
			_, err = ds.db.Exec(ctx, `INSERT INTO monitoring_down (id, since) VALUES (?, ?) ON CONFLICT (id) DO UPDATE SET since = excluded.since`,
				id, store.FormatTime(st.Since))
		} else {
			_, err = ds.db.Exec(ctx, `DELETE FROM monitoring_down WHERE id = ?`, id)
		}
	}
	if err != nil && ctx.Err() == nil {
		c.m.logWarn("keeping which services are down", err)
	}
}

// clearDown forgets which services' checks are down, as when the module
// drops everything it recorded.
func (c *checker) clearDown() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.down)
}

// downChecks reads the services' checks that are down, and since when.
func downChecks(ctx context.Context, db *store.DB) (map[string]time.Time, error) {
	rows, err := db.Reader().QueryContext(ctx, `SELECT id, since FROM monitoring_down`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id, since string
		if err := rows.Scan(&id, &since); err != nil {
			return nil, err
		}
		out[id], _ = store.ParseTime(since)
	}
	return out, rows.Err()
}

// writeStatus writes a check resource's status from where it stands.
func (c *checker) writeStatus(ctx context.Context, id store.ID, st checkState) {
	svc := c.m.services()
	if svc == nil {
		return
	}
	cur, err := Check.Get(ctx, svc.Store, id)
	if err != nil || cur.Deleted() {
		return
	}
	s := cur.Status
	s.State = st.State
	if !st.Since.IsZero() {
		since := st.Since
		s.Since = &since
	}
	last := st.Last.At
	s.LastRun, s.LatencyMS, s.LastError, s.Certificate = &last, st.Last.LatencyMS, st.Last.Error, st.Last.Certificate
	s.LastProblem, s.LastDetail = st.Last.Problem, st.Last.Detail
	s.Uptime = c.m.uptime(ctx, string(id))
	_ = store.SetStatus(ctx, svc.Store, id, s)
}

// uptime is how much of the last day, week and month a check passed.
func (m *Module) uptime(ctx context.Context, target string) Uptime {
	ds, err := m.store(ctx)
	if err != nil {
		return Uptime{}
	}
	now := m.now()
	share := func(span time.Duration) *float64 {
		from := now.Add(-span)
		res, step := resolutionFor(from, now, now, m.settings(ctx).retention(), span)
		series, err := ds.metrics.Series(ctx, seriesFilter{Names: []string{MetricCheckUp}, Target: &target})
		if err != nil || len(series) == 0 {
			return nil
		}
		points, err := ds.metrics.Points(ctx, series[0].id, from, now.Add(time.Minute), res, step)
		if err != nil || len(points) == 0 {
			return nil
		}
		var sum float64
		for _, p := range points {
			sum += p.Avg
		}
		v := sum / float64(len(points))
		return &v
	}
	return Uptime{Day: share(24 * time.Hour), Week: share(7 * 24 * time.Hour), Month: share(30 * 24 * time.Hour)}
}

// stateOf returns where a check stands, if it ran.
func (c *checker) stateOf(id string) (checkState, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.states[id]
	if !ok {
		return checkState{}, false
	}
	return *st, true
}

// downCount counts the checks and services that are down.
func (c *checker) downCount() (checks, services int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, st := range c.states {
		if st.State != StateDown {
			continue
		}
		if strings.HasPrefix(id, "svc:") {
			services++
		} else {
			checks++
		}
	}
	return checks, services
}

// downIDs lists the checks that are down, and the targets of the services
// that are.
func (c *checker) downIDs() (checks []store.ID, services []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, st := range c.states {
		if st.State != StateDown {
			continue
		}
		if rest, ok := strings.CutPrefix(id, "svc:"); ok {
			target, _, _ := strings.Cut(rest, ":")
			if !slices.Contains(services, target) {
				services = append(services, target)
			}
		} else {
			checks = append(checks, store.ID(id))
		}
	}
	return checks, services
}

// checkReconciler keeps a check's status; checks run from the panel, so
// there is nothing to put on the server.
type checkReconciler struct{ m *Module }

// Plan implements reconcile.TypedReconciler.
func (r *checkReconciler) Plan(ctx context.Context, obj *store.Object[CheckSpec, CheckStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

// Apply implements reconcile.TypedReconciler.
func (r *checkReconciler) Apply(ctx context.Context, obj *store.Object[CheckSpec, CheckStatus], plan reconcile.Plan, ex reconcile.Executor) (CheckStatus, error) {
	st := obj.Status
	if svc := r.m.services(); svc != nil {
		if cur, err := Check.Get(ctx, svc.Store, obj.ID); err == nil {
			st = cur.Status
		}
	}
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.now())
	switch {
	case obj.Spec.Paused:
		st.State = StatePaused
	case st.State == "" || st.State == StatePaused:
		st.State = StateUnknown
	}
	// A changed check starts again from its next run.
	r.m.checks.forget(string(obj.ID))
	return st, err
}

// PlanAction implements reconcile.ActionPlanner: running a check changes
// nothing on the server.
func (r *checkReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != ActionRun {
		return reconcile.ActionPlan{}, fmt.Errorf("monitoring: a check has no action called %q", req.Action)
	}
	return reconcile.ActionPlan{}, nil
}

// ApplyAction implements reconcile.ActionApplier: it runs the check once.
func (r *checkReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Check.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	return r.m.runProbe(ctx, probeOf(obj.Spec, obj.Scope.Level != store.ScopeServer)), nil
}

// forget drops what the checker knows of a check, so it runs again soon.
func (c *checker) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st, ok := c.states[id]; ok {
		st.Next, st.Failures = time.Time{}, 0
	}
}
