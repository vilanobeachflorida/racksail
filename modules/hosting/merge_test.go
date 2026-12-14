package hosting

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
func mergeStatus[S, T any](t *testing.T, rec reconcile.Reconciler, kind *store.KindOf[S, T], stored *store.Object[S, T], applied T) (T, bool) {
	t.Helper()
	merger, ok := rec.(reconcile.StatusMerger)
	if !ok {
		t.Fatalf("the reconciler of %s doesn't merge its status", kind.Name())
	}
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

// What telling a billing system, sending a notice and totalling a
// reseller's usage recorded while a reconcile of the same resource ran
// stays when the reconcile's status is stored, beside what the reconcile
// itself says.
func TestStatusKeepsWhatWasRecordedMeanwhile(t *testing.T) {
	recs := map[string]reconcile.Reconciler{}
	for _, rec := range New().Reconcilers() {
		recs[rec.Kind()] = rec
	}
	now := time.Now().UTC().Truncate(time.Second)
	degraded := store.Status{Phase: store.PhaseDegraded, ObservedGeneration: 2, Message: "The billing system's add-on is gone."}

	conn := Billing.New(store.ServerScope(), BillingSpec{Provider: "ledger"})
	// The reconcile read the connection before the notices were told.
	conn.Status.Sent, conn.Status.Pending, conn.Status.Failed = 5, 1, 2
	conn.Status.LastSent, conn.Status.LastError = &now, "the ledger is down"
	got, again := mergeStatus(t, recs[Billing.Name()], Billing, conn, BillingStatus{Status: degraded})
	if again || got.Sent != 5 || got.Pending != 1 || got.Failed != 2 || got.LastSent == nil || got.LastError != "the ledger is down" {
		t.Errorf("what telling the billing system recorded was lost: %+v, again %v", got, again)
	}
	if got.Phase != store.PhaseDegraded || got.ObservedGeneration != 2 || got.Message == "" {
		t.Errorf("what the reconcile said was lost: %+v", got.Status)
	}

	notice := Notice.New(store.ServerScope(), NoticeSpec{Subject: "Maintenance on Sunday"})
	if _, ok := recs[Notice.Name()].(reconcile.ActionApplier); !ok {
		t.Error("notices can't be sent")
	}
	notice.Status.SentAt, notice.Status.Recipients, notice.Status.Accounts, notice.Status.Skipped = &now, 3, 2, 1
	ngot, again := mergeStatus(t, recs[Notice.Name()], Notice, notice, NoticeStatus{Status: store.Status{Phase: store.PhaseReady, ObservedGeneration: 1}})
	if again || ngot.SentAt == nil || !ngot.SentAt.Equal(now) || ngot.Recipients != 3 || ngot.Accounts != 2 || ngot.Skipped != 1 {
		t.Errorf("what sending the notice recorded was lost: %+v, again %v", ngot, again)
	}
	if ngot.Phase != store.PhaseReady || ngot.ObservedGeneration != 1 {
		t.Errorf("what the reconcile said was lost: %+v", ngot.Status)
	}

	reseller := Reseller.New(store.ServerScope(), ResellerSpec{Name: "Brightweb"})
	limit := int64(10)
	reseller.Status.Usage = []UsageLine{{Meter: MeterSites, Value: 4, Limit: &limit, Percent: 40, Level: LevelOK}}
	reseller.Status.UsageAt, reseller.Status.Accounts = &now, 1
	applied := ResellerStatus{Status: store.Status{Phase: store.PhaseReady, ObservedGeneration: 3}, Accounts: 2, Addresses: []string{"203.0.113.20"}}
	rgot, again := mergeStatus(t, recs[Reseller.Name()], Reseller, reseller, applied)
	if again || len(rgot.Usage) != 1 || rgot.Usage[0].Value != 4 || rgot.UsageAt == nil {
		t.Errorf("what the usage round totalled was lost: %+v, again %v", rgot, again)
	}
	if rgot.Phase != store.PhaseReady || rgot.Accounts != 2 || len(rgot.Addresses) != 1 {
		t.Errorf("what the reconcile said was lost: %+v", rgot)
	}
}
