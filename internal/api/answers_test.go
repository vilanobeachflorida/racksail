package api

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The answers of keyed requests: a key is claimed once, its answer comes
// back for a day, a request still being answered holds it a while, and a
// failure frees it. The panel database keeps them across restarts.
func TestAnswers(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	open := func() Answers {
		t.Helper()
		a, err := NewSQLAnswers(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	for name, answers := range map[string]Answers{"memory": NewMemoryAnswers(), "sql": open()} {
		t.Run(name, func(t *testing.T) {
			reserve := func(key string, at time.Time) (json.RawMessage, bool) {
				t.Helper()
				earlier, busy, err := answers.Reserve(ctx, key, at)
				if err != nil {
					t.Fatal(err)
				}
				return earlier, busy
			}
			if earlier, busy := reserve("k1", now); earlier != nil || busy {
				t.Fatalf("a new key = %s, %v", earlier, busy)
			}
			if _, busy := reserve("k1", now.Add(time.Second)); !busy {
				t.Error("a key being answered isn't busy")
			}
			if err := answers.Settle(ctx, "k1", json.RawMessage(`{"restored":true}`), now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if earlier, busy := reserve("k1", now.Add(time.Hour)); string(earlier) != `{"restored":true}` || busy {
				t.Errorf("the key once answered = %s, %v", earlier, busy)
			}
			if name == "sql" {
				if earlier, _, _ := open().Reserve(ctx, "k1", now.Add(2*time.Hour)); string(earlier) != `{"restored":true}` {
					t.Errorf("after a restart = %s", earlier)
				}
			}
			if earlier, busy := reserve("k1", now.Add(AnswerWindow+2*time.Second)); earlier != nil || busy {
				t.Errorf("after a day = %s, %v", earlier, busy)
			}
			// A failure frees the key; a request that stopped part way
			// frees it in time.
			reserve("k2", now)
			if err := answers.Settle(ctx, "k2", nil, now); err != nil {
				t.Fatal(err)
			}
			if earlier, busy := reserve("k2", now); earlier != nil || busy {
				t.Errorf("a released key = %s, %v", earlier, busy)
			}
			if earlier, busy := reserve("k2", now.Add(answerReservation+time.Second)); earlier != nil || busy {
				t.Errorf("a key claimed long ago without an answer = %s, %v", earlier, busy)
			}
		})
	}
}
