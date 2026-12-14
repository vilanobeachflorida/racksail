package security

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The records kept in the panel database and their twin in memory count
// and age out the same.
func TestRecordStores(t *testing.T) {
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(ctx, "security", New().Migrations()); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for name, rec := range map[string]records{"sql": &sqlRecords{db: db}, "memory": newMemoryRecords()} {
		t.Run(name, func(t *testing.T) {
			put := func(kind, id, acct, state, owner string, at time.Time, v any) {
				t.Helper()
				row, err := encodeRow(kind, id, acct, state, owner, at, v)
				if err != nil {
					t.Fatal(err)
				}
				if err := rec.put(ctx, row); err != nil {
					t.Fatal(err)
				}
			}
			for i, sev := range []Severity{SeverityCritical, SeverityHigh, SeverityHigh, SeverityMedium} {
				put(recFinding, fmt.Sprintf("open%d", i), "acct_a", StateOpen, "", now, Finding{Severity: sev})
			}
			put(recFinding, "other", "acct_b", StateOpen, "", now, Finding{Severity: SeverityHigh})
			// Resolved a long time ago, lately, and one past the cap.
			put(recFinding, "old", "acct_a", StateResolved, "", now.AddDate(0, 0, -100), Finding{Severity: SeverityHigh})
			put(recFinding, "new1", "acct_a", StateResolved, "", now.Add(-2*time.Hour), Finding{Severity: SeverityHigh})
			put(recFinding, "new2", "acct_a", StateResolved, "", now.Add(-time.Hour), Finding{Severity: SeverityHigh})
			// An ignored finding is kept however old.
			put(recFinding, "ignored", "acct_a", StateIgnored, "", now.AddDate(-2, 0, 0), Finding{Severity: SeverityHigh})
			for i := range 5 {
				put(recRun, fmt.Sprintf("run_s1_%d", i), "", "", "s1", now.Add(-time.Duration(i)*time.Minute), Run{})
			}
			put(recRun, "run_s2_0", "", "", "s2", now, Run{})
			put(recRun, "run_s2_old", "", "", "s2", now.AddDate(0, 0, -91), Run{})

			n, err := rec.count(ctx, recordQuery{Kind: recFinding, Accounts: []string{"acct_a"}, States: []string{StateOpen}})
			if err != nil || n != 4 {
				t.Fatalf("count = %d, %v", n, err)
			}
			by, err := rec.countBy(ctx, recordQuery{Kind: recFinding, All: true, States: []string{StateOpen}}, "severity")
			if err != nil || by["critical"] != 1 || by["high"] != 3 || by["medium"] != 1 || len(by) != 3 {
				t.Fatalf("countBy = %v, %v", by, err)
			}
			by, err = rec.countBy(ctx, recordQuery{Kind: recFinding, Accounts: []string{"acct_a", "acct_b"}, States: []string{StateOpen}}, "account")
			if err != nil || by["acct_a"] != 4 || by["acct_b"] != 1 || len(by) != 2 {
				t.Fatalf("countBy account = %v, %v", by, err)
			}
			if _, err := rec.countBy(ctx, recordQuery{Kind: recFinding, All: true}, "doc"); err == nil {
				t.Fatal("counted by a field that isn't allowed")
			}

			gone, err := rec.prune(ctx, retention{Kind: recFinding, States: []string{StateResolved}, Before: now.AddDate(0, 0, -90), Keep: 1})
			if err != nil || gone != 2 {
				t.Fatalf("pruned %d findings, %v", gone, err)
			}
			left, err := rec.list(ctx, recordQuery{Kind: recFinding, All: true, States: []string{StateResolved, StateIgnored}})
			if err != nil {
				t.Fatal(err)
			}
			if ids := rowIDs(left); ids != "new2,ignored" {
				t.Fatalf("left %s", ids)
			}

			gone, err = rec.prune(ctx, retention{Kind: recRun, Before: now.AddDate(0, 0, -90), Keep: 3, PerOwner: true})
			if err != nil || gone != 3 {
				t.Fatalf("pruned %d runs, %v", gone, err)
			}
			runs, err := rec.list(ctx, recordQuery{Kind: recRun, All: true})
			if err != nil {
				t.Fatal(err)
			}
			if ids := rowIDs(runs); ids != "run_s2_0,run_s1_0,run_s1_1,run_s1_2" {
				t.Fatalf("runs left %s", ids)
			}
			if n, _ := rec.count(ctx, recordQuery{Kind: recFinding, All: true, States: []string{StateOpen}}); n != 5 {
				t.Fatalf("open findings left %d", n)
			}
		})
	}
}

func rowIDs(rows []recordRow) string {
	out := ""
	for i, r := range rows {
		if i > 0 {
			out += ","
		}
		out += r.ID
	}
	return out
}

// The scheduler ages out runs and resolved findings once an hour, keeping
// open, quarantined and ignored ones.
func TestPruneKeepsWhatIsOpen(t *testing.T) {
	m := New()
	rec := newMemoryRecords()
	m.rec = rec
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	for _, f := range []Finding{
		{ID: "a", State: StateOpen, LastSeen: now.AddDate(-1, 0, 0)},
		{ID: "b", State: StateResolved, Changed: now.AddDate(0, 0, -91)},
		{ID: "c", State: StateResolved, Changed: now.AddDate(0, 0, -89)},
		{ID: "d", State: StateQuarantined, Changed: now.AddDate(-1, 0, 0)},
	} {
		row, err := encodeRow(recFinding, f.ID, "acct_a", f.State, "", f.touched(), f)
		if err != nil {
			t.Fatal(err)
		}
		rec.put(ctx, row)
	}
	m.pruneRecords(ctx, now)
	rows, _ := rec.list(ctx, recordQuery{Kind: recFinding, All: true})
	if ids := rowIDs(rows); ids != "c,a,d" && ids != "c,d,a" {
		t.Fatalf("left %s", ids)
	}
}

// Integrity monitoring refuses a folder it can't watch and a pattern it
// can't match, each with what is wrong with it.
func TestIntegrityRefusesWhatItCantWatchOrMatch(t *testing.T) {
	check := func(spec IntegritySpec) []i18n.FieldError {
		t.Helper()
		err := validateIntegrity(ctx, &store.Object[IntegritySpec, IntegrityStatus]{Spec: spec}, nil)
		if err == nil {
			return nil
		}
		return i18n.From(err).Fields
	}
	if f := check(IntegritySpec{Paths: []string{"/etc", "/usr/bin"}, Exclude: []string{"*.log", "cache-[0-9]*"}}); f != nil {
		t.Fatalf("a good spec is refused: %+v", f)
	}
	f := check(IntegritySpec{Paths: []string{"/etc", "/home/ana"}, Exclude: []string{"*.log", "cache-[0-9", "a\x00b"}})
	want := map[string]i18n.Code{"spec.paths[1]": ErrBadSystemPath.Code, "spec.exclude[1]": ErrBadExclude.Code, "spec.exclude[2]": ErrBadExclude.Code}
	if len(f) != len(want) {
		t.Fatalf("refused for %+v", f)
	}
	for _, e := range f {
		if want[e.Path] != e.Code {
			t.Errorf("%s refused with %s", e.Path, e.Code)
		}
	}
}
