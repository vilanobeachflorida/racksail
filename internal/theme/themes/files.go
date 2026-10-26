package themes

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"io/fs"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Files keeps the files of theme packages by the SHA-256 of their
// contents, so a theme names its files without holding them, and the same
// file uploaded twice is kept once. Each file records when a theme last
// used it, or it was uploaded, so the files no theme uses go after a while.
type Files interface {
	// Put keeps a file and returns its hash; keeping it again marks it as
	// used now.
	Put(ctx context.Context, data []byte, now time.Time) (string, error)
	// Get returns a file by its hash, or store.ErrNotFound.
	Get(ctx context.Context, hash string) ([]byte, error)
	// Has reports which of the hashes are kept.
	Has(ctx context.Context, hashes []string) (map[string]bool, error)
	// Seen marks files as used now.
	Seen(ctx context.Context, hashes []string, now time.Time) error
	// Forget removes the files last used before a time, and says how many.
	Forget(ctx context.Context, before time.Time) (int, error)
}

// Hash is the name a file is kept by.
func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// memoryFiles keeps files in memory, for panels kept in memory and tests.
type memoryFiles struct {
	mu    sync.Mutex
	files map[string]memoryFile
}

type memoryFile struct {
	data []byte
	seen time.Time
}

// NewMemoryFiles returns files kept in memory.
func NewMemoryFiles() Files { return &memoryFiles{files: map[string]memoryFile{}} }

func (m *memoryFiles) Put(ctx context.Context, data []byte, now time.Time) (string, error) {
	hash := Hash(data)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[hash] = memoryFile{data: append([]byte(nil), data...), seen: now}
	return hash, nil
}

func (m *memoryFiles) Get(ctx context.Context, hash string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[hash]
	if !ok {
		return nil, store.ErrNotFound.New("what", "The theme file "+hash)
	}
	return f.data, nil
}

func (m *memoryFiles) Has(ctx context.Context, hashes []string) (map[string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]bool{}
	for _, h := range hashes {
		_, out[h] = m.files[h]
	}
	return out, nil
}

func (m *memoryFiles) Seen(ctx context.Context, hashes []string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, h := range hashes {
		if f, ok := m.files[h]; ok {
			f.seen = now
			m.files[h] = f
		}
	}
	return nil
}

func (m *memoryFiles) Forget(ctx context.Context, before time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for h, f := range m.files {
		if f.seen.Before(before) {
			delete(m.files, h)
			n++
		}
	}
	return n, nil
}

//go:embed migrations/*.sql
var migrations embed.FS

// MigrationOwner is the owner the theme files' migrations run under.
const MigrationOwner = "core.themes"

// Migrations returns the migrations of the theme files' table.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// sqlFiles keeps files in the panel database.
type sqlFiles struct {
	db *store.DB
}

// NewSQLFiles returns files kept in the panel database, after bringing
// their table up to date.
func NewSQLFiles(ctx context.Context, db *store.DB) (Files, error) {
	if err := db.Migrate(ctx, MigrationOwner, Migrations()); err != nil {
		return nil, err
	}
	return &sqlFiles{db: db}, nil
}

func (s *sqlFiles) Put(ctx context.Context, data []byte, now time.Time) (string, error) {
	hash := Hash(data)
	_, err := s.db.Exec(ctx, `INSERT INTO theme_files (hash, data, seen) VALUES (?, ?, ?)
		ON CONFLICT (hash) DO UPDATE SET seen = excluded.seen`, hash, data, store.FormatTime(now))
	return hash, err
}

func (s *sqlFiles) Get(ctx context.Context, hash string) ([]byte, error) {
	var data []byte
	err := s.db.Reader().QueryRowContext(ctx, `SELECT data FROM theme_files WHERE hash = ?`, hash).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound.New("what", "The theme file "+hash)
	}
	return data, err
}

func (s *sqlFiles) Has(ctx context.Context, hashes []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, h := range hashes {
		var one int
		err := s.db.Reader().QueryRowContext(ctx, `SELECT 1 FROM theme_files WHERE hash = ?`, h).Scan(&one)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			out[h] = false
		case err != nil:
			return nil, err
		default:
			out[h] = true
		}
	}
	return out, nil
}

func (s *sqlFiles) Seen(ctx context.Context, hashes []string, now time.Time) error {
	if len(hashes) == 0 {
		return nil
	}
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		for _, h := range hashes {
			if _, err := tx.ExecContext(ctx, `UPDATE theme_files SET seen = ? WHERE hash = ?`, store.FormatTime(now), h); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *sqlFiles) Forget(ctx context.Context, before time.Time) (int, error) {
	res, err := s.db.Exec(ctx, `DELETE FROM theme_files WHERE seen < ?`, store.FormatTime(before))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
