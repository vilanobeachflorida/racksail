package linux

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/fcgi"
	"os"
	"path/filepath"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The probe answers only from a socket of the request's owner: a link to
// another socket, or a socket of someone else, is refused, and a socket
// nothing listens on is reported as not found.
func TestProbeFastCGI(t *testing.T) {
	ctx := context.Background()
	// Socket paths are limited to about 100 bytes, which t.TempDir's
	// aren't on every system.
	root, err := os.MkdirTemp("", "rs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	uid, gid := os.Getuid(), os.Getgid()
	write(t, root, "/etc/passwd", fmt.Sprintf("root:x:0:0:root:/root:/bin/bash\nacme:x:%d:%d::/srv/racksail/accounts/acme:/usr/sbin/nologin\nother:x:%d:%d::/srv:/usr/sbin/nologin\n", uid, gid, uid+1, gid))
	write(t, root, "/etc/group", fmt.Sprintf("root:x:0:\nacme:x:%d:\n", gid))
	dir := filepath.Join(root, "run", "s")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "status.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go fcgi.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pool":"acme-blog","active processes":1}`))
	}))
	b := NewWith(Options{Root: root, Runner: &fakeRunner{}})
	resp, err := b.Probe.FastCGI(ctx, system.FastCGIRequest{Socket: "/run/s/status.sock", Owner: "acme", Params: map[string]string{"SCRIPT_NAME": "/fpm-status"}})
	if err != nil || resp.Status != 200 || string(resp.Body) != `{"pool":"acme-blog","active processes":1}` {
		t.Fatalf("status = %+v, %v", resp, err)
	}
	if _, err := b.Probe.FastCGI(ctx, system.FastCGIRequest{Socket: "/run/s/status.sock", Owner: "other"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("someone else's socket = %v", err)
	}
	if err := os.Symlink(filepath.Join(dir, "status.sock"), filepath.Join(dir, "php.sock")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Probe.FastCGI(ctx, system.FastCGIRequest{Socket: "/run/s/php.sock", Owner: "acme"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a link to a socket = %v", err)
	}
	if _, err := b.Probe.FastCGI(ctx, system.FastCGIRequest{Socket: "/run/s/gone.sock", Owner: "acme"}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a socket that isn't there = %v", err)
	}
	if _, err := b.Probe.FastCGI(ctx, system.FastCGIRequest{Socket: "/run/s/status.sock", Owner: "nobody"}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("an owner who doesn't exist = %v", err)
	}
}
