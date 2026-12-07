package sim

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// simBeneath is the simulated view of the files below a root. Nothing in
// the simulated filesystem ever follows a link, so a path that passes
// through one doesn't exist there; the view refuses such paths outright, as
// the real one does.
type simBeneath struct {
	f           simFiles
	root, limit string
	// as is the user the view reads for, nil for root.
	as *reader
}

// Beneath implements system.Files.
func (f simFiles) Beneath(root string) system.Files { return simBeneath{f: f, root: root, limit: root} }

// Beneath implements system.Files.
func (b simBeneath) Beneath(root string) system.Files {
	return simBeneath{f: b.f, root: b.root, limit: root, as: b.as}
}

// ReadingAs implements system.ReadsAs, checking from the view's root as
// its caller gave it, as on a server.
func (b simBeneath) ReadingAs(uid, gid int) system.Files {
	return simBeneath{f: b.f, root: b.root, limit: b.limit, as: &reader{uid: uid, gid: gid, from: b.limit}}
}

// reader is the user a view reads for, as system.ReadingAs describes, and
// from where its checks apply.
type reader struct {
	uid, gid int
	from     string
}

// allows checks that the reader may do what want asks with what is at p.
// What isn't there fails as it would for root. The caller holds m.mu.
func (r *reader) allows(m *Machine, p string, want fs.FileMode) error {
	if r == nil || !isUnder(p, r.from) {
		return nil
	}
	n, ok := m.files[p]
	if !ok || m.info(p, n).Allows(r.uid, r.gid, want) {
		return nil
	}
	what := "read"
	if want == system.AccessExecute {
		what = "search"
	}
	return fmt.Errorf("user %d may not %s %s: %w", r.uid, what, p, system.ErrDenied)
}

// reaches checks that the reader may search every directory p is looked
// up in on the way from top, which is where the walk to it starts. The
// caller holds m.mu.
func (r *reader) reaches(m *Machine, top, p string) error {
	if r == nil || p == top {
		return nil
	}
	for dir := path.Dir(p); ; dir = path.Dir(dir) {
		if err := r.allows(m, dir, system.AccessExecute); err != nil {
			return err
		}
		if dir == top || dir == "/" {
			return nil
		}
	}
}

// check refuses paths outside the view and paths that pass through a link
// below the root and, for a view reading for a user, a path the user may
// not reach, or may not do with what want asks.
func (b simBeneath) check(ctx context.Context, p string, want fs.FileMode) error {
	p, err := cleanAbs(p)
	if err != nil {
		return err
	}
	if !isUnder(p, b.limit) || !isUnder(b.limit, b.root) {
		return invalid("%s is outside %s", p, b.limit)
	}
	m := b.f.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	for dir := path.Dir(p); dir != b.root && isUnder(dir, b.root) && dir != "/"; dir = path.Dir(dir) {
		if n, ok := m.files[dir]; ok && n.mode&fs.ModeSymlink != 0 {
			return invalid("%s is a symbolic link, which isn't followed here", dir)
		}
	}
	if err := b.as.reaches(m, b.root, p); err != nil {
		return err
	}
	if want != 0 {
		return b.as.allows(m, p, want)
	}
	return nil
}

func (b simBeneath) Stat(ctx context.Context, p string) (system.FileInfo, error) {
	if err := b.check(ctx, p, 0); err != nil {
		return system.FileInfo{}, err
	}
	return b.f.Stat(ctx, p)
}

func (b simBeneath) ReadFile(ctx context.Context, p string, max int64) ([]byte, error) {
	if err := b.check(ctx, p, system.AccessRead); err != nil {
		return nil, err
	}
	return b.f.ReadFile(ctx, p, max)
}

func (b simBeneath) WriteFile(ctx context.Context, p string, data []byte, perm fs.FileMode, owner system.Owner) error {
	if err := b.check(ctx, p, 0); err != nil {
		return err
	}
	return b.f.WriteFile(ctx, p, data, perm, owner)
}

func (b simBeneath) WriteFrom(ctx context.Context, p string, r io.Reader, perm fs.FileMode, owner system.Owner) error {
	if err := b.check(ctx, p, 0); err != nil {
		return err
	}
	return b.f.WriteFrom(ctx, p, r, perm, owner)
}

func (b simBeneath) Open(ctx context.Context, p string) (io.ReadCloser, error) {
	if err := b.check(ctx, p, system.AccessRead); err != nil {
		return nil, err
	}
	return b.f.Open(ctx, p)
}

func (b simBeneath) OpenRandom(ctx context.Context, p string) (system.RandomReader, error) {
	if err := b.check(ctx, p, system.AccessRead); err != nil {
		return nil, err
	}
	return b.f.OpenRandom(ctx, p)
}

func (b simBeneath) OpenTree(ctx context.Context, dir string) (system.Tree, error) {
	if err := b.check(ctx, dir, 0); err != nil {
		return nil, err
	}
	// Nor is the directory itself a link followed, as on a server; the
	// root is resolved as usual.
	if dir, err := cleanAbs(dir); err == nil && dir != b.root {
		m := b.f.m
		if err := m.lock(ctx); err != nil {
			return nil, err
		}
		n, ok := m.files[dir]
		m.mu.Unlock()
		if ok && n.mode&fs.ModeSymlink != 0 {
			return nil, invalid("%s is a symbolic link, which isn't followed here", dir)
		}
	}
	t, err := b.f.openTree(ctx, dir)
	if err != nil {
		return nil, err
	}
	t.as = b.as
	return t, nil
}

func (b simBeneath) Mkdir(ctx context.Context, p string, perm fs.FileMode, owner system.Owner) error {
	if err := b.check(ctx, p, 0); err != nil {
		return err
	}
	return b.f.Mkdir(ctx, p, perm, owner)
}

func (b simBeneath) ReadDir(ctx context.Context, p string) ([]system.FileInfo, error) {
	if err := b.check(ctx, p, system.AccessRead|system.AccessExecute); err != nil {
		return nil, err
	}
	return b.f.ReadDir(ctx, p)
}

func (b simBeneath) Remove(ctx context.Context, p string) error {
	if err := b.check(ctx, p, 0); err != nil {
		return err
	}
	return b.f.Remove(ctx, p)
}

func (b simBeneath) RemoveAll(ctx context.Context, p string) error {
	if err := b.check(ctx, p, 0); err != nil {
		return err
	}
	return b.f.RemoveAll(ctx, p)
}

func (b simBeneath) Rename(ctx context.Context, from, to string) error {
	if err := b.check(ctx, from, 0); err != nil {
		return err
	}
	if err := b.check(ctx, to, 0); err != nil {
		return err
	}
	return b.f.Rename(ctx, from, to)
}

func (b simBeneath) Symlink(ctx context.Context, target, p string) error {
	if err := b.check(ctx, p, 0); err != nil {
		return err
	}
	return b.f.Symlink(ctx, target, p)
}

func (b simBeneath) Chown(ctx context.Context, p string, owner system.Owner) error {
	if err := b.check(ctx, p, 0); err != nil {
		return err
	}
	return b.f.Chown(ctx, p, owner)
}

func (b simBeneath) Chmod(ctx context.Context, p string, perm fs.FileMode) error {
	if err := b.check(ctx, p, 0); err != nil {
		return err
	}
	return b.f.Chmod(ctx, p, perm)
}
