package hosting

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The usage kept in the panel database and its twin in memory behave the
// same.
func TestUsageStores(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(ctx, "hosting", New().Migrations()); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]usageStore{"sql": newSQLUsage(db), "memory": newMemoryUsage()} {
		t.Run(name, func(t *testing.T) {
			acct := store.NewID("acct")
			day := time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)
			for i, v := range []int64{50, 80, 60} {
				if err := s.Record(ctx, acct, map[string]int64{MeterDisk: v, MeterSites: 2}, day.Add(time.Duration(i)*time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Record(ctx, acct, map[string]int64{MeterDisk: 70}, day.AddDate(0, 0, 1)); err != nil {
				t.Fatal(err)
			}
			latest, err := s.Latest(ctx, acct)
			if err != nil || latest[MeterDisk].Value != 70 || latest[MeterSites].Value != 2 || !latest[MeterDisk].At.Equal(day.AddDate(0, 0, 1)) {
				t.Errorf("latest = %+v, %v", latest, err)
			}
			history, err := s.History(ctx, acct, MeterDisk, day.AddDate(0, 0, -7))
			if err != nil || !slices.Equal(history, []DayValue{{Day: "2026-09-30", Value: 80}, {Day: "2026-10-01", Value: 70}}) {
				t.Errorf("history = %+v, %v", history, err)
			}
			september := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
			peaks, err := s.Peaks(ctx, acct, september, september.AddDate(0, 1, 0))
			if err != nil || peaks[MeterDisk] != 80 || peaks[MeterSites] != 2 {
				t.Errorf("peaks = %v, %v", peaks, err)
			}

			st := meterState{Level: LevelOver, Since: day, Notified: LevelWarning, Acted: ActionThrottle}
			if err := s.SetState(ctx, acct, MeterDisk, st); err != nil {
				t.Fatal(err)
			}
			states, err := s.States(ctx, acct)
			if got := states[MeterDisk]; err != nil || got.Level != LevelOver || !got.Since.Equal(day) || got.Notified != LevelWarning || got.Acted != ActionThrottle {
				t.Errorf("states = %+v, %v", states, err)
			}
			if err := s.DeleteState(ctx, acct, MeterDisk); err != nil {
				t.Fatal(err)
			}
			if states, _ := s.States(ctx, acct); len(states) != 0 {
				t.Errorf("states after deleting = %+v", states)
			}

			if done, err := s.Reported(ctx, acct, "2026-09"); err != nil || done {
				t.Errorf("reported before = %v, %v", done, err)
			}
			for range 2 {
				if err := s.MarkReported(ctx, acct, "2026-09", day); err != nil {
					t.Fatal(err)
				}
			}
			if done, _ := s.Reported(ctx, acct, "2026-09"); !done {
				t.Error("the report isn't marked as sent")
			}

			if err := s.Prune(ctx, day.AddDate(0, 0, 1)); err != nil {
				t.Fatal(err)
			}
			if history, _ := s.History(ctx, acct, MeterDisk, day.AddDate(0, 0, -7)); len(history) != 1 {
				t.Errorf("history after pruning = %+v", history)
			}
			if err := s.Forget(ctx, acct); err != nil {
				t.Fatal(err)
			}
			if latest, _ := s.Latest(ctx, acct); len(latest) != 0 {
				t.Errorf("latest after forgetting = %+v", latest)
			}
		})
	}
}
