package shares

import (
	"context"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// How often the housekeeping looks at the shares, and how often it does
// each of its jobs for one share.
const (
	housekeepingEvery = time.Minute
	// firstLook waits for the panel to settle after it starts.
	firstLook = 20 * time.Second
	// measureEvery is how often what a share takes is read again.
	measureEvery = 10 * time.Minute
	// cleanEvery is how often a recycle bin lets go of what it kept
	// long enough.
	cleanEvery = 6 * time.Hour
	// retrySnapshot is how long a failed scheduled snapshot waits before
	// it is tried again.
	retrySnapshot = time.Hour
	// quotaWarnPercent is how much of its quota a share takes before
	// people are told.
	quotaWarnPercent = 90
)

// housekeep takes the shares' scheduled snapshots and prunes them, empties
// recycle bins of what they kept as long as they keep it, and measures the
// shares, until ctx ends.
func (m *Module) housekeep(ctx context.Context) {
	timer := time.NewTimer(firstLook)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := m.housekeepOnce(ctx, time.Now().UTC()); err != nil {
			if svc := m.services(); svc != nil && svc.Log != nil && ctx.Err() == nil {
				svc.Log.Warn("looking after the shares", "error", err)
			}
		}
		timer.Reset(housekeepingEvery)
	}
}

// housekeepOnce does for every share what is due at now.
func (m *Module) housekeepOnce(ctx context.Context, now time.Time) error {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return errNoServices
	}
	storage, err := m.storage()
	if err != nil {
		return err
	}
	if err := m.checkHeld(ctx, svc); err != nil {
		return err
	}
	var shares []*store.Object[ShareSpec, ShareStatus]
	if err := each(ctx, svc.Store, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		shares = append(shares, o)
		return nil
	}); err != nil {
		return err
	}
	for _, s := range shares {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// One that works in part, as the server isn't announced, is kept
		// like any other.
		if s.Status.Path == "" || s.Status.Phase != store.PhaseReady && s.Status.Phase != store.PhaseDegraded {
			continue
		}
		m.snapshotIfDue(ctx, svc, storage, s, now)
		m.cleanIfDue(ctx, svc, s, now)
		m.measureIfDue(ctx, svc, storage, s, now)
	}
	return nil
}

// snapshotIfDue takes a share's scheduled snapshot when it is due, which
// also prunes those past how many it keeps.
func (m *Module) snapshotIfDue(ctx context.Context, svc *modules.Services, storage capabilities.StorageAllocation, s *store.Object[ShareSpec, ShareStatus], now time.Time) {
	names := make([]string, 0, len(s.Status.Snapshots))
	for _, sn := range s.Status.Snapshots {
		names = append(names, sn.Name)
	}
	if !snapshotDue(s.Spec.Snapshots, names, now) {
		return
	}
	if s.Status.SnapshotError != "" && now.Sub(s.Status.SnapshotTriedAt) < retrySnapshot {
		return
	}
	res, err := takeSnapshot(ctx, svc, storage, s, now)
	info, inspected := m.inspect(ctx, svc, s)
	_ = m.updateShare(ctx, svc, s.ID, func(st *ShareStatus) {
		st.SnapshotTriedAt = now
		st.SnapshotError = ""
		if err != nil {
			st.SnapshotError = i18n.From(err).Message
		}
		if inspected {
			st.Snapshots = snapshotInfos(info.Snapshots)
		}
	})
	if err != nil {
		if s.Status.SnapshotError == "" {
			publish(ctx, svc, events.Event{Type: EventSnapshotFailed, Severity: events.SeverityWarning, Subject: s.ID, Kind: Share.Name(), Scope: s.Scope,
				Message: "A scheduled snapshot of " + s.Spec.Name + " couldn't be taken: " + i18n.From(err).Message},
				SnapshotFailed{Share: s.Spec.Name, Reason: i18n.From(err).Message})
		}
		return
	}
	publish(ctx, svc, events.Event{Type: EventSnapshotTaken, Severity: events.SeverityInfo, Subject: s.ID, Kind: Share.Name(), Scope: s.Scope,
		Message: "A snapshot of " + s.Spec.Name + " was taken."}, SnapshotTaken{Share: s.Spec.Name, Snapshot: res.Name, Pruned: res.Pruned})
}

// takeSnapshot takes a share's snapshot now, as its schedule does, and
// says what it took and pruned.
func takeSnapshot(ctx context.Context, svc *modules.Services, storage capabilities.StorageAllocation, s *store.Object[ShareSpec, ShareStatus], now time.Time) (snapshotPlan, error) {
	steps, plan, err := snapshotSteps(ctx, svc.Store, storage, s, now)
	if err != nil {
		return plan, err
	}
	results, err := agent.Execute(ctx, svc.Agent, steps, agent.CallOptions{Owner: s.ID}, nil)
	if err != nil {
		return plan, err
	}
	var taken SnapshotResult
	if output(results, TakeSnapshot.Name(), &taken) {
		plan.Name, plan.Pruned = taken.Name, taken.Pruned
	}
	return plan, nil
}

// cleanIfDue removes from a share's recycle bin what it kept as long as it
// keeps it.
func (m *Module) cleanIfDue(ctx context.Context, svc *modules.Services, s *store.Object[ShareSpec, ShareStatus], now time.Time) {
	rb := s.Spec.RecycleBin
	if !rb.Enabled || rb.KeepDays <= 0 || now.Sub(s.Status.RecycleCleanedAt) < cleanEvery {
		return
	}
	res, err := PurgeRecycleBin.Call(ctx, svc.Agent, PurgeRecycleInput{Dir: s.Status.Path, OlderThanDays: rb.KeepDays}, agent.CallOptions{Owner: s.ID})
	if err != nil {
		if svc.Log != nil {
			svc.Log.Warn("emptying a share's recycle bin", "share", s.Spec.Name, "error", err)
		}
		return
	}
	info, inspected := m.inspect(ctx, svc, s)
	_ = m.updateShare(ctx, svc, s.ID, func(st *ShareStatus) {
		st.RecycleCleanedAt = now
		if inspected {
			st.RecycleFiles, st.RecycleBytes = info.RecycleFiles, info.RecycleBytes
		}
	})
	if res.Files > 0 {
		publish(ctx, svc, events.Event{Type: EventRecycleCleaned, Severity: events.SeverityInfo, Subject: s.ID, Kind: Share.Name(), Scope: s.Scope,
			Message: "The recycle bin of " + s.Spec.Name + " removed files it had kept as long as it keeps them."},
			RecycleCleaned{Share: s.Spec.Name, Files: res.Files, Bytes: res.Bytes})
	}
}

// measureIfDue reads again what a share takes and holds, and tells people
// once when it takes most of its quota, and once when it has room again.
func (m *Module) measureIfDue(ctx context.Context, svc *modules.Services, storage capabilities.StorageAllocation, s *store.Object[ShareSpec, ShareStatus], now time.Time) {
	if now.Sub(s.Status.MeasuredAt) < measureEvery {
		return
	}
	used := s.Status.UsedBytes
	if storage != nil {
		if vols, err := storage.Volumes(ctx, svc.Store, s.ID); err == nil {
			for _, v := range vols {
				if v.Name == volumeName {
					used = v.UsedBytes
				}
			}
		}
	}
	info, inspected := m.inspect(ctx, svc, s)
	percent := 0
	if q := s.Spec.QuotaBytes; q > 0 {
		percent = int(min(used*100/q, 999))
	}
	warn := percent >= quotaWarnPercent
	_ = m.updateShare(ctx, svc, s.ID, func(st *ShareStatus) {
		st.MeasuredAt, st.UsedBytes, st.QuotaWarned = now, used, warn
		if inspected {
			st.Snapshots = snapshotInfos(info.Snapshots)
			st.RecycleFiles, st.RecycleBytes = info.RecycleFiles, info.RecycleBytes
		}
	})
	if warn && !s.Status.QuotaWarned {
		publish(ctx, svc, events.Event{Type: EventQuotaReached, Severity: events.SeverityWarning, Subject: s.ID, Kind: Share.Name(), Scope: s.Scope,
			Message: s.Spec.Name + " takes most of its quota. Raise the quota, or make room in the share."},
			QuotaReached{Share: s.Spec.Name, UsedBytes: used, QuotaBytes: s.Spec.QuotaBytes, Percent: percent})
	}
	if !warn && s.Status.QuotaWarned {
		publish(ctx, svc, events.Event{Type: EventQuotaCleared, Severity: events.SeverityNotice, Subject: s.ID, Kind: Share.Name(), Scope: s.Scope,
			Message: s.Spec.Name + " has room in its quota again."},
			QuotaCleared{Share: s.Spec.Name, UsedBytes: used, QuotaBytes: s.Spec.QuotaBytes, Percent: percent})
	}
}

// inspect asks the server what a share holds.
func (m *Module) inspect(ctx context.Context, svc *modules.Services, s *store.Object[ShareSpec, ShareStatus]) (ShareInfo, bool) {
	info, err := InspectShare.Call(ctx, svc.Agent, InspectInput{Path: s.Status.Path, Dataset: s.Status.Dataset}, agent.CallOptions{Owner: s.ID})
	return info, err == nil && info.Exists
}

// updateShare changes a share's status with what fn makes of it.
func (m *Module) updateShare(ctx context.Context, svc *modules.Services, id store.ID, fn func(*ShareStatus)) error {
	return updateStatus(ctx, svc, Share, id, fn)
}

// updateStatus changes a resource's status with what fn makes of it.
// Status writes don't change the resource's revision, so they never
// conflict with changes of its settings.
func updateStatus[S, T any](ctx context.Context, svc *modules.Services, kind *store.KindOf[S, T], id store.ID, fn func(*T)) error {
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:shares"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		o, err := kind.Decode(r)
		if err != nil {
			return err
		}
		fn(&o.Status)
		enc, err := kind.Encode(o)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, enc.Status)
	})
	if store.ErrNotFound.Is(err) {
		return nil
	}
	return err
}
