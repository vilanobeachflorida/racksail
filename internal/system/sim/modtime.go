package sim

import (
	"time"
)

// SetModTime sets when a file of the machine was last modified, for
// simulated programs that keep a file's time as they change it, as image
// optimizers asked to preserve it do.
func (m *Machine) SetModTime(p string, t time.Time) error {
	p, err := cleanAbs(p)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.files[p]
	if !ok {
		return notFound(p)
	}
	n.modTime = t.UTC()
	m.changed()
	return nil
}
