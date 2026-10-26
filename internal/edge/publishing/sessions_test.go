package publishing

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Sessions kept in the panel database and in memory keep the same: who
// signed in to which publication, until they expire or go with their
// publication, and no more than the most recent ones past a cap.
func TestSessions(t *testing.T) {
	for name, make := range map[string]func(t *testing.T) Sessions{
		"memory": func(*testing.T) Sessions { return NewMemorySessions() },
		"sql": func(t *testing.T) Sessions {
			db, err := store.OpenDB(t.Context(), filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			s, err := NewSQLSessions(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s := make(t)
			now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
			pub, other := store.NewID("pub"), store.NewID("pub")
			actor := SessionActor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "alice", Impersonator: store.NewID("user"), ImpersonatorName: "root", Session: "sess_1"}
			put := func(hash string, p store.ID, created time.Time, life time.Duration) {
				t.Helper()
				if err := s.Put(ctx, Session{Hash: hash, Publication: p, Actor: actor, Created: created, Expires: created.Add(life)}); err != nil {
					t.Fatal(err)
				}
			}
			put("a", pub, now, time.Hour)
			got, err := s.Get(ctx, "a")
			if err != nil || got.Publication != pub || got.Actor != actor || !got.Created.Equal(now) || !got.Expires.Equal(now.Add(time.Hour)) {
				t.Fatalf("Get = %+v, %v", got, err)
			}
			if _, err := s.Get(ctx, "nothing"); !store.ErrNotFound.Is(err) {
				t.Errorf("a session that isn't = %v", err)
			}
			put("b", pub, now.Add(time.Minute), time.Minute)
			put("c", other, now.Add(2*time.Minute), time.Hour)
			put("d", other, now.Add(3*time.Minute), time.Hour)
			// Expired by then: b. Past the cap of two: a, the oldest left.
			n, err := s.Prune(ctx, now.Add(2*time.Minute), 2)
			if err != nil || n != 2 {
				t.Errorf("Prune = %d, %v", n, err)
			}
			for hash, want := range map[string]bool{"a": false, "b": false, "c": true, "d": true} {
				if _, err := s.Get(ctx, hash); (err == nil) != want {
					t.Errorf("%s kept = %v", hash, err == nil)
				}
			}
			if err := s.DeletePublication(ctx, other); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Get(ctx, "c"); !store.ErrNotFound.Is(err) {
				t.Errorf("a session of a publication that went = %v", err)
			}
			put("e", pub, now, time.Hour)
			if err := s.Delete(ctx, "e"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Get(ctx, "e"); !store.ErrNotFound.Is(err) {
				t.Errorf("a deleted session = %v", err)
			}
		})
	}
}
