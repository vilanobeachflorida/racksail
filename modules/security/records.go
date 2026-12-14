package security

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements modules.MigrationProvider: the table of findings,
// quarantined files, runs and integrity baselines.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// The kinds of record the module keeps.
const (
	recFinding    = "finding"
	recQuarantine = "quarantine"
	recRun        = "run"
	recBaseline   = "baseline"
	recCheck      = "check"
)

// Finding states.
const (
	StateOpen        = "open"
	StateQuarantined = "quarantined"
	StateIgnored     = "ignored"
	StateResolved    = "resolved"
)

// Finding is something a scan found in one file.
type Finding struct {
	ID      string      `json:"id" doc:"The finding"`
	Scan    store.ID    `json:"scan,omitempty" doc:"The scan that found it; empty for what a deploy check found"`
	Account store.ID    `json:"account" doc:"The account whose file it is"`
	Scope   store.Scope `json:"scope" doc:"Who the file belongs to"`
	Path    string      `json:"path" doc:"The file, within the account's files" example:"sites/example.com/wp-content/uploads/x.php"`
	// Entry is the file within the archive Path names, for what an upload
	// for a deploy holds; such a file can't be quarantined on its own.
	Entry string `json:"entry,omitempty" doc:"The file within the archive the path names, for what an upload for a deploy holds"`
	// Engine is rules for the web-shell rules, clamav for ClamAV.
	Engine   string   `json:"engine" enum:"rules,clamav" doc:"What found it: rules for Racksail's web-shell rules, clamav for ClamAV"`
	Rule     string   `json:"rule" doc:"The rule's id or ClamAV's signature" example:"php.shell.wso"`
	Title    string   `json:"title" doc:"What was found, in plain words"`
	Severity Severity `json:"severity" enum:"critical,high,medium" doc:"How sure it is: critical for a known shell or malware, high for code that runs what a request sends, medium for code hidden the way shells hide"`
	Line     int      `json:"line,omitempty" doc:"The line a rule matched first"`
	SHA256   string   `json:"sha256,omitempty" doc:"The SHA-256 of the file when it was found"`
	Size     int64    `json:"size,omitempty" doc:"Its size in bytes"`
	State    string   `json:"state" enum:"open,quarantined,ignored,resolved" doc:"open until someone deals with it; quarantined once the file is out of the account's reach; ignored for a file that is safe; resolved once it is gone or fixed"`
	// Quarantine is the quarantined file, while it is held.
	Quarantine string    `json:"quarantine,omitempty" doc:"The quarantined file, while the quarantine holds it"`
	FirstSeen  time.Time `json:"firstSeen" doc:"When it was first found"`
	LastSeen   time.Time `json:"lastSeen" doc:"When a scan last found it"`
	// Changed is when its state last changed, which with LastSeen orders
	// lists and says when a resolved finding is old enough to forget.
	Changed time.Time `json:"changed,omitzero" doc:"When its state last changed"`
	// By is who dealt with it.
	By string `json:"by,omitempty" doc:"Who last changed its state"`
}

// touched is when something last happened to a finding: a scan found it,
// or its state changed.
func (f Finding) touched() time.Time {
	if f.Changed.After(f.LastSeen) {
		return f.Changed
	}
	return f.LastSeen
}

// key names a finding by its file, so finding it again updates the same
// record.
func (f Finding) key() string {
	if f.Entry != "" {
		return findingID(f.Account, f.Path+"\x00"+f.Entry)
	}
	return findingID(f.Account, f.Path)
}

// QuarantinedFile is a file the quarantine holds.
type QuarantinedFile struct {
	ID      string      `json:"id" doc:"The quarantined file" example:"q0123456789abcdef01234567"`
	Account store.ID    `json:"account" doc:"The account it was taken from"`
	Scope   store.Scope `json:"scope" doc:"Who it belongs to"`
	Path    string      `json:"path" doc:"Where it was, within the account's files"`
	Size    int64       `json:"size" doc:"Its size in bytes"`
	SHA256  string      `json:"sha256" doc:"The SHA-256 of its contents"`
	Mode    uint32      `json:"mode" doc:"The permission bits it had"`
	Reason  string      `json:"reason" doc:"What was found in it"`
	Finding string      `json:"finding,omitempty" doc:"The finding it was quarantined for"`
	At      time.Time   `json:"at" doc:"When it went into quarantine"`
	By      string      `json:"by,omitempty" doc:"Who quarantined it; the scan when it did so itself"`
	// Expires is when it is deleted for good.
	Expires time.Time `json:"expires" doc:"When it is deleted for good"`
	// Server is the server of a cluster it is kept on, the one its
	// account ran on; empty for the panel's own.
	Server store.ID `json:"server,omitempty" doc:"The server of the cluster it is kept on, the one its account ran on; empty for the panel's own"`
}

// Run is one run of a scan.
type Run struct {
	RunSummary
	Scan    store.ID    `json:"scan" doc:"The scan"`
	Scope   store.Scope `json:"scope" doc:"Who the scan belongs to"`
	Job     store.ID    `json:"job,omitempty" doc:"The job it ran as"`
	Trigger string      `json:"trigger" enum:"schedule,manual,upload,deploy,files" doc:"What started it: its schedule, someone, an upload, a site's release going live, or the file manager putting files in place"`
}

// Baseline is what integrity monitoring checks the files against.
type Baseline struct {
	BaselineSummary
	Integrity store.ID   `json:"integrity" doc:"The integrity monitoring it belongs to"`
	Paths     []string   `json:"paths" doc:"The folders it covers"`
	Exclude   []string   `json:"exclude,omitempty" doc:"What it leaves out"`
	Files     []FileHash `json:"files" doc:"Every file it holds"`
	Note      string     `json:"note,omitempty" doc:"Why it was recorded"`
	// KeyID names the key its digests were made with.
	KeyID string `json:"keyId,omitempty" doc:"A name of the key its digests were made with"`
}

// FileChange is a file that differs from the baseline.
type FileChange struct {
	Path string `json:"path" doc:"The file's absolute path"`
	// Change is changed, added or removed.
	Change string `json:"change" enum:"changed,added,removed" doc:"How it differs: changed, added or removed"`
	// What lists what changed of a changed file: contents, mode, owner,
	// type or target.
	What   []string  `json:"what,omitempty" doc:"What changed of a changed file: contents, mode, owner, type or target"`
	Before *FileHash `json:"before,omitempty" doc:"The file as the baseline has it"`
	After  *FileHash `json:"after,omitempty" doc:"The file as it is now"`
}

// Check is integrity monitoring's check against the baseline.
type Check struct {
	CheckSummary
	ID        string       `json:"id" doc:"The check"`
	Integrity store.ID     `json:"integrity" doc:"The integrity monitoring it belongs to"`
	Changes   []FileChange `json:"changes" doc:"The files that differ from the baseline, by path"`
}

// recordRow is one row of the table.
type recordRow struct {
	Kind, ID, Account, State, Owner string
	At                              time.Time
	Doc                             []byte
}

// recordQuery narrows a list. Empty fields don't narrow it.
type recordQuery struct {
	Kind     string
	Accounts []string
	// Server includes the server's own rows beside Accounts'.
	Server bool
	// All ignores Accounts and Server.
	All    bool
	States []string
	Owner  string
	// Folder keeps the rows whose path lies below this folder, which ends
	// with a slash.
	Folder string
	Limit  int
	// Before and BeforeID list the rows after one in the order lists
	// keep, newest first: older rows, and rows of the same time with a
	// smaller ID.
	Before   time.Time
	BeforeID string
}

// cursorOf names the row a page ends with, for the next page.
func cursorOf(t time.Time, id string) string { return store.FormatTime(t) + "|" + id }

// parseCursor reads a cursor cursorOf wrote.
func parseCursor(c string) (time.Time, string, bool) {
	at, id, ok := strings.Cut(c, "|")
	if !ok || at == "" || id == "" {
		return time.Time{}, "", false
	}
	t, err := store.ParseTime(at)
	if err != nil {
		return time.Time{}, "", false
	}
	return t, id, true
}

// records keeps the module's rows.
type records interface {
	put(ctx context.Context, r recordRow) error
	get(ctx context.Context, kind, id string) (recordRow, error)
	list(ctx context.Context, q recordQuery) ([]recordRow, error)
	remove(ctx context.Context, kind, id string) error
	// removeOf deletes the rows of one kind that an account or an owner
	// has, for what goes when an account or a scan does.
	removeOf(ctx context.Context, kind, account, owner string) error
	// count counts the rows a query selects, whatever its limit.
	count(ctx context.Context, q recordQuery) (int, error)
	// countBy counts the rows a query selects by the value of one of their
	// records' fields, such as findings by severity.
	countBy(ctx context.Context, q recordQuery, field string) (map[string]int, error)
	// prune deletes what a retention rule no longer keeps, and says how
	// many rows went.
	prune(ctx context.Context, rule retention) (int, error)
}

// retention says which rows of a kind are kept: those in States, or in
// every state when it is empty, that are newer than Before, and at most
// Keep of them, newest first, or Keep of each owner's with PerOwner.
type retention struct {
	Kind     string
	States   []string
	Before   time.Time
	Keep     int
	PerOwner bool
}

// countFields are the fields countBy may count by, each with what the
// database counts: a field of the record, or the account the row keeps.
var countFields = map[string]string{
	"severity": "json_extract(doc, '$.severity')",
	"account":  "account",
}

var errNoRecord = errors.New("no such record")

func encodeRow(kind, id, account, state, owner string, at time.Time, v any) (recordRow, error) {
	doc, err := json.Marshal(v)
	if err != nil {
		return recordRow{}, err
	}
	return recordRow{Kind: kind, ID: id, Account: account, State: state, Owner: owner, At: at.UTC(), Doc: doc}, nil
}

func decodeRows[T any](rows []recordRow) []T {
	out := make([]T, 0, len(rows))
	for _, r := range rows {
		var v T
		if json.Unmarshal(r.Doc, &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

func (q recordQuery) matches(r recordRow) bool {
	if r.Kind != q.Kind {
		return false
	}
	if !q.All {
		ok := q.Server && r.Account == ""
		for _, a := range q.Accounts {
			ok = ok || r.Account == a
		}
		if !ok {
			return false
		}
	}
	if len(q.States) > 0 {
		ok := false
		for _, s := range q.States {
			ok = ok || r.State == s
		}
		if !ok {
			return false
		}
	}
	if q.Owner != "" && r.Owner != q.Owner {
		return false
	}
	if q.Folder != "" {
		var doc struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(r.Doc, &doc) != nil || !strings.HasPrefix(doc.Path, q.Folder) {
			return false
		}
	}
	return q.Before.IsZero() || r.At.Before(q.Before) || (r.At.Equal(q.Before) && q.BeforeID != "" && r.ID < q.BeforeID)
}

// memoryRecords keeps rows in memory, for panels without a database.
type memoryRecords struct {
	mu   sync.Mutex
	rows map[string]recordRow
}

func newMemoryRecords() *memoryRecords { return &memoryRecords{rows: map[string]recordRow{}} }

func (m *memoryRecords) put(_ context.Context, r recordRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[r.Kind+"/"+r.ID] = r
	return nil
}

func (m *memoryRecords) get(_ context.Context, kind, id string) (recordRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[kind+"/"+id]
	if !ok {
		return recordRow{}, errNoRecord
	}
	return r, nil
}

func (m *memoryRecords) list(_ context.Context, q recordQuery) ([]recordRow, error) {
	m.mu.Lock()
	var out []recordRow
	for _, r := range m.rows {
		if q.matches(r) {
			out = append(out, r)
		}
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].ID > out[j].ID
	})
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func (m *memoryRecords) remove(_ context.Context, kind, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, kind+"/"+id)
	return nil
}

func (m *memoryRecords) removeOf(_ context.Context, kind, account, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, r := range m.rows {
		if r.Kind == kind && (account == "" || r.Account == account) && (owner == "" || r.Owner == owner) {
			delete(m.rows, key)
		}
	}
	return nil
}

func (m *memoryRecords) count(ctx context.Context, q recordQuery) (int, error) {
	q.Limit = 0
	rows, err := m.list(ctx, q)
	return len(rows), err
}

func (m *memoryRecords) countBy(ctx context.Context, q recordQuery, field string) (map[string]int, error) {
	if _, ok := countFields[field]; !ok {
		return nil, errors.New("records can't be counted by " + field)
	}
	q.Limit = 0
	rows, err := m.list(ctx, q)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, r := range rows {
		if field == "account" {
			out[r.Account]++
			continue
		}
		var doc map[string]any
		if json.Unmarshal(r.Doc, &doc) != nil {
			continue
		}
		v, _ := doc[field].(string)
		out[v]++
	}
	return out, nil
}

func (m *memoryRecords) prune(ctx context.Context, rule retention) (int, error) {
	rows, err := m.list(ctx, recordQuery{Kind: rule.Kind, All: true, States: rule.States})
	if err != nil {
		return 0, err
	}
	kept := map[string]int{}
	m.mu.Lock()
	defer m.mu.Unlock()
	gone := 0
	// rows are newest first, so each owner's first Keep rows stay.
	for _, r := range rows {
		group := ""
		if rule.PerOwner {
			group = r.Owner
		}
		old := !rule.Before.IsZero() && r.At.Before(rule.Before)
		over := rule.Keep > 0 && kept[group] >= rule.Keep
		if old || over {
			delete(m.rows, r.Kind+"/"+r.ID)
			gone++
			continue
		}
		kept[group]++
	}
	return gone, nil
}

// sqlRecords keeps rows in the panel's database.
type sqlRecords struct{ db *store.DB }

func (s *sqlRecords) put(ctx context.Context, r recordRow) error {
	_, err := s.db.Exec(ctx, `INSERT INTO security_records (kind, id, account, state, owner, at, doc) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, id) DO UPDATE SET account = excluded.account, state = excluded.state, owner = excluded.owner, at = excluded.at, doc = excluded.doc`,
		r.Kind, r.ID, r.Account, r.State, r.Owner, store.FormatTime(r.At), string(r.Doc))
	return err
}

func scanRow(sc interface{ Scan(...any) error }) (recordRow, error) {
	var r recordRow
	var at, doc string
	if err := sc.Scan(&r.Kind, &r.ID, &r.Account, &r.State, &r.Owner, &at, &doc); err != nil {
		return recordRow{}, err
	}
	t, err := store.ParseTime(at)
	if err != nil {
		return recordRow{}, err
	}
	r.At, r.Doc = t, []byte(doc)
	return r, nil
}

func (s *sqlRecords) get(ctx context.Context, kind, id string) (recordRow, error) {
	row := s.db.Reader().QueryRowContext(ctx, `SELECT kind, id, account, state, owner, at, doc FROM security_records WHERE kind = ? AND id = ?`, kind, id)
	r, err := scanRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return recordRow{}, errNoRecord
	}
	return r, err
}

// where is the condition of a query, and false when it selects nothing.
func (q recordQuery) where() (string, []any, bool) {
	query := `kind = ?`
	args := []any{q.Kind}
	if !q.All {
		accounts := append([]string(nil), q.Accounts...)
		if q.Server {
			accounts = append(accounts, "")
		}
		if len(accounts) == 0 {
			return "", nil, false
		}
		query += ` AND account IN (` + placeholders(len(accounts)) + `)`
		for _, a := range accounts {
			args = append(args, a)
		}
	}
	if len(q.States) > 0 {
		query += ` AND state IN (` + placeholders(len(q.States)) + `)`
		for _, st := range q.States {
			args = append(args, st)
		}
	}
	if q.Owner != "" {
		query += ` AND owner = ?`
		args = append(args, q.Owner)
	}
	if q.Folder != "" {
		// The paths below a folder ending in a slash sort between it and
		// the same name ending in the byte after the slash.
		query += ` AND json_extract(doc, '$.path') >= ? AND json_extract(doc, '$.path') < ?`
		args = append(args, q.Folder, strings.TrimSuffix(q.Folder, "/")+"0")
	}
	if !q.Before.IsZero() {
		at := store.FormatTime(q.Before)
		query += ` AND (at < ? OR (at = ? AND id < ?))`
		args = append(args, at, at, q.BeforeID)
	}
	return query, args, true
}

func (s *sqlRecords) list(ctx context.Context, q recordQuery) ([]recordRow, error) {
	cond, args, ok := q.where()
	if !ok {
		return nil, nil
	}
	query := `SELECT kind, id, account, state, owner, at, doc FROM security_records WHERE ` + cond + ` ORDER BY at DESC, id DESC`
	if q.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, q.Limit)
	}
	rows, err := s.db.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []recordRow
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *sqlRecords) remove(ctx context.Context, kind, id string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM security_records WHERE kind = ? AND id = ?`, kind, id)
	return err
}

func (s *sqlRecords) removeOf(ctx context.Context, kind, account, owner string) error {
	if account == "" && owner == "" {
		return errors.New("name the account or the owner whose rows go")
	}
	query, args := `DELETE FROM security_records WHERE kind = ?`, []any{kind}
	if account != "" {
		query += ` AND account = ?`
		args = append(args, account)
	}
	if owner != "" {
		query += ` AND owner = ?`
		args = append(args, owner)
	}
	_, err := s.db.Exec(ctx, query, args...)
	return err
}

func (s *sqlRecords) count(ctx context.Context, q recordQuery) (int, error) {
	cond, args, ok := q.where()
	if !ok {
		return 0, nil
	}
	var n int
	err := s.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM security_records WHERE `+cond, args...).Scan(&n)
	return n, err
}

func (s *sqlRecords) countBy(ctx context.Context, q recordQuery, field string) (map[string]int, error) {
	expr, ok := countFields[field]
	if !ok {
		return nil, errors.New("records can't be counted by " + field)
	}
	out := map[string]int{}
	cond, args, ok := q.where()
	if !ok {
		return out, nil
	}
	rows, err := s.db.Reader().QueryContext(ctx,
		`SELECT COALESCE(`+expr+`, ''), COUNT(*) FROM security_records WHERE `+cond+` GROUP BY 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		var n int
		if err := rows.Scan(&v, &n); err != nil {
			return nil, err
		}
		out[v] = n
	}
	return out, rows.Err()
}

func (s *sqlRecords) prune(ctx context.Context, rule retention) (int, error) {
	cond, args, _ := recordQuery{Kind: rule.Kind, All: true, States: rule.States}.where()
	gone := 0
	if !rule.Before.IsZero() {
		res, err := s.db.Exec(ctx, `DELETE FROM security_records WHERE `+cond+` AND at < ?`, append(args, store.FormatTime(rule.Before))...)
		if err != nil {
			return gone, err
		}
		n, _ := res.RowsAffected()
		gone += int(n)
	}
	if rule.Keep > 0 {
		partition := ""
		if rule.PerOwner {
			partition = `PARTITION BY owner `
		}
		res, err := s.db.Exec(ctx, `DELETE FROM security_records WHERE kind = ? AND id IN (
			SELECT id FROM (SELECT id, ROW_NUMBER() OVER (`+partition+`ORDER BY at DESC, id DESC) AS n FROM security_records WHERE `+cond+`)
			WHERE n > ?)`, append(append([]any{rule.Kind}, args...), rule.Keep)...)
		if err != nil {
			return gone, err
		}
		n, _ := res.RowsAffected()
		gone += int(n)
	}
	return gone, nil
}

func placeholders(n int) string {
	b := make([]byte, 0, 2*n)
	for i := range n {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '?')
	}
	return string(b)
}
