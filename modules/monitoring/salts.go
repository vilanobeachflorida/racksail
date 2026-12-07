package monitoring

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// A day's salt is a file beside the module's other files rather than a row
// in the panel's database, which backups of the server copy whole: it
// stays on this server and goes once its day is over, so the visitor
// hashes a backup holds can't be tied to anyone.
const (
	saltsDir    = "salts"
	saltBytes   = 32
	saltPartial = ".salt-"
)

// saltDay matches the name of a day's salt.
var saltDay = lazyregexp.New(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// daySalts returns the salts of the days entries came on.
func (in *ingester) daySalts(dir string, entries []edge.AccessEntry) (map[string][]byte, error) {
	salts := map[string][]byte{}
	for _, e := range entries {
		day := e.Time.UTC().Format(time.DateOnly)
		if _, ok := salts[day]; ok {
			continue
		}
		salt, err := in.salt(dir, day)
		if err != nil {
			return nil, err
		}
		salts[day] = salt
	}
	return salts, nil
}

// salt returns a day's salt, making it the first time it is needed. A new
// salt is kept for the day only once it is safely on disk, so the day's
// visitors are told apart by the same one from start to end.
func (in *ingester) salt(dir, day string) ([]byte, error) {
	if dir == "" || !saltDay.MatchString(day) {
		return nil, fmt.Errorf("there is nowhere to keep the salt of %q", day)
	}
	in.saltMu.Lock()
	defer in.saltMu.Unlock()
	in.mu.Lock()
	salt, ok := in.salts[day]
	in.mu.Unlock()
	if ok {
		return salt, nil
	}
	p := filepath.Join(dir, saltsDir, day)
	salt, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if len(salt) != saltBytes {
		// A damaged salt is made anew: the day's visitors seen before count
		// again, which is better than counting none from then on.
		salt = make([]byte, saltBytes)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
		if err := writeSalt(p, salt); err != nil {
			return nil, fmt.Errorf("keeping the salt of %s: %w", day, err)
		}
	}
	in.mu.Lock()
	in.salts[day] = salt
	in.mu.Unlock()
	return salt, nil
}

// writeSalt keeps a salt only the panel reads, so a crash leaves it whole
// or not there at all.
func writeSalt(p string, salt []byte) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, saltPartial)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(salt)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// pruneSalts throws away the salts of the days before since, whose
// visitors are told apart no longer, and what a crash left of salts being
// written.
func (in *ingester) pruneSalts(dir, since string) error {
	if dir == "" {
		return nil
	}
	in.saltMu.Lock()
	defer in.saltMu.Unlock()
	in.mu.Lock()
	for day := range in.salts {
		if day < since {
			delete(in.salts, day)
		}
	}
	in.mu.Unlock()
	entries, err := os.ReadDir(filepath.Join(dir, saltsDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if (saltDay.MatchString(name) && name < since) || strings.HasPrefix(name, saltPartial) {
			if err := os.Remove(filepath.Join(dir, saltsDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// clearSalts throws away every salt.
func (in *ingester) clearSalts(dir string) error {
	if dir == "" {
		return nil
	}
	in.saltMu.Lock()
	defer in.saltMu.Unlock()
	in.mu.Lock()
	clear(in.salts)
	in.mu.Unlock()
	return os.RemoveAll(filepath.Join(dir, saltsDir))
}
