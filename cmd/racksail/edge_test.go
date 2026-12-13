package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The edge takes the admin socket systemd passes in. The test plays systemd:
// it creates the socket and starts the edge, in a process of its own, with
// the socket as file descriptor 3 and LISTEN_FDS set, as socket activation
// does.
func TestEdgeTakesTheSocketSystemdPasses(t *testing.T) {
	if config := os.Getenv("RACKSAIL_TEST_EDGE_CONFIG"); config != "" {
		// systemd sets LISTEN_PID to the process it starts; this is that
		// process.
		os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
		root := newRootCommand()
		// Were the edge to create a socket of its own, it would be in own.
		own := filepath.Join(filepath.Dir(config), "own", "edge.sock")
		root.SetArgs([]string{"edge", "--config", config, "--state", filepath.Join(filepath.Dir(config), "state"), "--socket", own})
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := shortTemp(t)
	sock := filepath.Join(dir, "edge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	file, err := ln.(*net.UnixListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	own := filepath.Join(dir, "own", "edge.sock")
	config := filepath.Join(dir, "racksail.toml")
	toml := "[edge]\nhttp = \"127.0.0.1:0\"\nhttps = \"127.0.0.1:0\"\n[log]\nformat = \"text\"\n"
	if err := os.WriteFile(config, []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestEdgeTakesTheSocketSystemdPasses$")
	child.Env = append(os.Environ(), "RACKSAIL_TEST_EDGE_CONFIG="+config, "LISTEN_FDS=1", "XDG_DATA_HOME="+dir)
	child.ExtraFiles = []*os.File{file}
	output := &edgeOutput{up: make(chan struct{})}
	child.Stdout, child.Stderr = output, output
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		child.Wait()
		close(exited)
	}()
	defer func() {
		child.Process.Kill()
		<-exited
	}()
	// The child is the whole test binary, which can take seconds to start
	// on a busy machine, so the edge's answers are timed from when it says
	// it waits for routes, which it does on whichever socket it took.
	select {
	case <-output.up:
	case <-exited:
		t.Fatalf("the edge exited before it started:\n%s", output)
	case <-time.After(time.Minute):
		t.Fatalf("the edge never started:\n%s", output)
	}

	// Nobody accepts on this process's copy of the socket, so an edge that
	// ignored it would leave requests waiting; each attempt has a deadline.
	// The edge takes a while to start where the race detector slows it.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := edge.DialAdmin(sock)
	var routes []edge.Route
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		attempt, stop := context.WithTimeout(ctx, time.Second)
		routes, err = client.Routes(attempt)
		stop()
		if err == nil {
			break
		}
		if time.Since(start) > 45*time.Second {
			t.Fatalf("the edge never answered on the socket it was given: %v\n%s", err, output.String())
		}
	}
	if len(routes) != 0 {
		t.Errorf("a new edge has no routes: %+v", routes)
	}
	route := edge.Route{ID: "main", Hosts: []string{"example.test"}, Handler: edge.Handler{Type: edge.HandleRespond, Body: "hello"}}
	if err := client.SetRoutes(ctx, store.NewID("site"), []edge.Route{route}); err != nil {
		t.Fatal(err)
	}
	if routes, err = client.Routes(ctx); err != nil || len(routes) != 1 {
		t.Errorf("routes after setting one = %+v, %v", routes, err)
	}
	if _, err := os.Stat(filepath.Dir(own)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the edge made a socket of its own: %v", err)
	}
}

// edgeOutput keeps what the edge's process writes, and closes up once the
// edge logs that it waits for routes.
type edgeOutput struct {
	mu  sync.Mutex
	buf bytes.Buffer
	up  chan struct{}
}

func (o *edgeOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	seen := bytes.Contains(o.buf.Bytes(), []byte(edgeWaitingMessage))
	o.buf.Write(p)
	if !seen && bytes.Contains(o.buf.Bytes(), []byte(edgeWaitingMessage)) {
		close(o.up)
	}
	return len(p), nil
}

func (o *edgeOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

func TestEdgeCreatesItsOwnSocketWithoutSystemd(t *testing.T) {
	path := filepath.Join(shortTemp(t), "run", "edge.sock")
	ln, activated, err := adminListener(path, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if activated {
		t.Error("a socket the edge made isn't one systemd passed in")
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode()&fs.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Errorf("the socket = %v, %v", fi, err)
	}
}

// The edge serves the panel under its hostname through the socket systemd
// passes the panel when there is one, and through the panel's own port when
// there isn't, as for a panel started by hand or by units from before the
// socket, so the hostname keeps working either way.
func TestThePanelsRouteFollowsItsSocket(t *testing.T) {
	cfg := config.Default()
	cfg.Panel.Hostname = "panel.example.com"
	route, err := panelRoute(cfg, true, hostnameOf(cfg))
	if err != nil || route == nil {
		t.Fatalf("with the socket: %v, %v", route, err)
	}
	if up := route.Handler.Upstreams; len(up) != 1 || up[0].Network != "unix" || up[0].Address != system.PanelSocket {
		t.Errorf("with the socket the edge proxies to %+v", up)
	}
	if !route.Passive || route.Owner != edge.PanelOwner || !slices.Equal(route.Hosts, []string{"panel.example.com"}) {
		t.Errorf("the panel's route = %+v", route)
	}
	route, err = panelRoute(cfg, false, hostnameOf(cfg))
	if err != nil || route == nil {
		t.Fatalf("without the socket: %v, %v", route, err)
	}
	if up := route.Handler.Upstreams; len(up) != 1 || up[0].Network != "tcp" || up[0].Address != "127.0.0.1:8443" || !up[0].TLS {
		t.Errorf("without the socket the edge proxies to %+v", up)
	}
	// A panel without a hostname of its own is served at the server's
	// addresses, and without either it has no route.
	cfg.Panel.Hostname = "localhost"
	if hosts := hostnameOf(cfg); hosts != nil {
		t.Errorf("localhost is a hostname of the panel's own: %v", hosts)
	}
	route, err = panelRoute(cfg, true, []string{"203.0.113.10", "2001:db8::10"})
	if err != nil || route == nil || !slices.Equal(route.Hosts, []string{"203.0.113.10", "2001:db8::10"}) {
		t.Errorf("the panel's route at the server's addresses = %+v, %v", route, err)
	}
	if route, err := panelRoute(cfg, true, nil); route != nil || err != nil {
		t.Errorf("a panel with no hosts got a route: %+v, %v", route, err)
	}
}

func shortTemp(t *testing.T) string {
	t.Helper()
	// Unix socket paths are limited to about 100 bytes, so avoid t.TempDir.
	dir, err := os.MkdirTemp("", "rs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// childOutput is what the edge's process prints, which the test reads
// while the process may still be writing.
type childOutput struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *childOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *childOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}
