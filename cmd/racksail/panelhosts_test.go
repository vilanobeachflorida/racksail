package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// fakePanelEdge records the panel's routes and how it serves itself, and
// hands out the certificates it was given.
type fakePanelEdge struct {
	mu     sync.Mutex
	routes []*edge.Route
	tls    edge.PanelTLS
	certs  map[string]edge.ExportedCertificate
	fail   error
}

func (f *fakePanelEdge) SetPanelTLS(_ context.Context, t edge.PanelTLS) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tls = t
	return nil
}

func (f *fakePanelEdge) SetPanel(_ context.Context, route *edge.Route) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append(f.routes, route)
	return nil
}

func (f *fakePanelEdge) ExportCertificate(_ context.Context, subject string) (edge.ExportedCertificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return edge.ExportedCertificate{}, f.fail
	}
	out, ok := f.certs[subject]
	if !ok {
		return edge.ExportedCertificate{}, fs.ErrNotExist
	}
	return out, nil
}

// exported makes a certificate for hosts as the edge hands one out.
func exported(t *testing.T, hosts ...string) edge.ExportedCertificate {
	t.Helper()
	dir := t.TempDir()
	if _, err := api.PanelCertificate(dir, hosts, time.Now()); err != nil {
		t.Fatal(err)
	}
	chain, err := os.ReadFile(filepath.Join(dir, "panel.crt"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(dir, "panel.key"))
	if err != nil {
		t.Fatal(err)
	}
	return edge.ExportedCertificate{Certificate: string(chain), Key: string(key)}
}

// localConn is a connection that arrived at an address of the server.
type localConn struct {
	net.Conn
	local net.Addr
}

func (c localConn) LocalAddr() net.Addr { return c.local }

func arrivedAt(addr string) net.Conn {
	return localConn{local: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(addr))}
}

// documented counts the addresses set aside for documentation as public,
// which system.PublicAddress doesn't, so they stand in for real ones.
func documented(a netip.Addr) bool {
	return a.IsGlobalUnicast() && !a.IsPrivate()
}

func address(ip, public string, role capabilities.AddressRole) capabilities.NetworkAddress {
	a := capabilities.NetworkAddress{IP: netip.MustParseAddr(ip), Role: role}
	if public != "" {
		a.Public = netip.MustParseAddr(public)
	}
	return a
}

// The edge serves the panel at the server's shared public addresses, the
// one NAT maps a private address to included, and the panel's port serves
// the certificates the edge keeps for them, chosen by the address a
// connection arrives at, since clients send no name for an address.
func TestThePanelIsServedAtTheServersAddresses(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.Panel.Hostname = "panel.example.com"
	fake := &fakePanelEdge{certs: map[string]edge.ExportedCertificate{
		"203.0.113.10":      exported(t, "203.0.113.10"),
		"198.51.100.20":     exported(t, "198.51.100.20"),
		"panel.example.com": exported(t, "panel.example.com"),
	}}
	addrs := []capabilities.NetworkAddress{
		address("203.0.113.10", "", capabilities.AddressShared),
		address("10.0.0.5", "198.51.100.20", capabilities.AddressShared),
		address("192.168.1.10", "", capabilities.AddressShared),
	}
	var readErr error
	p := newPanelHosts(cfg, true, fake, func(context.Context) ([]capabilities.NetworkAddress, error) {
		return addrs, readErr
	}, documented, slog.New(slog.DiscardHandler))
	own := exported(t, "localhost", "panel.example.com")
	ownPair, err := tls.X509KeyPair([]byte(own.Certificate), []byte(own.Key))
	if err != nil {
		t.Fatal(err)
	}
	conf := p.tlsConfig(ownPair)
	if len(conf.Certificates) != 0 || conf.GetCertificate == nil {
		t.Fatal("the panel's port must choose its certificate for clients that send no name too")
	}

	p.refresh(ctx)
	want := []string{"panel.example.com", "203.0.113.10", "198.51.100.20"}
	if len(fake.routes) != 1 || fake.routes[0] == nil || !slices.Equal(fake.routes[0].Hosts, want) || !fake.routes[0].Passive {
		t.Fatalf("the panel's routes = %+v", fake.routes)
	}
	if up := fake.routes[0].Handler.Upstreams; len(up) != 1 || up[0].Address != system.PanelSocket {
		t.Errorf("the edge reaches the panel at %+v", up)
	}
	// The edge serves the apps at ports of the server the same way: at the
	// same hosts and addresses with its own certificates, and with the
	// panel's elsewhere.
	if told := fake.tls; told.Certificate != own.Certificate || !slices.Equal(told.Hosts, want) || len(told.At) != 3 ||
		told.At[netip.MustParseAddr("10.0.0.5")] != "198.51.100.20" || told.At[netip.MustParseAddr("203.0.113.10")] != "203.0.113.10" {
		t.Errorf("the edge was told %v %v", told.Hosts, told.At)
	}
	if pair, err := tls.X509KeyPair([]byte(fake.tls.Certificate), []byte(fake.tls.Key)); err != nil || !pair.Leaf.Equal(ownPair.Leaf) {
		t.Errorf("the certificate the edge was given: %v", err)
	}
	served := func(name, local string) *x509.Certificate {
		t.Helper()
		cert, err := conf.GetCertificate(&tls.ClientHelloInfo{ServerName: name, Conn: arrivedAt(local)})
		if err != nil {
			t.Fatal(err)
		}
		return cert.Leaf
	}
	ips := func(c *x509.Certificate) []string {
		var out []string
		for _, ip := range c.IPAddresses {
			out = append(out, ip.String())
		}
		return out
	}
	for _, tc := range []struct {
		name, local, want string
	}{
		{"", "203.0.113.10:8443", "203.0.113.10"},
		{"", "[::ffff:203.0.113.10]:8443", "203.0.113.10"},
		// Behind NAT the connection arrives at the private address.
		{"", "10.0.0.5:8443", "198.51.100.20"},
		{"198.51.100.20", "10.0.0.5:8443", "198.51.100.20"},
	} {
		if got := ips(served(tc.name, tc.local)); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%q at %s got a certificate for %v", tc.name, tc.local, got)
		}
	}
	if leaf := served("panel.example.com", "203.0.113.10:8443"); !slices.Equal(leaf.DNSNames, []string{"panel.example.com"}) || len(leaf.IPAddresses) != 0 {
		t.Errorf("the hostname got %v %v", leaf.DNSNames, leaf.IPAddresses)
	}
	// Loopback, private addresses and names the edge has nothing for keep
	// the panel's own certificate, which the racksail command trusts.
	for _, tc := range [][2]string{{"", "127.0.0.1:8443"}, {"", "192.168.1.10:8443"}, {"localhost", "203.0.113.10:8443"}} {
		if leaf := served(tc[0], tc[1]); !leaf.Equal(ownPair.Leaf) {
			t.Errorf("%q at %s didn't get the panel's own certificate", tc[0], tc[1])
		}
	}

	// The route is sent again only when the addresses change.
	p.refresh(ctx)
	if len(fake.routes) != 1 {
		t.Errorf("unchanged addresses sent the route again: %d", len(fake.routes))
	}
	addrs = addrs[:1]
	p.refresh(ctx)
	if len(fake.routes) != 2 || !slices.Equal(fake.routes[1].Hosts, want[:2]) {
		t.Fatalf("the panel's routes = %+v", fake.routes)
	}
	if !slices.Equal(fake.tls.Hosts, want[:2]) || len(fake.tls.At) != 1 {
		t.Errorf("the edge was told %v %v", fake.tls.Hosts, fake.tls.At)
	}
	if leaf := served("", "10.0.0.5:8443"); !leaf.Equal(ownPair.Leaf) {
		t.Error("an address the panel is no longer served at keeps the edge's certificate")
	}
	// What can't be read changes nothing.
	readErr = errors.New("the database is busy")
	p.refresh(ctx)
	readErr = nil
	if len(fake.routes) != 2 || !slices.Equal(ips(served("", "203.0.113.10:8443")), []string{"203.0.113.10"}) {
		t.Error("a failed read changed the panel's route or certificates")
	}

	// A certificate fetched before keeps serving while it lasts, as when the
	// edge stops with the last site, but not once it expired.
	fake.mu.Lock()
	fake.fail = fs.ErrNotExist
	fake.mu.Unlock()
	p.refresh(ctx)
	if !slices.Equal(ips(served("", "203.0.113.10:8443")), []string{"203.0.113.10"}) {
		t.Error("the certificate fetched before stopped serving while it lasts")
	}
	p.now = func() time.Time { return time.Now().AddDate(2, 0, 0) }
	if leaf := served("", "203.0.113.10:8443"); !leaf.Equal(ownPair.Leaf) {
		t.Error("an expired certificate from the edge is served")
	}
	p.refresh(ctx)
	if p.cert("203.0.113.10") != nil {
		t.Error("an expired certificate is kept")
	}

	// Without addresses or a hostname the panel has no route.
	cfg.Panel.Hostname = ""
	bare := newPanelHosts(cfg, false, fake, func(context.Context) ([]capabilities.NetworkAddress, error) { return nil, nil }, documented, slog.New(slog.DiscardHandler))
	bare.refresh(ctx)
	if len(fake.routes) != 2 {
		t.Errorf("a panel with nothing to be served at changed its route: %+v", fake.routes[2:])
	}
	bare.sent = []string{"203.0.113.10"}
	bare.refresh(ctx)
	if len(fake.routes) != 3 || fake.routes[2] != nil {
		t.Errorf("the route of a panel with nothing to be served at stays: %+v", fake.routes[2:])
	}
}

// A configured certificate is the panel port's only one, and a panel that
// speaks plain HTTP fetches no certificates.
func TestAConfiguredCertificateWinsOverTheEdges(t *testing.T) {
	ctx := context.Background()
	fake := &fakePanelEdge{certs: map[string]edge.ExportedCertificate{"203.0.113.10": exported(t, "203.0.113.10")}}
	addrs := func(context.Context) ([]capabilities.NetworkAddress, error) {
		return []capabilities.NetworkAddress{address("203.0.113.10", "", capabilities.AddressShared)}, nil
	}
	own := exported(t, "panel.example.com")
	pair, err := tls.X509KeyPair([]byte(own.Certificate), []byte(own.Key))
	if err != nil {
		t.Fatal(err)
	}
	for _, tweak := range []func(*config.Config){
		func(c *config.Config) {
			c.Panel.TLSCert, c.Panel.TLSKey = "/etc/racksail/panel.crt", "/etc/racksail/panel.key"
		},
		func(c *config.Config) { c.Panel.Insecure = true },
	} {
		cfg := config.Default()
		tweak(&cfg)
		p := newPanelHosts(cfg, false, fake, addrs, documented, slog.New(slog.DiscardHandler))
		p.refresh(ctx)
		if len(p.certs) != 0 {
			t.Errorf("%+v: the panel fetched the edge's certificates", cfg.Panel)
		}
		if fake.tls.Certificate != "" {
			t.Errorf("%+v: the edge was told of a certificate the panel hasn't yet", cfg.Panel)
		}
		conf := p.tlsConfig(pair)
		if conf.GetCertificate != nil || len(conf.Certificates) != 1 {
			t.Errorf("%+v: the panel's port = %+v", cfg.Panel, conf)
		}
		// Apps at ports of the server have that one alone too.
		p.refresh(ctx)
		if fake.tls.Certificate != own.Certificate || len(fake.tls.Hosts) != 0 || len(fake.tls.At) != 0 {
			t.Errorf("%+v: the edge was told %v %v", cfg.Panel, fake.tls.Hosts, fake.tls.At)
		}
		fake.tls = edge.PanelTLS{}
	}
	// The edge still serves the panel at the address, on its own ports.
	if len(fake.routes) != 2 || !slices.Equal(fake.routes[0].Hosts, []string{"203.0.113.10"}) {
		t.Errorf("the panel's routes = %+v", fake.routes)
	}
}

// Once the edge serves a site, it keeps a certificate for the address the
// panel is served at, and the panel's own port hands that certificate to
// clients that reach the address, as does the port of an app that has one
// in place of a name. The test's edge issues everything from its local CA,
// and loopback stands in for the server's public address.
func TestThePanelsPortServesTheEdgesCertificate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	log := slog.New(slog.DiscardHandler)
	e, err := edge.New(edge.Options{StateDir: filepath.Join(dir, "state"), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Dev: true, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "edge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, ln) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("the edge: %v", err)
		}
	}()
	link := edge.NewLink(ctx, edge.LinkOptions{
		Client: edge.DialAdmin(sock), Log: log,
		Running: func(context.Context) (bool, error) { return e.Running(), nil },
	})
	defer link.Close()

	cfg := config.Default()
	cfg.Panel.Listen = "127.0.0.1:8443"
	loopback := func(context.Context) ([]capabilities.NetworkAddress, error) {
		return []capabilities.NetworkAddress{address("127.0.0.1", "", capabilities.AddressShared)}, nil
	}
	p := newPanelHosts(cfg, false, link, loopback, func(netip.Addr) bool { return true }, log)
	own, err := panelCertificate("", "", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	panel, err := tls.Listen("tcp", "127.0.0.1:0", p.tlsConfig(own))
	if err != nil {
		t.Fatal(err)
	}
	defer panel.Close()
	go func() {
		for {
			conn, err := panel.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.(*tls.Conn).HandshakeContext(ctx)
			}()
		}
	}()
	handshakeAt := func(addr string) *x509.Certificate {
		t.Helper()
		conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0]
	}
	handshake := func() *x509.Certificate {
		t.Helper()
		return handshakeAt(panel.Addr().String())
	}

	// With no site the edge doesn't run, and the panel keeps its own.
	p.refresh(ctx)
	if leaf := handshake(); !leaf.Equal(own.Leaf) || e.Running() {
		t.Fatalf("before any site: %s, the edge runs: %v", leaf.Issuer, e.Running())
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	app := free.Addr().(*net.TCPAddr)
	free.Close()
	if err := link.SetRoutes(ctx, store.NewID("app"), []edge.Route{{ID: "web", Port: app.Port, Handler: edge.Handler{Type: edge.HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); len(e.Health().Ports) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the edge never listened on the app's port: %+v", e.Health())
		}
	}
	site := store.NewID("site")
	if err := link.SetRoutes(ctx, site, []edge.Route{{ID: "main", Hosts: []string{"site.test"}, Handler: edge.Handler{Type: edge.HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); p.cert("127.0.0.1") == nil; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the panel never got the edge's certificate for its address")
		}
		p.refresh(ctx)
	}
	leaf := handshake()
	if !edge.IssuedByLocalCA(leaf.Issuer.CommonName) || len(leaf.IPAddresses) != 1 || !leaf.IPAddresses[0].Equal(net.IPv4(127, 0, 0, 1)) {
		t.Errorf("the panel's port served %v from %s", leaf.IPAddresses, leaf.Issuer)
	}
	if beside := handshakeAt(app.String()); !beside.Equal(leaf) {
		t.Errorf("the app's port served %v from %s", beside.IPAddresses, beside.Issuer)
	}
	routes, err := link.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(routes, func(r edge.Route) bool { return r.Owner == edge.PanelOwner })
	if i < 0 || !slices.Equal(routes[i].Hosts, []string{"127.0.0.1"}) || !routes[i].Passive {
		t.Errorf("the edge's routes = %+v", routes)
	}
}
