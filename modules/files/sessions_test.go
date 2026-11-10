package files

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A restart for an update, or a crash, cuts off the terminals open then
// with nothing left to close them in the log. The next run closes them as
// interrupted, ending when it started, and leaves alone what had closed and
// what it opened itself; once closed, they are forgotten with the rest.
func TestInterruptedSessionsClose(t *testing.T) {
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(ctx, "files", New().Migrations()); err != nil {
		t.Fatal(err)
	}
	for name, log := range map[string]sessionStore{"database": newSQLSessions(db), "memory": newMemorySessions()} {
		t.Run(name, func(t *testing.T) {
			restarted := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
			open := func(id string, at time.Time) {
				t.Helper()
				if err := log.Start(ctx, TerminalSession{ID: id, Kind: terminalRoot, Actor: "user_ada", Started: at, Logged: true}); err != nil {
					t.Fatal(err)
				}
			}
			get := func(id string) TerminalSession {
				t.Helper()
				s, err := log.Get(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			open("ses_cut", restarted.Add(-time.Hour))
			open("ses_closed", restarted.Add(-2*time.Hour))
			if err := log.End(ctx, "ses_closed", restarted.Add(-90*time.Minute), "closed", 3, 40); err != nil {
				t.Fatal(err)
			}
			open("ses_new", restarted.Add(time.Second))

			closed, err := log.Interrupt(ctx, restarted)
			if err != nil || len(closed) != 1 || closed[0].ID != "ses_cut" || closed[0].Reason != reasonInterrupted || !closed[0].Ended.Equal(restarted) {
				t.Fatalf("closed %+v: %v", closed, err)
			}
			if s := get("ses_cut"); s.Reason != reasonInterrupted || !s.Ended.Equal(restarted) {
				t.Errorf("the terminal cut off is %+v", s)
			}
			if s := get("ses_closed"); s.Reason != "closed" || !s.Ended.Equal(restarted.Add(-90*time.Minute)) || s.In != 3 || s.Out != 40 {
				t.Errorf("the terminal closed before is %+v", s)
			}
			if s := get("ses_new"); !s.Ended.IsZero() || s.Reason != "" {
				t.Errorf("the terminal open now is %+v", s)
			}
			if again, err := log.Interrupt(ctx, restarted); err != nil || len(again) != 0 {
				t.Errorf("closing again closed %+v: %v", again, err)
			}
			if n, err := log.Prune(ctx, restarted); err != nil || n != 2 {
				t.Errorf("pruning forgot %d: %v", n, err)
			}
			if s := get("ses_new"); !s.Ended.IsZero() {
				t.Errorf("the terminal open now is %+v", s)
			}
		})
	}
}

// Turning the module on closes what the log has open from before the panel
// started, and says so to what follows terminals.
func TestStartClosesInterruptedSessions(t *testing.T) {
	e := newEnv(t)
	log := e.mod.sessionLog()
	cut := TerminalSession{ID: "ses_cut", Kind: terminalAccount, Account: e.scope.ID, Slug: e.slug, Actor: "user_ada", Started: e.mod.started.Add(-time.Hour)}
	if err := log.Start(ctx, cut); err != nil {
		t.Fatal(err)
	}
	e.TurnOff(t, "files")
	e.TurnOn(t, "files")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		s, err := log.Get(ctx, cut.ID)
		if err != nil {
			t.Fatal(err)
		}
		if s.Reason == reasonInterrupted {
			if !s.Ended.Equal(e.mod.started.UTC().Truncate(time.Microsecond)) {
				t.Errorf("it ended %v, not when the panel started", s.Ended)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the terminal the last run left open is %+v", s)
		}
	}
	// The event follows the log's change.
	var list []events.Event
	for deadline := time.Now().Add(5 * time.Second); len(list) == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var err error
		if list, _, err = e.Events.QueryEvents(ctx, events.Query{Types: []string{EventTerminalClosed}, Limit: 10}); err != nil {
			t.Fatal(err)
		}
	}
	if len(list) != 1 {
		t.Fatalf("events = %+v", list)
	}
	var data TerminalEvent
	if err := json.Unmarshal(list[0].Data, &data); err != nil || data.Session != cut.ID || data.Reason != reasonInterrupted || data.Account != e.scope.ID || list[0].Scope != e.scope {
		t.Errorf("the event says %+v in %v: %v", data, list[0].Scope, err)
	}
}
