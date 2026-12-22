package backups

import (
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A failed backup's alert lasts until a backup of the same things at the
// same frequency works. One at another frequency, or of fewer accounts,
// doesn't say that the one that failed would work now.
func TestAFailedBackupEndsWhenTheSameBackupWorks(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	ann, bob := store.Scope{Level: store.ScopeAccount, ID: "acct_ann"}, store.Scope{Level: store.ScopeAccount, ID: "acct_bob"}
	backup := func(outcome, frequency string, scopes ...store.Scope) {
		t.Helper()
		now := te.clock()
		rec := RunRecord{ID: store.NewID("bkrun"), Policy: pol.ID, Frequency: frequency, Outcome: outcome, Scopes: scopes, Started: now, Finished: now}
		if outcome != OutcomeSucceeded {
			rec.Message = "The destination didn't answer."
		}
		te.m.publishRun(ctx, te.Services, pol, rec, nil)
	}
	alerts := func() []string {
		t.Helper()
		items, err := inbox.Alerts{Events: te.Events, Types: te.m.Events, Store: te.Store}.Items(ctx, inbox.Query{All: true, Now: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			if it.Subject == pol.ID {
				out = append(out, it.ID)
			}
		}
		return out
	}

	backup(OutcomeFailed, FrequencyDaily, bob, store.ServerScope(), ann)
	if got := alerts(); len(got) != 1 {
		t.Fatalf("a failed backup = %v", got)
	}
	backup(OutcomeSucceeded, FrequencyHourly, bob, store.ServerScope(), ann)
	if got := alerts(); len(got) != 1 {
		t.Errorf("after a backup at another frequency worked = %v", got)
	}
	backup(OutcomeSucceeded, FrequencyDaily, ann)
	if got := alerts(); len(got) != 1 {
		t.Errorf("after a backup of one account worked = %v", got)
	}
	backup(OutcomeSucceeded, FrequencyDaily, ann, bob, store.ServerScope())
	if got := alerts(); len(got) != 0 {
		t.Errorf("after the same backup worked = %v", got)
	}
	// One that works only in part is an alert of its own, which the same
	// backup working ends too.
	backup(OutcomePartial, FrequencyDaily, store.ServerScope())
	if got := alerts(); len(got) != 1 {
		t.Fatalf("a backup that worked only in part = %v", got)
	}
	backup(OutcomeSucceeded, FrequencyDaily, store.ServerScope())
	if got := alerts(); len(got) != 0 {
		t.Errorf("after it worked = %v", got)
	}
}
