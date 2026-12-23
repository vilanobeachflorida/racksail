package backups

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements modules.MigrationProvider: the tables of backups
// that ran, restore points, restore tests, what jobs found about
// resources, and archive imports with the jobs that unpack them.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Run outcomes.
const (
	OutcomeRunning   = "running"
	OutcomeSucceeded = "succeeded"
	OutcomePartial   = "partial"
	OutcomeFailed    = "failed"
)

// RunRecord is one backup a policy ran.
type RunRecord struct {
	ID        store.ID  `json:"id" doc:"The backup's ID"`
	Policy    store.ID  `json:"policy" doc:"The policy it ran for"`
	Frequency string    `json:"frequency" enum:"hourly,daily,weekly" doc:"Which of the policy's frequencies it ran at"`
	Manual    bool      `json:"manual,omitempty" doc:"Whether someone started it, rather than its schedule"`
	Job       store.ID  `json:"job,omitempty" doc:"The job that ran it"`
	Started   time.Time `json:"started" doc:"When it started"`
	Finished  time.Time `json:"finished,omitzero" doc:"When it ended"`
	Outcome   string    `json:"outcome" enum:"running,succeeded,partial,failed,held" doc:"How it went: running, succeeded, partial, failed, or held back by a hook"`
	Added     int64     `json:"addedBytes,omitempty" doc:"What it added at its destinations, in bytes"`
	Processed int64     `json:"processedBytes,omitempty" doc:"What it read, in bytes"`
	Message   string    `json:"message,omitempty" doc:"What went wrong"`
	// Destinations say how it went at each destination.
	Destinations []DestinationRun `json:"destinations,omitempty" doc:"How it went at each destination"`
	// Scopes are what it backed up: the server, and accounts.
	Scopes []store.Scope `json:"scopes,omitempty" doc:"What it backed up: the server and the accounts"`
}

// DestinationRun is how a backup went at one destination.
type DestinationRun struct {
	Destination store.ID `json:"destination" doc:"The destination"`
	Name        string   `json:"name" doc:"Its name"`
	Outcome     string   `json:"outcome" enum:"running,succeeded,partial,failed" doc:"How it went there"`
	Snapshots   int      `json:"snapshots,omitempty" doc:"How many backups it made there: one for each account and one for the server, on each server of the cluster their data is on"`
	Added       int64    `json:"addedBytes,omitempty" doc:"What it added there, in bytes"`
	Processed   int64    `json:"processedBytes,omitempty" doc:"What it read, in bytes"`
	Files       int64    `json:"files,omitempty" doc:"How many files it read"`
	Message     string   `json:"message,omitempty" doc:"What went wrong there"`
	// Problems are what some backups couldn't take, such as files that
	// couldn't be read.
	Problems []string `json:"problems,omitempty" doc:"What it couldn't take, such as files that couldn't be read"`
}

// Point is a restore point: a backup at a destination, a scheduled
// snapshot, a snapshot taken on request, or one taken before a change.
type Point struct {
	ID     string      `json:"id" doc:"The restore point, as restores name it" example:"snapshot:bksched_01jaz3k4m5n6p7q8r9s0t1u2v3_202610260200"`
	Source string      `json:"source" enum:"backup,snapshot,request,change" doc:"What it is: a backup at a destination, a scheduled snapshot, a snapshot taken before something risky, or one taken before a change was applied"`
	Time   time.Time   `json:"time" doc:"When it was taken"`
	Scope  store.Scope `json:"scope" doc:"Whose data it holds: an account's, or the server's"`
	// Origin is the policy, schedule, resource or change set it was taken
	// for.
	Origin      store.ID  `json:"origin,omitempty" doc:"The policy, schedule, resource or change it was taken for"`
	Destination store.ID  `json:"destination,omitempty" doc:"The destination a backup is at"`
	Run         store.ID  `json:"run,omitempty" doc:"The backup run that made it"`
	Snapshot    string    `json:"snapshot,omitempty" doc:"The backup's ID in its repository, or the snapshots' label"`
	SizeBytes   int64     `json:"sizeBytes,omitempty" doc:"What it added when it was taken, in bytes"`
	Expires     time.Time `json:"expires,omitzero" doc:"When it is deleted; kept as its retention says when left out"`
	Reason      string    `json:"reason,omitempty" doc:"Why it was taken" example:"Before updating to 1.2.3"`
	// Resources are the resources whose data it holds.
	Resources []PointResource `json:"resources,omitempty" doc:"The resources whose data it holds"`
	// Paths are further paths it holds, beside its resources'.
	Paths []string `json:"paths,omitempty" doc:"Further directories it holds"`
	// Mounts are where a snapshot's subvolumes are on the server.
	Mounts []agent.Snapshot `json:"mounts,omitempty" doc:"Where the snapshots of each subvolume are"`
	// Unprotected are what was at or below its paths that no snapshot
	// covers, such as another disk.
	Unprotected []string `json:"unprotected,omitempty" doc:"What was at or below its paths that no snapshot covers, such as another disk"`
	// Manifest says it holds the settings of its account's resources.
	Manifest bool `json:"manifest,omitempty" doc:"Whether it holds the settings of the account's resources, so deleted ones can be made again"`
	// Panel says it holds the panel's own state, for restoring the server.
	Panel bool `json:"panel,omitempty" doc:"Whether it holds the panel's settings and secrets, for restoring the whole server"`
	// Lacks are what a backup goes without, since it couldn't be read.
	Lacks []Lack `json:"lacks,omitempty" doc:"What it should hold but doesn't, since it couldn't be read when the backup was made"`
	// Server is the other server of a cluster it was taken on.
	Server store.ID `json:"server,omitempty" doc:"The other server of the cluster its data was taken on; empty for the panel's own"`
}

// PointResource is a resource whose data a restore point holds.
type PointResource struct {
	ID    store.ID `json:"id" doc:"The resource"`
	Kind  string   `json:"kind" doc:"Its kind"`
	Title string   `json:"title,omitempty" doc:"What it was called"`
	// Paths are the directories and files that held its data.
	Paths []string `json:"paths,omitempty" doc:"The directories and files that held its data"`
	// Dumps is the directory its dumps were written to, for data that
	// isn't files, such as a database's.
	Dumps string `json:"dumps,omitempty" doc:"Where its dumps were, for data that isn't files, such as a database's"`
}

// Lack is something a backup should hold but doesn't, since it couldn't be
// read when the backup was made.
type Lack struct {
	Resource store.ID `json:"resource,omitempty" doc:"The resource whose data is missing, or only its dump, if it is one's"`
	Path     string   `json:"path,omitempty" doc:"The directory that is missing, if it is one"`
	What     string   `json:"what,omitempty" doc:"What is missing, as people read it" example:"Database blog"`
}

// Holds reports whether the point holds a resource's data.
func (p Point) Holds(id store.ID) (PointResource, bool) {
	i := slices.IndexFunc(p.Resources, func(r PointResource) bool { return r.ID == id })
	if i < 0 {
		return PointResource{}, false
	}
	return p.Resources[i], true
}

// AllPaths are every path the point holds.
func (p Point) AllPaths() []string {
	out := slices.Clone(p.Paths)
	for _, r := range p.Resources {
		out = append(out, r.Paths...)
		if r.Dumps != "" {
			out = append(out, r.Dumps)
		}
	}
	return out
}

// Test kinds.
const (
	TestCheck   = "check"
	TestRestore = "restore"
)

// TestRecord is an integrity check or a restore test of a destination.
type TestRecord struct {
	ID          store.ID  `json:"id" doc:"The test's ID"`
	Destination store.ID  `json:"destination" doc:"The destination tested"`
	Kind        string    `json:"kind" enum:"check,restore" doc:"An integrity check of the repository, or a restore test"`
	Started     time.Time `json:"started" doc:"When it started"`
	Finished    time.Time `json:"finished,omitzero" doc:"When it ended"`
	Passed      bool      `json:"passed" doc:"Whether everything was as it should be"`
	Point       string    `json:"point,omitempty" doc:"The restore point a restore test restored"`
	Files       int64     `json:"files,omitempty" doc:"How many files it restored and compared"`
	Bytes       int64     `json:"bytes,omitempty" doc:"How much it read or restored, in bytes"`
	Message     string    `json:"message,omitempty" doc:"What it found wrong"`
	Problems    []string  `json:"problems,omitempty" doc:"Each thing it found wrong"`
	Job         store.ID  `json:"job,omitempty" doc:"The job that ran it"`
	Manual      bool      `json:"manual,omitempty" doc:"Whether someone started it, rather than the monthly schedule"`
}

// PointFilter selects restore points.
type PointFilter struct {
	// Scopes keeps the points of these accounts and the server; every
	// point when nil.
	Scopes      []store.Scope
	Source      string
	Destination store.ID
	Origin      store.ID
	Run         store.ID
	// Snapshot keeps the points of one snapshot, by its label or its ID.
	Snapshot string
	// Resource keeps points that hold a resource's data.
	Resource store.ID
	Before   time.Time
	Limit    int
	// Cursor continues an earlier list.
	Cursor string
}

// records keeps the module's own tables: in the panel database, or in
// memory for tests.
type records interface {
	PutRun(ctx context.Context, r RunRecord) error
	Run(ctx context.Context, id store.ID) (RunRecord, error)
	Runs(ctx context.Context, policy store.ID, limit int, cursor string) ([]RunRecord, string, error)
	PutPoints(ctx context.Context, points []Point) error
	DeletePoints(ctx context.Context, ids []string) error
	Point(ctx context.Context, id string) (Point, error)
	Points(ctx context.Context, f PointFilter) ([]Point, string, error)
	// Expired lists the points whose time to be deleted came.
	Expired(ctx context.Context, now time.Time) ([]Point, error)
	PutTest(ctx context.Context, t TestRecord) error
	Tests(ctx context.Context, destination store.ID, limit int, cursor string) ([]TestRecord, string, error)
	// Prune drops runs and tests that ended before a time.
	Prune(ctx context.Context, before time.Time) error
	// Facts are what the module's jobs found about a resource, as JSON;
	// empty when none did yet. UpdateFacts changes them in one write, so
	// two jobs never take back each other's.
	Facts(ctx context.Context, id store.ID) (json.RawMessage, error)
	UpdateFacts(ctx context.Context, id store.ID, fn func(json.RawMessage) (json.RawMessage, error)) error
	DeleteFacts(ctx context.Context, id store.ID) error
	// PutImport keeps an archive's import.
	PutImport(ctx context.Context, imp importRecord) error
	// UpdateImport changes a kept import with fn in one write, which the
	// writes fn makes with the context it is given join, such as the job
	// it queues, so the import's job is queued once.
	UpdateImport(ctx context.Context, id store.ID, fn func(ctx context.Context, imp *importRecord) error) (importRecord, error)
	// Imports lists the imports kept, newest first.
	Imports(ctx context.Context) ([]importRecord, error)
	DropImport(ctx context.Context, id store.ID) error
	// PruneImports forgets the imports asked for before a time.
	PruneImports(ctx context.Context, before time.Time) error
}

// How long runs and tests are kept.
const recordsKept = 400 * 24 * time.Hour

const defaultPage, maxPage = 50, 500

func pageSize(limit int) int {
	if limit <= 0 {
		return defaultPage
	}
	return min(limit, maxPage)
}

// cursorOf continues a list after an item of a time and an ID.
func cursorOf(t time.Time, id string) string { return store.FormatTime(t) + "|" + id }

func parseCursor(c string) (string, string, bool) {
	t, id, ok := strings.Cut(c, "|")
	return t, id, ok && t != "" && id != ""
}

// sqlRecords keeps the records in the panel database.
type sqlRecords struct{ db *store.DB }

func newSQLRecords(db *store.DB) *sqlRecords { return &sqlRecords{db: db} }

func timeOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return store.FormatTime(t)
}

func parseTimeOrZero(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return store.ParseTime(s)
}

func (s *sqlRecords) PutRun(ctx context.Context, r RunRecord) error {
	detail, err := json.Marshal(struct {
		Destinations []DestinationRun `json:"destinations,omitempty"`
		Scopes       []store.Scope    `json:"scopes,omitempty"`
	}{r.Destinations, r.Scopes})
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO backups_runs (id, policy, frequency, manual, job, started, finished, outcome, added, processed, message, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET job = excluded.job, finished = excluded.finished, outcome = excluded.outcome, added = excluded.added,
			processed = excluded.processed, message = excluded.message, detail = excluded.detail`,
		string(r.ID), string(r.Policy), r.Frequency, boolInt(r.Manual), string(r.Job), store.FormatTime(r.Started), timeOrEmpty(r.Finished),
		r.Outcome, r.Added, r.Processed, r.Message, string(detail))
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const runColumns = `id, policy, frequency, manual, job, started, finished, outcome, added, processed, message, detail`

func scanRun(sc interface{ Scan(...any) error }) (RunRecord, error) {
	var r RunRecord
	var id, policy, job, started, finished, detail string
	var manual int
	if err := sc.Scan(&id, &policy, &r.Frequency, &manual, &job, &started, &finished, &r.Outcome, &r.Added, &r.Processed, &r.Message, &detail); err != nil {
		return r, err
	}
	r.ID, r.Policy, r.Job, r.Manual = store.ID(id), store.ID(policy), store.ID(job), manual == 1
	var err error
	if r.Started, err = store.ParseTime(started); err != nil {
		return r, err
	}
	if r.Finished, err = parseTimeOrZero(finished); err != nil {
		return r, err
	}
	var d struct {
		Destinations []DestinationRun `json:"destinations"`
		Scopes       []store.Scope    `json:"scopes"`
	}
	if err := json.Unmarshal([]byte(detail), &d); err != nil {
		return r, err
	}
	r.Destinations, r.Scopes = d.Destinations, d.Scopes
	return r, nil
}

func (s *sqlRecords) Run(ctx context.Context, id store.ID) (RunRecord, error) {
	r, err := scanRun(s.db.Reader().QueryRowContext(ctx, `SELECT `+runColumns+` FROM backups_runs WHERE id = ?`, string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return r, store.ErrNotFound.New("what", string(id))
	}
	return r, err
}

func (s *sqlRecords) Runs(ctx context.Context, policy store.ID, limit int, cursor string) ([]RunRecord, string, error) {
	q := `SELECT ` + runColumns + ` FROM backups_runs WHERE 1 = 1`
	var args []any
	if policy != "" {
		q += ` AND policy = ?`
		args = append(args, string(policy))
	}
	if t, id, ok := parseCursor(cursor); ok {
		q += ` AND (started < ? OR (started = ? AND id < ?))`
		args = append(args, t, t, id)
	}
	n := pageSize(limit)
	q += ` ORDER BY started DESC, id DESC LIMIT ?`
	args = append(args, n+1)
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var out []RunRecord
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	return pageOf(out, n, func(r RunRecord) string { return cursorOf(r.Started, string(r.ID)) })
}

// pageOf cuts a list read one past the page into the page and the cursor
// of the next.
func pageOf[T any](items []T, n int, cursor func(T) string) ([]T, string, error) {
	if len(items) <= n {
		return items, "", nil
	}
	items = items[:n]
	return items, cursor(items[n-1]), nil
}

func (s *sqlRecords) PutPoints(ctx context.Context, points []Point) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		for _, p := range points {
			detail, err := pointDetail(p)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO backups_points (id, source, time, scope_level, scope_id, origin, destination, run, snapshot, size, expires, reason, detail)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (id) DO UPDATE SET size = excluded.size, expires = excluded.expires, reason = excluded.reason, detail = excluded.detail`,
				p.ID, p.Source, store.FormatTime(p.Time), string(p.Scope.Level), string(p.Scope.ID), string(p.Origin), string(p.Destination),
				string(p.Run), p.Snapshot, p.SizeBytes, timeOrEmpty(p.Expires), p.Reason, detail); err != nil {
				return err
			}
		}
		return nil
	})
}

// pointDetail is what a point holds, as the table keeps it.
type pointDetailJSON struct {
	Resources   []PointResource  `json:"resources,omitempty"`
	Paths       []string         `json:"paths,omitempty"`
	Mounts      []agent.Snapshot `json:"mounts,omitempty"`
	Unprotected []string         `json:"unprotected,omitempty"`
	Manifest    bool             `json:"manifest,omitempty"`
	Panel       bool             `json:"panel,omitempty"`
	Lacks       []Lack           `json:"lacks,omitempty"`
	Server      store.ID         `json:"server,omitempty"`
}

func pointDetail(p Point) (string, error) {
	raw, err := json.Marshal(pointDetailJSON{Resources: p.Resources, Paths: p.Paths, Mounts: p.Mounts, Unprotected: p.Unprotected,
		Manifest: p.Manifest, Panel: p.Panel, Lacks: p.Lacks, Server: p.Server})
	return string(raw), err
}

func (s *sqlRecords) DeletePoints(ctx context.Context, ids []string) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM backups_points WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

const pointColumns = `id, source, time, scope_level, scope_id, origin, destination, run, snapshot, size, expires, reason, detail`

func scanPoint(sc interface{ Scan(...any) error }) (Point, error) {
	var p Point
	var at, level, scope, origin, dest, run, expires, detail string
	if err := sc.Scan(&p.ID, &p.Source, &at, &level, &scope, &origin, &dest, &run, &p.Snapshot, &p.SizeBytes, &expires, &p.Reason, &detail); err != nil {
		return p, err
	}
	var err error
	if p.Time, err = store.ParseTime(at); err != nil {
		return p, err
	}
	if p.Expires, err = parseTimeOrZero(expires); err != nil {
		return p, err
	}
	p.Scope = store.Scope{Level: store.ScopeLevel(level), ID: store.ID(scope)}
	p.Origin, p.Destination, p.Run = store.ID(origin), store.ID(dest), store.ID(run)
	var d pointDetailJSON
	if err := json.Unmarshal([]byte(detail), &d); err != nil {
		return p, err
	}
	p.Resources, p.Paths, p.Mounts, p.Unprotected, p.Manifest, p.Panel, p.Lacks, p.Server = d.Resources, d.Paths, d.Mounts, d.Unprotected, d.Manifest, d.Panel, d.Lacks, d.Server
	return p, nil
}

func (s *sqlRecords) Point(ctx context.Context, id string) (Point, error) {
	p, err := scanPoint(s.db.Reader().QueryRowContext(ctx, `SELECT `+pointColumns+` FROM backups_points WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNoPoint.New("point", id)
	}
	return p, err
}

func (s *sqlRecords) Points(ctx context.Context, f PointFilter) ([]Point, string, error) {
	q := `SELECT ` + pointColumns + ` FROM backups_points WHERE 1 = 1`
	var args []any
	if f.Scopes != nil {
		if len(f.Scopes) == 0 {
			return nil, "", nil
		}
		clause, of := store.InScopes("scope_level", "scope_id", f.Scopes...)
		q += ` AND ` + clause
		args = append(args, of...)
	}
	for col, v := range map[string]string{"source": f.Source, "destination": string(f.Destination), "origin": string(f.Origin), "run": string(f.Run), "snapshot": f.Snapshot} {
		if v != "" {
			q += ` AND ` + col + ` = ?`
			args = append(args, v)
		}
	}
	if !f.Before.IsZero() {
		q += ` AND time <= ?`
		args = append(args, store.FormatTime(f.Before))
	}
	if t, id, ok := parseCursor(f.Cursor); ok {
		q += ` AND (time < ? OR (time = ? AND id < ?))`
		args = append(args, t, t, id)
	}
	if f.Resource != "" {
		q += ` AND detail LIKE ?`
		args = append(args, `%"`+string(f.Resource)+`"%`)
	}
	n := pageSize(f.Limit)
	q += ` ORDER BY time DESC, id DESC LIMIT ?`
	args = append(args, n+1)
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var out []Point
	for rows.Next() {
		p, err := scanPoint(rows)
		if err != nil {
			return nil, "", err
		}
		if f.Resource != "" {
			if _, ok := p.Holds(f.Resource); !ok {
				continue
			}
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	return pageOf(out, n, func(p Point) string { return cursorOf(p.Time, p.ID) })
}

func (s *sqlRecords) Expired(ctx context.Context, now time.Time) ([]Point, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT `+pointColumns+` FROM backups_points WHERE expires != '' AND expires <= ? ORDER BY expires LIMIT 500`, store.FormatTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Point
	for rows.Next() {
		p, err := scanPoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *sqlRecords) PutTest(ctx context.Context, t TestRecord) error {
	detail, err := json.Marshal(struct {
		Problems []string `json:"problems,omitempty"`
	}{t.Problems})
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO backups_tests (id, destination, kind, started, finished, passed, point, files, bytes, message, job, manual, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET finished = excluded.finished, passed = excluded.passed, point = excluded.point, files = excluded.files,
			bytes = excluded.bytes, message = excluded.message, detail = excluded.detail`,
		string(t.ID), string(t.Destination), t.Kind, store.FormatTime(t.Started), timeOrEmpty(t.Finished), boolInt(t.Passed), t.Point,
		t.Files, t.Bytes, t.Message, string(t.Job), boolInt(t.Manual), string(detail))
	return err
}

func (s *sqlRecords) Tests(ctx context.Context, destination store.ID, limit int, cursor string) ([]TestRecord, string, error) {
	q := `SELECT id, destination, kind, started, finished, passed, point, files, bytes, message, job, manual, detail FROM backups_tests WHERE 1 = 1`
	var args []any
	if destination != "" {
		q += ` AND destination = ?`
		args = append(args, string(destination))
	}
	if t, id, ok := parseCursor(cursor); ok {
		q += ` AND (started < ? OR (started = ? AND id < ?))`
		args = append(args, t, t, id)
	}
	n := pageSize(limit)
	q += ` ORDER BY started DESC, id DESC LIMIT ?`
	args = append(args, n+1)
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var out []TestRecord
	for rows.Next() {
		var t TestRecord
		var id, dest, started, finished, job, detail string
		var passed, manual int
		if err := rows.Scan(&id, &dest, &t.Kind, &started, &finished, &passed, &t.Point, &t.Files, &t.Bytes, &t.Message, &job, &manual, &detail); err != nil {
			return nil, "", err
		}
		t.ID, t.Destination, t.Job, t.Passed, t.Manual = store.ID(id), store.ID(dest), store.ID(job), passed == 1, manual == 1
		if t.Started, err = store.ParseTime(started); err != nil {
			return nil, "", err
		}
		if t.Finished, err = parseTimeOrZero(finished); err != nil {
			return nil, "", err
		}
		var d struct {
			Problems []string `json:"problems"`
		}
		if err := json.Unmarshal([]byte(detail), &d); err != nil {
			return nil, "", err
		}
		t.Problems = d.Problems
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	return pageOf(out, n, func(t TestRecord) string { return cursorOf(t.Started, string(t.ID)) })
}

func (s *sqlRecords) Prune(ctx context.Context, before time.Time) error {
	cut := store.FormatTime(before)
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM backups_runs WHERE finished != '' AND finished < ?`, cut); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM backups_tests WHERE finished != '' AND finished < ?`, cut)
		return err
	})
}

func (s *sqlRecords) Facts(ctx context.Context, id store.ID) (json.RawMessage, error) {
	var raw string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT facts FROM backups_facts WHERE resource = ?`, string(id)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return json.RawMessage(raw), err
}

func (s *sqlRecords) UpdateFacts(ctx context.Context, id store.ID, fn func(json.RawMessage) (json.RawMessage, error)) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRowContext(ctx, `SELECT facts FROM backups_facts WHERE resource = ?`, string(id)).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		next, err := fn(json.RawMessage(raw))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO backups_facts (resource, facts, updated) VALUES (?, ?, ?)
			ON CONFLICT (resource) DO UPDATE SET facts = excluded.facts, updated = excluded.updated`,
			string(id), string(next), store.FormatTime(time.Now()))
		return err
	})
}

func (s *sqlRecords) DeleteFacts(ctx context.Context, id store.ID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM backups_facts WHERE resource = ?`, string(id))
	return err
}

const importColumns = `id, change_set, job, created, detail`

func scanImport(sc interface{ Scan(...any) error }) (importRecord, error) {
	var imp importRecord
	var id, cs, job, created, detail string
	if err := sc.Scan(&id, &cs, &job, &created, &detail); err != nil {
		return imp, err
	}
	imp.ID, imp.ChangeSet, imp.Job = store.ID(id), store.ID(cs), store.ID(job)
	var err error
	if imp.Created, err = store.ParseTime(created); err != nil {
		return imp, err
	}
	return imp, json.Unmarshal([]byte(detail), &imp.importDetail)
}

func (s *sqlRecords) PutImport(ctx context.Context, imp importRecord) error {
	detail, err := json.Marshal(imp.importDetail)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO backups_imports (`+importColumns+`) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET change_set = excluded.change_set, job = excluded.job, detail = excluded.detail`,
		string(imp.ID), string(imp.ChangeSet), string(imp.Job), store.FormatTime(imp.Created), string(detail))
	return err
}

// UpdateImport reads and writes the import in one transaction, which the
// job queue joins when fn queues the import's job with its context, so
// the job and the import that names it are written together or not at
// all.
func (s *sqlRecords) UpdateImport(ctx context.Context, id store.ID, fn func(context.Context, *importRecord) error) (importRecord, error) {
	var imp importRecord
	err := s.db.Atomic(ctx, func(ctx context.Context) error {
		return s.db.Write(ctx, func(tx *sql.Tx) error {
			var err error
			imp, err = scanImport(tx.QueryRowContext(ctx, `SELECT `+importColumns+` FROM backups_imports WHERE id = ?`, string(id)))
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound.New("what", string(id))
			}
			if err != nil {
				return err
			}
			if err := fn(ctx, &imp); err != nil {
				return err
			}
			detail, err := json.Marshal(imp.importDetail)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE backups_imports SET change_set = ?, job = ?, detail = ? WHERE id = ?`,
				string(imp.ChangeSet), string(imp.Job), string(detail), string(id))
			return err
		})
	})
	return imp, err
}

func (s *sqlRecords) Imports(ctx context.Context) ([]importRecord, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT `+importColumns+` FROM backups_imports ORDER BY created DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []importRecord
	for rows.Next() {
		imp, err := scanImport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, imp)
	}
	return out, rows.Err()
}

func (s *sqlRecords) DropImport(ctx context.Context, id store.ID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM backups_imports WHERE id = ?`, string(id))
	return err
}

func (s *sqlRecords) PruneImports(ctx context.Context, before time.Time) error {
	_, err := s.db.Exec(ctx, `DELETE FROM backups_imports WHERE created < ?`, store.FormatTime(before))
	return err
}

// memoryRecords is sqlRecords' twin in memory, for tests.
type memoryRecords struct {
	mu      sync.Mutex
	runs    map[store.ID]RunRecord
	points  map[string]Point
	tests   map[store.ID]TestRecord
	facts   map[store.ID]json.RawMessage
	imports map[store.ID]importRecord
}

func newMemoryRecords() *memoryRecords {
	return &memoryRecords{
		runs: map[store.ID]RunRecord{}, points: map[string]Point{}, tests: map[store.ID]TestRecord{}, facts: map[store.ID]json.RawMessage{},
		imports: map[store.ID]importRecord{},
	}
}

// copyImport is a copy of an import that shares nothing with it, as one
// read back from the panel database would be.
func copyImport(imp importRecord) (importRecord, error) {
	raw, err := json.Marshal(imp.importDetail)
	if err != nil {
		return imp, err
	}
	out := imp
	out.importDetail = importDetail{}
	return out, json.Unmarshal(raw, &out.importDetail)
}

func (m *memoryRecords) PutImport(_ context.Context, imp importRecord) error {
	kept, err := copyImport(imp)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if was, ok := m.imports[imp.ID]; ok {
		kept.Created = was.Created
	}
	m.imports[imp.ID] = kept
	return nil
}

func (m *memoryRecords) UpdateImport(ctx context.Context, id store.ID, fn func(context.Context, *importRecord) error) (importRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	was, ok := m.imports[id]
	if !ok {
		return importRecord{}, store.ErrNotFound.New("what", string(id))
	}
	imp, err := copyImport(was)
	if err != nil {
		return imp, err
	}
	if err := fn(ctx, &imp); err != nil {
		return was, err
	}
	kept, err := copyImport(imp)
	if err != nil {
		return was, err
	}
	kept.ID, kept.Created = was.ID, was.Created
	m.imports[id] = kept
	return imp, nil
}

func (m *memoryRecords) Imports(context.Context) ([]importRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]importRecord, 0, len(m.imports))
	for _, imp := range m.imports {
		c, err := copyImport(imp)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.After(out[j].Created)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (m *memoryRecords) DropImport(_ context.Context, id store.ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.imports, id)
	return nil
}

func (m *memoryRecords) PruneImports(_ context.Context, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, imp := range m.imports {
		if imp.Created.Before(before) {
			delete(m.imports, id)
		}
	}
	return nil
}

func (m *memoryRecords) Facts(_ context.Context, id store.ID) (json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.facts[id]), nil
}

func (m *memoryRecords) UpdateFacts(_ context.Context, id store.ID, fn func(json.RawMessage) (json.RawMessage, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next, err := fn(slices.Clone(m.facts[id]))
	if err != nil {
		return err
	}
	m.facts[id] = slices.Clone(next)
	return nil
}

func (m *memoryRecords) DeleteFacts(_ context.Context, id store.ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.facts, id)
	return nil
}

func (m *memoryRecords) PutRun(_ context.Context, r RunRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs[r.ID] = r
	return nil
}

func (m *memoryRecords) Run(_ context.Context, id store.ID) (RunRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[id]
	if !ok {
		return r, store.ErrNotFound.New("what", string(id))
	}
	return r, nil
}

// newestFirst sorts by time and then ID, newest first, and keeps what
// comes after a cursor.
func newestFirst[T any](items []T, at func(T) (time.Time, string), cursor string, n int) ([]T, string, error) {
	sort.Slice(items, func(i, j int) bool {
		ti, ii := at(items[i])
		tj, ij := at(items[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return ii > ij
	})
	if t, id, ok := parseCursor(cursor); ok {
		var rest []T
		for _, it := range items {
			ti, ii := at(it)
			ft := store.FormatTime(ti)
			if ft < t || (ft == t && ii < id) {
				rest = append(rest, it)
			}
		}
		items = rest
	}
	return pageOf(items, n, func(it T) string { t, id := at(it); return cursorOf(t, id) })
}

func (m *memoryRecords) Runs(_ context.Context, policy store.ID, limit int, cursor string) ([]RunRecord, string, error) {
	m.mu.Lock()
	var list []RunRecord
	for _, r := range m.runs {
		if policy == "" || r.Policy == policy {
			list = append(list, r)
		}
	}
	m.mu.Unlock()
	return newestFirst(list, func(r RunRecord) (time.Time, string) { return r.Started, string(r.ID) }, cursor, pageSize(limit))
}

func (m *memoryRecords) PutPoints(_ context.Context, points []Point) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range points {
		m.points[p.ID] = p
	}
	return nil
}

func (m *memoryRecords) DeletePoints(_ context.Context, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		delete(m.points, id)
	}
	return nil
}

func (m *memoryRecords) Point(_ context.Context, id string) (Point, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.points[id]
	if !ok {
		return p, ErrNoPoint.New("point", id)
	}
	return p, nil
}

func (m *memoryRecords) Points(_ context.Context, f PointFilter) ([]Point, string, error) {
	m.mu.Lock()
	var list []Point
	for _, p := range m.points {
		switch {
		case f.Scopes != nil && !slices.Contains(f.Scopes, p.Scope):
		case f.Source != "" && p.Source != f.Source:
		case f.Destination != "" && p.Destination != f.Destination:
		case f.Origin != "" && p.Origin != f.Origin:
		case f.Run != "" && p.Run != f.Run:
		case f.Snapshot != "" && p.Snapshot != f.Snapshot:
		case !f.Before.IsZero() && p.Time.After(f.Before):
		default:
			if f.Resource != "" {
				if _, ok := p.Holds(f.Resource); !ok {
					continue
				}
			}
			list = append(list, p)
		}
	}
	m.mu.Unlock()
	return newestFirst(list, func(p Point) (time.Time, string) { return p.Time, p.ID }, f.Cursor, pageSize(f.Limit))
}

func (m *memoryRecords) Expired(_ context.Context, now time.Time) ([]Point, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Point
	for _, p := range m.points {
		if !p.Expires.IsZero() && !p.Expires.After(now) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Expires.Before(out[j].Expires) })
	return out, nil
}

func (m *memoryRecords) PutTest(_ context.Context, t TestRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tests[t.ID] = t
	return nil
}

func (m *memoryRecords) Tests(_ context.Context, destination store.ID, limit int, cursor string) ([]TestRecord, string, error) {
	m.mu.Lock()
	var list []TestRecord
	for _, t := range m.tests {
		if destination == "" || t.Destination == destination {
			list = append(list, t)
		}
	}
	m.mu.Unlock()
	return newestFirst(list, func(t TestRecord) (time.Time, string) { return t.Started, string(t.ID) }, cursor, pageSize(limit))
}

func (m *memoryRecords) Prune(_ context.Context, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, r := range m.runs {
		if !r.Finished.IsZero() && r.Finished.Before(before) {
			delete(m.runs, id)
		}
	}
	for id, t := range m.tests {
		if !t.Finished.IsZero() && t.Finished.Before(before) {
			delete(m.tests, id)
		}
	}
	return nil
}
