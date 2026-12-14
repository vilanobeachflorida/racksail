package databases

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// mergeStatus merges what a reconcile returned into a resource as stored,
// as the runner does, and decodes the result.
func mergeStatus[S, T any](t *testing.T, merger reconcile.StatusMerger, kind *store.KindOf[S, T], stored *store.Object[S, T], applied T) (T, bool) {
	t.Helper()
	res, err := kind.Encode(stored)
	if err != nil {
		t.Fatal(err)
	}
	raw, again, err := merger.MergeStatus(context.Background(), res, modulestest.JSON(t, applied))
	if err != nil {
		t.Fatal(err)
	}
	var got T
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got, again
}

// What measuring and a database's actions recorded while a reconcile of
// the same server or database ran stays when the reconcile's status is
// stored, beside what the reconcile itself says: a database measuring
// locked stays locked.
func TestStatusKeepsWhatMeasuringRecorded(t *testing.T) {
	recs := map[string]reconcile.Reconciler{}
	for _, rec := range New().Reconcilers() {
		recs[rec.Kind()] = rec
	}
	merger := func(kind string, applies bool) reconcile.StatusMerger {
		t.Helper()
		rec := recs[kind]
		mg, merges := rec.(reconcile.StatusMerger)
		_, plans := rec.(reconcile.ActionPlanner)
		_, applier := rec.(reconcile.ActionApplier)
		if !merges || !plans || applier != applies {
			t.Fatalf("the reconciler of %s merges %v, plans actions %v, applies them %v", kind, merges, plans, applier)
		}
		return mg
	}
	now := time.Now().UTC().Truncate(time.Second)

	db := Database.New(store.AccountScope(store.NewID("acct")), DatabaseSpec{Name: "acme_shop", QuotaBytes: 1000})
	// The reconcile read the database before measuring locked it.
	applied := db.Status
	applied.Phase, applied.ObservedGeneration, applied.Copied = store.PhaseReady, 2, true
	db.Status.Phase = store.PhaseApplying
	db.Status.SizeBytes, db.Status.Tables, db.Status.MeasuredAt, db.Status.QuotaPercent = 2000, 3, now, 200
	db.Status.WriteLocked, db.Status.LockedAt = true, now
	db.Status.Dumps = []DumpInfo{{Name: "20261214-100000", Time: now, Label: "Before restoring 20261213-100000"}}
	got, again := mergeStatus(t, merger(Database.Name(), true), Database, db, applied)
	if again || !got.WriteLocked || !got.LockedAt.Equal(now) || got.SizeBytes != 2000 || got.Tables != 3 || got.QuotaPercent != 200 ||
		len(got.Dumps) != 1 || got.Dumps[0].Label == "" {
		t.Errorf("what measuring recorded was lost: %+v, again %v", got, again)
	}
	if got.Phase != store.PhaseReady || got.ObservedGeneration != 2 || !got.Copied {
		t.Errorf("what the reconcile said was lost: %+v", got)
	}

	srv := Server.New(store.ServerScope(), ServerSpec{Name: "main", Engine: engineMariaDB, Version: "11.8"})
	if l, ok := recs[Server.Name()].(reconcile.Limiter); !ok || l.Concurrency() != 1 {
		t.Error("servers no longer reconcile one at a time")
	}
	// The reconcile read the server before its slow queries were read.
	sapplied := srv.Status
	sapplied.Phase, sapplied.ObservedGeneration = store.PhaseReady, 1
	sapplied.Engine, sapplied.Version, sapplied.Unit, sapplied.Port, sapplied.Running = engineMariaDB, "11.8", "racksail-db-main.service", 3306, true
	srv.Status.SlowQueries = []SlowQueryDigest{{ID: "1f2e", Fingerprint: "select * from orders where email = ?", Count: 2}}
	srv.Status.SlowLogOffset, srv.Status.SlowCheckedAt, srv.Status.SlowResetAt = 412, now, now
	srv.Status.Databases, srv.Status.SizeBytes, srv.Status.Connections, srv.Status.MeasuredAt = 2, 5000, 3, now
	sgot, again := mergeStatus(t, merger(Server.Name(), false), Server, srv, sapplied)
	if again || len(sgot.SlowQueries) != 1 || sgot.SlowLogOffset != 412 || !sgot.SlowCheckedAt.Equal(now) || !sgot.SlowResetAt.Equal(now) ||
		sgot.Databases != 2 || sgot.SizeBytes != 5000 || sgot.Connections != 3 || !sgot.MeasuredAt.Equal(now) {
		t.Errorf("what measuring recorded was lost: %+v, again %v", sgot, again)
	}
	if sgot.Phase != store.PhaseReady || !sgot.Running || sgot.Engine != engineMariaDB || sgot.Unit != "racksail-db-main.service" || sgot.Port != 3306 {
		t.Errorf("what the reconcile said was lost: %+v", sgot)
	}
}
