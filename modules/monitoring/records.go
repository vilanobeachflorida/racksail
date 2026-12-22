package monitoring

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What the module found and keeps in its own tables: early warnings, every
// time an alert fired, the updates waiting and the vulnerabilities known.

// Warning is an early warning.
type Warning struct {
	ID       string      `json:"id" doc:"The warning's ID, the same while it holds"`
	Kind     string      `json:"kind" enum:"disk_full,memory_creep,restart_loop,error_spike,login_attack,mail_volume,kernel_error" doc:"What it warns about"`
	Target   string      `json:"target,omitempty" doc:"What it is about: a mount point, a resource's ID or a unit"`
	Scope    store.Scope `json:"scope" doc:"Who may see it"`
	Resource store.ID    `json:"resource,omitempty" doc:"The resource it is about"`
	// Name is what the warning is about as people know it, for screens
	// that put the warning in their own words.
	Name     string          `json:"name,omitempty" doc:"What it is about, as people know it: a mount point, a site's domain, a service's or a unit's name; left out for the server"`
	Severity events.Severity `json:"severity" enum:"info,notice,warning,error,critical" doc:"How urgent it is"`
	Title    string          `json:"title" doc:"What it warns about, in English"`
	Message  string          `json:"message" doc:"What was found and what to do, in English"`
	// Forecast is a disk's forecast of when it fills up.
	Forecast *Forecast `json:"forecast,omitempty" doc:"For a disk filling up, when it is forecast to be full"`
	// Values are the figures it was raised on, by name.
	Values map[string]float64 `json:"values,omitempty" doc:"The figures it was raised on, by name: a disk's percent in use, and used and capacity in bytes; memory creep's from and to, in bytes; a restart loop's restarts and total; an error spike's errors and usual; a sign-in attack's failures, panel and ssh; sudden mail's messages and usual, in an hour; kernel errors' errors, and of them oopses, lockups and hardware errors, and the hardware errors the hardware corrected"`
	// Sources are where a sign-in attack came from.
	Sources []string `json:"sources,omitempty" doc:"For a sign-in attack, the addresses most failed sign-ins came from"`
	// Kernel is when the kernel reported the errors a warning of kernel
	// errors counts.
	Kernel  *KernelErrors `json:"kernel,omitempty" doc:"For kernel errors, when the first and the latest came and what the kernel said of the latest"`
	Since   time.Time     `json:"since" doc:"When it was first raised"`
	Updated time.Time     `json:"updated" doc:"When it was last found to hold"`
	Cleared *time.Time    `json:"cleared,omitempty" doc:"When it stopped holding"`
	// Dismissed is when someone last dismissed a warning of kernel
	// errors, which counts only the errors that came after.
	Dismissed *time.Time `json:"dismissed,omitempty" doc:"For kernel errors, when someone last dismissed the warning; it counts only the errors that came after"`
}

// KernelErrors are when the kernel reported the errors a warning counts.
type KernelErrors struct {
	First  time.Time `json:"first" doc:"When the kernel reported the first of the errors"`
	Latest time.Time `json:"latest" doc:"When it reported the latest"`
	Line   string    `json:"line" doc:"The first line the kernel logged of the latest, as it logged it"`
}

// Forecast is when a disk is forecast to be full.
type Forecast struct {
	FullAt     time.Time `json:"fullAt" doc:"When it is forecast to be full"`
	Days       float64   `json:"days" doc:"How many days that is from now"`
	PerDay     float64   `json:"perDay" doc:"How many bytes it grows by a day"`
	Confidence float64   `json:"confidence" doc:"How well the trend fits what was measured, from 0 to 1"`
}

// warningData is what a warning row keeps besides its columns.
type warningData struct {
	Name      string             `json:"name,omitempty"`
	Forecast  *Forecast          `json:"forecast,omitempty"`
	Values    map[string]float64 `json:"values,omitempty"`
	Sources   []string           `json:"sources,omitempty"`
	Kernel    *KernelErrors      `json:"kernel,omitempty"`
	Dismissed *time.Time         `json:"dismissed,omitempty"`
}

func scanWarning(rows interface{ Scan(...any) error }) (Warning, error) {
	var w Warning
	var scope, resource, severity, data, since, updated, cleared string
	if err := rows.Scan(&w.ID, &w.Kind, &w.Target, &scope, &resource, &severity, &w.Title, &w.Message, &data, &since, &updated, &cleared); err != nil {
		return w, err
	}
	w.Resource, w.Severity = store.ID(resource), events.Severity(severity)
	if sc, err := store.ParseScope(scope); err == nil {
		w.Scope = sc
	}
	var d warningData
	_ = json.Unmarshal([]byte(data), &d)
	w.Name, w.Forecast, w.Values, w.Sources, w.Kernel, w.Dismissed = d.Name, d.Forecast, d.Values, d.Sources, d.Kernel, d.Dismissed
	w.Since, _ = store.ParseTime(since)
	w.Updated, _ = store.ParseTime(updated)
	if cleared != "" {
		if t, err := store.ParseTime(cleared); err == nil {
			w.Cleared = &t
		}
	}
	return w, nil
}

const warningColumns = `id, kind, target, scope, resource, severity, title, message, data, since, updated, cleared`

// activeWarnings lists the warnings that hold.
func activeWarnings(ctx context.Context, db *store.DB) ([]Warning, error) {
	return queryWarnings(ctx, db, `SELECT `+warningColumns+` FROM monitoring_warnings WHERE cleared = '' ORDER BY since DESC`)
}

// warningOf returns a warning as it was last kept, whether it holds or
// cleared.
func warningOf(ctx context.Context, db *store.DB, id string) (Warning, bool, error) {
	list, err := queryWarnings(ctx, db, `SELECT `+warningColumns+` FROM monitoring_warnings WHERE id = ?`, id)
	if err != nil || len(list) == 0 {
		return Warning{}, false, err
	}
	return list[0], true, nil
}

// recentWarnings lists the warnings that hold and those that cleared since
// a time.
func recentWarnings(ctx context.Context, db *store.DB, since time.Time) ([]Warning, error) {
	return queryWarnings(ctx, db, `SELECT `+warningColumns+` FROM monitoring_warnings WHERE cleared = '' OR cleared >= ? ORDER BY since DESC LIMIT 500`, store.FormatTime(since))
}

func queryWarnings(ctx context.Context, db *store.DB, q string, args ...any) ([]Warning, error) {
	rows, err := db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Warning{}
	for rows.Next() {
		w, err := scanWarning(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// saveWarning keeps a warning that holds, keeping when it was first
// raised.
func saveWarning(ctx context.Context, db *store.DB, w Warning) error {
	data, err := json.Marshal(warningData{Name: w.Name, Forecast: w.Forecast, Values: w.Values, Sources: w.Sources, Kernel: w.Kernel, Dismissed: w.Dismissed})
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `INSERT INTO monitoring_warnings (`+warningColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')
		ON CONFLICT (id) DO UPDATE SET severity = excluded.severity, title = excluded.title, message = excluded.message, data = excluded.data,
			updated = excluded.updated, since = CASE WHEN monitoring_warnings.cleared = '' THEN monitoring_warnings.since ELSE excluded.since END, cleared = ''`,
		w.ID, w.Kind, w.Target, w.Scope.String(), string(w.Resource), string(w.Severity), w.Title, w.Message, string(data),
		store.FormatTime(w.Since), store.FormatTime(w.Updated))
	return err
}

// dismissWarningAt clears a warning someone dismissed, keeping when they
// did.
func dismissWarningAt(ctx context.Context, db *store.DB, w Warning, at time.Time) error {
	w.Dismissed = &at
	data, err := json.Marshal(warningData{Name: w.Name, Forecast: w.Forecast, Values: w.Values, Sources: w.Sources, Kernel: w.Kernel, Dismissed: w.Dismissed})
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `UPDATE monitoring_warnings SET cleared = ?, data = ? WHERE id = ? AND cleared = ''`, store.FormatTime(at), string(data), w.ID)
	return err
}

// clearWarning marks a warning as no longer holding.
func clearWarning(ctx context.Context, db *store.DB, id string, at time.Time) error {
	_, err := db.Exec(ctx, `UPDATE monitoring_warnings SET cleared = ? WHERE id = ? AND cleared = ''`, store.FormatTime(at), id)
	return err
}

// AlertRecord is one time an alert fired.
type AlertRecord struct {
	ID       int64           `json:"id" doc:"The record's number"`
	Rule     store.ID        `json:"rule" doc:"The alert rule"`
	Scope    store.Scope     `json:"scope" doc:"Who the rule belongs to"`
	Severity events.Severity `json:"severity" enum:"info,notice,warning,error,critical" doc:"How urgent it was"`
	Fired    time.Time       `json:"fired" doc:"When it fired"`
	Resolved *time.Time      `json:"resolved,omitempty" doc:"When it resolved; left out while it fires"`
	Value    *float64        `json:"value,omitempty" doc:"The value it fired with"`
	Detail   string          `json:"detail" doc:"What made it fire, in English"`
	Reason   *AlertReason    `json:"reason,omitempty" doc:"What made it fire, for screens to put in their own words"`
}

// recordFiring keeps that an alert fired.
func recordFiring(ctx context.Context, db *store.DB, rule store.ID, scope store.Scope, sev events.Severity, at time.Time, value *float64, detail string, reason AlertReason) error {
	raw, err := json.Marshal(reason)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `INSERT INTO monitoring_alerts (rule, scope, severity, fired, value, detail, reason) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(rule), scope.String(), string(sev), store.FormatTime(at), value, detail, string(raw))
	return err
}

// recordResolved keeps that an alert resolved.
func recordResolved(ctx context.Context, db *store.DB, rule store.ID, at time.Time) error {
	_, err := db.Exec(ctx, `UPDATE monitoring_alerts SET resolved = ? WHERE rule = ? AND resolved = ''`, store.FormatTime(at), string(rule))
	return err
}

// alertHistory lists when alerts fired since a time, newest first, for the
// rules given or every rule.
func alertHistory(ctx context.Context, db *store.DB, since time.Time, limit int) ([]AlertRecord, error) {
	rows, err := db.Reader().QueryContext(ctx, `SELECT id, rule, scope, severity, fired, resolved, value, detail, reason FROM monitoring_alerts
		WHERE fired >= ? OR resolved = '' ORDER BY fired DESC LIMIT ?`, store.FormatTime(since), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AlertRecord{}
	for rows.Next() {
		var r AlertRecord
		var rule, scope, sev, fired, resolved, reason string
		var value sql.NullFloat64
		if err := rows.Scan(&r.ID, &rule, &scope, &sev, &fired, &resolved, &value, &r.Detail, &reason); err != nil {
			return nil, err
		}
		if reason != "" {
			var why AlertReason
			if json.Unmarshal([]byte(reason), &why) == nil && why.Code != "" {
				r.Reason = &why
			}
		}
		r.Rule, r.Severity = store.ID(rule), events.Severity(sev)
		if sc, err := store.ParseScope(scope); err == nil {
			r.Scope = sc
		}
		r.Fired, _ = store.ParseTime(fired)
		if resolved != "" {
			if t, err := store.ParseTime(resolved); err == nil {
				r.Resolved = &t
			}
		}
		if value.Valid {
			v := value.Float64
			r.Value = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// pruneFindings drops warnings and alerts long over, and the history of
// rules that are gone.
func (m *Module) pruneFindings(ctx context.Context, ds *dataStore, now time.Time) error {
	month := store.FormatTime(now.AddDate(0, 0, -30))
	quarter := store.FormatTime(now.AddDate(0, 0, -90))
	return ds.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_warnings WHERE cleared != '' AND cleared < ?`, month); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM monitoring_alerts WHERE resolved != '' AND resolved < ?`, quarter)
		return err
	})
}

// forgetRule drops the history of an alert rule that was deleted.
func forgetRule(ctx context.Context, db *store.DB, rule store.ID) error {
	_, err := db.Exec(ctx, `DELETE FROM monitoring_alerts WHERE rule = ?`, string(rule))
	return err
}

// cursorTime reads a time kept as a cursor.
func cursorTime(ctx context.Context, db *store.DB, name string) (time.Time, bool) {
	v, ok, err := readCursor(ctx, db, name)
	if err != nil || !ok {
		return time.Time{}, false
	}
	t, err := store.ParseTime(v)
	return t, err == nil
}

// setCursor keeps where some work left off.
func setCursor(ctx context.Context, db *store.DB, name, value string) error {
	return db.Write(ctx, func(tx *sql.Tx) error { return writeCursor(ctx, tx, name, value) })
}
