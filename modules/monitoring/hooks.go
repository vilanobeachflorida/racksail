package monitoring

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What the module keeps about a resource goes with it: a site's analytics
// and access log archive, and the metrics of whatever is deleted. An
// account's journal settings follow the accounts there are. Removing the
// module without keeping its data drops everything it recorded.

// hookOwner is who the module's hooks belong to.
const hookOwner = "module:monitoring"

// hooks are the module's own hooks.
func (m *Module) hooks() []hooks.Registration {
	return []hooks.Registration{
		{
			// Turning visitor analytics on for an account's site is held to
			// the account's hosting plan.
			Point: hooks.KindPoint(SiteAnalytics.Name(), "create", changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Monitoring and analytics", OnValidate: m.checkPlan,
		},
		{
			Point: hooks.KindPoint(SiteAnalytics.Name(), "delete", changeset.StageApplied), Kind: hooks.Observe, Owner: hookOwner,
			OnObserve: func(ctx context.Context, c *hooks.Context) {
				for _, i := range c.Changes {
					ch := c.ChangeSet.Changes[i]
					site, ok := analyticsSiteOf(ch.Before)
					if !ok {
						continue
					}
					// The analytics of a site turned on again meanwhile, as an
					// undo does, stay.
					if on, err := m.analyticsOf(ctx, site); err == nil && on != nil {
						continue
					}
					if err := m.forgetVisitors(ctx, site); err != nil {
						m.logWarn("forgetting a site's visitors", err)
					}
				}
			},
		},
		{
			// Whatever is deleted takes its metrics with it, and a site its
			// traffic, analytics and access log archive too. The point covers
			// every kind, so the module needs web hosting's kinds for none of
			// its hooks.
			Point: hooks.Point("*.*.delete.applied"), Kind: hooks.Observe, Owner: hookOwner,
			OnObserve: func(ctx context.Context, c *hooks.Context) {
				ds, err := m.store(ctx)
				if err != nil {
					return
				}
				for _, i := range c.Changes {
					ch := c.ChangeSet.Changes[i]
					if ch.Kind != webSiteKind {
						if err := ds.metrics.Forget(ctx, ch.ID); err != nil {
							m.logWarn("forgetting a deleted resource's metrics", err)
						}
						continue
					}
					if err := m.forgetSite(ctx, ch.ID); err != nil {
						m.logWarn("forgetting a deleted site's analytics", err)
					}
					m.siteGone(ch.ID)
				}
			},
		},
		{
			Point: hooks.Point("modules.monitoring.off"), Kind: hooks.Observe, Owner: hookOwner,
			OnObserve: func(ctx context.Context, c *hooks.Context) {
				if err := m.clearIfRemoved(ctx); err != nil {
					m.logWarn("dropping what monitoring recorded", err)
				}
			},
		},
	}
}

// checkPlan refuses turning visitor analytics on for a site of an account
// whose hosting plan doesn't include them. Analytics turned on before the
// account moved to a smaller plan keep counting until someone turns them
// off; without the hosting module, or for an account without hosting, no
// plan holds them back.
func (m *Module) checkPlan(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != SiteAnalytics.Name() || ch.Op != changeset.OpCreate || ch.Scope.Level != store.ScopeAccount {
		return nil
	}
	svc := m.services()
	if svc == nil {
		return nil
	}
	plans, err := capabilities.Plans.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	plan, has, err := plans.Plan(ctx, rd, ch.Scope.ID)
	if err != nil || !has || plan.Has(capabilities.FeatureAnalytics) {
		return err
	}
	refusal := plan.NotInPlan(capabilities.FeatureAnalytics)
	refusal.Fields = append(refusal.Fields, refusal.At("spec.site"))
	return refusal
}

// logWarn logs a problem of background work.
func (m *Module) logWarn(what string, err error) {
	if svc := m.services(); svc != nil && svc.Log != nil {
		svc.Log.Warn(what, "error", err)
	}
}

// siteGone notes a site that was deleted, whose analytics are deleted
// soon after in a change set of their own.
func (m *Module) siteGone(id store.ID) {
	m.goneMu.Lock()
	if m.gone == nil {
		m.gone = map[store.ID]bool{}
	}
	m.gone[id] = true
	m.goneMu.Unlock()
	select {
	case m.goneSignal <- struct{}{}:
	default:
	}
}

// releaseWait is how long the module waits after a site goes before it
// deletes the site's analytics, so a burst of deletes is one change set.
const releaseWait = 2 * time.Second

// releaseGone deletes the analytics of sites that are gone: shortly after
// one is deleted, and at the hour's pruning for any the panel missed, as
// when it stopped in between.
func (m *Module) releaseGone(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.goneSignal:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(releaseWait):
		}
		m.goneMu.Lock()
		only := m.gone
		m.gone = nil
		m.goneMu.Unlock()
		if len(only) == 0 {
			continue
		}
		if err := m.release(ctx, only); err != nil && ctx.Err() == nil {
			m.logWarn("deleting the analytics of sites that are gone", err)
		}
	}
}

// release submits the deletes of the analytics whose sites are gone, of
// only those sites when only isn't nil.
func (m *Module) release(ctx context.Context, only map[store.ID]bool) error {
	svc := m.services()
	if svc == nil || svc.Pipeline == nil {
		return nil
	}
	changes, err := releaseChanges(ctx, svc.Store, only)
	if err != nil || len(changes) == 0 {
		return err
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{
		Actor: systemActor, Title: "Delete the analytics of sites that are gone", Changes: changes,
	})
	return err
}

// releaseChanges returns the deletes of the analytics whose sites are
// gone.
func releaseChanges(ctx context.Context, rd store.Reader, only map[store.ID]bool) ([]changeset.Change, error) {
	var out []changeset.Change
	q := store.Query{Limit: store.MaxLimit}
	for {
		page, next, err := SiteAnalytics.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, a := range page {
			if a.Deleted() || (only != nil && !only[a.Spec.Site]) {
				continue
			}
			r, err := rd.Get(ctx, a.Spec.Site)
			switch {
			case store.ErrNotFound.Is(err):
			case err != nil:
				return nil, err
			case !r.Deleted():
				continue
			}
			out = append(out, changeset.Change{Op: changeset.OpDelete, Kind: SiteAnalytics.Name(), ID: a.ID, Revision: a.Revision})
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// clearIfRemoved drops what the module recorded once it was removed and
// its resources went with it: removing it while keeping its data keeps
// them, and so does turning it off.
func (m *Module) clearIfRemoved(ctx context.Context) error {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return nil
	}
	id, ok := svc.Modules.Resource(m.Manifest().ID)
	if !ok {
		return nil
	}
	obj, err := modules.Kind.Get(ctx, svc.Store, id)
	if err != nil || !obj.Spec.Removed {
		return err
	}
	for _, k := range allKinds {
		page, err := svc.Store.List(ctx, store.Query{Kind: k.Info().Name, IncludeDeleted: true, Limit: 1})
		if err != nil {
			return err
		}
		if len(page.Items) > 0 {
			return nil
		}
	}
	return m.forget(ctx)
}

// forget drops everything the module recorded once it was removed.
func (m *Module) forget(ctx context.Context) error {
	ds, err := m.store(ctx)
	if err != nil {
		return err
	}
	return m.clear(ctx, ds)
}

// clear drops everything the module recorded.
func (m *Module) clear(ctx context.Context, ds *dataStore) error {
	err := ds.db.Write(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{
			"monitoring_visitors", "monitoring_site_hours", "monitoring_site_days", "monitoring_geo",
			"monitoring_updates", "monitoring_vulns", "monitoring_warnings", "monitoring_alerts", "monitoring_down",
		} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
				return err
			}
		}
		return nil
	})
	m.geo.Store(nil)
	m.checks.clearDown()
	return errors.Join(err, ds.metrics.Clear(ctx), m.archive(ds).Clear(), m.ingest.clearSalts(ds.dir), os.RemoveAll(filepath.Join(ds.dir, importsDir)))
}

// watchStore has the journals' settings written again when accounts come
// and go, while the module runs and Racksail sets the journals' limits.
func (m *Module) watchStore(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	w := svc.Store.Watch(store.WatchFilter{Kinds: []string{account.Kind.Name()}}, 64)
	defer w.Close()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case n, ok := <-w.C:
			if !ok {
				return
			}
			switch n.Op {
			case store.NoticeCreated, store.NoticeDeleted, store.NoticePurged:
				timer.Reset(2 * time.Second)
			}
		case <-timer.C:
			s := m.settings(ctx)
			if s.ID != "" && s.Logs.Journals && svc.Modules != nil {
				svc.Modules.Enqueue(s.ID, "the accounts changed")
			}
		}
	}
}
