package hosting

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements modules.MigrationProvider: the tables of usage,
// where accounts stand against their limits and the usage reports sent.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Sample is a meter's latest measurement.
type Sample struct {
	Value int64     `json:"value" doc:"The usage, in the meter's unit"`
	At    time.Time `json:"at" doc:"When it was measured"`
}

// DayValue is the highest usage of one day.
type DayValue struct {
	Day   string `json:"day" format:"date" doc:"The day, as YYYY-MM-DD in UTC" example:"2026-10-19"`
	Value int64  `json:"value" doc:"The highest usage measured that day"`
}

// meterState is where an account stands against one of its limits.
type meterState struct {
	Level Level
	Since time.Time
	// Notified is the level the customer was last told about.
	Notified Level
	// Acted is what was done about it, throttle or suspend.
	Acted OverLimitAction
}

// usageStore keeps what accounts used and where they stand against their
// limits. The SQL one keeps them in the panel database; the memory one is
// its twin for tests.
type usageStore interface {
	// Record keeps measurements: each meter's latest value, and the
	// highest of the day.
	Record(ctx context.Context, account store.ID, values map[string]int64, at time.Time) error
	// Latest returns each meter's latest measurement.
	Latest(ctx context.Context, account store.ID) (map[string]Sample, error)
	// History returns the highest value of each day from since on.
	History(ctx context.Context, account store.ID, meter string, since time.Time) ([]DayValue, error)
	// Peaks returns the highest value of each meter in [from, to).
	Peaks(ctx context.Context, account store.ID, from, to time.Time) (map[string]int64, error)
	States(ctx context.Context, account store.ID) (map[string]meterState, error)
	SetState(ctx context.Context, account store.ID, meter string, st meterState) error
	DeleteState(ctx context.Context, account store.ID, meter string) error
	// Reported says whether a period's report went out; MarkReported
	// records that it did.
	Reported(ctx context.Context, account store.ID, period string) (bool, error)
	MarkReported(ctx context.Context, account store.ID, period string, at time.Time) error
	// TrafficMarks returns what the edge last said each owner's routes
	// served; RecordTraffic replaces them with a new reading's and adds
	// what accounts served since to their month's bandwidth, together.
	TrafficMarks(ctx context.Context) (map[store.ID]trafficMark, error)
	RecordTraffic(ctx context.Context, marks map[store.ID]trafficMark, served map[store.ID]int64, month string) error
	// Bandwidth is what an account's sites and apps served in a month.
	Bandwidth(ctx context.Context, account store.ID, month string) (int64, error)
	// Hold keeps a notice a billing connection couldn't be told, to send
	// again from its Next on; one held already keeps when it was first.
	Hold(ctx context.Context, n heldNotice) error
	// Due returns up to limit held notices whose time to be sent again
	// came by now, the longest held first.
	Due(ctx context.Context, now time.Time, limit int) ([]heldNotice, error)
	// Release drops a held notice, once it went out or was given up.
	Release(ctx context.Context, connection store.ID, notice string) error
	// Held counts the notices held for a connection.
	Held(ctx context.Context, connection store.ID) (int, error)
	// Forget drops everything kept of an account.
	Forget(ctx context.Context, account store.ID) error
	// Prune drops the days, months and reports before a time.
	Prune(ctx context.Context, before time.Time) error
}

// trafficMark is what the edge said an owner's routes served, since when
// it counted, and the account the owner belonged to.
type trafficMark struct {
	Since   time.Time
	Bytes   int64
	Account store.ID
}

// heldNotice is a notice a billing connection couldn't be told yet.
type heldNotice struct {
	Connection store.ID
	Account    store.ID
	Notice     hooks.BillingNotice
	// Attempts is how many times it was sent.
	Attempts int
	First    time.Time
	Next     time.Time
	Error    string
}

// monthOf is a time's calendar month in UTC.
func monthOf(t time.Time) string { return t.UTC().Format("2006-01") }

// dayOf is a time's day in UTC.
func dayOf(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// sqlUsage keeps usage in the panel database.
type sqlUsage struct{ db *store.DB }

func newSQLUsage(db *store.DB) *sqlUsage { return &sqlUsage{db: db} }

func (s *sqlUsage) Record(ctx context.Context, account store.ID, values map[string]int64, at time.Time) error {
	day, when := dayOf(at), store.FormatTime(at)
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		for _, meter := range slices.Sorted(maps.Keys(values)) {
			v := values[meter]
			if _, err := tx.ExecContext(ctx, `INSERT INTO hosting_usage (account, meter, day, value, at, latest) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (account, meter, day) DO UPDATE SET value = max(value, excluded.value), at = excluded.at, latest = excluded.latest`,
				string(account), meter, day, v, when, v); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *sqlUsage) Latest(ctx context.Context, account store.ID) (map[string]Sample, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT u.meter, u.latest, u.at FROM hosting_usage u
		WHERE u.account = ? AND u.day = (SELECT max(day) FROM hosting_usage WHERE account = u.account AND meter = u.meter)`, string(account))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Sample{}
	for rows.Next() {
		var meter, at string
		var v int64
		if err := rows.Scan(&meter, &v, &at); err != nil {
			return nil, err
		}
		t, err := store.ParseTime(at)
		if err != nil {
			return nil, err
		}
		out[meter] = Sample{Value: v, At: t}
	}
	return out, rows.Err()
}

func (s *sqlUsage) History(ctx context.Context, account store.ID, meter string, since time.Time) ([]DayValue, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT day, value FROM hosting_usage WHERE account = ? AND meter = ? AND day >= ? ORDER BY day`,
		string(account), meter, dayOf(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DayValue{}
	for rows.Next() {
		var d DayValue
		if err := rows.Scan(&d.Day, &d.Value); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *sqlUsage) Peaks(ctx context.Context, account store.ID, from, to time.Time) (map[string]int64, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT meter, max(value) FROM hosting_usage WHERE account = ? AND day >= ? AND day < ? GROUP BY meter`,
		string(account), dayOf(from), dayOf(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var meter string
		var v int64
		if err := rows.Scan(&meter, &v); err != nil {
			return nil, err
		}
		out[meter] = v
	}
	return out, rows.Err()
}

func (s *sqlUsage) States(ctx context.Context, account store.ID) (map[string]meterState, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT meter, level, since, notified, acted FROM hosting_limits WHERE account = ?`, string(account))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]meterState{}
	for rows.Next() {
		var meter, level, since, notified, acted string
		if err := rows.Scan(&meter, &level, &since, &notified, &acted); err != nil {
			return nil, err
		}
		t, err := store.ParseTime(since)
		if err != nil {
			return nil, err
		}
		out[meter] = meterState{Level: Level(level), Since: t, Notified: Level(notified), Acted: OverLimitAction(acted)}
	}
	return out, rows.Err()
}

func (s *sqlUsage) SetState(ctx context.Context, account store.ID, meter string, st meterState) error {
	_, err := s.db.Exec(ctx, `INSERT INTO hosting_limits (account, meter, level, since, notified, acted) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (account, meter) DO UPDATE SET level = excluded.level, since = excluded.since, notified = excluded.notified, acted = excluded.acted`,
		string(account), meter, string(st.Level), store.FormatTime(st.Since), string(st.Notified), string(st.Acted))
	return err
}

func (s *sqlUsage) DeleteState(ctx context.Context, account store.ID, meter string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM hosting_limits WHERE account = ? AND meter = ?`, string(account), meter)
	return err
}

func (s *sqlUsage) Reported(ctx context.Context, account store.ID, period string) (bool, error) {
	var n int
	err := s.db.Reader().QueryRowContext(ctx, `SELECT count(*) FROM hosting_reports WHERE account = ? AND period = ?`, string(account), period).Scan(&n)
	return n > 0, err
}

func (s *sqlUsage) MarkReported(ctx context.Context, account store.ID, period string, at time.Time) error {
	_, err := s.db.Exec(ctx, `INSERT INTO hosting_reports (account, period, at) VALUES (?, ?, ?) ON CONFLICT (account, period) DO NOTHING`,
		string(account), period, store.FormatTime(at))
	return err
}

func (s *sqlUsage) TrafficMarks(ctx context.Context) (map[store.ID]trafficMark, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT owner, since, bytes, account FROM hosting_traffic`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[store.ID]trafficMark{}
	for rows.Next() {
		var owner, since, acct string
		var bytes int64
		if err := rows.Scan(&owner, &since, &bytes, &acct); err != nil {
			return nil, err
		}
		t, err := store.ParseTime(since)
		if err != nil {
			return nil, err
		}
		out[store.ID(owner)] = trafficMark{Since: t, Bytes: bytes, Account: store.ID(acct)}
	}
	return out, rows.Err()
}

func (s *sqlUsage) RecordTraffic(ctx context.Context, marks map[store.ID]trafficMark, served map[store.ID]int64, month string) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM hosting_traffic`); err != nil {
			return err
		}
		for _, owner := range slices.Sorted(maps.Keys(marks)) {
			mk := marks[owner]
			if _, err := tx.ExecContext(ctx, `INSERT INTO hosting_traffic (owner, since, bytes, account) VALUES (?, ?, ?, ?)`,
				string(owner), store.FormatTime(mk.Since), mk.Bytes, string(mk.Account)); err != nil {
				return err
			}
		}
		for _, acct := range slices.Sorted(maps.Keys(served)) {
			if _, err := tx.ExecContext(ctx, `INSERT INTO hosting_bandwidth (account, month, bytes) VALUES (?, ?, ?)
				ON CONFLICT (account, month) DO UPDATE SET bytes = bytes + excluded.bytes`, string(acct), month, served[acct]); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *sqlUsage) Bandwidth(ctx context.Context, account store.ID, month string) (int64, error) {
	var n int64
	err := s.db.Reader().QueryRowContext(ctx, `SELECT bytes FROM hosting_bandwidth WHERE account = ? AND month = ?`, string(account), month).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

func (s *sqlUsage) Hold(ctx context.Context, n heldNotice) error {
	body, err := json.Marshal(n.Notice)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO hosting_billing_outbox (connection, notice, account, body, attempts, first_at, next_at, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (connection, notice) DO UPDATE SET attempts = excluded.attempts, next_at = excluded.next_at, error = excluded.error`,
		string(n.Connection), n.Notice.ID, string(n.Account), string(body), n.Attempts, store.FormatTime(n.First), store.FormatTime(n.Next), n.Error)
	return err
}

func (s *sqlUsage) Due(ctx context.Context, now time.Time, limit int) ([]heldNotice, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT connection, account, body, attempts, first_at, next_at, error FROM hosting_billing_outbox
		WHERE next_at <= ? ORDER BY first_at, connection, notice LIMIT ?`, store.FormatTime(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []heldNotice
	for rows.Next() {
		var conn, acct, body, first, next, msg string
		var attempts int
		if err := rows.Scan(&conn, &acct, &body, &attempts, &first, &next, &msg); err != nil {
			return nil, err
		}
		n := heldNotice{Connection: store.ID(conn), Account: store.ID(acct), Attempts: attempts, Error: msg}
		if err := json.Unmarshal([]byte(body), &n.Notice); err != nil {
			return nil, err
		}
		if n.First, err = store.ParseTime(first); err != nil {
			return nil, err
		}
		if n.Next, err = store.ParseTime(next); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *sqlUsage) Release(ctx context.Context, connection store.ID, notice string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM hosting_billing_outbox WHERE connection = ? AND notice = ?`, string(connection), notice)
	return err
}

func (s *sqlUsage) Held(ctx context.Context, connection store.ID) (int, error) {
	var n int
	err := s.db.Reader().QueryRowContext(ctx, `SELECT count(*) FROM hosting_billing_outbox WHERE connection = ?`, string(connection)).Scan(&n)
	return n, err
}

func (s *sqlUsage) Forget(ctx context.Context, account store.ID) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"hosting_usage", "hosting_limits", "hosting_reports", "hosting_bandwidth", "hosting_traffic"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE account = ?`, string(account)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *sqlUsage) Prune(ctx context.Context, before time.Time) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM hosting_usage WHERE day < ?`, dayOf(before)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM hosting_bandwidth WHERE month < ?`, monthOf(before)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM hosting_reports WHERE at < ?`, store.FormatTime(before))
		return err
	})
}

// memoryUsage is the twin of sqlUsage kept in memory.
type memoryUsage struct {
	mu        sync.Mutex
	days      map[store.ID]map[string]map[string]memDay
	states    map[store.ID]map[string]meterState
	reports   map[store.ID]map[string]time.Time
	marks     map[store.ID]trafficMark
	bandwidth map[store.ID]map[string]int64
	held      map[heldKey]heldNotice
}

type heldKey struct {
	connection store.ID
	notice     string
}

type memDay struct {
	value, latest int64
	at            time.Time
}

func newMemoryUsage() *memoryUsage {
	return &memoryUsage{
		days: map[store.ID]map[string]map[string]memDay{}, states: map[store.ID]map[string]meterState{},
		reports: map[store.ID]map[string]time.Time{}, marks: map[store.ID]trafficMark{}, bandwidth: map[store.ID]map[string]int64{},
		held: map[heldKey]heldNotice{},
	}
}

func (s *memoryUsage) Record(ctx context.Context, account store.ID, values map[string]int64, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	meters := s.days[account]
	if meters == nil {
		meters = map[string]map[string]memDay{}
		s.days[account] = meters
	}
	day := dayOf(at)
	for meter, v := range values {
		days := meters[meter]
		if days == nil {
			days = map[string]memDay{}
			meters[meter] = days
		}
		d := days[day]
		d.value, d.latest, d.at = max(d.value, v), v, at.UTC()
		if _, ok := days[day]; !ok {
			d.value = v
		}
		days[day] = d
	}
	return nil
}

func (s *memoryUsage) Latest(ctx context.Context, account store.ID) (map[string]Sample, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]Sample{}
	for meter, days := range s.days[account] {
		last := ""
		for day := range days {
			if day > last {
				last = day
			}
		}
		if last != "" {
			out[meter] = Sample{Value: days[last].latest, At: days[last].at}
		}
	}
	return out, nil
}

func (s *memoryUsage) History(ctx context.Context, account store.ID, meter string, since time.Time) ([]DayValue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []DayValue{}
	from := dayOf(since)
	for day, d := range s.days[account][meter] {
		if day >= from {
			out = append(out, DayValue{Day: day, Value: d.value})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out, nil
}

func (s *memoryUsage) Peaks(ctx context.Context, account store.ID, from, to time.Time) (map[string]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int64{}
	lo, hi := dayOf(from), dayOf(to)
	for meter, days := range s.days[account] {
		for day, d := range days {
			if day >= lo && day < hi {
				if v, ok := out[meter]; !ok || d.value > v {
					out[meter] = d.value
				}
			}
		}
	}
	return out, nil
}

func (s *memoryUsage) States(ctx context.Context, account store.ID) (map[string]meterState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.states[account]), nil
}

func (s *memoryUsage) SetState(ctx context.Context, account store.ID, meter string, st meterState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.states[account] == nil {
		s.states[account] = map[string]meterState{}
	}
	st.Since = st.Since.UTC()
	s.states[account][meter] = st
	return nil
}

func (s *memoryUsage) DeleteState(ctx context.Context, account store.ID, meter string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.states[account], meter)
	return nil
}

func (s *memoryUsage) Reported(ctx context.Context, account store.ID, period string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.reports[account][period]
	return ok, nil
}

func (s *memoryUsage) MarkReported(ctx context.Context, account store.ID, period string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reports[account] == nil {
		s.reports[account] = map[string]time.Time{}
	}
	if _, ok := s.reports[account][period]; !ok {
		s.reports[account][period] = at
	}
	return nil
}

func (s *memoryUsage) TrafficMarks(ctx context.Context) (map[store.ID]trafficMark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := maps.Clone(s.marks)
	for owner, mk := range out {
		mk.Since = mk.Since.UTC()
		out[owner] = mk
	}
	return out, nil
}

func (s *memoryUsage) RecordTraffic(ctx context.Context, marks map[store.ID]trafficMark, served map[store.ID]int64, month string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marks = maps.Clone(marks)
	if s.marks == nil {
		s.marks = map[store.ID]trafficMark{}
	}
	for acct, n := range served {
		if s.bandwidth[acct] == nil {
			s.bandwidth[acct] = map[string]int64{}
		}
		s.bandwidth[acct][month] += n
	}
	return nil
}

func (s *memoryUsage) Bandwidth(ctx context.Context, account store.ID, month string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bandwidth[account][month], nil
}

func (s *memoryUsage) Hold(ctx context.Context, n heldNotice) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := heldKey{n.Connection, n.Notice.ID}
	if was, ok := s.held[key]; ok {
		n.First, n.Notice, n.Account = was.First, was.Notice, was.Account
	}
	n.First, n.Next = n.First.UTC(), n.Next.UTC()
	s.held[key] = n
	return nil
}

func (s *memoryUsage) Due(ctx context.Context, now time.Time, limit int) ([]heldNotice, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []heldNotice
	for _, n := range s.held {
		if !n.Next.After(now) {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.First.Equal(b.First) {
			return a.First.Before(b.First)
		}
		if a.Connection != b.Connection {
			return a.Connection < b.Connection
		}
		return a.Notice.ID < b.Notice.ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *memoryUsage) Release(ctx context.Context, connection store.ID, notice string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.held, heldKey{connection, notice})
	return nil
}

func (s *memoryUsage) Held(ctx context.Context, connection store.ID) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for key := range s.held {
		if key.connection == connection {
			n++
		}
	}
	return n, nil
}

func (s *memoryUsage) Forget(ctx context.Context, account store.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.days, account)
	delete(s.states, account)
	delete(s.reports, account)
	delete(s.bandwidth, account)
	for owner, mk := range s.marks {
		if mk.Account == account {
			delete(s.marks, owner)
		}
	}
	return nil
}

func (s *memoryUsage) Prune(ctx context.Context, before time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := dayOf(before)
	for _, meters := range s.days {
		for _, days := range meters {
			for day := range days {
				if strings.Compare(day, cut) < 0 {
					delete(days, day)
				}
			}
		}
	}
	for _, periods := range s.reports {
		for p, at := range periods {
			if at.Before(before) {
				delete(periods, p)
			}
		}
	}
	month := monthOf(before)
	for _, months := range s.bandwidth {
		for m := range months {
			if m < month {
				delete(months, m)
			}
		}
	}
	return nil
}
