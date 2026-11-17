package performance

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements modules.MigrationProvider: the samples collection
// takes, what the collectors read last of each target, and the latest
// findings.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// collectorState is what the collectors read last of a target, so the next
// round measures what changed since: counters as their source keeps them,
// when its source started, which tells a restart from a counter that went
// down, and how far into the edge's access log it got.
type collectorState struct {
	At       time.Time          `json:"at"`
	Counters map[string]float64 `json:"counters,omitempty"`
	Started  string             `json:"started,omitempty"`
	Edge     time.Time          `json:"edge,omitzero"`
	// PHPLog is where the last reading of a site's PHP access log stopped.
	PHPLog int64 `json:"phpLog,omitempty"`
}

// Findings are what the latest round found of a target beyond its sample.
type Findings struct {
	At time.Time `json:"at" doc:"When the target was last looked at"`
	// State says how the latest collection went: measured, asleep when the
	// site's PHP wasn't running, partial when its PHP doesn't serve its
	// status to Racksail, stopped when a server wasn't running, or failed.
	State string `json:"state" enum:"measured,asleep,partial,stopped,failed" doc:"How the latest measurement went: measured; asleep when the site's PHP wasn't running; partial when PHP-FPM's status page couldn't be read, as PHP before 8.0 doesn't serve it to Racksail; stopped when the server wasn't running; or failed"`
	Error string `json:"error,omitempty" doc:"Why the latest measurement failed"`
	// Suggestions are the rules' latest suggestions.
	Suggestions []Suggestion `json:"suggestions,omitempty" doc:"What the rules suggest now"`
	// SlowRequests are the site's slowest requests of the last day.
	SlowRequests []RequestDigest `json:"slowRequests,omitempty" doc:"The site's slowest requests of the last day, by page"`
}

// Collection states.
const (
	stateMeasured = "measured"
	stateAsleep   = "asleep"
	statePartial  = "partial"
	stateStopped  = "stopped"
	stateFailed   = "failed"
)

// dataStore keeps what collection found. The SQL one keeps it in the
// panel database; the memory one is its twin for tests.
type dataStore interface {
	// Record keeps a round's sample of a target with the collectors' state.
	Record(ctx context.Context, target store.ID, s Sample, st collectorState) error
	// Series returns a target's samples from since on, oldest first.
	Series(ctx context.Context, target store.ID, since time.Time) (Series, error)
	State(ctx context.Context, target store.ID) (collectorState, error)
	SetFindings(ctx context.Context, target store.ID, f Findings) error
	Findings(ctx context.Context, target store.ID) (Findings, bool, error)
	// AllFindings returns the findings of every target.
	AllFindings(ctx context.Context) (map[store.ID]Findings, error)
	// Targets lists the targets anything is kept of.
	Targets(ctx context.Context) ([]store.ID, error)
	// Forget drops everything kept of a target.
	Forget(ctx context.Context, target store.ID) error
	// Prune drops samples taken before a time.
	Prune(ctx context.Context, before time.Time) error
}

// memoryData keeps collection in memory.
type memoryData struct {
	mu       sync.Mutex
	samples  map[store.ID]Series
	states   map[store.ID]collectorState
	findings map[store.ID]Findings
}

func newMemoryData() *memoryData {
	return &memoryData{samples: map[store.ID]Series{}, states: map[store.ID]collectorState{}, findings: map[store.ID]Findings{}}
}

func cloneSample(s Sample) Sample {
	return Sample{At: s.At, Values: maps.Clone(s.Values), Slow: slices.Clone(s.Slow)}
}

func (d *memoryData) Record(ctx context.Context, target store.ID, s Sample, st collectorState) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	series := d.samples[target]
	i := slices.IndexFunc(series, func(x Sample) bool { return x.At.Equal(s.At) })
	if i >= 0 {
		series[i] = cloneSample(s)
	} else {
		series = append(series, cloneSample(s))
		slices.SortFunc(series, func(a, b Sample) int { return a.At.Compare(b.At) })
	}
	d.samples[target] = series
	st.Counters = maps.Clone(st.Counters)
	d.states[target] = st
	return nil
}

func (d *memoryData) Series(ctx context.Context, target store.ID, since time.Time) (Series, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out Series
	for _, s := range d.samples[target] {
		if !s.At.Before(since) {
			out = append(out, cloneSample(s))
		}
	}
	return out, nil
}

func (d *memoryData) State(ctx context.Context, target store.ID) (collectorState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.states[target]
	st.Counters = maps.Clone(st.Counters)
	return st, nil
}

func (d *memoryData) SetFindings(ctx context.Context, target store.ID, f Findings) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.findings[target] = f
	return nil
}

func (d *memoryData) Findings(ctx context.Context, target store.ID) (Findings, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, ok := d.findings[target]
	return f, ok, nil
}

func (d *memoryData) AllFindings(ctx context.Context) (map[store.ID]Findings, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.findings), nil
}

func (d *memoryData) Targets(ctx context.Context) ([]store.ID, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	seen := map[store.ID]bool{}
	for id := range d.samples {
		seen[id] = true
	}
	for id := range d.findings {
		seen[id] = true
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

func (d *memoryData) Forget(ctx context.Context, target store.ID) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.samples, target)
	delete(d.states, target)
	delete(d.findings, target)
	return nil
}

func (d *memoryData) Prune(ctx context.Context, before time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, series := range d.samples {
		d.samples[id] = slices.DeleteFunc(series, func(s Sample) bool { return s.At.Before(before) })
	}
	return nil
}

// sqlData keeps collection in the panel database.
type sqlData struct{ db *store.DB }

func newSQLData(db *store.DB) *sqlData { return &sqlData{db: db} }

func (d *sqlData) Record(ctx context.Context, target store.ID, s Sample, st collectorState) error {
	values, err := json.Marshal(s.Values)
	if err != nil {
		return err
	}
	slow := ""
	if len(s.Slow) > 0 {
		raw, err := json.Marshal(s.Slow)
		if err != nil {
			return err
		}
		slow = string(raw)
	}
	state, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return d.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO performance_samples (target, at, metrics, slow) VALUES (?, ?, ?, ?)
			ON CONFLICT (target, at) DO UPDATE SET metrics = excluded.metrics, slow = excluded.slow`,
			string(target), store.FormatTime(s.At), string(values), slow); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO performance_state (target, state) VALUES (?, ?)
			ON CONFLICT (target) DO UPDATE SET state = excluded.state`, string(target), string(state))
		return err
	})
}

func (d *sqlData) Series(ctx context.Context, target store.ID, since time.Time) (Series, error) {
	rows, err := d.db.Reader().QueryContext(ctx, `SELECT at, metrics, slow FROM performance_samples WHERE target = ? AND at >= ? ORDER BY at`,
		string(target), store.FormatTime(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out Series
	for rows.Next() {
		var at, raw, slow string
		if err := rows.Scan(&at, &raw, &slow); err != nil {
			return nil, err
		}
		t, err := store.ParseTime(at)
		if err != nil {
			return nil, err
		}
		s := Sample{At: t}
		if err := json.Unmarshal([]byte(raw), &s.Values); err != nil {
			return nil, err
		}
		if slow != "" {
			if err := json.Unmarshal([]byte(slow), &s.Slow); err != nil {
				return nil, err
			}
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *sqlData) State(ctx context.Context, target store.ID) (collectorState, error) {
	var raw string
	err := d.db.Reader().QueryRowContext(ctx, `SELECT state FROM performance_state WHERE target = ?`, string(target)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return collectorState{}, nil
	}
	if err != nil {
		return collectorState{}, err
	}
	var st collectorState
	return st, json.Unmarshal([]byte(raw), &st)
}

func (d *sqlData) SetFindings(ctx context.Context, target store.ID, f Findings) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return d.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO performance_findings (target, findings) VALUES (?, ?)
			ON CONFLICT (target) DO UPDATE SET findings = excluded.findings`, string(target), string(raw))
		return err
	})
}

func (d *sqlData) Findings(ctx context.Context, target store.ID) (Findings, bool, error) {
	var raw string
	err := d.db.Reader().QueryRowContext(ctx, `SELECT findings FROM performance_findings WHERE target = ?`, string(target)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Findings{}, false, nil
	}
	if err != nil {
		return Findings{}, false, err
	}
	var f Findings
	return f, true, json.Unmarshal([]byte(raw), &f)
}

func (d *sqlData) AllFindings(ctx context.Context) (map[store.ID]Findings, error) {
	rows, err := d.db.Reader().QueryContext(ctx, `SELECT target, findings FROM performance_findings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[store.ID]Findings{}
	for rows.Next() {
		var target, raw string
		if err := rows.Scan(&target, &raw); err != nil {
			return nil, err
		}
		var f Findings
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			return nil, err
		}
		out[store.ID(target)] = f
	}
	return out, rows.Err()
}

func (d *sqlData) Targets(ctx context.Context) ([]store.ID, error) {
	rows, err := d.db.Reader().QueryContext(ctx, `SELECT target FROM performance_state UNION SELECT target FROM performance_findings ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.ID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, store.ID(id))
	}
	return out, rows.Err()
}

func (d *sqlData) Forget(ctx context.Context, target store.ID) error {
	return d.db.Write(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"performance_samples", "performance_state", "performance_findings"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE target = ?`, string(target)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *sqlData) Prune(ctx context.Context, before time.Time) error {
	return d.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM performance_samples WHERE at < ?`, store.FormatTime(before))
		return err
	})
}
