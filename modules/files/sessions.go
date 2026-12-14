package files

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"io/fs"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements modules.MigrationProvider: the log of terminals
// people opened, with what root terminals showed.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// TerminalSession is a terminal someone opened.
type TerminalSession struct {
	ID string `json:"id" doc:"The session"`
	// Kind is root for the server's sign-in prompt, account for an
	// account's shell.
	Kind    string   `json:"kind" enum:"root,account" doc:"root for the server's sign-in prompt, account for a shell in an account's sandbox"`
	Account store.ID `json:"account,omitempty" doc:"The account whose shell it was"`
	Slug    string   `json:"slug,omitempty" doc:"The account's short name"`
	// Actor is who opened it, as the audit log names them.
	Actor     string    `json:"actor" doc:"Who opened it, as the audit log names them"`
	ActorName string    `json:"actorName,omitempty" doc:"The username of whoever opened it"`
	From      string    `json:"from,omitempty" doc:"The address they opened it from"`
	Started   time.Time `json:"started" doc:"When it opened"`
	Ended     time.Time `json:"ended,omitzero" doc:"When it closed; empty while it is open"`
	// Reason says why it closed: closed, idle, exited, suspended, stopped,
	// interrupted or error, or signed_out, kept_out, denied, root_off or
	// no_shell once it couldn't be opened any more.
	Reason string `json:"reason,omitempty" enum:"closed,idle,exited,suspended,stopped,interrupted,error,signed_out,kept_out,denied,root_off,no_shell," doc:"Why it closed: closed by the person, idle for too long, the shell exited, the account was suspended, the module or panel stopped, the panel restarted or stopped unexpectedly while it was open, an error, the sign-in it was opened with ended, an address rule came to keep out the address it was opened from, its person lost the permission, the root terminal was turned off, or the account's shell access went"`
	In     int64  `json:"in" doc:"How many bytes were typed"`
	Out    int64  `json:"out" doc:"How many bytes it showed"`
	// Logged says what it showed was kept, as it is for root terminals.
	Logged    bool `json:"logged,omitempty" doc:"Whether what it showed was kept, as it is for root terminals"`
	Truncated bool `json:"truncated,omitempty" doc:"Whether it showed more than the 4 MiB kept of it"`
}

// sessionQuery narrows the log.
type sessionQuery struct {
	// Accounts keeps the sessions of these accounts; Root keeps root
	// sessions too. Neither keeps every session.
	Accounts []store.ID
	Root     bool
	All      bool
	Before   time.Time
	Limit    int
}

// maxTranscript is how much of what a root terminal showed is kept.
const maxTranscript = 4 << 20

// maxSessions is how many sessions the log keeps at most.
const maxSessions = 100000

// sessionStore keeps the log of terminals. The SQL one keeps it in the
// panel database; the memory one is its twin for tests.
type sessionStore interface {
	Start(ctx context.Context, s TerminalSession) error
	End(ctx context.Context, id string, at time.Time, reason string, in, out int64) error
	// Append keeps more of what a session showed, up to maxTranscript.
	Append(ctx context.Context, id string, data []byte) error
	Get(ctx context.Context, id string) (TerminalSession, error)
	List(ctx context.Context, q sessionQuery) ([]TerminalSession, error)
	Transcript(ctx context.Context, id string) ([]byte, error)
	// Prune forgets sessions that started before a time, and the oldest
	// past maxSessions.
	Prune(ctx context.Context, before time.Time) (int, error)
	// Interrupt closes the sessions still open that started before a
	// time, as ending at it, and returns them closed.
	Interrupt(ctx context.Context, before time.Time) ([]TerminalSession, error)
}

// reasonInterrupted is why a session the panel's last run left open
// closed.
const reasonInterrupted = "interrupted"

// closeInterrupted closes in the log the terminals the panel's last run
// left open, as a restart for an update or a crash cuts them off: no
// process has them now, and the log forgets a session after the days its
// settings keep only once it is closed. They end when this run started,
// which is as near as anything knows, and what follows terminals hears
// they closed.
func (m *Module) closeInterrupted(ctx context.Context) {
	closed, err := m.sessionLog().Interrupt(ctx, m.started)
	if err != nil {
		m.log().Warn("closing the terminals the panel's last run left open", "error", err)
		return
	}
	if len(closed) > 0 {
		m.log().Info("closed the terminals the panel's last run left open", "terminals", len(closed))
	}
	for _, t := range closed {
		scope := store.ServerScope()
		if t.Kind == terminalAccount {
			scope = store.AccountScope(t.Account)
		}
		m.publish(ctx, events.Event{
			Type: EventTerminalClosed, Severity: events.SeverityInfo, Scope: scope,
			Message: "A terminal " + t.ActorName + " opened closed when the panel restarted.",
		}, TerminalEvent{Session: t.ID, Kind: t.Kind, Account: t.Account, Reason: t.Reason, Seconds: int64(t.Ended.Sub(t.Started).Seconds())})
	}
}

// sessionLog returns where the module keeps its terminal log: the panel's
// database when it has one.
func (m *Module) sessionLog() sessionStore {
	m.sessionsOnce.Do(func() {
		if svc := m.services(); svc != nil {
			if sq, ok := svc.Store.(*store.SQLite); ok {
				m.sessions = newSQLSessions(sq.DB())
				return
			}
		}
		m.sessions = newMemorySessions()
	})
	return m.sessions
}

type sqlSessions struct{ db *store.DB }

func newSQLSessions(db *store.DB) *sqlSessions { return &sqlSessions{db: db} }

func (s *sqlSessions) Start(ctx context.Context, t TerminalSession) error {
	_, err := s.db.Exec(ctx, `INSERT INTO files_terminal_sessions (id, kind, account, slug, actor, actor_name, address, started, logged)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.ID, t.Kind, string(t.Account), t.Slug, t.Actor, t.ActorName, t.From, store.FormatTime(t.Started), boolInt(t.Logged))
	return err
}

func (s *sqlSessions) End(ctx context.Context, id string, at time.Time, reason string, in, out int64) error {
	_, err := s.db.Exec(ctx, `UPDATE files_terminal_sessions SET ended = ?, reason = ?, bytes_in = ?, bytes_out = ? WHERE id = ? AND ended = ''`,
		store.FormatTime(at), reason, in, out, id)
	return err
}

func (s *sqlSessions) Append(ctx context.Context, id string, data []byte) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		var kept, seq int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(length(data)), 0), coalesce(max(seq), 0) FROM files_terminal_output WHERE session = ?`, id).Scan(&kept, &seq); err != nil {
			return err
		}
		if kept >= maxTranscript {
			_, err := tx.ExecContext(ctx, `UPDATE files_terminal_sessions SET truncated = 1 WHERE id = ?`, id)
			return err
		}
		if room := maxTranscript - kept; int64(len(data)) > room {
			data = data[:room]
			if _, err := tx.ExecContext(ctx, `UPDATE files_terminal_sessions SET truncated = 1 WHERE id = ?`, id); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO files_terminal_output (session, seq, data) VALUES (?, ?, ?)`, id, seq+1, data)
		return err
	})
}

const sessionColumns = `id, kind, account, slug, actor, actor_name, address, started, ended, reason, bytes_in, bytes_out, logged, truncated`

func scanSession(row interface{ Scan(...any) error }) (TerminalSession, error) {
	var t TerminalSession
	var account, started, ended string
	var logged, truncated int
	if err := row.Scan(&t.ID, &t.Kind, &account, &t.Slug, &t.Actor, &t.ActorName, &t.From, &started, &ended, &t.Reason, &t.In, &t.Out, &logged, &truncated); err != nil {
		return t, err
	}
	t.Account, t.Logged, t.Truncated = store.ID(account), logged != 0, truncated != 0
	var err error
	if t.Started, err = store.ParseTime(started); err != nil {
		return t, err
	}
	if ended != "" {
		if t.Ended, err = store.ParseTime(ended); err != nil {
			return t, err
		}
	}
	return t, nil
}

func (s *sqlSessions) Get(ctx context.Context, id string) (TerminalSession, error) {
	t, err := scanSession(s.db.Reader().QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM files_terminal_sessions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, store.ErrNotFound.New("what", id)
	}
	return t, err
}

func (s *sqlSessions) List(ctx context.Context, q sessionQuery) ([]TerminalSession, error) {
	query := `SELECT ` + sessionColumns + ` FROM files_terminal_sessions WHERE started < ?`
	before := q.Before
	if before.IsZero() {
		before = time.Now().Add(time.Hour)
	}
	args := []any{store.FormatTime(before)}
	if !q.All {
		var cond []string
		if q.Root {
			cond = append(cond, `kind = 'root'`)
		}
		for _, a := range q.Accounts {
			cond = append(cond, `account = ?`)
			args = append(args, string(a))
		}
		if len(cond) == 0 {
			return []TerminalSession{}, nil
		}
		query += ` AND (` + joinOr(cond) + `)`
	}
	query += ` ORDER BY started DESC LIMIT ?`
	args = append(args, limitOf(q.Limit))
	rows, err := s.db.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TerminalSession{}
	for rows.Next() {
		t, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *sqlSessions) Transcript(ctx context.Context, id string) ([]byte, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT data FROM files_terminal_output WHERE session = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []byte
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	return out, rows.Err()
}

func (s *sqlSessions) Prune(ctx context.Context, before time.Time) (int, error) {
	n := 0
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		cut := store.FormatTime(before)
		// Past the cap, the oldest go whatever their age.
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM files_terminal_sessions`).Scan(&count); err != nil {
			return err
		}
		if count > maxSessions {
			var oldest string
			if err := tx.QueryRowContext(ctx, `SELECT started FROM files_terminal_sessions ORDER BY started DESC LIMIT 1 OFFSET ?`, maxSessions).Scan(&oldest); err != nil {
				return err
			}
			if oldest >= cut {
				cut = oldest
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM files_terminal_output WHERE session IN (SELECT id FROM files_terminal_sessions WHERE started <= ? AND ended != '')`, cut); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM files_terminal_sessions WHERE started <= ? AND ended != ''`, cut)
		if err != nil {
			return err
		}
		affected, _ := res.RowsAffected()
		n = int(affected)
		return nil
	})
	return n, err
}

func (s *sqlSessions) Interrupt(ctx context.Context, before time.Time) ([]TerminalSession, error) {
	at := store.FormatTime(before)
	ended, err := store.ParseTime(at)
	if err != nil {
		return nil, err
	}
	var closed []TerminalSession
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		closed = nil
		rows, err := tx.QueryContext(ctx, `SELECT `+sessionColumns+` FROM files_terminal_sessions WHERE ended = '' AND started < ?`, at)
		if err != nil {
			return err
		}
		for rows.Next() {
			t, err := scanSession(rows)
			if err != nil {
				rows.Close()
				return err
			}
			t.Ended, t.Reason = ended, reasonInterrupted
			closed = append(closed, t)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE files_terminal_sessions SET ended = ?, reason = ? WHERE ended = '' AND started < ?`, at, reasonInterrupted, at)
		return err
	})
	return closed, err
}

func joinOr(cond []string) string {
	out := ""
	for i, c := range cond {
		if i > 0 {
			out += " OR "
		}
		out += c
	}
	return out
}

func limitOf(n int) int {
	if n <= 0 || n > 500 {
		return 100
	}
	return n
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// memorySessions keeps the log in memory, for tests.
type memorySessions struct {
	mu         sync.Mutex
	sessions   map[string]TerminalSession
	transcript map[string][]byte
}

func newMemorySessions() *memorySessions {
	return &memorySessions{sessions: map[string]TerminalSession{}, transcript: map[string][]byte{}}
}

func (s *memorySessions) Start(ctx context.Context, t TerminalSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Started = t.Started.UTC().Truncate(time.Microsecond)
	s.sessions[t.ID] = t
	return nil
}

func (s *memorySessions) End(ctx context.Context, id string, at time.Time, reason string, in, out int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.sessions[id]
	if !ok || !t.Ended.IsZero() {
		return nil
	}
	t.Ended, t.Reason, t.In, t.Out = at.UTC().Truncate(time.Microsecond), reason, in, out
	s.sessions[id] = t
	return nil
}

func (s *memorySessions) Append(ctx context.Context, id string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.sessions[id]
	if !ok {
		return nil
	}
	kept := s.transcript[id]
	if room := maxTranscript - len(kept); len(data) > room {
		data = data[:max(room, 0)]
		t.Truncated = true
		s.sessions[id] = t
	}
	s.transcript[id] = append(kept, data...)
	return nil
}

func (s *memorySessions) Get(ctx context.Context, id string) (TerminalSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.sessions[id]
	if !ok {
		return t, store.ErrNotFound.New("what", id)
	}
	return t, nil
}

func (s *memorySessions) List(ctx context.Context, q sessionQuery) ([]TerminalSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []TerminalSession{}
	for _, t := range s.sessions {
		if !q.Before.IsZero() && !t.Started.Before(q.Before) {
			continue
		}
		if !q.All && !(q.Root && t.Kind == "root") && !slices.Contains(q.Accounts, t.Account) {
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	if n := limitOf(q.Limit); len(out) > n {
		out = out[:n]
	}
	return out, nil
}

func (s *memorySessions) Transcript(ctx context.Context, id string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.transcript[id]), nil
}

func (s *memorySessions) Interrupt(ctx context.Context, before time.Time) ([]TerminalSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var closed []TerminalSession
	at := before.UTC().Truncate(time.Microsecond)
	for id, t := range s.sessions {
		if t.Ended.IsZero() && t.Started.Before(before) {
			t.Ended, t.Reason = at, reasonInterrupted
			s.sessions[id] = t
			closed = append(closed, t)
		}
	}
	return closed, nil
}

func (s *memorySessions) Prune(ctx context.Context, before time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, t := range s.sessions {
		if !t.Ended.IsZero() && !t.Started.After(before) {
			delete(s.sessions, id)
			delete(s.transcript, id)
			n++
		}
	}
	return n, nil
}
