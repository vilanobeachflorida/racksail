package automations

import (
	"cmp"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements modules.MigrationProvider: the tables of runs and
// of where the module keeps its place.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Run states.
const (
	RunQueued    = "queued"
	RunRunning   = "running"
	RunWaiting   = "waiting"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunCanceled  = "canceled"
	RunRejected  = "rejected"
	RunSkipped   = "skipped"
)

// finished reports whether a run state is the last one.
func finished(state string) bool {
	switch state {
	case RunSucceeded, RunFailed, RunCanceled, RunRejected, RunSkipped:
		return true
	}
	return false
}

// Step states.
const (
	StepPending   = "pending"
	StepRunning   = "running"
	StepWaiting   = "waiting"
	StepSucceeded = "succeeded"
	StepFailed    = "failed"
	StepSkipped   = "skipped"
	StepCanceled  = "canceled"
)

// Run is one run of a workflow.
type Run struct {
	ID           store.ID    `json:"id" doc:"The run's ID"`
	Workflow     store.ID    `json:"workflow" doc:"The workflow it is a run of"`
	WorkflowName string      `json:"workflowName" doc:"The workflow's name"`
	Scope        store.Scope `json:"scope" doc:"Who the workflow belongs to"`
	// Generation is the workflow's generation the run follows: a run
	// keeps the steps it started with, however the workflow changes.
	Generation int64          `json:"generation" doc:"The generation of the workflow the run follows; it keeps the steps it started with"`
	Trigger    RunTrigger     `json:"trigger" doc:"What started it"`
	State      string         `json:"state" enum:"queued,running,waiting,succeeded,failed,canceled,rejected,skipped" doc:"Where it is: queued, running, waiting, succeeded, failed, canceled, rejected, or skipped by its concurrency limit or a hook"`
	DryRun     bool           `json:"dryRun,omitempty" doc:"Whether it is a dry run, which changes nothing"`
	Inputs     map[string]any `json:"inputs,omitempty" doc:"The inputs it was given"`
	Vars       map[string]any `json:"vars,omitempty" doc:"Its variables, as they are now"`
	// Step is the index of the step it is at.
	Step    int          `json:"step" doc:"The index of the step it is at"`
	Steps   []StepRecord `json:"steps" doc:"What each step did, in order"`
	Waiting *Waiting     `json:"waiting,omitempty" doc:"What it waits for, while it waits"`
	Error   string       `json:"error,omitempty" doc:"Why it failed, was rejected or skipped"`
	Queued  time.Time    `json:"queued" doc:"When it was started"`
	Started time.Time    `json:"started,omitzero" doc:"When its first step ran"`
	Ended   time.Time    `json:"ended,omitzero" doc:"When it ended"`
	// Wake is when the engine looks at it again, while it waits.
	Wake time.Time `json:"wake,omitzero" doc:"When it is looked at again, while it waits"`
	// Spec is the workflow as the run started, which it follows.
	Spec WorkflowSpec `json:"spec" doc:"The workflow as the run started, which it follows"`
	// Redacted is set on a run shown to someone who may see the workflow
	// but not all that its identity may read.
	Redacted bool `json:"redacted,omitempty" doc:"Whether its steps' results, its variables, its trigger's data and its log lines' details are left out, as they can hold what the workflow may read and the viewer may not"`
}

// RunTrigger is what started a run.
type RunTrigger struct {
	Type string `json:"type" enum:"schedule,event,webhook,manual" doc:"schedule, event, webhook or manual"`
	ID   string `json:"id,omitempty" doc:"The trigger's ID"`
	// By is who started a run by hand.
	By string `json:"by,omitempty" doc:"Who started it, for a run started by hand"`
	// Event is the event that started it.
	Event     store.ID `json:"event,omitempty" doc:"The event that started it"`
	EventType string   `json:"eventType,omitempty" doc:"The type of that event"`
	// Data is what the trigger hands the run, which steps read as trigger.
	Data any `json:"data,omitempty" doc:"What the trigger handed the run, which steps read as trigger.data"`
}

// Waiting says what a run waits for.
type Waiting struct {
	Reason string    `json:"reason" enum:"turn,wait,approval,retry,change" doc:"turn: queued, for runs before it to end, as a limit on runs at once holds it; wait: for a time or a condition; approval: for a decision; retry: to try a step again; change: for a change set's job"`
	Until  time.Time `json:"until,omitzero" doc:"When the wait ends, or when it times out"`
	// Approvers and Message are an approval's.
	Approvers []store.ID `json:"approvers,omitempty" doc:"Who may decide, for an approval; anyone with the approve permission when empty"`
	Message   string     `json:"message,omitempty" doc:"What the people asked are asked"`
	ChangeSet store.ID   `json:"changeSet,omitempty" doc:"The change set whose job it waits for"`
}

// StepRecord is what one step did.
type StepRecord struct {
	ID        string    `json:"id" doc:"The step's ID"`
	Name      string    `json:"name,omitempty" doc:"What the step does"`
	Type      string    `json:"type" doc:"The step's type"`
	State     string    `json:"state" enum:"pending,running,waiting,succeeded,failed,skipped,canceled" doc:"How it went, or pending before it ran"`
	Attempts  int       `json:"attempts,omitempty" doc:"How many times it was tried"`
	Started   time.Time `json:"started,omitzero" doc:"When it first ran"`
	Ended     time.Time `json:"ended,omitzero" doc:"When it ended"`
	ChangeSet store.ID  `json:"changeSet,omitempty" doc:"The change set it made, or previewed in a dry run"`
	Job       store.ID  `json:"job,omitempty" doc:"The job that carried out its change set"`
	// Result is what the step gives later steps, as steps.<id>.result.
	Result   any       `json:"result,omitempty" doc:"What it gave, which later steps read as steps.<id>.result"`
	Error    string    `json:"error,omitempty" doc:"Why it failed"`
	Decision *Decision `json:"decision,omitempty" doc:"Who decided, for an approval"`
	Logs     []LogLine `json:"logs,omitempty" doc:"What it did, line by line"`
}

// Decision is how an approval was decided.
type Decision struct {
	Approved bool      `json:"approved" doc:"Whether it was approved"`
	By       string    `json:"by" doc:"Who decided"`
	At       time.Time `json:"at" doc:"When"`
	Comment  string    `json:"comment,omitempty" doc:"Why"`
}

// LogLine is one line of a step's log.
type LogLine struct {
	At      time.Time `json:"at" doc:"When"`
	Level   string    `json:"level" enum:"info,warning,error" doc:"info, warning or error"`
	Message string    `json:"message" doc:"What happened"`
	// Detail is what the run's expressions gave the line, such as an
	// approval's message or a notification's title, which can hold what
	// the workflow read; Message reads on its own without it.
	Detail string `json:"detail,omitempty" doc:"What the run's expressions gave the line, such as an approval's message or a notification's title; left out of a redacted run"`
}

// runQuery selects runs.
type runQuery struct {
	Workflows []store.ID
	State     string
	// Reason keeps the runs waiting for it, such as approval.
	Reason string
	// EndedSince keeps the runs that ended at or after it.
	EndedSince time.Time
	// Latest keeps each workflow's newest run, which the rest then narrow.
	Latest bool
	Limit  int
	// Cursor is the queued time and ID of the last run of the page before.
	Cursor string
}

// matches reports whether q selects r, its page aside.
func (q runQuery) matches(r *Run) bool {
	switch {
	case q.Workflows != nil && !slices.Contains(q.Workflows, r.Workflow),
		q.State != "" && r.State != q.State,
		q.Reason != "" && (r.Waiting == nil || r.Waiting.Reason != q.Reason),
		!q.EndedSince.IsZero() && (r.Ended.IsZero() || r.Ended.Before(q.EndedSince)):
		return false
	}
	return true
}

// records keeps runs and the module's marks. The SQL one keeps them in
// the panel database; the memory one is its twin for tests.
type records interface {
	PutRun(ctx context.Context, r *Run) error
	Run(ctx context.Context, id store.ID) (*Run, error)
	// Runs lists runs newest first, with the cursor of the next page.
	Runs(ctx context.Context, q runQuery) ([]*Run, string, error)
	// Count counts the runs q selects, however many pages they fill.
	Count(ctx context.Context, q runQuery) (int, error)
	// Due lists the runs to look at: queued and running ones, and waiting
	// ones whose wake time came.
	Due(ctx context.Context, now time.Time) ([]*Run, error)
	// Active counts a workflow's runs that are running or waiting.
	Active(ctx context.Context, workflow store.ID) (int, error)
	// Queued counts the runs of a workflow waiting in the queue.
	Queued(ctx context.Context, workflow store.ID) (int, error)
	// Open lists every run that hasn't ended.
	Open(ctx context.Context) ([]*Run, error)
	DeleteRuns(ctx context.Context, workflow store.ID) error
	// Prune deletes ended runs queued before a time, and those of each
	// workflow past the newest keep that ended.
	Prune(ctx context.Context, before time.Time, keep int) error
	Mark(ctx context.Context, key string) (string, error)
	SetMark(ctx context.Context, key, value string) error
	DeleteMarks(ctx context.Context, prefix string) error
	// Clear deletes every run and mark.
	Clear(ctx context.Context) error
}

var errNoRun = errors.New("no such run")

func cursorOf(r *Run) string { return store.FormatTime(r.Queued) + "|" + string(r.ID) }

func timeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return store.FormatTime(t)
}

// sqlRecords keeps records in the panel database.
type sqlRecords struct{ db *store.DB }

func newSQLRecords(db *store.DB) *sqlRecords { return &sqlRecords{db: db} }

func (s *sqlRecords) PutRun(ctx context.Context, r *Run) error {
	doc, err := json.Marshal(r)
	if err != nil {
		return err
	}
	wake := ""
	if r.State == RunWaiting {
		wake = timeText(r.Wake)
	}
	_, err = s.db.Exec(ctx, `INSERT INTO automations_runs (id, workflow, state, queued, wake, ended, doc) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET state = excluded.state, wake = excluded.wake, ended = excluded.ended, doc = excluded.doc`,
		string(r.ID), string(r.Workflow), r.State, store.FormatTime(r.Queued), wake, timeText(r.Ended), string(doc))
	return err
}

func (s *sqlRecords) scan(rows *sql.Rows) ([]*Run, error) {
	defer rows.Close()
	var out []*Run
	for rows.Next() {
		var doc string
		if err := rows.Scan(&doc); err != nil {
			return nil, err
		}
		r := &Run{}
		if err := json.Unmarshal([]byte(doc), r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *sqlRecords) Run(ctx context.Context, id store.ID) (*Run, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT doc FROM automations_runs WHERE id = ?`, string(id))
	if err != nil {
		return nil, err
	}
	list, err := s.scan(rows)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errNoRun
	}
	return list[0], nil
}

// where is the condition that selects what q selects, its page aside.
func (q runQuery) where() (string, []any, error) {
	where, args := []string{"1 = 1"}, []any{}
	if q.Workflows != nil {
		// One JSON array rather than a placeholder each, which the
		// database caps however many workflows there are.
		list := make([]string, len(q.Workflows))
		for i, w := range q.Workflows {
			list[i] = string(w)
		}
		raw, err := json.Marshal(list)
		if err != nil {
			return "", nil, err
		}
		where = append(where, "workflow IN (SELECT value FROM json_each(?))")
		args = append(args, string(raw))
	}
	if q.State != "" {
		where = append(where, "state = ?")
		args = append(args, q.State)
	}
	if q.Reason != "" {
		where = append(where, "json_extract(doc, '$.waiting.reason') = ?")
		args = append(args, q.Reason)
	}
	if !q.EndedSince.IsZero() {
		where = append(where, "ended >= ?")
		args = append(args, store.FormatTime(q.EndedSince))
	}
	if q.Latest {
		// No run of the workflow is newer, in the order runs are listed.
		where = append(where, `NOT EXISTS (SELECT 1 FROM automations_runs AS newer WHERE newer.workflow = automations_runs.workflow
			AND (newer.queued > automations_runs.queued OR (newer.queued = automations_runs.queued AND newer.id > automations_runs.id)))`)
	}
	return strings.Join(where, " AND "), args, nil
}

func (s *sqlRecords) Runs(ctx context.Context, q runQuery) ([]*Run, string, error) {
	limit := clampLimit(q.Limit)
	if q.Workflows != nil && len(q.Workflows) == 0 {
		return nil, "", nil
	}
	where, args, err := q.where()
	if err != nil {
		return nil, "", err
	}
	if at, id, ok := strings.Cut(q.Cursor, "|"); ok {
		where += " AND (queued < ? OR (queued = ? AND id < ?))"
		args = append(args, at, at, id)
	}
	args = append(args, limit+1)
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT doc FROM automations_runs WHERE `+where+
		` ORDER BY queued DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, "", err
	}
	list, err := s.scan(rows)
	if err != nil {
		return nil, "", err
	}
	return page(list, limit)
}

func (s *sqlRecords) Count(ctx context.Context, q runQuery) (int, error) {
	if q.Workflows != nil && len(q.Workflows) == 0 {
		return 0, nil
	}
	where, args, err := q.where()
	if err != nil {
		return 0, err
	}
	var n int
	err = s.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM automations_runs WHERE `+where, args...).Scan(&n)
	return n, err
}

func (s *sqlRecords) Due(ctx context.Context, now time.Time) ([]*Run, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT doc FROM automations_runs
		WHERE state IN ('queued', 'running') OR (state = 'waiting' AND wake <= ?) ORDER BY queued, id`, store.FormatTime(now))
	if err != nil {
		return nil, err
	}
	return s.scan(rows)
}

func (s *sqlRecords) Active(ctx context.Context, workflow store.ID) (int, error) {
	var n int
	err := s.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM automations_runs WHERE workflow = ? AND state IN ('running', 'waiting')`,
		string(workflow)).Scan(&n)
	return n, err
}

func (s *sqlRecords) Queued(ctx context.Context, workflow store.ID) (int, error) {
	var n int
	err := s.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM automations_runs WHERE workflow = ? AND state = 'queued'`,
		string(workflow)).Scan(&n)
	return n, err
}

func (s *sqlRecords) Open(ctx context.Context) ([]*Run, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT doc FROM automations_runs WHERE state IN ('queued', 'running', 'waiting') ORDER BY queued, id`)
	if err != nil {
		return nil, err
	}
	return s.scan(rows)
}

func (s *sqlRecords) DeleteRuns(ctx context.Context, workflow store.ID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM automations_runs WHERE workflow = ?`, string(workflow))
	return err
}

func (s *sqlRecords) Prune(ctx context.Context, before time.Time, keep int) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM automations_runs WHERE queued < ? AND state NOT IN ('queued', 'running', 'waiting')`, store.FormatTime(before)); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `DELETE FROM automations_runs WHERE id IN (
		SELECT id FROM (
			SELECT id, ROW_NUMBER() OVER (PARTITION BY workflow ORDER BY queued DESC, id DESC) AS n
			FROM automations_runs WHERE state NOT IN ('queued', 'running', 'waiting')
		) WHERE n > ?)`, keep)
	return err
}

func (s *sqlRecords) Mark(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT value FROM automations_marks WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *sqlRecords) SetMark(ctx context.Context, key, value string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO automations_marks (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func (s *sqlRecords) DeleteMarks(ctx context.Context, prefix string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM automations_marks WHERE substr(key, 1, ?) = ?`, len(prefix), prefix)
	return err
}

func (s *sqlRecords) Clear(ctx context.Context) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM automations_runs`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM automations_marks`)
		return err
	})
}

func clampLimit(n int) int {
	if n <= 0 {
		return 50
	}
	return min(n, 200)
}

// page cuts a list read with one more than limit to a page and its cursor.
func page(list []*Run, limit int) ([]*Run, string, error) {
	if len(list) > limit {
		return list[:limit], cursorOf(list[limit-1]), nil
	}
	return list, "", nil
}

// memoryRecords keeps records in memory, for tests.
type memoryRecords struct {
	mu    sync.Mutex
	runs  map[store.ID][]byte
	marks map[string]string
}

func newMemoryRecords() *memoryRecords {
	return &memoryRecords{runs: map[store.ID][]byte{}, marks: map[string]string{}}
}

func (s *memoryRecords) PutRun(ctx context.Context, r *Run) error {
	doc, err := json.Marshal(r)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs[r.ID] = doc
	return nil
}

// selected is every run q's conditions, its page aside, may select,
// oldest first: each workflow's newest run when it asks for those.
func (s *memoryRecords) selected(q runQuery) ([]*Run, error) {
	all, err := s.all()
	if err != nil || !q.Latest {
		return all, err
	}
	last := map[store.ID]int{}
	for i, r := range all {
		last[r.Workflow] = i
	}
	out := make([]*Run, 0, len(last))
	for i, r := range all {
		if last[r.Workflow] == i {
			out = append(out, r)
		}
	}
	return out, nil
}

// all decodes every run, oldest first.
func (s *memoryRecords) all() ([]*Run, error) {
	s.mu.Lock()
	docs := make([][]byte, 0, len(s.runs))
	for _, d := range s.runs {
		docs = append(docs, d)
	}
	s.mu.Unlock()
	out := make([]*Run, 0, len(docs))
	for _, d := range docs {
		r := &Run{}
		if err := json.Unmarshal(d, r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b *Run) int {
		return cmp.Or(a.Queued.Compare(b.Queued), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

func (s *memoryRecords) Run(ctx context.Context, id store.ID) (*Run, error) {
	s.mu.Lock()
	doc, ok := s.runs[id]
	s.mu.Unlock()
	if !ok {
		return nil, errNoRun
	}
	r := &Run{}
	return r, json.Unmarshal(doc, r)
}

func (s *memoryRecords) Runs(ctx context.Context, q runQuery) ([]*Run, string, error) {
	all, err := s.selected(q)
	if err != nil {
		return nil, "", err
	}
	limit := clampLimit(q.Limit)
	var out []*Run
	for i := len(all) - 1; i >= 0; i-- {
		r := all[i]
		if !q.matches(r) || q.Cursor != "" && cursorOf(r) >= q.Cursor {
			continue
		}
		out = append(out, r)
		if len(out) > limit {
			break
		}
	}
	return page(out, limit)
}

func (s *memoryRecords) Count(ctx context.Context, q runQuery) (int, error) {
	all, err := s.selected(q)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range all {
		if q.matches(r) {
			n++
		}
	}
	return n, nil
}

func (s *memoryRecords) Due(ctx context.Context, now time.Time) ([]*Run, error) {
	all, err := s.all()
	if err != nil {
		return nil, err
	}
	var out []*Run
	for _, r := range all {
		if r.State == RunQueued || r.State == RunRunning || (r.State == RunWaiting && !r.Wake.After(now)) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *memoryRecords) Active(ctx context.Context, workflow store.ID) (int, error) {
	all, err := s.all()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range all {
		if r.Workflow == workflow && (r.State == RunRunning || r.State == RunWaiting) {
			n++
		}
	}
	return n, nil
}

func (s *memoryRecords) Queued(ctx context.Context, workflow store.ID) (int, error) {
	all, err := s.all()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range all {
		if r.Workflow == workflow && r.State == RunQueued {
			n++
		}
	}
	return n, nil
}

func (s *memoryRecords) Open(ctx context.Context) ([]*Run, error) {
	all, err := s.all()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(r *Run) bool { return finished(r.State) }), nil
}

func (s *memoryRecords) DeleteRuns(ctx context.Context, workflow store.ID) error {
	all, err := s.all()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range all {
		if r.Workflow == workflow {
			delete(s.runs, r.ID)
		}
	}
	return nil
}

func (s *memoryRecords) Prune(ctx context.Context, before time.Time, keep int) error {
	all, err := s.all()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := map[store.ID]int{}
	for i := len(all) - 1; i >= 0; i-- {
		r := all[i]
		if !finished(r.State) {
			continue
		}
		kept[r.Workflow]++
		if r.Queued.Before(before) || kept[r.Workflow] > keep {
			delete(s.runs, r.ID)
		}
	}
	return nil
}

func (s *memoryRecords) Mark(ctx context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.marks[key], nil
}

func (s *memoryRecords) SetMark(ctx context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marks[key] = value
	return nil
}

func (s *memoryRecords) DeleteMarks(ctx context.Context, prefix string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.marks {
		if strings.HasPrefix(k, prefix) {
			delete(s.marks, k)
		}
	}
	return nil
}

func (s *memoryRecords) Clear(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs, s.marks = map[store.ID][]byte{}, map[string]string{}
	return nil
}
