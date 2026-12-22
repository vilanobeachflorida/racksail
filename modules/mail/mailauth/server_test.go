package mailauth

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// running is the service on sockets of its own, and what it ended with.
type running struct {
	dir, state string
	stop       context.CancelFunc
	ended      chan error
}

func serveOn(t *testing.T, opts Options, names ...string) *running {
	t.Helper()
	// A socket's path fits in 104 bytes here, which a test's own directory
	// may not leave room for.
	dir, err := os.MkdirTemp("/tmp", "rma")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	opts.Listeners = map[string]net.Listener{}
	for _, name := range names {
		l, err := net.Listen("unix", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		opts.Listeners[name] = l
	}
	opts.StateDir, opts.Log = t.TempDir(), slog.New(slog.DiscardHandler)
	ctx, stop := context.WithCancel(context.Background())
	r := &running{dir: dir, state: opts.StateDir, stop: stop, ended: make(chan error, 1)}
	go func() { r.ended <- Serve(ctx, opts) }()
	t.Cleanup(stop)
	return r
}

func (r *running) connect(t *testing.T, name string) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", filepath.Join(r.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// ends fails the test unless the service ends well before systemd, which
// gives it half a minute, would kill it.
func (r *running) ends(t *testing.T) {
	t.Helper()
	select {
	case err := <-r.ended:
		if err != nil {
			t.Errorf("the service ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the service was still running after five seconds")
	}
}

// Postfix keeps its connections open between its questions. The service
// answers what it was asked and then stops all the same.
func TestServiceStopsWithConnectionsOpen(t *testing.T) {
	data, _ := fixture(t)
	r := serveOn(t, Options{DataDir: data}, SocketMaps, SocketPolicy, SocketReports, SocketCyrusSASL)
	maps := r.connect(t, SocketMaps)
	if _, err := io.WriteString(maps, Netstring("domains example.com")); err != nil {
		t.Fatal(err)
	}
	if answer, err := ReadNetstring(bufio.NewReader(maps)); err != nil || answer == "" {
		t.Fatalf("a lookup got %q, %v", answer, err)
	}
	r.connect(t, SocketPolicy)
	r.connect(t, SocketCyrusSASL)
	if hello, err := bufio.NewReader(r.connect(t, SocketReports)).ReadString('\n'); err != nil {
		t.Fatalf("the report collector said %q, %v", hello, err)
	}
	r.stop()
	r.ends(t)
	if _, err := os.Stat(StatsFile(r.state)); err != nil {
		t.Errorf("the counters weren't written: %v", err)
	}
}

// An update of Racksail puts another binary where the service's was. The
// service ends, so systemd starts it from that one, and until then it goes
// on, whatever else changes about the file.
func TestServiceEndsOnceItsBinaryIsReplaced(t *testing.T) {
	data, _ := fixture(t)
	binary := filepath.Join(t.TempDir(), "racksail")
	if err := os.WriteFile(binary, []byte("one"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := serveOn(t, Options{DataDir: data, Program: binary, StatsEvery: 10 * time.Millisecond}, SocketMaps)
	r.connect(t, SocketMaps)
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(binary, later, later); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-r.ended:
		t.Fatalf("the service ended by itself: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := os.WriteFile(binary+".new", []byte("two"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(binary+".new", binary); err != nil {
		t.Fatal(err)
	}
	r.ends(t)
}
