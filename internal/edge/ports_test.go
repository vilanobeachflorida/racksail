package edge

import (
	"context"
	"net"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Ports the edge picks for itself are free over UDP too, where HTTP/3
// serves, and a port someone takes before Caddy binds it has the edge pick
// others rather than fail to start, as on a busy machine.
func TestPickedPortsTakenMeanwhileArePickedAgain(t *testing.T) {
	ctx := context.Background()
	quic, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer quic.Close()
	taken := quic.LocalAddr().String()
	free, err := resolveAddr("127.0.0.1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	for range 50 {
		addr, err := resolveAddr("127.0.0.1:0", true)
		if err != nil {
			t.Fatal(err)
		}
		if addr == taken {
			t.Fatalf("picked %s, whose UDP is taken", addr)
		}
	}
	if addr, err := resolveAddr("127.0.0.1:8443", true); err != nil || addr != "127.0.0.1:8443" {
		t.Errorf("a port set = %s, %v", addr, err)
	}

	// The HTTPS port is taken over UDP after it was picked.
	te := startEdge(t, Options{Dev: true}, func(e *Edge) { e.httpAddr, e.httpsAddr = free, taken })
	owner := store.NewID("site")
	if err := te.admin.SetRoutes(ctx, owner, []Route{{ID: "main", Hosts: []string{"busy.test"}, Handler: Handler{Type: HandleRespond, Body: "served"}}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	if _, https := te.Addrs(); https == taken {
		t.Fatalf("the edge kept %s, whose UDP is taken", https)
	}
	if _, b := get(t, te.client(t), "https://busy.test/"); b != "served" {
		t.Errorf("body = %q", b)
	}

	// Ports set in the options are never traded for others.
	te.stop()
	fixed := startEdge(t, Options{Dev: true, HTTP: free, HTTPS: taken})
	if err := fixed.startCaddy(true); err == nil {
		fixed.stopCaddy()
		t.Fatal("the edge started on a port whose UDP is taken")
	}
	if http, https := fixed.Addrs(); http != free || https != taken {
		t.Errorf("addresses = %s, %s, want those set", http, https)
	}
}
