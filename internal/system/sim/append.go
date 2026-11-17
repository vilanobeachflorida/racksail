package sim

import (
	"context"
	"io"
	"io/fs"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// AppendFrom implements system.Appender. What the reader gave before it
// failed is kept, as on a real disk.
func (f simFiles) AppendFrom(ctx context.Context, p string, r io.Reader, perm fs.FileMode, owner system.Owner) (int64, error) {
	p, err := cleanAbs(p)
	if err != nil {
		return 0, err
	}
	data, readErr := io.ReadAll(r)
	m := f.m
	if err := m.lock(ctx); err != nil {
		return 0, err
	}
	defer m.mu.Unlock()
	if err := m.record("files", "append", p); err != nil {
		return 0, err
	}
	if n, ok := m.files[p]; ok {
		if !n.mode.IsRegular() {
			return 0, invalid("%s isn't a regular file", p)
		}
		if err := m.writable(p); err != nil {
			return 0, err
		}
		n.data = append(n.data, data...)
		n.modTime = m.now()
	} else if err := m.writeFile(p, data, perm, owner); err != nil {
		return 0, err
	}
	return int64(len(data)), readErr
}
