package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The agent only writes its audit trail; these read it back for the
// tests.

// AuditFilter narrows what Recent returns. Empty fields match everything.
type AuditFilter struct {
	Op     string
	Owner  store.ID
	Since  time.Time
	Failed bool
	Limit  int
}

func (f AuditFilter) matches(r AuditRecord) bool {
	return (f.Op == "" || f.Op == r.Op) && (f.Owner == "" || f.Owner == r.Owner) &&
		(f.Since.IsZero() || !r.Time.Before(f.Since)) && (!f.Failed || r.Failed())
}

// newestMatching returns the records that match, newest first, up to the
// filter's limit or 200.
func newestMatching(records []AuditRecord, f AuditFilter) []AuditRecord {
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	out := []AuditRecord{}
	for i := len(records) - 1; i >= 0 && len(out) < limit; i-- {
		if f.matches(records[i]) {
			out = append(out, records[i])
		}
	}
	return out
}

// Audit returns the runtime's audit trail, which the tests' runtimes keep
// in memory.
func (rt *Runtime) Audit() *MemoryAudit { return rt.audit.(*MemoryAudit) }

// Recent returns the records kept that match, newest first.
func (m *MemoryAudit) Recent(f AuditFilter) ([]AuditRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return newestMatching(m.records, f), nil
}

// Recent returns the records in the trail and the file before it that
// match, newest first.
func (a *FileAudit) Recent(f AuditFilter) ([]AuditRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var all []AuditRecord
	for _, p := range []string{a.path + ".1", a.path} {
		records, err := readAuditFile(p)
		if err != nil {
			return nil, err
		}
		all = append(all, records...)
	}
	return newestMatching(all, f), nil
}

func readAuditFile(p string) ([]AuditRecord, error) {
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []AuditRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r AuditRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	return out, sc.Err()
}
