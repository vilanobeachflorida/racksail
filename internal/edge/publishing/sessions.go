package publishing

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

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Session is a person signed in to a publication with the panel's sign-in
// in front, which a cookie of the publication's host carries. It goes on
// only while what they signed in to the panel with does.
type Session struct {
	// Hash is the SHA-256 of the cookie's secret, in hex; the secret itself
	// is never kept.
	Hash        string
	Publication store.ID
	Actor       SessionActor
	Created     time.Time
	Expires     time.Time
}

// SessionActor is who signed in, as the panel's sign-in had them: the
// panel session they came with, so ending it ends this too.
type SessionActor struct {
	Type             auth.ActorType `json:"type"`
	ID               store.ID       `json:"id"`
	Name             string         `json:"name"`
	User             store.ID       `json:"user,omitempty"`
	UserName         string         `json:"userName,omitempty"`
	Impersonator     store.ID       `json:"impersonator,omitempty"`
	ImpersonatorName string         `json:"impersonatorName,omitempty"`
	Session          string         `json:"session,omitempty"`
}

// actorOf keeps what a session needs of an actor.
func actorOf(a *auth.Actor) SessionActor {
	return SessionActor{
		Type: a.Type, ID: a.ID, Name: a.Name, User: a.User, UserName: a.UserName,
		Impersonator: a.Impersonator, ImpersonatorName: a.ImpersonatorName, Session: a.SessionID,
	}
}

// actor rebuilds the actor a session was signed in as, with the grants
// given, as people reach the publication through the edge.
func (s SessionActor) actor(grants []auth.Grant) *auth.Actor {
	return &auth.Actor{
		Type: s.Type, ID: s.ID, Name: s.Name, User: s.User, UserName: s.UserName, Source: auth.SourceUI,
		Impersonator: s.Impersonator, ImpersonatorName: s.ImpersonatorName, SessionID: s.Session, Grants: grants,
	}
}

// Sessions keeps the sign-ins to publications.
type Sessions interface {
	Put(ctx context.Context, s Session) error
	// Get returns a session by its hash, store.ErrNotFound when there is
	// none.
	Get(ctx context.Context, hash string) (Session, error)
	Delete(ctx context.Context, hash string) error
	// DeletePublication ends every session of a publication.
	DeletePublication(ctx context.Context, publication store.ID) error
	// Prune deletes the sessions that expired by now, and the oldest ones
	// past max, and reports how many it deleted.
	Prune(ctx context.Context, now time.Time, max int) (int, error)
}

// MemorySessions keeps sessions in memory, for tests and tools.
type MemorySessions struct {
	mu sync.Mutex
	by map[string]Session
}

// NewMemorySessions returns sessions kept in memory.
func NewMemorySessions() *MemorySessions { return &MemorySessions{by: map[string]Session{}} }

// Put implements Sessions.
func (m *MemorySessions) Put(ctx context.Context, s Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.by[s.Hash] = s
	return nil
}

// Get implements Sessions.
func (m *MemorySessions) Get(ctx context.Context, hash string) (Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.by[hash]
	if !ok {
		return Session{}, store.ErrNotFound.New("what", "The sign-in")
	}
	return s, nil
}

// Delete implements Sessions.
func (m *MemorySessions) Delete(ctx context.Context, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.by, hash)
	return nil
}

// DeletePublication implements Sessions.
func (m *MemorySessions) DeletePublication(ctx context.Context, publication store.ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.by, func(_ string, s Session) bool { return s.Publication == publication })
	return nil
}

// Prune implements Sessions.
func (m *MemorySessions) Prune(ctx context.Context, now time.Time, max int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.by)
	maps.DeleteFunc(m.by, func(_ string, s Session) bool { return !s.Expires.After(now) })
	if over := len(m.by) - max; max > 0 && over > 0 {
		all := slices.SortedFunc(maps.Values(m.by), func(a, b Session) int { return a.Created.Compare(b.Created) })
		for _, s := range all[:over] {
			delete(m.by, s.Hash)
		}
	}
	return n - len(m.by), nil
}

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations returns the migrations of the sessions' table.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// MigrationOwner is the owner the sessions' migrations run under.
const MigrationOwner = "core.publishing"

// SQLSessions keeps sessions in the panel database, so a restarted panel
// doesn't sign everyone out of what it publishes.
type SQLSessions struct {
	db *store.DB
}

// NewSQLSessions returns sessions kept in the panel database, after
// bringing their table up to date.
func NewSQLSessions(ctx context.Context, db *store.DB) (*SQLSessions, error) {
	if err := db.Migrate(ctx, MigrationOwner, Migrations()); err != nil {
		return nil, err
	}
	return &SQLSessions{db: db}, nil
}

// Put implements Sessions.
func (q *SQLSessions) Put(ctx context.Context, s Session) error {
	actor, err := json.Marshal(s.Actor)
	if err != nil {
		return err
	}
	_, err = q.db.Exec(ctx, `INSERT INTO edge_sessions (hash, publication, actor, created, expires) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (hash) DO UPDATE SET publication = excluded.publication, actor = excluded.actor, created = excluded.created, expires = excluded.expires`,
		s.Hash, string(s.Publication), string(actor), store.FormatTime(s.Created), store.FormatTime(s.Expires))
	return err
}

// Get implements Sessions.
func (q *SQLSessions) Get(ctx context.Context, hash string) (Session, error) {
	var publication, actor, created, expires string
	err := q.db.Reader().QueryRowContext(ctx, `SELECT publication, actor, created, expires FROM edge_sessions WHERE hash = ?`, hash).
		Scan(&publication, &actor, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, store.ErrNotFound.New("what", "The sign-in")
	}
	if err != nil {
		return Session{}, err
	}
	s := Session{Hash: hash, Publication: store.ID(publication)}
	if err := json.Unmarshal([]byte(actor), &s.Actor); err != nil {
		return Session{}, err
	}
	if s.Created, err = store.ParseTime(created); err != nil {
		return Session{}, err
	}
	if s.Expires, err = store.ParseTime(expires); err != nil {
		return Session{}, err
	}
	return s, nil
}

// Delete implements Sessions.
func (q *SQLSessions) Delete(ctx context.Context, hash string) error {
	_, err := q.db.Exec(ctx, `DELETE FROM edge_sessions WHERE hash = ?`, hash)
	return err
}

// DeletePublication implements Sessions.
func (q *SQLSessions) DeletePublication(ctx context.Context, publication store.ID) error {
	_, err := q.db.Exec(ctx, `DELETE FROM edge_sessions WHERE publication = ?`, string(publication))
	return err
}

// Prune implements Sessions.
func (q *SQLSessions) Prune(ctx context.Context, now time.Time, max int) (int, error) {
	total := 0
	res, err := q.db.Exec(ctx, `DELETE FROM edge_sessions WHERE expires <= ?`, store.FormatTime(now))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	total += int(n)
	if max > 0 {
		res, err := q.db.Exec(ctx, `DELETE FROM edge_sessions WHERE hash IN (
			SELECT hash FROM edge_sessions ORDER BY created DESC LIMIT -1 OFFSET ?)`, max)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += int(n)
	}
	return total, nil
}
