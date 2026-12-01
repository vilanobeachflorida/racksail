package monitoring

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Metrics are kept as one value a minute, rolled up into hours and days:
// how many values, their sum, the lowest and the highest. The hour and the
// day under way are rolled up again every minute, so charts of long ranges
// reach up to now, and rolling up is idempotent, so a minute written twice
// counts once.

// Resolutions of stored metrics, in seconds.
const (
	resMinute = 60
	resHour   = 3600
	resDay    = 86400
)

// seriesKey says which series a value belongs to.
type seriesKey struct {
	Name   string
	Target string
	Labels string
}

// labelString writes labels as the key keeps them: name=value pairs
// sorted by name and joined by commas.
func labelString(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	parts := make([]string, 0, len(labels))
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, ",")
}

// parseLabels reads labels written by labelString.
func parseLabels(s string) map[string]string {
	if s == "" {
		return nil
	}
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		k, v, _ := strings.Cut(part, "=")
		out[k] = v
	}
	return out
}

// sample is one value of a series for a minute.
type sample struct {
	Key   seriesKey
	Scope store.Scope
	// Resource is what the series is about, for forgetting it with the
	// resource and for deciding who may read it.
	Resource store.ID
	Value    float64
}

// metricsDB keeps series in the panel's database.
type metricsDB struct {
	db *store.DB

	mu  sync.Mutex
	ids map[seriesKey]int64
}

func newMetricsDB(db *store.DB) *metricsDB {
	return &metricsDB{db: db, ids: map[seriesKey]int64{}}
}

// Write keeps the values of a minute, replacing what the minute had.
func (d *metricsDB) Write(ctx context.Context, minute time.Time, samples []sample) error {
	return d.write(ctx, minute, samples, false)
}

// WriteAdd adds values to what a minute has, for counts that come in
// bit by bit, such as a minute's errors as its entries arrive.
func (d *metricsDB) WriteAdd(ctx context.Context, minute time.Time, samples []sample) error {
	return d.write(ctx, minute, samples, true)
}

func (d *metricsDB) write(ctx context.Context, minute time.Time, samples []sample, add bool) error {
	if len(samples) == 0 {
		return nil
	}
	t := minute.Unix() / resMinute * resMinute
	d.mu.Lock()
	defer d.mu.Unlock()
	added := map[seriesKey]int64{}
	err := d.db.Write(ctx, func(tx *sql.Tx) error {
		for _, s := range samples {
			if math.IsNaN(s.Value) || math.IsInf(s.Value, 0) {
				continue
			}
			id, ok := d.ids[s.Key]
			if !ok {
				id, ok = added[s.Key]
			}
			if !ok {
				err := tx.QueryRowContext(ctx, `INSERT INTO monitoring_series (name, target, labels, scope, resource, last) VALUES (?, ?, ?, ?, ?, ?)
					ON CONFLICT (name, target, labels) DO UPDATE SET scope = excluded.scope, resource = excluded.resource, last = excluded.last
					RETURNING id`, s.Key.Name, s.Key.Target, s.Key.Labels, s.Scope.String(), string(s.Resource), t).Scan(&id)
				if err != nil {
					return err
				}
				added[s.Key] = id
			}
			upsert := `INSERT INTO monitoring_minutes (series, t, v) VALUES (?, ?, ?) ON CONFLICT (series, t) DO UPDATE SET v = excluded.v`
			if add {
				upsert = `INSERT INTO monitoring_minutes (series, t, v) VALUES (?, ?, ?) ON CONFLICT (series, t) DO UPDATE SET v = v + excluded.v`
			}
			if _, err := tx.ExecContext(ctx, upsert, id, t, s.Value); err != nil {
				return err
			}
		}
		// Series already known only need their last time moved on, once a
		// minute.
		_, err := tx.ExecContext(ctx, `UPDATE monitoring_series SET last = ? WHERE last < ? AND id IN (SELECT series FROM monitoring_minutes WHERE t = ?)`, t, t, t)
		return err
	})
	if err != nil {
		return err
	}
	maps.Copy(d.ids, added)
	return nil
}

// Rollup rolls the minutes of the hours from the one after the last
// complete hour rolled up until now into hours, and those hours into days.
func (d *metricsDB) Rollup(ctx context.Context, now time.Time) error {
	hour := now.Unix() / resHour * resHour
	from := hour - resHour
	if v, ok, err := d.cursor(ctx, "rollup.hour"); err != nil {
		return err
	} else if ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n < from {
			// After a pause, the hours missed are rolled up too, at most two
			// days of them, which is all the minutes kept.
			from = max(n, hour-2*resDay)
		}
	}
	day := now.Unix() / resDay * resDay
	dayFrom := from / resDay * resDay
	return d.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_rollups (series, res, t, n, sum, min, max)
			SELECT series, ?, (t / ?) * ?, count(*), sum(v), min(v), max(v) FROM monitoring_minutes WHERE t >= ? AND t < ?
			GROUP BY series, t / ?
			ON CONFLICT (series, res, t) DO UPDATE SET n = excluded.n, sum = excluded.sum, min = excluded.min, max = excluded.max`,
			resHour, resHour, resHour, from, hour+resHour, resHour); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_rollups (series, res, t, n, sum, min, max)
			SELECT series, ?, (t / ?) * ?, sum(n), sum(sum), min(min), max(max) FROM monitoring_rollups WHERE res = ? AND t >= ? AND t < ?
			GROUP BY series, t / ?
			ON CONFLICT (series, res, t) DO UPDATE SET n = excluded.n, sum = excluded.sum, min = excluded.min, max = excluded.max`,
			resDay, resDay, resDay, resHour, dayFrom, day+resDay, resDay); err != nil {
			return err
		}
		// The hour under way is rolled up again next time; the one before
		// it is complete.
		_, err := tx.ExecContext(ctx, `INSERT INTO monitoring_cursors (name, value) VALUES ('rollup.hour', ?)
			ON CONFLICT (name) DO UPDATE SET value = excluded.value`, strconv.FormatInt(hour-resHour, 10))
		return err
	})
}

// retention is how long metrics are kept at each resolution.
type retention struct {
	Minutes time.Duration
	Hours   time.Duration
	// Days of zero keeps days for good.
	Days time.Duration
}

// Prune drops what is older than the retention, and the series nothing
// was written to since the oldest values kept.
func (d *metricsDB) Prune(ctx context.Context, now time.Time, r retention) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_minutes WHERE t < ?`, now.Add(-r.Minutes).Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_rollups WHERE res = ? AND t < ?`, resHour, now.Add(-r.Hours).Unix()); err != nil {
			return err
		}
		if r.Days <= 0 {
			// Daily values are kept for good, so every series keeps some.
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_rollups WHERE res = ? AND t < ?`, resDay, now.Add(-r.Days).Unix()); err != nil {
			return err
		}
		oldest := now.Add(-max(r.Days, r.Hours))
		_, err := tx.ExecContext(ctx, `DELETE FROM monitoring_series WHERE last < ?
			AND NOT EXISTS (SELECT 1 FROM monitoring_rollups WHERE series = monitoring_series.id)
			AND NOT EXISTS (SELECT 1 FROM monitoring_minutes WHERE series = monitoring_series.id)`, oldest.Unix())
		return err
	})
	if err == nil {
		clear(d.ids)
	}
	return err
}

// Forget drops every series about a resource.
func (d *metricsDB) Forget(ctx context.Context, resource store.ID) error {
	if resource == "" {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.db.Write(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM monitoring_minutes WHERE series IN (SELECT id FROM monitoring_series WHERE resource = ?)`,
			`DELETE FROM monitoring_rollups WHERE series IN (SELECT id FROM monitoring_series WHERE resource = ?)`,
			`DELETE FROM monitoring_series WHERE resource = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, string(resource)); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		clear(d.ids)
	}
	return err
}

// Clear drops every metric, as removing the module without keeping its
// data does.
func (d *metricsDB) Clear(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.db.Write(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"monitoring_minutes", "monitoring_rollups", "monitoring_series", "monitoring_cursors"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		clear(d.ids)
	}
	return err
}

// SeriesInfo describes a series.
type SeriesInfo struct {
	Name     string            `json:"name" doc:"The metric" example:"resource.memory"`
	Target   string            `json:"target,omitempty" doc:"What the series is about: a disk, a mount point, an interface, a resource's ID or a check's; the server when empty"`
	Labels   map[string]string `json:"labels,omitempty" doc:"What tells the metric's series apart, for modules' own metrics"`
	Resource store.ID          `json:"resource,omitempty" doc:"The resource the series is about"`
	Scope    store.Scope       `json:"scope" doc:"Who may see it"`
	Last     time.Time         `json:"last" doc:"When it was last written"`
	id       int64
	labels   string
}

// key is the series' key, which lists are ordered and continued by.
func (s SeriesInfo) key() seriesKey {
	return seriesKey{Name: s.Name, Target: s.Target, Labels: s.labels}
}

// maxSeries is the most series a read lists when it doesn't say how many.
const maxSeries = 5000

// seriesFilter selects series.
type seriesFilter struct {
	Names []string
	// Target, when set, keeps the series about it.
	Target   *string
	Resource store.ID
	Prefix   string
	// After, when set, continues a list after the series with this key.
	After *seriesKey
	// Limit is how many series to list at most; maxSeries when 0.
	Limit int
}

// Series lists the series a filter selects, ordered by metric, target and
// labels.
func (d *metricsDB) Series(ctx context.Context, f seriesFilter) ([]SeriesInfo, error) {
	var where []string
	var args []any
	if len(f.Names) > 0 {
		where = append(where, "name IN ("+placeholders(len(f.Names))+")")
		for _, n := range f.Names {
			args = append(args, n)
		}
	}
	if f.Target != nil {
		where = append(where, "target = ?")
		args = append(args, *f.Target)
	}
	if f.Resource != "" {
		where = append(where, "resource = ?")
		args = append(args, string(f.Resource))
	}
	if f.Prefix != "" {
		where = append(where, "substr(name, 1, ?) = ?")
		args = append(args, len(f.Prefix), f.Prefix)
	}
	if f.After != nil {
		where = append(where, "(name, target, labels) > (?, ?, ?)")
		args = append(args, f.After.Name, f.After.Target, f.After.Labels)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = maxSeries
	}
	q := `SELECT id, name, target, labels, scope, resource, last FROM monitoring_series`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY name, target, labels LIMIT ?"
	args = append(args, limit)
	rows, err := d.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeriesInfo
	for rows.Next() {
		var s SeriesInfo
		var scope, resource string
		var last int64
		if err := rows.Scan(&s.id, &s.Name, &s.Target, &s.labels, &scope, &resource, &last); err != nil {
			return nil, err
		}
		s.Labels, s.Resource, s.Last = parseLabels(s.labels), store.ID(resource), time.Unix(last, 0).UTC()
		if sc, err := store.ParseScope(scope); err == nil {
			s.Scope = sc
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Names lists the metrics that have series, of names that start with
// prefix, each once and sorted.
func (d *metricsDB) Names(ctx context.Context, prefix string) ([]string, error) {
	rows, err := d.db.Reader().QueryContext(ctx, `SELECT DISTINCT name FROM monitoring_series WHERE substr(name, 1, ?) = ? ORDER BY name`, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// Point is a metric's value over one step of a chart.
type Point struct {
	// T is the step's start, in Unix milliseconds.
	T   int64   `json:"t" doc:"When the step starts, in milliseconds since 1970"`
	Avg float64 `json:"avg" doc:"The average value over the step"`
	Min float64 `json:"min" doc:"The lowest value over the step"`
	Max float64 `json:"max" doc:"The highest value over the step"`
}

// resolutionFor picks the finest resolution that still holds the whole
// range, and the step points are summed up over: about 300 of them.
func resolutionFor(from, to, now time.Time, r retention, step time.Duration) (int64, int64) {
	span := to.Sub(from)
	res := int64(resDay)
	switch {
	case !from.Before(now.Add(-r.Minutes)) && span <= 2*24*time.Hour:
		res = resMinute
	case !from.Before(now.Add(-r.Hours)):
		res = resHour
	}
	s := int64(step / time.Second)
	if s <= 0 {
		s = int64(span/time.Second) / 300
	}
	s = max(s, res)
	s = (s + res - 1) / res * res
	return res, s
}

// Points returns a series' values from from up to to, summed up over
// steps of step seconds at resolution res.
func (d *metricsDB) Points(ctx context.Context, series int64, from, to time.Time, res, step int64) ([]Point, error) {
	var rows *sql.Rows
	var err error
	if res == resMinute {
		// The minute under way is in the range: it is the latest value.
		rows, err = d.db.Reader().QueryContext(ctx, `SELECT (t / ?) * ?, avg(v), min(v), max(v) FROM monitoring_minutes
			WHERE series = ? AND t >= ? AND t <= ? GROUP BY t / ? ORDER BY 1`, step, step, series, from.Unix(), to.Unix(), step)
	} else {
		rows, err = d.db.Reader().QueryContext(ctx, `SELECT (t / ?) * ?, sum(sum) / sum(n), min(min), max(max) FROM monitoring_rollups
			WHERE series = ? AND res = ? AND t >= ? AND t <= ? GROUP BY t / ? ORDER BY 1`, step, step, series, res, from.Unix()/res*res, to.Unix(), step)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Point{}
	for rows.Next() {
		var p Point
		var t int64
		if err := rows.Scan(&t, &p.Avg, &p.Min, &p.Max); err != nil {
			return nil, err
		}
		p.T = t * 1000
		out = append(out, p)
	}
	return out, rows.Err()
}

// Recent returns the per-minute values of a series since a time, oldest
// first, for alerts and warnings.
func (d *metricsDB) Recent(ctx context.Context, key seriesKey, since time.Time) ([]float64, error) {
	rows, err := d.db.Reader().QueryContext(ctx, `SELECT m.v FROM monitoring_minutes m JOIN monitoring_series s ON s.id = m.series
		WHERE s.name = ? AND s.target = ? AND s.labels = ? AND m.t >= ? ORDER BY m.t`, key.Name, key.Target, key.Labels, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []float64
	for rows.Next() {
		var v float64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// TimedValue is a value at a time, for forecasts.
type TimedValue struct {
	T time.Time
	V float64
}

// RecentTimes returns the per-minute values of a series since a time with
// the minute of each, oldest first, for warnings that compare the last
// minutes with those before.
func (d *metricsDB) RecentTimes(ctx context.Context, key seriesKey, since time.Time) ([]TimedValue, error) {
	rows, err := d.db.Reader().QueryContext(ctx, `SELECT m.t, m.v FROM monitoring_minutes m JOIN monitoring_series s ON s.id = m.series
		WHERE s.name = ? AND s.target = ? AND s.labels = ? AND m.t >= ? ORDER BY m.t`, key.Name, key.Target, key.Labels, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TimedValue
	for rows.Next() {
		var t int64
		var v float64
		if err := rows.Scan(&t, &v); err != nil {
			return nil, err
		}
		out = append(out, TimedValue{T: time.Unix(t, 0).UTC(), V: v})
	}
	return out, rows.Err()
}

// History returns a series' hourly averages since a time, oldest first,
// with the minutes of the hour under way, for forecasts.
func (d *metricsDB) History(ctx context.Context, key seriesKey, since time.Time) ([]TimedValue, error) {
	rows, err := d.db.Reader().QueryContext(ctx, `SELECT r.t, r.sum / r.n FROM monitoring_rollups r JOIN monitoring_series s ON s.id = r.series
		WHERE s.name = ? AND s.target = ? AND s.labels = ? AND r.res = ? AND r.t >= ? ORDER BY r.t`, key.Name, key.Target, key.Labels, resHour, since.Unix()/resHour*resHour)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TimedValue
	for rows.Next() {
		var t int64
		var v float64
		if err := rows.Scan(&t, &v); err != nil {
			return nil, err
		}
		out = append(out, TimedValue{T: time.Unix(t, 0).UTC(), V: v})
	}
	return out, rows.Err()
}

// cursor reads where some background work left off.
func (d *metricsDB) cursor(ctx context.Context, name string) (string, bool, error) {
	return readCursor(ctx, d.db, name)
}

func readCursor(ctx context.Context, db *store.DB, name string) (string, bool, error) {
	var v string
	err := db.Reader().QueryRowContext(ctx, `SELECT value FROM monitoring_cursors WHERE name = ?`, name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

func writeCursor(ctx context.Context, tx *sql.Tx, name, value string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO monitoring_cursors (name, value) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, value)
	return err
}
