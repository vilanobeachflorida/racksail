//go:build linux

package linux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// As root, an SFTP login's folder is mounted in its jail, read-only when
// asked and never with set-ID programs, devices or programs to run, and
// comes off again.
func TestBindMounts(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("mounting needs root")
	}
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	write(t, root, "/srv/racksail/accounts/blog/www/index.html", "page")
	target := "/run/racksail-sftp/blog-designer/www"
	full := filepath.Join(root, target)
	if err := os.MkdirAll(full, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := b.Logins.Bind(ctx, "/srv/racksail/accounts/blog", "www", target, true); err != nil {
		t.Fatal(err)
	}
	defer b.Logins.Unbind(ctx, target)
	if ok, err := b.Logins.Bound(ctx, "/srv/racksail/accounts/blog", "www", target, true); err != nil || !ok {
		t.Errorf("bound = %v, %v", ok, err)
	}
	if ok, err := b.Logins.Bound(ctx, "/srv/racksail/accounts/blog", "www", target, false); err != nil || ok {
		t.Errorf("bound writable = %v, %v", ok, err)
	}
	if data, err := os.ReadFile(filepath.Join(full, "index.html")); err != nil || string(data) != "page" {
		t.Errorf("the jail shows %q, %v", data, err)
	}
	if err := os.WriteFile(filepath.Join(full, "planted"), []byte("x"), 0o644); !errors.Is(err, unix.EROFS) {
		t.Errorf("writing in a read-only jail = %v", err)
	}
	var st unix.Statfs_t
	if err := unix.Statfs(full, &st); err != nil {
		t.Fatal(err)
	}
	if want := int64(unix.ST_RDONLY | unix.ST_NOSUID | unix.ST_NODEV | unix.ST_NOEXEC); int64(st.Flags)&want != want {
		t.Errorf("mount flags = %#x", st.Flags)
	}
	if err := b.Logins.Unbind(ctx, target); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.Logins.Bound(ctx, "/srv/racksail/accounts/blog", "www", target, true); err != nil || ok {
		t.Errorf("bound once unmounted = %v, %v", ok, err)
	}
	// Nothing mounted is no error.
	if err := b.Logins.Unbind(ctx, target); err != nil {
		t.Errorf("unmounting again = %v", err)
	}
}
