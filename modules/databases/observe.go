package databases

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// How often the module looks at its servers while it is on.
const (
	watchdogEvery = time.Minute
	sweepEvery    = 24 * time.Hour
	firstLook     = 30 * time.Second
)

// settings are the module's settings, as its manifest's schema describes
// them.
type settings struct {
	QuotaWarningPercent int `json:"quotaWarningPercent"`
	MeasureMinutes      int `json:"measureMinutes"`
	SlowQueryMinutes    int `json:"slowQueryMinutes"`
}

// settingsOf reads the module's settings, with their defaults.
func (m *Module) settingsOf(ctx context.Context) settings {
	s := settings{QuotaWarningPercent: 80, MeasureMinutes: 10, SlowQueryMinutes: 5}
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return s
	}
	id, ok := svc.Modules.Resource("databases")
	if !ok {
		return s
	}
	mod, err := modules.Kind.Get(ctx, svc.Store, id)
	if err != nil {
		return s
	}
	raw, err := json.Marshal(mod.Spec.Settings)
	if err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	if s.QuotaWarningPercent < 50 || s.QuotaWarningPercent > 99 {
		s.QuotaWarningPercent = 80
	}
	s.MeasureMinutes = min(max(s.MeasureMinutes, 1), 1440)
	s.SlowQueryMinutes = min(max(s.SlowQueryMinutes, 1), 1440)
	return s
}

// observe measures databases against their quotas, collects slow queries,
// stops queries that run past their users' limits and clears passwords of
// users gone for good, each as often as it needs, until ctx ends.
func (m *Module) observe(ctx context.Context) {
	next := map[string]time.Time{}
	start := time.Now().Add(firstLook)
	for _, task := range []string{"measure", "slow", "watchdog", "sweep"} {
		next[task] = start
	}
	timer := time.NewTimer(firstLook)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		now := time.Now()
		s := m.settingsOf(ctx)
		every := map[string]time.Duration{
			"measure": time.Duration(s.MeasureMinutes) * time.Minute, "slow": time.Duration(s.SlowQueryMinutes) * time.Minute,
			"watchdog": watchdogEvery, "sweep": sweepEvery,
		}
		for task, at := range next {
			if now.Before(at) {
				continue
			}
			m.runTask(ctx, task, now.UTC())
			next[task] = now.Add(every[task])
		}
		soonest := now.Add(time.Hour)
		for _, at := range next {
			if at.Before(soonest) {
				soonest = at
			}
		}
		timer.Reset(max(time.Until(soonest), time.Second))
	}
}

// runTask runs one kind of background work, logging what failed.
func (m *Module) runTask(ctx context.Context, task string, now time.Time) {
	svc := m.services()
	if svc == nil {
		return
	}
	var err error
	switch task {
	case "measure":
		err = m.measureAll(ctx, now)
	case "slow":
		err = m.collectSlow(ctx, now)
	case "watchdog":
		err = m.watchQueries(ctx)
	case "sweep":
		err = m.keepGenerated(ctx, now)
	}
	if err != nil && ctx.Err() == nil && svc.Log != nil {
		svc.Log.Warn("watching databases", "task", task, "error", err)
	}
}

// runningServers lists the SQL servers that are ready, with their
// references.
func (m *Module) runningServers(ctx context.Context) ([]*store.Object[ServerSpec, ServerStatus], []ServerRef, error) {
	svc := m.services()
	var objs []*store.Object[ServerSpec, ServerStatus]
	var refs []ServerRef
	var firstErr error
	err := eachServer(ctx, svc.Store, func(s *store.Object[ServerSpec, ServerStatus]) {
		if s.Status.Phase != store.PhaseReady || !mustEngine(s.Spec.Engine).sql() {
			return
		}
		ref, err := refFor(ctx, svc.Store, s, true)
		if err != nil {
			firstErr = err
			return
		}
		objs, refs = append(objs, s), append(refs, ref)
	})
	if err == nil {
		err = firstErr
	}
	return objs, refs, err
}

// measureAll measures every database and checks it against its quota,
// locking writes to those over it and unlocking those back under.
func (m *Module) measureAll(ctx context.Context, now time.Time) error {
	svc := m.services()
	objs, refs, err := m.runningServers(ctx)
	if err != nil {
		return err
	}
	warnAt := m.settingsOf(ctx).QuotaWarningPercent
	for i, srv := range objs {
		ref := refs[i]
		client, err := m.agentOn(ctx, srv.Server)
		if err != nil {
			if svc.Log != nil {
				svc.Log.Warn("measuring a database server", "server", srv.Spec.Name, "error", err)
			}
			continue
		}
		measured, err := MeasureServer.Call(ctx, client, ServerInput{Server: ref}, agent.CallOptions{Owner: srv.ID})
		if err != nil {
			if svc.Log != nil {
				svc.Log.Warn("measuring a database server", "server", srv.Spec.Name, "error", err)
			}
			continue
		}
		var total int64
		sizes := map[string]DatabaseSize{}
		for _, d := range measured.Databases {
			sizes[d.Name] = d
			total += d.SizeBytes
		}
		if err := m.updateStatus(ctx, srv.ID, func(r *store.Resource) error {
			s, err := Server.Decode(r)
			if err != nil {
				return err
			}
			s.Status.SizeBytes, s.Status.Databases, s.Status.Connections, s.Status.MeasuredAt = total, len(measured.Databases), measured.Connections, now
			return encodeStatus(r, s.Status)
		}); err != nil {
			return err
		}
		dbs, err := listOf(ctx, svc.Store, Database, map[string]string{"onServer": string(srv.ID)})
		if err != nil {
			return err
		}
		for _, db := range dbs {
			if err := m.checkQuota(ctx, db, ref, sizes[db.Spec.Name], warnAt, now); err != nil && svc.Log != nil {
				svc.Log.Warn("checking a database's quota", "database", db.Spec.Name, "error", err)
			}
		}
	}
	return nil
}

// quotaState is where a database stands against its quota.
func quotaState(size, quota int64, keepWritable bool, warnAt int) (percent int, warning, lock bool) {
	if quota <= 0 {
		return 0, false, false
	}
	percent = int(min(size*100/quota, 999))
	return percent, percent >= warnAt && percent < 100 || percent >= 100 && keepWritable, percent >= 100 && !keepWritable
}

// checkQuota records a database's size and acts on where it stands
// against its quota.
func (m *Module) checkQuota(ctx context.Context, db *store.Object[DatabaseSpec, DatabaseStatus], ref ServerRef, size DatabaseSize, warnAt int, now time.Time) error {
	svc := m.services()
	percent, warning, lock := quotaState(size.SizeBytes, db.Spec.QuotaBytes, db.Spec.KeepWritable, warnAt)
	was := db.Status
	if err := m.updateStatus(ctx, db.ID, func(r *store.Resource) error {
		d, err := Database.Decode(r)
		if err != nil {
			return err
		}
		d.Status.SizeBytes, d.Status.Tables, d.Status.MeasuredAt = size.SizeBytes, size.Tables, now
		d.Status.QuotaPercent, d.Status.Warning = percent, warning
		if lock != d.Status.WriteLocked {
			d.Status.WriteLocked = lock
			d.Status.LockedAt = time.Time{}
			if lock {
				d.Status.LockedAt = now
			}
		}
		return encodeStatus(r, d.Status)
	}); err != nil {
		return err
	}
	data := QuotaData{Database: db.Spec.Name, SizeBytes: size.SizeBytes, QuotaBytes: db.Spec.QuotaBytes, Percent: percent}
	evt := events.Event{Subject: db.ID, Kind: Database.Name(), Scope: db.Scope}
	switch {
	case lock != was.WriteLocked:
		if err := m.applyLock(ctx, db, ref, lock); err != nil {
			return err
		}
		evt.Type, evt.Severity, evt.Message = EventWriteUnlocked, events.SeverityNotice, db.Spec.Name+" is under its quota again; writes to it are unlocked."
		if lock {
			evt.Type, evt.Severity, evt.Message = EventWriteLocked, events.SeverityError, db.Spec.Name+" went over its quota; writes to it are locked until it shrinks or its quota grows."
		}
		publish(ctx, svc, evt, data)
	case warning && !was.Warning:
		evt.Type, evt.Severity, evt.Message = EventQuotaWarning, events.SeverityWarning, db.Spec.Name+" takes "+strconv.Itoa(percent)+"% of its quota."
		publish(ctx, svc, evt, data)
	case was.Warning && !warning && !lock:
		evt.Type, evt.Severity, evt.Message = EventQuotaCleared, events.SeverityNotice, db.Spec.Name+" is no longer close to its quota: it takes "+strconv.Itoa(percent)+"% of it."
		publish(ctx, svc, evt, data)
	}
	return nil
}

// applyLock gives a database's users and its loader the access its lock
// leaves them.
func (m *Module) applyLock(ctx context.Context, db *store.Object[DatabaseSpec, DatabaseStatus], ref ServerRef, locked bool) error {
	svc := m.services()
	users, err := usersOf(ctx, svc.Store, db.ID)
	if err != nil {
		return err
	}
	srv, err := Server.Get(ctx, svc.Store, db.Spec.Server)
	if err != nil {
		return err
	}
	client, err := m.agentOn(ctx, srv.Server)
	if err != nil {
		return err
	}
	for _, u := range users {
		in, err := m.userInput(ctx, svc.Store, svc.Secrets, ref, srv, u, false)
		if err != nil {
			return err
		}
		if _, err := EnsureUser.Call(ctx, client, in, agent.CallOptions{Owner: u.ID}); err != nil {
			return err
		}
	}
	lock := LoaderLockInput{Server: ref, Database: db.Spec.Name, Locked: locked}
	_, err = LockLoader.Call(ctx, client, lock, agent.CallOptions{Owner: db.ID})
	return err
}

// collectSlow reads every server's slow queries into its digests, with
// index suggestions for the new ones that read many rows.
func (m *Module) collectSlow(ctx context.Context, now time.Time) error {
	svc := m.services()
	objs, refs, err := m.runningServers(ctx)
	if err != nil {
		return err
	}
	for i, srv := range objs {
		if srv.Spec.SlowQueries.Disabled {
			continue
		}
		ref := refs[i]
		reset := ref.Engine == enginePostgreSQL && !srv.Status.SlowCheckedAt.IsZero() && now.Sub(srv.Status.SlowResetAt) > digestWindow
		client, err := m.agentOn(ctx, srv.Server)
		if err != nil {
			if svc.Log != nil {
				svc.Log.Warn("reading slow queries", "server", srv.Spec.Name, "error", err)
			}
			continue
		}
		read, err := ReadSlowQueries.Call(ctx, client, SlowReadInput{Server: ref, Offset: srv.Status.SlowLogOffset, Reset: reset}, agent.CallOptions{Owner: srv.ID})
		if err != nil {
			if svc.Log != nil {
				svc.Log.Warn("reading slow queries", "server", srv.Spec.Name, "error", err)
			}
			continue
		}
		threshold := srv.Spec.SlowQueries.ThresholdMS
		if threshold == 0 {
			threshold = defaultSlowQueryMS
		}
		digests := mergeDigests(srv.Status.SlowQueries, read.Entries, ref.Engine == enginePostgreSQL, threshold, now)
		fresh := 0
		for j := range digests {
			if !slices.ContainsFunc(srv.Status.SlowQueries, func(d SlowQueryDigest) bool { return d.ID == digests[j].ID }) {
				fresh++
			}
		}
		suggestions := m.suggest(ctx, client, ref, srv.ID, digests, srv.Status.SlowQueries)
		if err := m.updateStatus(ctx, srv.ID, func(r *store.Resource) error {
			s, err := Server.Decode(r)
			if err != nil {
				return err
			}
			s.Status.SlowQueries, s.Status.SlowLogOffset, s.Status.SlowCheckedAt = digests, read.Offset, now
			if reset || s.Status.SlowResetAt.IsZero() {
				s.Status.SlowResetAt = now
			}
			return encodeStatus(r, s.Status)
		}); err != nil {
			return err
		}
		if fresh > 0 {
			publish(ctx, svc, events.Event{
				Type: EventSlowQueries, Severity: events.SeverityNotice, Subject: srv.ID, Kind: Server.Name(), Scope: srv.Scope,
				Message: srv.Spec.Name + " ran " + strconv.Itoa(fresh) + " kinds of query slowly for the first time.",
			}, SlowQueriesFound{Server: srv.Spec.Name, New: fresh, Suggestions: suggestions})
		}
	}
	return nil
}

// suggest finds indexes for the digests that read many rows and have none
// suggested yet, keeping what earlier reads suggested, and returns how
// many were found now.
func (m *Module) suggest(ctx context.Context, client agent.Client, ref ServerRef, server store.ID, digests, before []SlowQueryDigest) int {
	type want struct {
		index int
		shape queryShape
	}
	byDB := map[string][]want{}
	for i := range digests {
		d := &digests[i]
		if j := slices.IndexFunc(before, func(b SlowQueryDigest) bool { return b.ID == d.ID }); j >= 0 && before[j].Suggestions != nil {
			d.Suggestions = before[j].Suggestions
			continue
		}
		if !worthIndexing(*d) || !databaseNamePattern.MatchString(d.Database) {
			continue
		}
		if shape, ok := shapeOf(d.Fingerprint); ok && tableNamePattern.MatchString(shape.Table) {
			byDB[d.Database] = append(byDB[d.Database], want{index: i, shape: shape})
		}
	}
	found := 0
	for db, wants := range byDB {
		var tables []string
		for _, w := range wants {
			if !slices.Contains(tables, w.shape.Table) && len(tables) < 32 {
				tables = append(tables, w.shape.Table)
			}
		}
		schema, err := InspectSchema.Call(ctx, client, SchemaInput{Server: ref, Database: db, Tables: tables}, agent.CallOptions{Owner: server})
		if err != nil {
			continue
		}
		for _, w := range wants {
			d := &digests[w.index]
			d.Suggestions = []string{}
			i := slices.IndexFunc(schema.Tables, func(t TableSchema) bool { return t.Name == w.shape.Table })
			if i < 0 {
				continue
			}
			if s, ok := suggestIndex(ref.Engine, w.shape, schema.Tables[i]); ok {
				d.Suggestions = append(d.Suggestions, s)
				found++
			}
		}
	}
	return found
}

// watchQueries stops queries that run past their users' limits, on the
// engines that don't enforce such a limit themselves.
func (m *Module) watchQueries(ctx context.Context) error {
	svc := m.services()
	objs, refs, err := m.runningServers(ctx)
	if err != nil {
		return err
	}
	for i, srv := range objs {
		ref := refs[i]
		if ref.Engine != engineMySQL && ref.Engine != enginePercona {
			continue
		}
		users, err := listOf(ctx, svc.Store, User, map[string]string{"onServer": string(srv.ID)})
		if err != nil {
			return err
		}
		var limits []UserLimit
		for _, u := range users {
			if u.Spec.MaxQuerySeconds > 0 {
				limits = append(limits, UserLimit{User: u.Spec.Username, Seconds: u.Spec.MaxQuerySeconds})
			}
		}
		if len(limits) == 0 {
			continue
		}
		client, err := m.agentOn(ctx, srv.Server)
		if err == nil {
			_, err = KillLongQueries.Call(ctx, client, LimitInput{Server: ref, Limits: limits}, agent.CallOptions{Owner: srv.ID})
		}
		if err != nil && svc.Log != nil {
			svc.Log.Warn("stopping long queries", "server", srv.Spec.Name, "error", err)
		}
	}
	return nil
}
