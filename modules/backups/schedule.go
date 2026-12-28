package backups

import (
	"context"
	"hash/fnv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Backups are spread out: each policy, frequency and destination has a
// moment of its own, chosen from its ID, within the hour for hourly work
// and within the backup window for daily and weekly work, so servers and
// destinations never get every backup at once, and the moment stays the
// same from one day to the next.

// tickEvery is how often the scheduler looks at what is due.
const tickEvery = time.Minute

// spread is a stable number for an ID, from which its moment is chosen.
func spread(id string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	return h.Sum64()
}

// windowOffset is when within the backup window an ID's work starts, from
// midnight.
func windowOffset(id string, s settings) time.Duration {
	window := time.Duration(s.WindowHours) * time.Hour
	return time.Duration(s.WindowStart)*time.Hour + time.Duration(spread(id)%uint64(window/time.Second))*time.Second
}

// nextDue is when work at a frequency is next due after it last ran, or,
// when it never ran, at its first moment after it was made.
func nextDue(freq, id string, last, created time.Time, s settings) time.Time {
	from := last
	if from.IsZero() {
		from = created
	}
	from = from.UTC()
	day := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	switch freq {
	case FrequencyHourly:
		at := from.Truncate(time.Hour).Add(time.Duration(spread(id)%3600) * time.Second)
		for !at.After(from) {
			at = at.Add(time.Hour)
		}
		return at
	case FrequencyWeekly:
		weekday := time.Weekday(spread(id+"/weekday") % 7)
		at := day.Add(windowOffset(id, s))
		for at.Weekday() != weekday || !at.After(from) {
			at = at.AddDate(0, 0, 1)
		}
		return at
	default:
		at := day.Add(windowOffset(id, s))
		for !at.After(from) {
			at = at.AddDate(0, 0, 1)
		}
		return at
	}
}

// nextEvery is when work every few minutes is next due after it last ran,
// at an offset of its own; right away when it never ran.
func nextEvery(id string, minutes int, last, now time.Time) time.Time {
	if minutes <= 0 {
		return time.Time{}
	}
	if last.IsZero() {
		return now.UTC()
	}
	period := time.Duration(minutes) * time.Minute
	offset := time.Duration(spread(id)%uint64(minutes)) * time.Minute
	at := last.UTC().Truncate(period).Add(offset)
	for !at.After(last) {
		at = at.Add(period)
	}
	return at
}

// monthlyDue is when a destination's monthly check is next due: on a day
// of the month of its own, within the window.
func monthlyDue(id string, last, created time.Time, s settings) time.Time {
	from := last
	if from.IsZero() {
		from = created
	}
	from = from.UTC()
	day := int(spread(id+"/check")%28) + 1
	at := time.Date(from.Year(), from.Month(), day, 0, 0, 0, 0, time.UTC).Add(windowOffset(id+"/check", s))
	for !at.After(from) {
		at = at.AddDate(0, 1, 0)
	}
	return at
}

// again is when work that is still due after it was tried, since it failed or
// was stopped, is tried again: the next day, at its own moment.
func again(id string, tried time.Time, s settings) time.Time {
	if tried.IsZero() {
		return tried
	}
	return nextDue(FrequencyDaily, id, tried, tried, s)
}

// schedule looks at what is due every minute until ctx ends.
func (m *Module) schedule(ctx context.Context) {
	svc := m.services()
	waits := svc != nil && waitsForPool(ctx, svc)
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	daily := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if svc := m.services(); svc != nil {
			m.mu.Lock()
			m.lastTick = time.Now()
			m.mu.Unlock()
			if !waits {
				m.look(ctx, svc, m.clock(), &daily)
			}
		}
		timer.Reset(tickEvery)
	}
}

// look starts what is due, and does once a day what else needs doing. Nothing
// is due while a restored server's data still comes back: a backup would hold
// little of it, and a copy take the place of a good one.
func (m *Module) look(ctx context.Context, svc *modules.Services, now time.Time, daily *time.Time) {
	if m.comingBack(ctx, svc, now) {
		return
	}
	m.tick(ctx, svc, now)
	if now.Sub(*daily) >= 24*time.Hour {
		*daily = now
		m.daily(ctx, svc, now)
	}
}

// waitsForPool reports whether this is a new server that runs from a USB
// stick and has the settings of another one, restored. Until its own data
// has a pool it has none of what those settings are about, so there is
// nothing to back up, and no place for what a backup would bring back. It
// restarts when it gets one.
func waitsForPool(ctx context.Context, svc *modules.Services) bool {
	if svc.Agent == nil || !svc.Stick.OnStick() {
		return false
	}
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	return err == nil && facts.Stick != nil && facts.Stick.Restored
}

// tick starts whatever is due now: backups, snapshots, checks, prunes and
// copies, and expires what is past its time.
func (m *Module) tick(ctx context.Context, svc *modules.Services, now time.Time) {
	log := func(what string, err error) {
		if err != nil && svc.Log != nil && ctx.Err() == nil {
			svc.Log.Warn("backups: "+what, "error", err)
		}
	}
	s := m.settingsOf(ctx)
	rec := m.records()
	policies, err := listAll(ctx, svc.Store, Policy.Name(), nil)
	log("listing the policies", err)
	for _, res := range policies {
		pol, err := Policy.Decode(res)
		if err != nil || pol.Deleted() || pol.Spec.Paused || pol.Status.Phase != store.PhaseReady {
			continue
		}
		ran := factsOr(ctx, rec, pol.ID, policyFactsOf(pol.Status)).Ran
		for _, f := range m.frequencies(ctx, svc, pol) {
			if now.Before(nextDue(f, string(pol.ID)+f, ran[f], pol.CreatedAt, s)) {
				continue
			}
			if _, busy := running(ctx, svc.Jobs, jobRun, pol.ID); busy {
				break
			}
			_, err := m.enqueueRun(ctx, svc, pol, f, false, nil)
			log("starting a backup", err)
			break
		}
	}
	schedules, err := listAll(ctx, svc.Store, Schedule.Name(), nil)
	log("listing the snapshot schedules", err)
	for _, res := range schedules {
		sch, err := Schedule.Decode(res)
		if err != nil || sch.Deleted() || sch.Spec.Paused || sch.Status.Phase != store.PhaseReady {
			continue
		}
		f := factsOr(ctx, rec, sch.ID, scheduleFactsOf(sch.Status))
		if now.Before(nextEvery(string(sch.ID), sch.Spec.Every, due(f.Last, f.Tried), now)) {
			continue
		}
		_, err = m.enqueueSnapshot(ctx, svc, sch, false, nil)
		log("starting a snapshot", err)
	}
	dests, err := listAll(ctx, svc.Store, Destination.Name(), nil)
	log("listing the destinations", err)
	for _, res := range dests {
		d, err := Destination.Decode(res)
		if err != nil || d.Deleted() || !d.Status.ready() {
			continue
		}
		f := factsOr(ctx, rec, d.ID, destinationFactsOf(d.Status))
		var lastCheck time.Time
		if f.Check != nil {
			lastCheck = f.Check.At
		}
		if s.RestoreTests && !now.Before(monthlyDue(string(d.ID), lastCheck, d.CreatedAt, s)) && !now.Before(again(string(d.ID)+"/check", f.CheckTried, s)) {
			_, err := m.enqueueCheck(ctx, svc, d, false, nil)
			log("starting a check", err)
			continue
		}
		if !f.LastBackup.IsZero() {
			last := f.LastPrune
			if last.IsZero() {
				last = d.CreatedAt
			}
			due := nextDue(FrequencyDaily, string(d.ID)+"/prune", last.Add(time.Duration(s.PruneDays-1)*24*time.Hour), d.CreatedAt, s)
			if !now.Before(due) && !now.Before(again(string(d.ID)+"/prune", f.PruneTried, s)) {
				_, err := m.enqueuePrune(ctx, svc, d, nil)
				log("starting a prune", err)
			}
		}
	}
	replications, err := listAll(ctx, svc.Store, Replication.Name(), nil)
	log("listing the replications", err)
	for _, res := range replications {
		rp, err := Replication.Decode(res)
		if err != nil || rp.Deleted() || rp.Spec.Paused || rp.Status.Phase != store.PhaseReady {
			continue
		}
		f := factsOr(ctx, rec, rp.ID, replicationFactsOf(rp.Status))
		if now.Before(nextEvery(string(rp.ID), rp.Spec.Every, due(f.Last, f.Tried), now)) {
			continue
		}
		_, err = m.enqueueReplicate(ctx, svc, rp, nil)
		log("starting a copy", err)
	}
	log("deleting the snapshots past their time", m.expirePoints(ctx, svc))
	log("deleting the archives past their time", m.expireArchives(ctx, svc, now))
	log("starting the jobs of applied imports", m.startAppliedImports(ctx, svc))
}

// daily does what needs doing once a day: it forgets old records, deletes
// what work that was cut off left behind, and says when the backup key is
// due for a new one.
func (m *Module) daily(ctx context.Context, svc *modules.Services, now time.Time) {
	if err := m.records().Prune(ctx, now.Add(-recordsKept)); err != nil && svc.Log != nil {
		svc.Log.Warn("backups: forgetting old records", "error", err)
	}
	if err := m.records().PruneImports(ctx, now.Add(-importsKept)); err != nil && svc.Log != nil {
		svc.Log.Warn("backups: forgetting old imports", "error", err)
	}
	m.sweep(ctx, svc, now)
	m.keyRotationDue(ctx, svc, now)
}

// frequencies are those a policy runs at: its own, and those the plans of
// its accounts have them backed up at.
func (m *Module) frequencies(ctx context.Context, svc *modules.Services, pol *store.Object[PolicySpec, PolicyStatus]) []string {
	out := []string{pol.Spec.Frequency}
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return out
	}
	work, err := newResolver(svc, data).resolve(ctx, pol.Spec.Target)
	if err != nil {
		return out
	}
	for _, p := range m.planPolicies(ctx, svc, pol, work) {
		if p.Frequency != capabilities.BackupNone && !contains(out, p.Frequency) {
			out = append(out, p.Frequency)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// expireArchives deletes the archives made for download whose time came,
// as a change of the panel's own.
func (m *Module) expireArchives(ctx context.Context, svc *modules.Services, now time.Time) error {
	list, err := listAll(ctx, svc.Store, Archive.Name(), nil)
	if err != nil {
		return err
	}
	var changes []changeset.Change
	for _, res := range list {
		arc, err := Archive.Decode(res)
		if err != nil || arc.Deleted() {
			continue
		}
		if f := factsOr(ctx, m.records(), arc.ID, archiveFactsOf(arc.Status)); f.Expires.IsZero() || now.Before(f.Expires) {
			continue
		}
		changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Archive.Name(), ID: arc.ID})
	}
	if len(changes) == 0 || svc.Pipeline == nil {
		return nil
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{Title: "Delete archives past their time", Changes: changes, Actor: systemActor()})
	return err
}
