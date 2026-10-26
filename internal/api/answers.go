package api

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Requests with an Idempotency-Key that don't go through the change
// pipeline, such as canceling a job or dismissing an inbox item, are
// answered again as the first request with the key was, for a day: the key
// is claimed before anything is read for the request, so a retry gets the
// first answer whatever became since of what it was about, as a job no
// longer kept or an item already brought back.

// AnswerWindow is how long the answer of a keyed request is kept.
const AnswerWindow = 24 * time.Hour

// answerReservation is how long a key claimed by a request still being
// answered holds; past it, as after a stop part way, the key is free again.
const answerReservation = 5 * time.Minute

// maxAnswers caps the answers kept, the oldest going first.
const maxAnswers = 100_000

// Answers keeps the answers of keyed requests that don't go through the
// change pipeline.
type Answers interface {
	// Reserve claims a key for a request, or returns the body the request
	// that claimed it first answered with. busy says that request is still
	// being answered.
	Reserve(ctx context.Context, key string, now time.Time) (earlier json.RawMessage, busy bool, err error)
	// Settle records the body a request answered with; nil releases the
	// key, so a retry after a failure runs again.
	Settle(ctx context.Context, key string, body json.RawMessage, now time.Time) error
}

// KeyedParams are the dryRun parameter and the Idempotency-Key header of an
// operation that changes something outside the change pipeline, as
// ChangeParams are of one that goes through it.
type KeyedParams struct {
	DryRun         bool   `query:"dryRun" doc:"Check the request, who may make it included, without changing or sending anything"`
	IdempotencyKey string `header:"Idempotency-Key" maxLength:"128" doc:"Any unique string; a repeat with the same key answers as the first request did, for a day"`
}

// Keyed answers a request that changes something outside the change
// pipeline with its Idempotency-Key, as the API's own such operations do:
// with the first request's answer again, for a day, or with what run
// answers. It is for the operations extensions add; outside a request of
// the API, it only runs.
func Keyed[T any](ctx context.Context, operation string, params KeyedParams, run func() (*T, error)) (*T, error) {
	s, ok := serverOf(ctx)
	if !ok {
		return run()
	}
	return keyedAnswer(ctx, s, operation, ChangeParams(params), run)
}

// keyedAnswer answers a request with its Idempotency-Key: the answer of
// the first request with the key by the same actor to the same operation,
// or what run answers, which is kept for a retry. Dry runs and requests
// without a key always run.
func keyedAnswer[T any](ctx context.Context, s *Server, operation string, params ChangeParams, run func() (*T, error)) (*T, error) {
	if params.DryRun || params.IdempotencyKey == "" {
		return run()
	}
	actor, err := Actor(ctx)
	if err != nil {
		return nil, err
	}
	key := operation + "\x00" + actor.String() + "\x00" + params.IdempotencyKey
	earlier, busy, err := s.opts.Answers.Reserve(ctx, key, s.opts.Now())
	switch {
	case err != nil:
		return nil, err
	case busy:
		return nil, changeset.ErrDuplicateRequest.New()
	case earlier != nil:
		out := new(T)
		if err := json.Unmarshal(earlier, out); err != nil {
			return nil, err
		}
		return out, nil
	}
	out, err := run()
	settle := context.WithoutCancel(ctx)
	if err != nil {
		if err := s.opts.Answers.Settle(settle, key, nil, s.opts.Now()); err != nil {
			s.opts.Log.Warn("releasing an idempotency key", "error", err)
		}
		return nil, err
	}
	body, err := json.Marshal(out)
	if err == nil {
		err = s.opts.Answers.Settle(settle, key, body, s.opts.Now())
	}
	if err != nil {
		s.opts.Log.Warn("keeping the answer of a request with an idempotency key", "error", err)
	}
	return out, nil
}

// memoryAnswers keeps answers in memory, for panels kept in memory and
// tests.
type memoryAnswers struct {
	mu   sync.Mutex
	keys map[string]memoryAnswer
}

type memoryAnswer struct {
	body json.RawMessage
	at   time.Time
}

// NewMemoryAnswers returns answers kept in memory.
func NewMemoryAnswers() Answers { return &memoryAnswers{keys: map[string]memoryAnswer{}} }

func (m *memoryAnswers) Reserve(ctx context.Context, key string, now time.Time) (json.RawMessage, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.keys[key]; ok && now.Sub(a.at) <= AnswerWindow {
		if a.body != nil {
			return a.body, false, nil
		}
		if now.Sub(a.at) <= answerReservation {
			return nil, true, nil
		}
	}
	m.prune(now)
	m.keys[key] = memoryAnswer{at: now}
	return nil, false, nil
}

func (m *memoryAnswers) Settle(ctx context.Context, key string, body json.RawMessage, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if body == nil {
		delete(m.keys, key)
		return nil
	}
	m.keys[key] = memoryAnswer{body: body, at: now}
	return nil
}

// prune drops answers past the window, and the oldest beyond the cap.
func (m *memoryAnswers) prune(now time.Time) {
	for key, a := range m.keys {
		if now.Sub(a.at) > AnswerWindow {
			delete(m.keys, key)
		}
	}
	for len(m.keys) >= maxAnswers {
		oldest, at := "", now
		for key, a := range m.keys {
			if !a.at.After(at) {
				oldest, at = key, a.at
			}
		}
		delete(m.keys, oldest)
	}
}

//go:embed migrations/*.sql
var answerMigrations embed.FS

// AnswersMigrationOwner is the owner the answers' migrations run under.
const AnswersMigrationOwner = "core.answers"

// AnswersMigrations returns the migrations of the answers' table.
func AnswersMigrations() fs.FS {
	sub, err := fs.Sub(answerMigrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// sqlAnswers keeps answers in the panel database, so a retry gets the first
// answer after the panel restarts too.
type sqlAnswers struct {
	db *store.DB
}

// NewSQLAnswers returns answers kept in the panel database, after bringing
// their table up to date.
func NewSQLAnswers(ctx context.Context, db *store.DB) (Answers, error) {
	if err := db.Migrate(ctx, AnswersMigrationOwner, AnswersMigrations()); err != nil {
		return nil, err
	}
	return &sqlAnswers{db: db}, nil
}

func (s *sqlAnswers) Reserve(ctx context.Context, key string, now time.Time) (json.RawMessage, bool, error) {
	var earlier json.RawMessage
	var busy bool
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		var body sql.NullString
		var when string
		err := tx.QueryRowContext(ctx, `SELECT body, time FROM answers WHERE key = ?`, key).Scan(&body, &when)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			at, err := store.ParseTime(when)
			if err != nil {
				return err
			}
			if now.Sub(at) <= AnswerWindow {
				if body.Valid {
					earlier = json.RawMessage(body.String)
					return nil
				}
				if now.Sub(at) <= answerReservation {
					busy = true
					return nil
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM answers WHERE time < ?`, store.FormatTime(now.Add(-AnswerWindow))); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM answers WHERE key IN (
			SELECT key FROM answers ORDER BY time DESC LIMIT -1 OFFSET ?)`, maxAnswers-1); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO answers (key, body, time) VALUES (?, NULL, ?)
			ON CONFLICT (key) DO UPDATE SET body = NULL, time = excluded.time`, key, store.FormatTime(now))
		return err
	})
	return earlier, busy, err
}

func (s *sqlAnswers) Settle(ctx context.Context, key string, body json.RawMessage, now time.Time) error {
	if body == nil {
		_, err := s.db.Exec(ctx, `DELETE FROM answers WHERE key = ?`, key)
		return err
	}
	_, err := s.db.Exec(ctx, `INSERT INTO answers (key, body, time) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET body = excluded.body, time = excluded.time`, key, string(body), store.FormatTime(now))
	return err
}
