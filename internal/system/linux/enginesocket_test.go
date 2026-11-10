package linux

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// socketRoot is a machine root short enough for the paths of engines'
// sockets below it to fit in a socket address, which macOS keeps to 104
// bytes.
func socketRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "rs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	return root
}

// listenEngine answers the engine API on a Unix socket below the root.
func listenEngine(t *testing.T, root, socket string, routes map[string]http.HandlerFunc) {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(root, socket))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: &fakeEngine{routes: routes, bodies: map[string][]byte{}}}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

// engineRoutes are what an engine answers to a ping: rootless or not, as
// Podman says it.
func engineRoutes(rootless bool) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /version": answer(map[string]any{"Version": "5.4.2", "ApiVersion": "1.41"}),
		"GET /info":    answer(map[string]any{"Containers": 1, "Rootless": rootless}),
	}
}

// socketBackend is a backend on a root with the server's Docker Engine and
// the rootless Podman of the account with the ID 20001 listening, whose
// files and processes all belong to whoever runs the test, as both root's
// and the account's.
func socketBackend(t *testing.T) (*containers, string) {
	t.Helper()
	root := socketRoot(t)
	for _, d := range []struct {
		path string
		perm os.FileMode
	}{{"run", 0o755}, {"run/user", 0o755}, {"run/user/20001", 0o700}, {"run/user/20001/podman", 0o755}} {
		if err := os.Mkdir(filepath.Join(root, d.path), d.perm); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(root, d.path), d.perm); err != nil {
			t.Fatal(err)
		}
	}
	listenEngine(t, root, "run/docker.sock", engineRoutes(false))
	listenEngine(t, root, "run/user/20001/podman/podman.sock", engineRoutes(true))
	b := NewWith(Options{Root: root, Runner: &fakeRunner{}, Systemd: &fakeSystemd{props: map[string]map[string]any{}}})
	c := b.Containers.(*containers)
	me := os.Getuid()
	c.ids = func(system.EngineRef) (int, int) { return me, me }
	return c, root
}

var acmeEngine = system.EngineRef{Runtime: system.RuntimePodman, User: "acme", UID: 20001}

func TestEnginesAnswerOnTheirOwnSockets(t *testing.T) {
	ctx := context.Background()
	c, _ := socketBackend(t)
	info, err := c.Ping(ctx, dockerRef)
	if err != nil || info.Rootless || info.Containers != 1 {
		t.Fatalf("Docker Engine: %+v, %v", info, err)
	}
	if info, err = c.Ping(ctx, acmeEngine); err != nil || !info.Rootless {
		t.Fatalf("the account's Podman: %+v, %v", info, err)
	}
	// Who listens is who the kernel says.
	conn, err := c.dialEngine(ctx, acmeEngine)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if uid, err := peerUID(conn); err != nil || uid != os.Getuid() {
		t.Errorf("the engine runs as %d: %v", uid, err)
	}
}

// An account owns its runtime directory, where its Podman listens, so it
// can put anything there: the agent reaches only the account's own engine,
// never through a link.
func TestAccountsCanNotRedirectTheirEngines(t *testing.T) {
	ctx := context.Background()
	me := os.Getuid()
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, c *containers, root string)
		want  string
	}{
		{"the socket is a link to the server's engine", func(t *testing.T, c *containers, root string) {
			sock := filepath.Join(root, "run/user/20001/podman/podman.sock")
			if err := os.Remove(sock); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../../../docker.sock", sock); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		{"its directory is a link", func(t *testing.T, c *containers, root string) {
			dir := filepath.Join(root, "run/user/20001/podman")
			if err := os.Rename(dir, dir+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../..", dir); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		{"the socket is a file", func(t *testing.T, c *containers, root string) {
			sock := filepath.Join(root, "run/user/20001/podman/podman.sock")
			if err := os.Remove(sock); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sock, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, "isn't a socket"},
		{"others may write in its directory", func(t *testing.T, c *containers, root string) {
			if err := os.Chmod(filepath.Join(root, "run/user/20001"), 0o777); err != nil {
				t.Fatal(err)
			}
		}, "written by others"},
		{"the socket isn't the account's", func(t *testing.T, c *containers, root string) {
			// Root owns what the test made; the account is someone else.
			c.ids = func(system.EngineRef) (int, int) { return me, me + 1 }
		}, "not to the engine's user"},
		{"a directory on the way is someone else's", func(t *testing.T, c *containers, root string) {
			c.ids = func(system.EngineRef) (int, int) { return me + 1, me + 2 }
		}, "could swap"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs, root := socketBackend(t)
			c.setup(t, cs, root)
			_, err := cs.Ping(ctx, acmeEngine)
			if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Ping = %v, want %q", err, c.want)
			}
			if _, err := cs.ListContainers(ctx, acmeEngine, nil); !errors.Is(err, system.ErrInvalid) {
				t.Errorf("listing its containers: %v", err)
			}
		})
	}
}

// Whoever listens on an engine's socket must run as the engine's user, as
// the kernel tells it once connected, so a socket swapped in after the way
// to it was checked, or a link followed there, reaches no other engine.
func TestEnginesListenedOnByOthersAreRefused(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		engine system.EngineRef
		// peer is who listens, given the engine's own user.
		peer func(owner int) int
	}{
		{"root listens on the account's socket", acmeEngine, func(int) int { return 0 }},
		{"another user listens on the account's socket", acmeEngine, func(owner int) int { return owner + 1 }},
		{"another user listens on the server's socket", dockerRef, func(owner int) int { return owner + 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs, _ := socketBackend(t)
			_, owner := cs.ids(c.engine)
			cs.peer = func(net.Conn) (int, error) { return c.peer(owner), nil }
			_, err := cs.Ping(ctx, c.engine)
			if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), "not as the engine's user") {
				t.Errorf("Ping = %v", err)
			}
			if _, err := cs.ListContainers(ctx, c.engine, nil); !errors.Is(err, system.ErrInvalid) {
				t.Errorf("listing its containers: %v", err)
			}
			if _, err := cs.Exec(ctx, c.engine, "web", system.ExecSpec{Cmd: []string{"sh"}}); !errors.Is(err, system.ErrInvalid) {
				t.Errorf("a shell in its container: %v", err)
			}
		})
	}
	// A peer that can't be told is no engine either.
	cs, _ := socketBackend(t)
	cs.peer = func(conn net.Conn) (int, error) { return -1, errors.New("no credentials") }
	if _, err := cs.Ping(ctx, acmeEngine); err == nil {
		t.Error("an engine whose user can't be told answered")
	}
}

func TestEnginesNotListeningAreStopped(t *testing.T) {
	ctx := context.Background()
	c, root := socketBackend(t)
	if err := os.Remove(filepath.Join(root, "run/user/20001/podman/podman.sock")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Ping(ctx, acmeEngine); !errors.Is(err, system.ErrEngineStopped) {
		t.Errorf("without its socket: %v", err)
	}
	// Without the user's runtime directory, as when it doesn't linger.
	if err := os.RemoveAll(filepath.Join(root, "run/user/20001")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Ping(ctx, acmeEngine); !errors.Is(err, system.ErrEngineStopped) {
		t.Errorf("without its runtime directory: %v", err)
	}
	// The server's Podman has no socket here.
	if _, err := c.Ping(ctx, system.EngineRef{Runtime: system.RuntimePodman}); !errors.Is(err, system.ErrEngineStopped) {
		t.Errorf("the server's Podman: %v", err)
	}
}

// An account's engine is reached with its user's ID, and only an
// account's: never in root's runtime directory.
func TestAccountEnginesNeedTheirAccountsID(t *testing.T) {
	ctx := context.Background()
	c, _ := socketBackend(t)
	for _, e := range []system.EngineRef{
		{Runtime: system.RuntimePodman, User: "acme"},
		{Runtime: system.RuntimePodman, User: "root"},
		{Runtime: system.RuntimePodman, User: "acme", UID: 1000},
	} {
		if _, err := c.Ping(ctx, e); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("%+v: %v", e, err)
		}
	}
}

// An engine behind an account's socket that doesn't say it runs rootless
// isn't the account's Podman, whatever else it says.
func TestAccountEnginesMustRunRootless(t *testing.T) {
	ctx := context.Background()
	b, _, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"GET /version": answer(map[string]any{"Version": "28.1.1", "ApiVersion": "1.49"}),
		"GET /info":    answer(map[string]any{"Containers": 9, "SecurityOptions": []string{"name=seccomp,profile=builtin", "name=cgroupns"}}),
	})
	if _, err := b.Containers.Ping(ctx, acmeEngine); !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), "rootless") {
		t.Errorf("an engine running as root behind an account's socket: %v", err)
	}
	info, err := b.Containers.Ping(ctx, dockerRef)
	if err != nil || info.Rootless {
		t.Errorf("the server's engine: %+v, %v", info, err)
	}
}

func TestRootlessSecurityOption(t *testing.T) {
	for o, want := range map[string]bool{
		"name=rootless":                           true,
		"name=seccomp,profile=builtin":            false,
		"name=seccomp,profile=/srv/rootless.json": false,
		"name=cgroupns":                           false,
	} {
		if rootlessOption(o) != want {
			t.Errorf("%s: %v", o, !want)
		}
	}
}
