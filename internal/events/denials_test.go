package events

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func denied(t *testing.T, l *Log, q Query) []AuditRecord {
	t.Helper()
	q.Outcome, q.Limit = OutcomeDenied, 100
	list, _, err := l.QueryAudit(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A refusal the same as one recorded within the hour counts on that record;
// one that differs in anything the record says gets its own.
func TestRepeatedRefusalsCountOnOneRecord(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	forEachLog(t, Options{Now: func() time.Time { return now }}, func(t *testing.T, l *Log) {
		ctx := context.Background()
		user := auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Source: auth.SourceAPI, IP: "203.0.113.7"}
		site := store.NewID("site")
		refusal := AuditRecord{Actor: user, Action: "web.site.delete", Kind: "web.site", Subject: site, Outcome: OutcomeDenied, Reason: "forbidden"}
		record := func(r AuditRecord, at time.Duration) {
			t.Helper()
			r.Time = now.Add(at)
			if err := l.Record(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 5 {
			record(refusal, time.Duration(i)*time.Minute)
		}
		got := denied(t, l, Query{})
		if len(got) != 1 {
			t.Fatalf("five refusals the same make %d records, want one", len(got))
		}
		if r := got[0]; r.Repeats != 4 || r.LastTime == nil || !r.LastTime.Equal(now.Add(4*time.Minute)) || !r.Time.Equal(now) {
			t.Errorf("record = %+v, want the first time and four repeats up to the last", r)
		}

		other, elsewhere, someoneElse, why := refusal, refusal, refusal, refusal
		other.Subject = store.NewID("site")
		elsewhere.Actor.IP = "198.51.100.2"
		someoneElse.Actor.ID = store.NewID("user")
		why.Reason = "the site is locked"
		for _, r := range []AuditRecord{other, elsewhere, someoneElse, why} {
			record(r, 5*time.Minute)
		}
		if got := denied(t, l, Query{}); len(got) != 5 {
			t.Errorf("%d records of refusals that differ, want one each", len(got))
		}
		for range 2 {
			record(AuditRecord{Actor: user, Action: "web.site.update", Subject: site, Outcome: OutcomeSuccess}, 0)
		}
		if all, _, _ := l.QueryAudit(ctx, Query{Outcome: OutcomeSuccess}); len(all) != 2 {
			t.Errorf("%d records of two changes", len(all))
		}

		// Once the hour is over the refusal is recorded again.
		record(refusal, time.Hour)
		got = denied(t, l, Query{Subject: site, Actor: user.ID})
		if len(got) != 4 || got[0].Repeats != 0 || !got[0].Time.Equal(now.Add(time.Hour)) {
			t.Errorf("after the hour = %+v", got)
		}
	})
}

// The different refusals of one actor beyond the cap all count on one
// record, so a caller trying everything adds a bounded number of records.
func TestRefusalsBeyondTheCapCountTogether(t *testing.T) {
	forEachLog(t, Options{Denials: Denials{PerActor: 3}}, func(t *testing.T, l *Log) {
		ctx := context.Background()
		prober := auth.Actor{Type: auth.ActorToken, ID: store.NewID("tok"), Source: auth.SourceAPI}
		for range 200 {
			if err := l.Record(ctx, AuditRecord{Actor: prober, Action: "web.site.read", Subject: store.NewID("site"), Outcome: OutcomeDenied}); err != nil {
				t.Fatal(err)
			}
		}
		got := denied(t, l, Query{Actor: prober.ID})
		if len(got) != 4 {
			t.Fatalf("200 refusals make %d records, want 3 and one for the rest", len(got))
		}
		if r := got[0]; r.Action != RefusalsAction || r.Repeats != 196 || r.Outcome != OutcomeDenied || r.Scope != store.ServerScope() || r.Actor.ID != prober.ID || len(r.Details) == 0 {
			t.Errorf("the record of the rest = %+v", r)
		}
		// Someone else's refusals are recorded as ever.
		guesser := auth.Actor{Type: auth.ActorUser, Name: "admin", Source: auth.SourceUI, IP: "192.0.2.1"}
		if err := l.Record(ctx, AuditRecord{Actor: guesser, Action: "auth.sign_in", Outcome: OutcomeDenied}); err != nil {
			t.Fatal(err)
		}
		if got := denied(t, l, Query{}); len(got) != 5 || got[0].Action != "auth.sign_in" {
			t.Errorf("another caller's refusal = %+v", got[0])
		}
	})
}

// People who haven't shown who they are can come from any number of
// addresses, so all of them together add a bounded number of records too.
// Attempts at users there are don't get lost among made-up names, and what
// signed-in people do is recorded as ever.
func TestStrangersCountTogether(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	forEachLog(t, Options{Denials: Denials{PerActor: 3, Strangers: 5}, Now: func() time.Time { return now }}, func(t *testing.T, l *Log) {
		ctx := context.Background()
		try := func(id store.ID, name, ip string) {
			t.Helper()
			r := AuditRecord{Actor: auth.Actor{Type: auth.ActorUser, ID: id, Name: name, Source: auth.SourceUI, IP: ip}, Action: SignInAction, Outcome: OutcomeFailed, Summary: "Sign in as " + name}
			if err := l.Record(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
		// told is how many records there are, and how many attempts they
		// count.
		told := func(ids ...store.ID) (records []AuditRecord, attempts int) {
			t.Helper()
			all, _, err := l.QueryAudit(ctx, Query{Outcome: OutcomeFailed, Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range all {
				if len(ids) == 0 || slices.Contains(ids, r.Actor.ID) {
					records, attempts = append(records, r), attempts+1+r.Repeats
				}
			}
			return records, attempts
		}

		// One machine has a whole IPv6 network, which counts as one.
		for i := range 20 {
			try("", fmt.Sprintf("name%d", i), fmt.Sprintf("2001:db8::%d", i+1))
		}
		if got, n := told(); len(got) != 4 || n != 20 || got[0].Action != FailuresAction || got[0].Actor.IP == "" {
			t.Fatalf("20 attempts from one network make %d records counting %d: %+v", len(got), n, got)
		}
		for i := range 200 {
			try("", fmt.Sprintf("name%d", i), fmt.Sprintf("2001:db8:1:%x::1", i))
		}
		got, n := told()
		if len(got) != 6 || n != 220 {
			t.Fatalf("200 more from as many networks make it %d records counting %d", len(got), n)
		}
		if r := got[0]; r.Action != FailuresAction || r.Repeats != 198 || r.Actor.Name != "strangers" || r.Actor.IP != "" || r.Actor.ID != "" {
			t.Errorf("the record of the rest = %+v", r)
		}
		l.denials.mu.Lock()
		windows := len(l.denials.actors)
		l.denials.mu.Unlock()
		if windows > 3 {
			t.Errorf("%d windows are remembered", windows)
		}

		// Attempts at users there are have a cap of their own.
		var users []store.ID
		for i := range 20 {
			users = append(users, store.NewID("user"))
			try(users[i], fmt.Sprintf("user%d", i), "192.0.2.7")
			try(users[i], fmt.Sprintf("user%d", i), "192.0.2.7")
		}
		if got, n := told(users...); len(got) != 5 || n != 10 {
			t.Errorf("attempts at 20 users make %d records counting %d", len(got), n)
		}
		if got, n := told(); len(got) != 12 || n != 260 || got[0].Actor.Name != "strangers" || got[0].Repeats != 29 {
			t.Errorf("with the rest of them there are %d records counting %d", len(got), n)
		}

		// People who are signed in, and the panel itself, are no strangers.
		for _, a := range []auth.Actor{{Type: auth.ActorUser, ID: users[0]}, {Type: auth.ActorSystem, Name: "updates"}} {
			if err := l.Record(ctx, AuditRecord{Actor: a, Action: "core.updates.install", Outcome: OutcomeFailed}); err != nil {
				t.Fatal(err)
			}
			if got, _ := told(); got[0].Action != "core.updates.install" || got[0].Actor.Name != a.Name {
				t.Errorf("the record of what %s did = %+v", a.Type, got[0])
			}
		}

		// Another hour starts over.
		now = now.Add(time.Hour)
		try("", "name", "2001:db8:2::1")
		if got, _ := told(); got[0].Action != SignInAction || got[0].Actor.IP != "2001:db8:2::1" {
			t.Errorf("an hour later = %+v", got[0])
		}
	})
}

// Whoever follows the log hears of every attempt, those included that only
// count on another's record.
func TestFollowAudit(t *testing.T) {
	forEachLog(t, Options{Denials: Denials{Strangers: 2}}, func(t *testing.T, l *Log) {
		heard := map[string]int{}
		stop := l.FollowAudit(func(r AuditRecord) { heard[string(r.Outcome)+" "+r.Actor.IP]++ })
		record := func(ip string, outcome Outcome) {
			t.Helper()
			if err := l.Record(context.Background(), AuditRecord{Actor: auth.Actor{Type: auth.ActorUser, IP: ip}, Action: SignInAction, Outcome: outcome}); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 10 {
			record(fmt.Sprintf("192.0.2.%d", i%5), OutcomeFailed)
		}
		record("192.0.2.9", OutcomeSuccess)
		stop()
		record("192.0.2.9", OutcomeSuccess)
		if len(heard) != 6 || heard["failed 192.0.2.4"] != 2 || heard["success 192.0.2.9"] != 1 {
			t.Errorf("heard of %v", heard)
		}
	})
}

// Failed attempts, changes the panel allowed but couldn't make, are bounded
// as refusals are and apart from them: a repeat counts on the first record,
// and an actor's different failures past the cap count together on one
// record of FailuresAction, while their refusals keep a cap of their own.
func TestFailedAttemptsAreBoundedToo(t *testing.T) {
	forEachLog(t, Options{Denials: Denials{PerActor: 3}}, func(t *testing.T, l *Log) {
		ctx := context.Background()
		user := auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Source: auth.SourceAPI, IP: "203.0.113.7"}
		hook := store.NewID("whk")
		failed := func(subject store.ID) AuditRecord {
			return AuditRecord{Actor: user, Action: "core.webhook.update", Kind: "core.webhook", Subject: subject, Outcome: OutcomeFailed, Reason: "Give the webhook a signing secret."}
		}
		list := func(outcome Outcome) []AuditRecord {
			t.Helper()
			got, _, err := l.QueryAudit(ctx, Query{Outcome: outcome, Actor: user.ID, Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		for range 5 {
			if err := l.Record(ctx, failed(hook)); err != nil {
				t.Fatal(err)
			}
		}
		if got := list(OutcomeFailed); len(got) != 1 || got[0].Repeats != 4 {
			t.Fatalf("five failures the same = %+v, want one record with four repeats", got)
		}
		for range 200 {
			if err := l.Record(ctx, failed(store.NewID("whk"))); err != nil {
				t.Fatal(err)
			}
		}
		got := list(OutcomeFailed)
		if len(got) != 4 {
			t.Fatalf("201 different failures make %d records, want 3 and one for the rest", len(got))
		}
		if r := got[0]; r.Action != FailuresAction || r.Repeats != 197 || r.Outcome != OutcomeFailed || r.Scope != store.ServerScope() || len(r.Details) == 0 {
			t.Errorf("the record of the rest = %+v", r)
		}
		// The actor's refusals still have their own records, up to their cap.
		if err := l.Record(ctx, AuditRecord{Actor: user, Action: "core.webhook.delete", Subject: hook, Outcome: OutcomeDenied}); err != nil {
			t.Fatal(err)
		}
		if got := list(OutcomeDenied); len(got) != 1 || got[0].Action != "core.webhook.delete" {
			t.Errorf("a refusal after the failures = %+v", got)
		}
	})
}

// A repeat of a refusal whose record is gone, pruned or rolled back with
// the transaction that wrote it, is recorded again.
func TestRepeatsOfARecordThatIsGone(t *testing.T) {
	forEachLog(t, Options{Retention: Retention{MaxAudit: 2}}, func(t *testing.T, l *Log) {
		ctx := context.Background()
		refusal := AuditRecord{Actor: auth.Actor{Type: auth.ActorUser, ID: store.NewID("user")}, Action: "web.site.read", Subject: store.NewID("site"), Outcome: OutcomeDenied}
		if err := l.Record(ctx, refusal); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := l.Record(ctx, AuditRecord{Action: "web.site.update", Outcome: OutcomeSuccess}); err != nil {
				t.Fatal(err)
			}
		}
		if err := l.Prune(ctx); err != nil {
			t.Fatal(err)
		}
		if got := denied(t, l, Query{}); len(got) != 0 {
			t.Fatalf("pruning kept %+v", got)
		}
		if err := l.Record(ctx, refusal); err != nil {
			t.Fatal(err)
		}
		if got := denied(t, l, Query{}); len(got) != 1 || got[0].Repeats != 0 {
			t.Errorf("after pruning = %+v", got)
		}
	})

	ctx := context.Background()
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l, err := NewSQL(ctx, db, Options{})
	if err != nil {
		t.Fatal(err)
	}
	refusal := AuditRecord{Actor: auth.Actor{Type: auth.ActorUser, ID: store.NewID("user")}, Action: "web.site.read", Subject: store.NewID("site"), Outcome: OutcomeDenied}
	undone := errors.New("undone")
	if err := db.Atomic(ctx, func(ctx context.Context) error {
		if err := l.Record(ctx, refusal); err != nil {
			return err
		}
		return undone
	}); !errors.Is(err, undone) {
		t.Fatal(err)
	}
	if err := l.Record(ctx, refusal); err != nil {
		t.Fatal(err)
	}
	if got := denied(t, l, Query{}); len(got) != 1 || got[0].Repeats != 0 {
		t.Errorf("after a rollback = %+v", got)
	}
}

// What the log remembers to count repeats by stays within its bound, however
// many actors are refused, and goes once their windows end.
func TestRememberedRefusalsAreBounded(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	forEachLog(t, Options{Denials: Denials{PerActor: 3}, Now: func() time.Time { return now }}, func(t *testing.T, l *Log) {
		ctx := context.Background()
		l.denials.most = 5
		remembered := func() (tracked, held int) {
			l.denials.mu.Lock()
			defer l.denials.mu.Unlock()
			for _, a := range l.denials.actors {
				held += a.size()
			}
			return l.denials.tracked, held
		}
		for range 20 {
			actor := auth.Actor{Type: auth.ActorUser, ID: store.NewID("user")}
			for range 2 {
				if err := l.Record(ctx, AuditRecord{Actor: actor, Action: "web.site.read", Subject: store.NewID("site"), Outcome: OutcomeDenied}); err != nil {
					t.Fatal(err)
				}
			}
			if tracked, held := remembered(); tracked > 5 || tracked != held {
				t.Fatalf("remembers %d records, counting %d; at most 5", held, tracked)
			}
		}
		if got := denied(t, l, Query{}); len(got) != 40 {
			t.Errorf("%d records of 40 different refusals", len(got))
		}
		now = now.Add(2 * time.Hour)
		if err := l.Prune(ctx); err != nil {
			t.Fatal(err)
		}
		if tracked, held := remembered(); tracked != 0 || held != 0 {
			t.Errorf("after the windows ended it remembers %d records, counting %d", held, tracked)
		}
	})
}

// Callers stamp their refusals before they take turns, so a refusal can
// come stamped a moment before the window it counts in began. One a whole
// window earlier, as after the clock was set back, starts another.
func TestRefusalsOutOfOrderCountInTheirWindow(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	forEachLog(t, Options{}, func(t *testing.T, l *Log) {
		ctx := context.Background()
		refusal := AuditRecord{Actor: auth.Actor{Type: auth.ActorUser, ID: store.NewID("user")}, Action: "web.site.read", Subject: store.NewID("site"), Outcome: OutcomeDenied}
		record := func(at time.Time) {
			t.Helper()
			refusal.Time = at
			if err := l.Record(ctx, refusal); err != nil {
				t.Fatal(err)
			}
		}
		for _, at := range []time.Time{now, now.Add(-2 * time.Microsecond), now.Add(time.Minute)} {
			record(at)
		}
		if got := denied(t, l, Query{}); len(got) != 1 || got[0].Repeats != 2 {
			t.Fatalf("refusals a moment apart, out of order = %+v, want one record with two repeats", got)
		}
		record(now.Add(-2 * time.Hour))
		if got := denied(t, l, Query{}); len(got) != 2 {
			t.Errorf("a refusal two hours earlier makes %d records, want a second", len(got))
		}
	})
}

// Refusals that come at once still make one record each, with every one of
// them counted.
func TestConcurrentRefusalsCountOnce(t *testing.T) {
	forEachLog(t, Options{Denials: Denials{PerActor: 2}}, func(t *testing.T, l *Log) {
		ctx := context.Background()
		actor := auth.Actor{Type: auth.ActorUser, ID: store.NewID("user")}
		site := store.NewID("site")
		var wg sync.WaitGroup
		for i := range 40 {
			wg.Go(func() {
				r := AuditRecord{Actor: actor, Action: "web.site.read", Subject: site, Outcome: OutcomeDenied}
				if i%2 == 1 {
					// Different from each other, so most go past the cap.
					r.Subject = store.NewID("site")
				}
				if err := l.Record(ctx, r); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		all := denied(t, l, Query{})
		total := 0
		for _, r := range all {
			total += 1 + r.Repeats
		}
		if len(all) > 3 || total != 40 {
			t.Errorf("%d records count %d refusals, want at most 3 counting 40", len(all), total)
		}
	})
}
