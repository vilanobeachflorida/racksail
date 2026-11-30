package cluster

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// How far behind a standby may fall before the health report says so.
const (
	// The replica is shipped every minute, so ten of them missed is more
	// than a server that is slow to answer.
	panelStandbyLag = 10 * time.Minute
	// Litestream starts again five seconds after it stops; one that
	// doesn't run for a minute doesn't come back by itself.
	litestreamGrace = time.Minute
	// A pair copies every interval after its last copy finished, so three
	// of them is more than one slow copy.
	pairLagCopies = 3
)

// standbysBehind reports what keeps a standby from being ready to take
// over: the standby panel's replica not arriving, Litestream not running
// on the panel's server, pairs that stopped copying, and replicas of their
// database servers that don't follow them or lag far behind. A paused
// pair, or one whose standby serves already, isn't expected to copy; one whose
// standby serves while its primary answers is reported instead, since the
// pair can't copy their accounts again until it fails back, as is why
// freezing what the primary ran for them failed, if it did. So is a pair
// that doesn't fail over on its own since its standby still reaches the
// websites of the primary the panel lost.
func (m *Module) standbysBehind(ctx context.Context, svc *modules.Services) error {
	if svc == nil || svc.Store == nil {
		return nil
	}
	now := time.Now().UTC()
	var behind []error
	panels, _, err := PanelStandby.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil {
		return err
	}
	for _, ps := range panels {
		if ps.Deleted() || promotedHere(ps.Spec, ps.Status) {
			continue
		}
		since := ps.CreatedAt
		if ps.Status.Shipped != nil {
			since = *ps.Status.Shipped
		}
		if age := now.Sub(since); age > panelStandbyLag {
			behind = append(behind, ErrPanelStandbyBehind.New("server", serverLabel(ctx, svc.Store, ps.Spec.Server), "minutes", int(age.Minutes())))
		}
	}
	if why, since := m.litestreamFailure(ctx); why != "" && now.Sub(since) > litestreamGrace {
		behind = append(behind, ErrLitestreamDown.New("minutes", int(now.Sub(since).Minutes()), "reason", why))
	}
	pairs, _, err := Standby.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, p := range pairs {
		if p.Deleted() {
			continue
		}
		if p.Status.State == StateFailedOver || p.Status.State == StateFailingBack && p.Status.Error != "" {
			// The panel's own server answers whenever this runs.
			up := p.Spec.Primary == ""
			if !up {
				up, _ = m.online(p.Spec.Primary)
			}
			if up {
				behind = append(behind, ErrStandbyPrimaryUp.New("server", serverLabel(ctx, svc.Store, p.Spec.Primary), "name", p.Spec.Name))
				if p.Status.Unfrozen != "" && p.Status.State == StateFailedOver {
					behind = append(behind, ErrStandbyNotFrozen.New("server", serverLabel(ctx, svc.Store, p.Spec.Primary), "name", p.Spec.Name, "reason", p.Status.Unfrozen))
				}
			}
			continue
		}
		if p.Status.State == StateStandingBy && p.Status.Down != nil && p.Status.Reached != nil {
			behind = append(behind, ErrStandbyHeld.New("server", serverLabel(ctx, svc.Store, p.Spec.Primary), "name", p.Spec.Name))
		}
		if p.Status.State == StateStandingBy && p.Status.Down != nil && p.Status.Unchecked != "" {
			behind = append(behind, ErrStandbyUnchecked.New("server", serverLabel(ctx, svc.Store, p.Spec.Primary), "name", p.Spec.Name, "reason", p.Status.Unchecked))
		}
		if p.Spec.Paused || (p.Status.State != StateStandingBy && p.Status.State != "") {
			continue
		}
		since := p.CreatedAt
		if p.Status.LastCopy != nil {
			since = *p.Status.LastCopy
		}
		if age := now.Sub(since); age > pairLagCopies*p.Spec.every() {
			behind = append(behind, ErrStandbyBehind.New("name", p.Spec.Name, "minutes", int(age.Minutes())))
		}
		for _, r := range p.Status.Replicas {
			name := cmp.Or(r.Name, string(r.Server))
			switch {
			case r.State != capabilities.ReplicaFollowing:
				behind = append(behind, ErrStandbyReplica.New("server", name, "name", p.Spec.Name, "reason", replicaTrouble(r)))
			case time.Duration(r.LagSeconds)*time.Second > replicaLagLimit:
				behind = append(behind, ErrStandbyReplicaLag.New("server", name, "name", p.Spec.Name, "seconds", r.LagSeconds))
			}
		}
	}
	return errors.Join(behind...)
}

// replicaTrouble says why a replica doesn't follow its server.
func replicaTrouble(r capabilities.DatabaseReplica) string {
	if r.Error != "" {
		return r.Error
	}
	switch r.State {
	case capabilities.ReplicaMissing:
		return "it wasn't seeded yet"
	case capabilities.ReplicaConnecting:
		return "it doesn't reach the server"
	case capabilities.ReplicaPromoted:
		return "it took over from the server"
	}
	return "it stopped following the server"
}

// standbyMetrics are how long ago each pair's last copy and the standby
// panel's replica reached their standby, and whether each replica of a
// pair's database servers follows its server and how far behind, for
// alerts on what stopped.
func standbyMetrics(ctx context.Context, svc *modules.Services, now time.Time) []capabilities.MetricSample {
	var out []capabilities.MetricSample
	if pairs, _, err := Standby.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit}); err == nil {
		for _, p := range pairs {
			if p.Deleted() {
				continue
			}
			if p.Status.State == StateStandingBy {
				for _, r := range p.Status.Replicas {
					labels := map[string]string{"pair": p.Spec.Name, "server": cmp.Or(r.Name, string(r.Server))}
					up := 0.0
					if r.State == capabilities.ReplicaFollowing {
						up = 1
						out = append(out, capabilities.MetricSample{Name: "racksail_cluster_standby_replica_lag_seconds", Help: "Seconds the replica of a standby pair's database server is behind its server",
							Labels: labels, Value: float64(r.LagSeconds), Resource: p.ID})
					}
					out = append(out, capabilities.MetricSample{Name: "racksail_cluster_standby_replica_following", Help: "Whether the replica of a standby pair's database server follows its server",
						Labels: labels, Value: up, Resource: p.ID})
				}
			}
			if p.Status.LastCopy == nil {
				continue
			}
			out = append(out, capabilities.MetricSample{Name: "racksail_cluster_standby_copy_age_seconds", Help: "Seconds since the standby pair's last copy reached its standby",
				Labels: map[string]string{"pair": p.Spec.Name}, Value: now.Sub(*p.Status.LastCopy).Seconds(), Resource: p.ID})
		}
	}
	if panels, _, err := PanelStandby.List(ctx, svc.Store, store.Query{Limit: 1}); err == nil {
		for _, ps := range panels {
			if ps.Deleted() || ps.Status.Shipped == nil {
				continue
			}
			out = append(out, capabilities.MetricSample{Name: "racksail_cluster_panel_standby_replica_age_seconds", Help: "Seconds since the panel's replica last reached the standby panel's server",
				Labels: map[string]string{"server": serverLabel(ctx, svc.Store, ps.Spec.Server)}, Value: now.Sub(*ps.Status.Shipped).Seconds(), Resource: ps.ID})
		}
	}
	return out
}
