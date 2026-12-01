package cluster

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A standby pair has each database server of its primary that can keep a
// replica keep one on its standby, through the databases module's
// provisioning (capabilities.DatabaseReplicas): MariaDB servers by GTID
// replication and PostgreSQL ones by streaming replication. Each copy has
// the servers keep their replicas there, dumps the databases of only the
// servers whose replica doesn't follow them, or that keep none, and once
// the copy landed seeds the replicas that don't follow: a seed empties a
// replica first, so one that fails leaves the copy's dumps. A failover
// promotes each replica before its server runs on the standby, where the
// server runs on from it, and loads no dump of a server whose replica held
// all it wrote. One that stops before it runs anything there has the
// servers take writes again, which the replicas that took over lack, so
// until a copy seeds those anew, a failover tried again copies first or
// waits for a primary that doesn't answer. A failback has the servers that
// failed over keep replicas on the primary, seeded there from the standby,
// and promotes those before the servers run on the primary again; the next
// copy seeds the standby's anew.

const (
	// replicaWait is how long the database servers of a pair may take to
	// apply keeping their replicas before those are read and seeded
	// anyway; one that doesn't follow then has its databases dumped.
	replicaWait = 5 * time.Minute
	// replicaRecheck is how often the watch records how replicas stand
	// when nothing about them changed.
	replicaRecheck = 10 * time.Minute
	// replicaLagLimit is how far behind its server a replica may fall
	// before the health report says so.
	replicaLagLimit = 5 * time.Minute
)

// databaseReplicas is the databases module's provisioning, when it is on
// and keeps replicas.
func (m *Module) databaseReplicas() (capabilities.DatabaseReplicas, bool) {
	svc := m.services()
	if svc == nil || svc.Capabilities == nil {
		return nil, false
	}
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		return nil, false
	}
	reps, ok := provider.(capabilities.DatabaseReplicas)
	return reps, ok
}

// databaseServers lists the database servers among resources that run on
// a server.
func databaseServers(resources []*store.Resource, on store.ID) []store.ID {
	var out []store.ID
	for _, r := range resources {
		if r.Kind == databaseServerKind && r.Server == on && !r.Deleted() {
			out = append(out, r.ID)
		}
	}
	return out
}

// serverOf is the database server a database's spec names.
func serverOf(r *store.Resource) store.ID {
	var spec struct {
		Server store.ID `json:"server"`
	}
	if json.Unmarshal(r.Spec, &spec) != nil {
		return ""
	}
	return spec.Server
}

// following lists the database servers whose replica follows them.
func following(replicas []capabilities.DatabaseReplica) map[store.ID]bool {
	out := map[store.ID]bool{}
	for _, r := range replicas {
		if r.State == capabilities.ReplicaFollowing {
			out[r.Server] = true
		}
	}
	return out
}

// toDump leaves out of databases those whose server's replica holds them.
func toDump(databases []*store.Resource, held map[store.ID]bool) []*store.Resource {
	var out []*store.Resource
	for _, db := range databases {
		if !held[serverOf(db)] {
			out = append(out, db)
		}
	}
	return out
}

// keepReplicas has database servers keep their replicas on a server of a
// pair, and lists those that keep one there.
func (m *Module) keepReplicas(ctx context.Context, reps capabilities.DatabaseReplicas, pair *store.Object[StandbySpec, StandbyStatus], servers []store.ID, on store.ID) ([]store.ID, error) {
	svc := m.services()
	changes, kept, err := reps.ReplicaChanges(ctx, svc.Store, servers, on)
	if err != nil {
		return nil, err
	}
	if len(changes) > 0 {
		if _, err := svc.Pipeline.Submit(ctx, changeset.Request{
			Actor: auth.System("cluster"), Changes: changes,
			Title: "Keep the replicas of the database servers of " + pair.Spec.Name + " on " + serverLabel(ctx, svc.Store, on),
		}); err != nil {
			return nil, err
		}
	}
	slices.Sort(kept)
	// The servers keep what their replicas follow them with once their
	// reconciles apply it, and their ports open to where the replicas run
	// before those are seeded, rather than at the minute's reading.
	m.waitReconciled(ctx, kept, replicaWait)
	m.openChangedPorts(ctx)
	return kept, nil
}

// replicaStates says how the replica of each database server stands,
// without seeding any.
func (m *Module) replicaStates(ctx context.Context, reps capabilities.DatabaseReplicas, pair store.ID, servers []store.ID, on store.ID) []capabilities.DatabaseReplica {
	svc := m.services()
	out := make([]capabilities.DatabaseReplica, 0, len(servers))
	for _, id := range servers {
		rep, err := reps.ReplicaState(ctx, svc.Store, id)
		out = append(out, m.replicaOutcome(pair, id, on, rep, err, "reading how a database server's replica stands"))
	}
	return out
}

// seedReplicas has the replica of each database server follow it, seeding
// those that don't, and says how each stands. One that can't be seeded
// stands as broken or missing, with why.
func (m *Module) seedReplicas(ctx context.Context, reps capabilities.DatabaseReplicas, pair store.ID, servers []store.ID, on store.ID) []capabilities.DatabaseReplica {
	svc := m.services()
	out := make([]capabilities.DatabaseReplica, 0, len(servers))
	for _, id := range servers {
		rep, err := reps.SyncReplica(ctx, svc.Store, id)
		out = append(out, m.replicaOutcome(pair, id, on, rep, err, "seeding a database server's replica"))
	}
	return out
}

// replicaOutcome is how a replica stands after working on it: one whose
// work failed doesn't follow, for why.
func (m *Module) replicaOutcome(pair, id, on store.ID, rep capabilities.DatabaseReplica, err error, doing string) capabilities.DatabaseReplica {
	if err == nil {
		return rep
	}
	if rep.Server == "" {
		rep = capabilities.DatabaseReplica{Server: id, On: on, CheckedAt: time.Now().UTC()}
	}
	switch rep.State {
	case "":
		rep.State = capabilities.ReplicaMissing
	case capabilities.ReplicaFollowing, capabilities.ReplicaConnecting:
		rep.State = capabilities.ReplicaBroken
	}
	rep.LagSeconds, rep.Error = 0, err.Error()
	if svc := m.services(); svc != nil && svc.Log != nil {
		svc.Log.Warn(doing, "pair", pair, "server", id, "error", err)
	}
	return rep
}

// waitReconciled waits, up to limit, for resources to apply their specs,
// whether they end ready or failed.
func (m *Module) waitReconciled(ctx context.Context, ids []store.ID, limit time.Duration) {
	svc := m.services()
	deadline := time.Now().Add(limit)
	for {
		pending := false
		for _, id := range ids {
			r, err := svc.Store.Get(ctx, id)
			if err != nil {
				continue
			}
			st, err := r.CommonStatus()
			if err != nil {
				continue
			}
			switch st.Phase {
			case store.PhaseReady, store.PhaseDegraded, store.PhaseFailed:
				if st.ObservedGeneration >= r.Generation {
					continue
				}
			}
			pending = true
		}
		if !pending || time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// promoteReplicas has the replicas of the database servers among replicas
// that still run on from take over from them, and lists those promoted and
// those whose replica holds more than the dumps of the copy made at copied
// would. A server whose replica was never seeded, or that keeps none any
// more, runs from its dumps, if any.
func (m *Module) promoteReplicas(ctx context.Context, reps capabilities.DatabaseReplicas, replicas []capabilities.DatabaseReplica, from store.ID, copied *time.Time) (promoted []store.ID, held map[store.ID]bool, err error) {
	svc := m.services()
	held = map[store.ID]bool{}
	for _, r := range replicas {
		srv, err := svc.Store.Get(ctx, r.Server)
		if errors.Is(err, store.ErrNotFound) || (err == nil && (srv.Deleted() || srv.Server != from)) {
			// Gone, or running on its replica's server already, as after a
			// failover that stopped half way.
			continue
		}
		if err != nil {
			return promoted, held, err
		}
		rep, err := reps.PromoteReplica(ctx, svc.Store, r.Server)
		switch {
		case err == nil:
			promoted = append(promoted, r.Server)
			// One that followed its server to the end holds all it wrote.
			// One whose server stopped answering holds what it applied
			// until then, past the copy's dumps when it was last seen
			// following it, behind as it was, after the copy.
			seen := r.CheckedAt.Add(-time.Duration(r.LagSeconds) * time.Second)
			held[r.Server] = rep.State == capabilities.ReplicaFollowing ||
				r.State == capabilities.ReplicaFollowing && copied != nil && seen.After(*copied)
		case errors.Is(err, capabilities.ErrNoReplica):
		default:
			return promoted, held, err
		}
	}
	return promoted, held, nil
}

// unlockServers lets database servers that stopped taking writes for their
// replicas' promotion take them again, once what it was for stopped.
func (m *Module) unlockServers(ctx context.Context, reps capabilities.DatabaseReplicas, pair store.ID, servers []store.ID) {
	svc := m.services()
	for _, id := range servers {
		if err := reps.UnlockServer(ctx, svc.Store, id); err != nil && svc.Log != nil {
			svc.Log.Warn("letting a database server take writes again", "pair", pair, "server", id, "error", err)
		}
	}
}

// markPromoted records that the replicas of servers took over.
func markPromoted(replicas []capabilities.DatabaseReplica, servers []store.ID, at time.Time) []capabilities.DatabaseReplica {
	out := slices.Clone(replicas)
	for i, r := range out {
		if slices.Contains(servers, r.Server) {
			out[i].State, out[i].LagSeconds, out[i].Error, out[i].CheckedAt = capabilities.ReplicaPromoted, 0, "", at
		}
	}
	return out
}

// divergedReplicas names the database servers of a pair that stands by
// whose replicas took over from them while they still run on the primary,
// as after a failover that stopped before it ran anything on the standby,
// while the primary answers: the servers took writes again since, which
// the replicas lack until a copy seeds them anew. A primary that doesn't
// answer takes none, and a replica that can't be read now is the
// failover's to find out about.
func (m *Module) divergedReplicas(ctx context.Context, pair *store.Object[StandbySpec, StandbyStatus]) []string {
	reps, ok := m.databaseReplicas()
	if !ok || len(pair.Status.Replicas) == 0 {
		return nil
	}
	up := pair.Spec.Primary == ""
	if !up {
		up, _ = m.online(pair.Spec.Primary)
	}
	if !up {
		return nil
	}
	svc := m.services()
	var out []string
	for _, r := range pair.Status.Replicas {
		srv, err := svc.Store.Get(ctx, r.Server)
		if err != nil || srv.Deleted() || srv.Server != pair.Spec.Primary {
			continue
		}
		now, err := reps.ReplicaState(ctx, svc.Store, r.Server)
		if err != nil || now.State != capabilities.ReplicaPromoted {
			continue
		}
		out = append(out, cmp.Or(now.Name, r.Name, string(r.Server)))
	}
	return out
}

// dropReplicas has no database server keep its replica on either server of
// a removed pair any more, which has each remove the replica it kept.
func (m *Module) dropReplicas(ctx context.Context, obj *store.Object[StandbySpec, StandbyStatus]) {
	reps, ok := m.databaseReplicas()
	if !ok {
		return
	}
	svc := m.services()
	var changes []changeset.Change
	for _, on := range []store.ID{obj.Spec.Standby, obj.Spec.Primary} {
		c, err := reps.NoReplicaChanges(ctx, svc.Store, on)
		if err != nil {
			if svc.Log != nil {
				svc.Log.Warn("removing the database servers' replicas of a removed standby pair", "pair", obj.ID, "error", err)
			}
			return
		}
		changes = append(changes, c...)
	}
	if len(changes) == 0 {
		return
	}
	if _, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("cluster"), Title: "Remove the replicas of the database servers of " + obj.Spec.Name, Changes: changes}); err != nil && svc.Log != nil {
		svc.Log.Warn("removing the database servers' replicas of a removed standby pair", "pair", obj.ID, "error", err)
	}
}

// readReplicas records how the replicas of a pair that stands by stand,
// when that changed or wasn't recorded for a while.
func (m *Module) readReplicas(ctx context.Context, p *store.Object[StandbySpec, StandbyStatus], now time.Time) {
	if len(p.Status.Replicas) == 0 {
		return
	}
	reps, ok := m.databaseReplicas()
	if !ok {
		return
	}
	svc := m.services()
	changed := false
	var out []capabilities.DatabaseReplica
	for _, was := range p.Status.Replicas {
		rep, err := reps.ReplicaState(ctx, svc.Store, was.Server)
		switch {
		case errors.Is(err, store.ErrNotFound) || errors.Is(err, capabilities.ErrNoReplica):
			// The server was deleted, or keeps no replica any more.
			changed = true
			continue
		case err != nil:
			// It stands as it was last seen, which a failover goes by, with
			// why it couldn't be read now.
			rep = was
			rep.Error = err.Error()
			changed = changed || rep.Error != was.Error
			out = append(out, rep)
			continue
		}
		if rep.State != was.State || rep.LagSeconds != was.LagSeconds || rep.Error != was.Error || rep.On != was.On || now.Sub(was.CheckedAt) >= replicaRecheck {
			changed = true
			rep.CheckedAt = now
		} else {
			rep.CheckedAt = was.CheckedAt
		}
		out = append(out, rep)
	}
	if !changed {
		return
	}
	_ = m.writeStandby(ctx, p.ID, func(st *StandbyStatus) {
		// A copy that ran meanwhile recorded them anew.
		if st.State == StateStandingBy && slices.EqualFunc(st.Replicas, p.Status.Replicas, func(a, b capabilities.DatabaseReplica) bool {
			return a.Server == b.Server && a.CheckedAt.Equal(b.CheckedAt)
		}) {
			st.Replicas = out
		}
	})
}
