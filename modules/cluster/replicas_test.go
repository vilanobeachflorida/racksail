package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// fakeReplicas is a fake of the databases module's provisioning for the
// stand-in database servers, whose specs say where they keep their
// replicas; MariaDB and PostgreSQL servers keep one, as the module's own
// do. It notes each seed, promotion and unlock, with where the server ran.
type fakeReplicas struct {
	*capabilitiestest.Databases

	mu sync.Mutex
	// seeded is where each server's replica was seeded.
	seeded map[store.ID]store.ID
	// standing is how a seeded replica stands, in place of following.
	standing map[store.ID]capabilities.DatabaseReplica
	// failRead, failSeed and failPromote fail reading, seeding or
	// promoting a replica.
	failRead, failSeed, failPromote map[store.ID]error
	// promotedAs is how a replica stood as it took over, in place of how
	// it stands.
	promotedAs map[store.ID]string
	calls      []string
}

var _ capabilities.DatabaseReplicas = (*fakeReplicas)(nil)

func newFakeReplicas() *fakeReplicas {
	return &fakeReplicas{
		Databases: capabilitiestest.NewDatabases(),
		seeded:    map[store.ID]store.ID{}, standing: map[store.ID]capabilities.DatabaseReplica{},
		failRead: map[store.ID]error{}, failSeed: map[store.ID]error{}, failPromote: map[store.ID]error{},
		promotedAs: map[store.ID]string{},
	}
}

// Calls lists what the fake did, in order.
func (f *fakeReplicas) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// set changes how the fake answers, under its lock.
func (f *fakeReplicas) set(fn func(f *fakeReplicas)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func replicatesStandIn(engine string) bool { return engine == "mariadb" || engine == "postgresql" }

// where names a server of the cluster in what the fake notes.
func where(id store.ID) string {
	if id == "" {
		return "the panel's server"
	}
	return string(id)
}

func (f *fakeReplicas) changes(ctx context.Context, rd store.Reader, servers []store.ID, on store.ID) ([]changeset.Change, []store.ID, error) {
	page, err := rd.List(ctx, store.Query{Kind: databaseServerKind, Limit: store.MaxLimit})
	if err != nil {
		return nil, nil, err
	}
	var changes []changeset.Change
	var kept []store.ID
	for _, r := range page.Items {
		if r.Deleted() {
			continue
		}
		var spec serverStandInSpec
		if err := json.Unmarshal(r.Spec, &spec); err != nil {
			return nil, nil, err
		}
		var want *standInReplica
		switch {
		case slices.Contains(servers, r.ID):
			if replicatesStandIn(spec.Engine) && r.Server != on {
				want = &standInReplica{On: on}
				kept = append(kept, r.ID)
			}
		case spec.Replica == nil || spec.Replica.On != on:
			continue
		}
		if (want == nil) == (spec.Replica == nil) && (want == nil || want.On == spec.Replica.On) {
			continue
		}
		spec.Replica = want
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, nil, err
		}
		changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: databaseServerKind, ID: r.ID, Revision: r.Revision, Spec: raw})
	}
	return changes, kept, nil
}

func (f *fakeReplicas) ReplicaChanges(ctx context.Context, rd store.Reader, servers []store.ID, on store.ID) ([]changeset.Change, []store.ID, error) {
	return f.changes(ctx, rd, servers, on)
}

func (f *fakeReplicas) NoReplicaChanges(ctx context.Context, rd store.Reader, on store.ID) ([]changeset.Change, error) {
	changes, _, err := f.changes(ctx, rd, nil, on)
	return changes, err
}

// replicaOf reads a server that keeps a replica, and how its replica
// stands before the fake looks at it.
func (f *fakeReplicas) replicaOf(ctx context.Context, rd store.Reader, id store.ID) (*store.Resource, capabilities.DatabaseReplica, error) {
	r, err := rd.Get(ctx, id)
	if err != nil {
		return nil, capabilities.DatabaseReplica{}, err
	}
	var spec serverStandInSpec
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		return nil, capabilities.DatabaseReplica{}, err
	}
	if !replicatesStandIn(spec.Engine) || spec.Replica == nil || spec.Replica.On == r.Server {
		return nil, capabilities.DatabaseReplica{}, fmt.Errorf("%s keeps no replica: %w", spec.Name, capabilities.ErrNoReplica)
	}
	return r, capabilities.DatabaseReplica{Server: id, Name: spec.Name, Engine: spec.Engine, On: spec.Replica.On, State: capabilities.ReplicaMissing, CheckedAt: time.Now().UTC()}, nil
}

// stands is how a server's replica stands; the caller holds the lock.
func (f *fakeReplicas) stands(out capabilities.DatabaseReplica) capabilities.DatabaseReplica {
	if on, ok := f.seeded[out.Server]; !ok || on != out.On {
		return out
	}
	out.State = capabilities.ReplicaFollowing
	if st, ok := f.standing[out.Server]; ok {
		out.State, out.LagSeconds, out.Error = st.State, st.LagSeconds, st.Error
	}
	return out
}

func (f *fakeReplicas) ReplicaState(ctx context.Context, rd store.Reader, id store.ID) (capabilities.DatabaseReplica, error) {
	_, out, err := f.replicaOf(ctx, rd, id)
	if err != nil {
		return out, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRead[id]; err != nil {
		return out, err
	}
	return f.stands(out), nil
}

// SyncReplica leaves a replica that follows, or only lost its server for
// now, alone, and seeds any other anew; a seed that fails empties it.
func (f *fakeReplicas) SyncReplica(ctx context.Context, rd store.Reader, id store.ID) (capabilities.DatabaseReplica, error) {
	_, out, err := f.replicaOf(ctx, rd, id)
	if err != nil {
		return out, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if st := f.stands(out); st.State == capabilities.ReplicaFollowing || st.State == capabilities.ReplicaConnecting {
		return st, nil
	}
	f.calls = append(f.calls, "seed "+out.Name+" on "+where(out.On))
	delete(f.standing, id)
	if err := f.failSeed[id]; err != nil {
		delete(f.seeded, id)
		out.State, out.Error = capabilities.ReplicaBroken, err.Error()
		return out, err
	}
	f.seeded[id] = out.On
	return f.stands(out), nil
}

// PromoteReplica notes where the server ran as its replica took over.
func (f *fakeReplicas) PromoteReplica(ctx context.Context, rd store.Reader, id store.ID) (capabilities.DatabaseReplica, error) {
	r, out, err := f.replicaOf(ctx, rd, id)
	if err != nil {
		return out, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out = f.stands(out)
	if out.State == capabilities.ReplicaMissing {
		return out, fmt.Errorf("%s: %w", out.Name, capabilities.ErrNoReplica)
	}
	if err := f.failPromote[id]; err != nil {
		return out, err
	}
	f.calls = append(f.calls, "promote "+out.Name+" from "+where(r.Server))
	if as, ok := f.promotedAs[id]; ok {
		out.State = as
	}
	f.standing[id] = capabilities.DatabaseReplica{State: capabilities.ReplicaPromoted}
	return out, nil
}

func (f *fakeReplicas) UnlockServer(ctx context.Context, rd store.Reader, id store.ID) error {
	r, err := rd.Get(ctx, id)
	if err != nil {
		return err
	}
	var spec serverStandInSpec
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "unlock "+spec.Name+" on "+where(r.Server))
	return nil
}

// replicatingDatabases stands in for the databases module with servers
// that keep replicas, through the fake of its provisioning.
type replicatingDatabases struct {
	modules.Base
	reps *fakeReplicas
}

func (replicatingDatabases) Kinds() []store.Kind { return databaseServersModule{}.Kinds() }

func (replicatingDatabases) Reconcilers() []reconcile.Reconciler {
	return databaseServersModule{}.Reconcilers()
}

func (replicatingDatabases) Backups() []modules.Backup { return databasesModule{}.Backups() }

func (d replicatingDatabases) Capabilities(*modules.Services) []capabilities.Provision {
	return []capabilities.Provision{capabilities.Databases.Provide(d.reps)}
}

func newReplicatingDatabases() replicatingDatabases {
	return replicatingDatabases{Base: modules.NewBase([]byte(`id: databases
name: Databases
description: Database servers that keep replicas, for the cluster's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
capabilities: {provides: [databases.provisioning]}
`)), reps: newFakeReplicas()}
}

// standInServers makes database servers on the panel's own server, each
// with a database, both reconciled, and returns them in order.
func standInServers(t *testing.T, e *modulestest.Env, engines map[string]string) (servers, databases map[string]store.ID) {
	t.Helper()
	ctx := t.Context()
	names := make([]string, 0, len(engines))
	for name := range engines {
		names = append(names, name)
	}
	slices.Sort(names)
	servers, databases = map[string]store.ID{}, map[string]store.ID{}
	var ids []store.ID
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		for _, name := range names {
			srv, db := store.NewID("tdbserver"), store.NewID(databaseKind.Info().Prefix)
			servers[name], databases[name] = srv, db
			ids = append(ids, srv, db)
			if err := tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: srv, Kind: databaseServerKind, Scope: store.ServerScope()},
				Spec: modulestest.JSON(t, serverStandInSpec{Name: name, Engine: engines[name]})}); err != nil {
				return err
			}
			if err := tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: db, Kind: databaseKindName, Scope: store.ServerScope()},
				Spec: modulestest.JSON(t, databaseStandInSpec{Name: name + "_db", Server: srv})}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	e.Settle(t)
	return servers, databases
}

// replicaOn is where a stand-in server keeps its replica, or "none".
func replicaOn(t *testing.T, e *modulestest.Env, id store.ID) string {
	t.Helper()
	r, err := e.Store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var spec serverStandInSpec
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Replica == nil {
		return "none"
	}
	return where(spec.Replica.On)
}

func exists(files system.Files, p string) bool {
	_, err := files.Stat(context.Background(), p)
	return err == nil
}

func sortedIDs(ids []store.ID) []store.ID {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

// A standby pair has each MariaDB and PostgreSQL server of its primary
// keep a replica on its standby. A copy dumps the databases of only the
// servers whose replica doesn't follow them, before seeding those, and
// drops the dumps it no longer makes. A failover promotes each replica
// while its server still runs on the primary and loads no dump of a
// server whose replica held all it wrote. A failback seeds replicas on the
// primary, promotes them while their servers still run on the standby,
// and dumps only what no replica holds; the next copy seeds the standby's
// replicas anew.
func TestStandbyReplicas(t *testing.T) {
	ctx := t.Context()
	mod := newReplicatingDatabases()
	reps := mod.reps
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil, mod)
	e.TurnOn(t, "databases")
	servers, databases := standInServers(t, e, map[string]string{"shared": "mariadb", "legacy": "mysql"})
	shared, legacy := servers["shared"], servers["legacy"]
	shop, blog := databases["shared"], databases["legacy"]
	panelFiles, standbyFiles := e.Machine.Backend().Files, machine.Backend().Files
	there := where(web2)

	// The first copy dumps both servers' databases, as the replica wasn't
	// seeded yet, and seeds it once the copy landed.
	id := pairOf(t, e, m, web2, FailoverSpec{})
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := replicaOn(t, e, shared); got != there {
		t.Errorf("the MariaDB server keeps its replica on %s, want web2", got)
	}
	if got := replicaOn(t, e, legacy); got != "none" {
		t.Errorf("the MySQL server keeps a replica on %s", got)
	}
	if got, want := reps.Calls(), []string{"seed shared on " + there}; !slices.Equal(got, want) {
		t.Errorf("the first copy did %q, want %q", got, want)
	}
	if got, want := sortedIDs(pair.Status.Databases), sortedIDs([]store.ID{shop, blog}); !slices.Equal(got, want) {
		t.Errorf("the first copy holds the dumps of %v, want %v", got, want)
	}
	if r := pair.Status.Replicas; len(r) != 1 || r[0].Server != shared || r[0].State != capabilities.ReplicaFollowing || r[0].On != web2 {
		t.Fatalf("after the first copy the replicas stand as %+v", r)
	}

	// Once it follows, the server's databases aren't dumped any more, and
	// their old dumps go.
	if err := m.copyStandby(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	if got := pair.Status.Databases; !slices.Equal(got, []store.ID{blog}) {
		t.Errorf("with the replica following, the copy holds the dumps of %v, want only %s", got, blog)
	}
	if exists(panelFiles, dumpDir(id, shop)) {
		t.Error("the dump of the replicated database stayed on the panel's server")
	}
	if inStandby := inCopy(pair.Status.Subvolumes, dumpDir(id, shop)); exists(standbyFiles, path.Join(inStandby, "dump.sql")) {
		t.Error("the copy carries the dump of the replicated database")
	}
	if got := read(t, standbyFiles, path.Join(inCopy(pair.Status.Subvolumes, dumpDir(id, blog)), "dump.sql")); got != "legacy_db" {
		t.Errorf("the copy's dump of the MySQL database holds %q", got)
	}

	// A replica that doesn't reach its server for now has its server's
	// databases dumped, and isn't seeded anew.
	reps.set(func(f *fakeReplicas) {
		f.standing[shared] = capabilities.DatabaseReplica{State: capabilities.ReplicaConnecting, Error: "the server doesn't answer"}
	})
	if err := m.copyStandby(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	if got, want := sortedIDs(pair.Status.Databases), sortedIDs([]store.ID{shop, blog}); !slices.Equal(got, want) {
		t.Errorf("with the replica connecting, the copy holds the dumps of %v, want %v", got, want)
	}
	if r := pair.Status.Replicas; len(r) != 1 || r[0].State != capabilities.ReplicaConnecting {
		t.Errorf("with the replica connecting, the replicas stand as %+v", r)
	}
	if got := len(reps.Calls()); got != 1 {
		t.Errorf("a connecting replica was seeded anew: %q", reps.Calls())
	}

	// It reaches its server again and takes over in a failover, before
	// the server runs on web2, which loads no dump of its databases.
	reps.set(func(f *fakeReplicas) { delete(f.standing, shared) })
	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := reps.Calls()[1:], []string{"promote shared from the panel's server"}; !slices.Equal(got, want) {
		t.Errorf("failing over did %q, want %q", got, want)
	}
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	if r := pair.Status.Replicas; pair.Status.State != StateFailedOver || len(r) != 1 || r[0].State != capabilities.ReplicaPromoted {
		t.Errorf("failed over, the pair is %s with replicas %+v", pair.Status.State, r)
	}
	if exists(standbyFiles, path.Join(restoredDir, string(shop))) {
		t.Error("web2 loaded the dump of a database its replica held")
	}
	if !exists(standbyFiles, path.Join(restoredDir, string(blog))) {
		t.Error("web2 didn't load the dump of the MySQL database")
	}
	for _, rid := range []store.ID{shared, legacy, shop, blog} {
		if r, err := e.Store.Get(ctx, rid); err != nil || r.Server != web2 {
			t.Errorf("%s runs on %q after failing over, %v", rid, r.Server, err)
		}
	}

	// Failing back seeds a replica on the panel's server and promotes it
	// while the server still runs on web2, which dumps only the MySQL
	// database.
	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := reps.Calls()[2:], []string{"seed shared on the panel's server", "promote shared from " + there}; !slices.Equal(got, want) {
		t.Errorf("failing back did %q, want %q", got, want)
	}
	if exists(panelFiles, path.Join(restoredDir, string(shop))) {
		t.Error("the panel's server loaded a dump of a database its replica held")
	}
	if !exists(panelFiles, path.Join(restoredDir, string(blog))) {
		t.Error("the panel's server didn't load the dump of the MySQL database")
	}
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	if pair.Status.State != StateStandingBy || len(pair.Status.Replicas) > 0 {
		t.Errorf("failed back, the pair is %s with replicas %+v", pair.Status.State, pair.Status.Replicas)
	}
	for _, rid := range []store.ID{shared, legacy, shop, blog} {
		if r, err := e.Store.Get(ctx, rid); err != nil || r.Server != "" {
			t.Errorf("%s runs on %q after failing back, %v", rid, r.Server, err)
		}
	}

	// The next copy has the server keep its replica on web2 again, where
	// the one that took over is seeded anew.
	if err := m.copyStandby(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := replicaOn(t, e, shared); got != there {
		t.Errorf("after failing back, the server keeps its replica on %s, want web2", got)
	}
	if got, want := reps.Calls()[4:], []string{"seed shared on " + there}; !slices.Equal(got, want) {
		t.Errorf("the copy after failing back did %q, want %q", got, want)
	}
}

// A replica that can't be seeded has its server's databases dumped with
// the copy, which a failover loads in its place; a replica that doesn't
// take over stops the failover, and every server whose replica took over
// already takes writes again.
func TestStandbyReplicasThatFail(t *testing.T) {
	ctx := t.Context()
	mod := newReplicatingDatabases()
	reps := mod.reps
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil, mod)
	e.TurnOn(t, "databases")
	servers, databases := standInServers(t, e, map[string]string{"a-maria": "mariadb", "b-pg": "postgresql"})
	maria, pg := servers["a-maria"], servers["b-pg"]
	// The replicas are promoted in the order of their servers' IDs.
	first, second := maria, pg
	if second < first {
		first, second = second, first
	}
	reps.set(func(f *fakeReplicas) { f.failSeed[pg] = errors.New("the server refused the replica") })
	id := pairOf(t, e, m, web2, FailoverSpec{})
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(pair.Status.Databases, databases["b-pg"]) {
		t.Errorf("the copy holds the dumps of %v, without the database of the server whose replica couldn't be seeded", pair.Status.Databases)
	}
	var broken *capabilities.DatabaseReplica
	for i, r := range pair.Status.Replicas {
		if r.Server == pg {
			broken = &pair.Status.Replicas[i]
		}
	}
	if broken == nil || broken.State != capabilities.ReplicaBroken || !strings.Contains(broken.Error, "refused") {
		t.Fatalf("the replica that couldn't be seeded stands as %+v", broken)
	}

	// The next copy seeds it, and a promotion that fails stops the
	// failover before anything runs on web2.
	reps.set(func(f *fakeReplicas) {
		delete(f.failSeed, pg)
		f.failPromote[second] = errors.New("the replica didn't catch up with its server")
	})
	if err := m.copyStandby(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	calls := len(reps.Calls())
	err = m.failover(ctx, id, nil)
	if err == nil || !strings.Contains(err.Error(), "didn't catch up") {
		t.Fatalf("failing over with a replica that doesn't take over = %v", err)
	}
	name := map[store.ID]string{maria: "a-maria", pg: "b-pg"}
	want := []string{"promote " + name[first] + " from the panel's server", "unlock " + name[first] + " on the panel's server"}
	if got := reps.Calls()[calls:]; !slices.Equal(got, want) {
		t.Errorf("the failover that stopped did %q, want %q", got, want)
	}
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	if pair.Status.State != StateStandingBy || !strings.Contains(pair.Status.Error, "didn't catch up") || len(pair.Status.Resources) > 0 {
		t.Errorf("after the failover stopped, the pair is %s (%q) with %v recorded", pair.Status.State, pair.Status.Error, pair.Status.Resources)
	}
	for _, r := range pair.Status.Replicas {
		if r.State == capabilities.ReplicaPromoted {
			t.Errorf("the failover that stopped recorded the replica of %s as promoted", r.Server)
		}
	}
	for _, rid := range []store.ID{maria, pg} {
		if r, err := e.Store.Get(ctx, rid); err != nil || r.Server != "" {
			t.Errorf("%s runs on %q after the failover stopped, %v", rid, r.Server, err)
		}
	}

	// A replica never seeded doesn't take over: its server runs on web2
	// from the dump of its database. One that didn't reach its server as
	// the copy was made, so the copy dumped its database too, but that was
	// seen following it since, holds more than that dump even when its
	// server stops answering as it takes over, so the dump isn't loaded.
	reps.set(func(f *fakeReplicas) {
		clear(f.failPromote)
		delete(f.seeded, pg)
		f.failSeed[pg] = errors.New("the server refused the replica")
		f.standing[maria] = capabilities.DatabaseReplica{State: capabilities.ReplicaConnecting}
	})
	if err := m.copyStandby(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	if got, want := sortedIDs(pair.Status.Databases), sortedIDs([]store.ID{databases["a-maria"], databases["b-pg"]}); !slices.Equal(got, want) {
		t.Fatalf("the copy holds the dumps of %v, want %v", got, want)
	}
	reps.set(func(f *fakeReplicas) {
		delete(f.standing, maria)
		f.promotedAs[maria] = capabilities.ReplicaConnecting
	})
	m.readReplicas(ctx, pair, time.Now().UTC())
	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	standbyFiles := machine.Backend().Files
	if !exists(standbyFiles, path.Join(restoredDir, string(databases["b-pg"]))) {
		t.Error("web2 didn't load the dump of the database whose server's replica was never seeded")
	}
	if exists(standbyFiles, path.Join(restoredDir, string(databases["a-maria"]))) {
		t.Error("web2 loaded the copy's dump of a database over its replica, which was seen following after the copy")
	}
	reps.set(func(f *fakeReplicas) { clear(f.promotedAs) })

	// A replica on the panel's server that stopped following before it
	// took over stops the failback, and the server on web2 takes writes
	// again; failing back again seeds it anew.
	reps.set(func(f *fakeReplicas) {
		delete(f.failSeed, pg)
		f.promotedAs[maria] = capabilities.ReplicaBroken
	})
	calls = len(reps.Calls())
	err = m.failback(ctx, id, nil)
	if !ErrStandbyReplicaBroke.Is(err) || !strings.Contains(err.Error(), "a-maria") {
		t.Fatalf("failing back with a replica that stopped following = %v", err)
	}
	if got := reps.Calls()[calls:]; !slices.Contains(got, "unlock a-maria on "+where(web2)) {
		t.Errorf("the failback that stopped did %q, without letting the server on web2 take writes again", got)
	}
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	if pair.Status.State != StateFailedOver {
		t.Errorf("after the failback stopped, the pair is %s", pair.Status.State)
	}
	if r, err := e.Store.Get(ctx, maria); err != nil || r.Server != web2 {
		t.Errorf("the server runs on %q after the failback stopped, %v", r.Server, err)
	}
	reps.set(func(f *fakeReplicas) { clear(f.promotedAs) })
	calls = len(reps.Calls())
	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := reps.Calls()[calls:]; !slices.Contains(got, "seed a-maria on the panel's server") {
		t.Errorf("failing back again did %q, without seeding the replica anew", got)
	}
}

// A failover that stops once a replica took over has its server take
// writes again, which the replica lacks. Tried again while the primary
// answers, the failover doesn't run the server from that replica: it
// refuses, unless it copies first, which seeds the replica anew. A primary
// that doesn't answer takes no writes, so a failover then goes on.
func TestFailoverAfterAReplicaTookOver(t *testing.T) {
	ctx := t.Context()
	mod := newReplicatingDatabases()
	reps := mod.reps
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, mod)
	e.TurnOn(t, "databases")
	servers, _ := standInServers(t, e, map[string]string{"a-maria": "mariadb", "b-pg": "postgresql"})
	maria, pg := servers["a-maria"], servers["b-pg"]
	name := map[store.ID]string{maria: "a-maria", pg: "b-pg"}
	// The replicas are promoted in the order of their servers' IDs.
	first, second := maria, pg
	if second < first {
		first, second = second, first
	}
	id := pairOf(t, e, m, web2, FailoverSpec{})
	reps.set(func(f *fakeReplicas) {
		f.failPromote[second] = errors.New("the replica didn't catch up with its server")
	})
	if err := m.failover(ctx, id, nil); err == nil || !strings.Contains(err.Error(), "didn't catch up") {
		t.Fatalf("failing over with a replica that doesn't take over = %v", err)
	}
	reps.set(func(f *fakeReplicas) { clear(f.failPromote) })

	calls := len(reps.Calls())
	err := m.failover(ctx, id, nil)
	if !ErrStandbyDiverged.Is(err) || !strings.Contains(err.Error(), name[first]) || strings.Contains(err.Error(), name[second]) {
		t.Fatalf("failing over again while the primary answers = %v", err)
	}
	if got := reps.Calls()[calls:]; len(got) > 0 {
		t.Errorf("the failover that refused did %q", got)
	}
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if pair.Status.State != StateStandingBy || len(pair.Status.Resources) > 0 {
		t.Errorf("after the failover refused, the pair is %s with %v recorded", pair.Status.State, pair.Status.Resources)
	}
	for _, rid := range []store.ID{maria, pg} {
		if r, err := e.Store.Get(ctx, rid); err != nil || r.Server != "" {
			t.Fatalf("%s runs on %q after the failover refused, %v", rid, r.Server, err)
		}
	}

	// With a primary that doesn't answer, the replica stands as it took
	// over, and nothing counts as written since.
	web3 := storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13"}, true)
	place := func(server store.ID) {
		t.Helper()
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
			r, err := tx.Get(ctx, first)
			if err != nil {
				return err
			}
			r.Server = server
			return tx.Update(ctx, r)
		}); err != nil {
			t.Fatal(err)
		}
	}
	place(web3)
	down := *pair
	down.Spec.Primary = web3
	if got := m.divergedReplicas(ctx, &down); len(got) > 0 {
		t.Errorf("with a primary that doesn't answer, %v count as having taken writes", got)
	}
	place("")
	if err := e.Runner.Reconcile(ctx, first, nil); err != nil {
		t.Fatal(err)
	}

	// Copying first seeds the replica anew, from the server as it is now,
	// and the failover goes on.
	calls = len(reps.Calls())
	if err := m.failoverWith(ctx, id, FailoverInput{CopyFirst: true}, nil); err != nil {
		t.Fatal(err)
	}
	got := reps.Calls()[calls:]
	seed, promote := slices.Index(got, "seed "+name[first]+" on "+where(web2)), slices.Index(got, "promote "+name[first]+" from the panel's server")
	if seed < 0 || promote < seed {
		t.Errorf("failing over with a copy first did %q", got)
	}
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	if pair.Status.State != StateFailedOver {
		t.Errorf("after failing over with a copy first, the pair is %s (%q)", pair.Status.State, pair.Status.Error)
	}
}

// Removing a pair has its primary's database servers keep no replicas on
// its standby.
func TestRemovingAPairDropsItsReplicas(t *testing.T) {
	ctx := t.Context()
	mod := newReplicatingDatabases()
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, mod)
	e.TurnOn(t, "databases")
	servers, _ := standInServers(t, e, map[string]string{"shared": "mariadb"})
	id := pairOf(t, e, m, web2, FailoverSpec{})
	if got := replicaOn(t, e, servers["shared"]); got != where(web2) {
		t.Fatalf("the server keeps its replica on %s, want web2", got)
	}
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Remove the pair", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Standby.Name(), ID: id, Revision: pair.Revision,
	}}})
	e.Settle(t)
	if got := replicaOn(t, e, servers["shared"]); got != "none" {
		t.Errorf("once the pair is removed, the server keeps its replica on %s", got)
	}
}

// The cluster says which servers its standby pairs join, either way round,
// which is where the databases module lets database servers keep their
// replicas: a pair that is being removed, or that a change set removes,
// joins none.
func TestStandbyPairsJoinTheirServers(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	web2 := storeServer(t, e, ServerSpec{Name: "web2", Address: "10.0.0.12"}, true)
	web3 := storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13"}, true)
	web4 := storeServer(t, e, ServerSpec{Name: "web4", Address: "10.0.0.14"}, true)
	put := func(spec StandbySpec, deleted bool) *store.Resource {
		t.Helper()
		r := &store.Resource{Meta: store.Meta{ID: store.NewID(Standby.Info().Prefix), Kind: Standby.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, spec)}
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
			if err := tx.Create(ctx, r); err != nil || !deleted {
				return err
			}
			// Removed, with what its removal does still to come.
			return tx.Delete(ctx, r.ID, 0)
		}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	put(StandbySpec{Name: "panel-standby", Standby: web2}, false)
	pair := put(StandbySpec{Name: "web3-standby", Primary: web3, Standby: web4}, false)
	put(StandbySpec{Name: "going", Primary: web2, Standby: web4}, true)

	c := &servers{m: m}
	for _, tc := range []struct {
		a, b store.ID
		want bool
	}{
		{"", web2, true},
		{web2, "", true},
		{web3, web4, true},
		{web4, web3, true},
		{web2, web3, false},
		{web2, web4, false},
		{"", web4, false},
		{web2, web2, false},
	} {
		if got, err := c.Paired(ctx, e.Store, tc.a, tc.b); err != nil || got != tc.want {
			t.Errorf("Paired(%q, %q) = %v, %v; want %v", tc.a, tc.b, got, err, tc.want)
		}
	}
	if got, err := capabilities.StandbyPaired(ctx, e.Capabilities, e.Store, web3, web4); err != nil || !got {
		t.Errorf("through the capability, web3 and web4 are paired = %v, %v", got, err)
	}

	// While a change set removes the pair, what it plans finds it gone.
	view := store.NewOverlay(e.Store, e.Kinds)
	gone := pair.Clone()
	now := time.Now().UTC()
	gone.DeletedAt = &now
	view.Put(gone)
	if got, err := c.Paired(ctx, view, web3, web4); err != nil || got {
		t.Errorf("with the pair removed, web3 and web4 are paired = %v, %v", got, err)
	}
}

// The watch records how the replicas of a pair that stands by stand, when
// that changed, and forgets those of servers that keep none any more.
func TestReadingReplicas(t *testing.T) {
	ctx := t.Context()
	mod := newReplicatingDatabases()
	reps := mod.reps
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, mod)
	e.TurnOn(t, "databases")
	servers, _ := standInServers(t, e, map[string]string{"shared": "mariadb"})
	shared := servers["shared"]
	id := pairOf(t, e, m, web2, FailoverSpec{})
	readNow := func() *store.Object[StandbySpec, StandbyStatus] {
		t.Helper()
		pair, err := Standby.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		m.readReplicas(ctx, pair, time.Now().UTC())
		if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
			t.Fatal(err)
		}
		return pair
	}
	before, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if after := readNow(); after.Revision != before.Revision {
		t.Errorf("reading replicas that stand as they did wrote the pair: %+v", after.Status.Replicas)
	}
	reps.set(func(f *fakeReplicas) {
		f.standing[shared] = capabilities.DatabaseReplica{State: capabilities.ReplicaFollowing, LagSeconds: 420}
	})
	seen := readNow().Status.Replicas
	if len(seen) != 1 || seen[0].LagSeconds != 420 || seen[0].State != capabilities.ReplicaFollowing {
		t.Fatalf("a replica seven minutes behind is recorded as %+v", seen)
	}
	// One that can't be read now stands as it was last seen, with why.
	reps.set(func(f *fakeReplicas) { f.failRead[shared] = errors.New("web2 doesn't answer") })
	if r := readNow().Status.Replicas; len(r) != 1 || r[0].State != capabilities.ReplicaFollowing || r[0].LagSeconds != 420 ||
		r[0].Error != "web2 doesn't answer" || !r[0].CheckedAt.Equal(seen[0].CheckedAt) {
		t.Errorf("a replica that couldn't be read is recorded as %+v, last seen as %+v", r, seen)
	}
	reps.set(func(f *fakeReplicas) { delete(f.failRead, shared) })
	changes, err := reps.NoReplicaChanges(ctx, e.Store, web2)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Keep no replica", Changes: changes})
	if r := readNow().Status.Replicas; len(r) > 0 {
		t.Errorf("the replica of a server that keeps none any more is still recorded: %+v", r)
	}
}

// The health report names each replica of a pair's database servers that
// doesn't follow its server, and each far behind it, unless the pair is
// paused; monitoring gets whether each follows and how far behind.
func TestStandbyReplicaHealth(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	web2 := storeServer(t, e, ServerSpec{Name: "web2", Address: "10.0.0.12"}, true)
	now := time.Now().UTC()
	recent := now.Add(-time.Minute)
	put := func(spec StandbySpec, replicas ...capabilities.DatabaseReplica) {
		t.Helper()
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
			return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: store.NewID(Standby.Info().Prefix), Kind: Standby.Name(), Scope: store.ServerScope()},
				Spec: modulestest.JSON(t, spec), Status: modulestest.JSON(t, StandbyStatus{State: StateStandingBy, LastCopy: &recent, Replicas: replicas})})
		}); err != nil {
			t.Fatal(err)
		}
	}
	put(StandbySpec{Name: "watched", Standby: web2},
		capabilities.DatabaseReplica{Server: "dbserver_a", Name: "slow", State: capabilities.ReplicaFollowing, LagSeconds: 600, On: web2},
		capabilities.DatabaseReplica{Server: "dbserver_b", Name: "stopped", State: capabilities.ReplicaBroken, Error: "a duplicate key stopped it", On: web2},
		capabilities.DatabaseReplica{Server: "dbserver_c", Name: "fine", State: capabilities.ReplicaFollowing, LagSeconds: 4, On: web2},
	)
	put(StandbySpec{Name: "resting", Standby: web2, Paused: true},
		capabilities.DatabaseReplica{Server: "dbserver_d", Name: "idle", State: capabilities.ReplicaMissing, On: web2})
	var err error
	for _, c := range m.HealthChecks() {
		if c.Name == "standby" {
			err = c.Check(ctx, e.Services)
		}
	}
	if !ErrStandbyReplicaLag.Is(err) || !strings.Contains(err.Error(), "server slow on the standby of the pair watched is 600 seconds behind") {
		t.Errorf("a replica ten minutes behind = %v", err)
	}
	if !ErrStandbyReplica.Is(err) || !strings.Contains(err.Error(), "server stopped on the standby of the pair watched doesn't follow it") ||
		!strings.Contains(err.Error(), "a duplicate key stopped it") {
		t.Errorf("a replica that stopped following = %v", err)
	}
	for _, name := range []string{"server fine ", "server idle "} {
		if err != nil && strings.Contains(err.Error(), name) {
			t.Errorf("the replica of the %s counts as behind: %v", name, err)
		}
	}

	samples, err := monitoringTargets{m: m}.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, s := range samples {
		if strings.HasPrefix(s.Name, "racksail_cluster_standby_replica_") {
			got[s.Name+" "+s.Labels["pair"]+" "+s.Labels["server"]] = s.Value
		}
	}
	want := map[string]float64{
		"racksail_cluster_standby_replica_following watched slow":    1,
		"racksail_cluster_standby_replica_following watched stopped": 0,
		"racksail_cluster_standby_replica_following watched fine":    1,
		"racksail_cluster_standby_replica_lag_seconds watched slow":  600,
		"racksail_cluster_standby_replica_lag_seconds watched fine":  4,
		"racksail_cluster_standby_replica_following resting idle":    0,
	}
	if len(got) != len(want) {
		t.Errorf("monitoring gets %v, want %v", got, want)
	}
	for key, v := range want {
		if g, ok := got[key]; !ok || math.Abs(g-v) > 0.5 {
			t.Errorf("%s = %v, want %v", key, g, v)
		}
	}
}

// A pair whose primary had nothing to send, only database servers whose
// replicas follow them, made a copy all the same, and can fail over.
func TestFailingOverWithReplicasAlone(t *testing.T) {
	now := time.Now().UTC()
	if !canFailOver(StandbyStatus{State: StateStandingBy, LastCopy: &now}) {
		t.Error("a pair that copied without sending anything can't fail over")
	}
	if canFailOver(StandbyStatus{State: StateStandingBy}) {
		t.Error("a pair that never copied can fail over")
	}
}

// A replica whose server stopped answering as it took over holds more than
// the last copy's dumps only when it was seen following its server after
// the copy, behind as it was then.
func TestReplicasHeldPastTheCopy(t *testing.T) {
	ctx := t.Context()
	mod := newReplicatingDatabases()
	reps := mod.reps
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, mod)
	e.TurnOn(t, "databases")
	servers, _ := standInServers(t, e, map[string]string{"shared": "mariadb"})
	shared := servers["shared"]
	pairOf(t, e, m, web2, FailoverSpec{})
	reps.set(func(f *fakeReplicas) { f.promotedAs[shared] = capabilities.ReplicaConnecting })
	copied := time.Now().UTC().Add(-time.Minute)
	after := copied.Add(30 * time.Second)
	for _, c := range []struct {
		name string
		seen capabilities.DatabaseReplica
		want bool
	}{
		{"following after the copy", capabilities.DatabaseReplica{State: capabilities.ReplicaFollowing, CheckedAt: after}, true},
		{"following after the copy but far behind", capabilities.DatabaseReplica{State: capabilities.ReplicaFollowing, LagSeconds: 120, CheckedAt: after}, false},
		{"following before the copy", capabilities.DatabaseReplica{State: capabilities.ReplicaFollowing, CheckedAt: copied.Add(-time.Second)}, false},
		{"reconnecting after the copy", capabilities.DatabaseReplica{State: capabilities.ReplicaConnecting, CheckedAt: after}, false},
	} {
		c.seen.Server, c.seen.On = shared, web2
		promoted, held, err := m.promoteReplicas(ctx, reps, []capabilities.DatabaseReplica{c.seen}, "", &copied)
		if err != nil || !slices.Equal(promoted, []store.ID{shared}) {
			t.Fatalf("%s: promoted %v, %v", c.name, promoted, err)
		}
		if held[shared] != c.want {
			t.Errorf("seen %s, the replica holds more than the copy's dumps: %v, want %v", c.name, held[shared], c.want)
		}
	}
	if _, held, err := m.promoteReplicas(ctx, reps, []capabilities.DatabaseReplica{{Server: shared, On: web2, State: capabilities.ReplicaFollowing, CheckedAt: after}}, "", nil); err != nil || held[shared] {
		t.Errorf("with no copy made, a replica whose server stopped answering holds more than its dumps: %v, %v", held, err)
	}
}
