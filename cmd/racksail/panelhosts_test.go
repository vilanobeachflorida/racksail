package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/ownca"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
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
	return exportedBy(t, "", hosts...)
}

// exportedBy makes one whose issuer has a name.
func exportedBy(t *testing.T, issuer string, hosts ...string) edge.ExportedCertificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: issuer},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return edge.ExportedCertificate{
		Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		Key:         string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
	}
}

// pairOf reads a certificate the edge handed out.
func pairOf(t *testing.T, cert edge.ExportedCertificate) *tls.Certificate {
	t.Helper()
	pair, err := tls.X509KeyPair([]byte(cert.Certificate), []byte(cert.Key))
	if err != nil {
		t.Fatal(err)
	}
	return &pair
}

// fakeCA gives the panel the certificate a test has for it, and records the
// addresses it was to be for.
type fakeCA struct {
	authority []byte
	own       *tls.Certificate
	at        [][]netip.Addr
	elsewhere []string
	fail      error
}

func (f *fakeCA) Refresh(_ context.Context, at []netip.Addr) error {
	f.at = append(f.at, at)
	return f.fail
}

func (f *fakeCA) Authority() []byte { return f.authority }

func (f *fakeCA) Certificate() *tls.Certificate { return f.own }

func (f *fakeCA) Elsewhere(hosts []string) { f.elsewhere = slices.Sorted(slices.Values(hosts)) }

func (f *fakeCA) For(*tls.ClientHelloInfo) *tls.Certificate {
	if f.fail != nil {
		return nil
	}
	return f.own
}

// arrived is a connection from a client to an address of the server.
type arrived struct {
	net.Conn
	from, at netip.AddrPort
}

func (c arrived) LocalAddr() net.Addr  { return net.TCPAddrFromAddrPort(c.at) }
func (c arrived) RemoteAddr() net.Addr { return net.TCPAddrFromAddrPort(c.from) }

func arrivedFrom(from, at string) net.Conn {
	return arrived{from: netip.MustParseAddrPort(from), at: netip.MustParseAddrPort(at)}
}

// arrivedAt is a connection from someone on the internet.
func arrivedAt(at string) net.Conn { return arrivedFrom("192.0.2.77:50123", at) }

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
	own := exported(t, "localhost", "panel.example.com")
	ownPair := pairOf(t, own)
	ca := &fakeCA{own: ownPair}
	p := newPanelHosts(cfg, true, fake, ca, func(context.Context) ([]capabilities.NetworkAddress, error) {
		return addrs, readErr
	}, documented, slog.New(slog.DiscardHandler))
	conf, err := p.tlsConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The panel's own certificate is for the addresses on the server's
	// interfaces: whoever comes in over NAT gets the edge's.
	if want := []netip.Addr{addrs[0].IP, addrs[1].IP, addrs[2].IP}; len(ca.at) != 1 || !slices.Equal(ca.at[0], want) {
		t.Errorf("the panel's own certificate is for %v", ca.at)
	}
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
	// Someone at home reaches the private address as it is.
	for _, conn := range []net.Conn{arrivedFrom("10.0.0.77:50123", "10.0.0.5:8443"), arrivedFrom("[::ffff:192.168.7.7]:50123", "[::ffff:10.0.0.5]:8443")} {
		if cert, err := conf.GetCertificate(&tls.ClientHelloInfo{Conn: conn}); err != nil || !cert.Leaf.Equal(ownPair.Leaf) {
			t.Errorf("from %s, 10.0.0.5 didn't get the panel's own certificate: %v", conn.RemoteAddr(), err)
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

	// Nobody needs the authority's certificate where the edge has one.
	if want := []string{"198.51.100.20", "203.0.113.10", "panel.example.com"}; !slices.Equal(ca.elsewhere, want) {
		t.Errorf("the authority was told that the edge has certificates for %v", ca.elsewhere)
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
	bare := newPanelHosts(cfg, false, fake, ca, func(context.Context) ([]capabilities.NetworkAddress, error) { return nil, nil }, documented, slog.New(slog.DiscardHandler))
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

// The edge's local CA, which no device trusts, stands in for the server's
// own authority while the edge can't ask for its certificates. The panel's
// port keeps the authority's meanwhile, and so do the apps' ports.
func TestThePanelsNameAtHomeKeepsItsOwnCertificate(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.Panel.Hostname = "nas.lan"
	fake := &fakePanelEdge{certs: map[string]edge.ExportedCertificate{
		"nas.lan":      exportedBy(t, "Racksail Local CA - ECC Intermediate", "nas.lan"),
		"203.0.113.10": exported(t, "203.0.113.10"),
	}}
	ca := &fakeCA{authority: []byte("the authority"), own: pairOf(t, exported(t, "nas.lan"))}
	p := newPanelHosts(cfg, false, fake, ca, sharedAt("203.0.113.10"), documented, slog.New(slog.DiscardHandler))
	conf, err := p.tlsConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	served := func() *x509.Certificate {
		t.Helper()
		cert, err := conf.GetCertificate(&tls.ClientHelloInfo{ServerName: "nas.lan", Conn: arrivedAt("192.168.1.10:8443")})
		if err != nil {
			t.Fatal(err)
		}
		return cert.Leaf
	}
	p.refresh(ctx)
	if !served().Equal(ca.own.Leaf) {
		t.Error("the panel's port serves the local CA's certificate")
	}
	if want := []string{"203.0.113.10"}; !slices.Equal(fake.tls.Hosts, want) || !slices.Equal(ca.elsewhere, want) || fake.tls.Authority != "the authority" {
		t.Errorf("the edge was told %v and %q, the authority %v", fake.tls.Hosts, fake.tls.Authority, ca.elsewhere)
	}
	// The edge serves the name all the same.
	if want := []string{"nas.lan", "203.0.113.10"}; len(fake.routes) != 1 || !slices.Equal(fake.routes[0].Hosts, want) {
		t.Errorf("the panel's routes = %+v", fake.routes)
	}

	// Once the authority signed the edge's too, either will do.
	signed := exportedBy(t, "Racksail on harbour", "nas.lan")
	fake.mu.Lock()
	fake.certs["nas.lan"] = signed
	fake.mu.Unlock()
	p.refresh(ctx)
	if !served().Equal(pairOf(t, signed).Leaf) {
		t.Error("the panel's port doesn't serve the edge's certificate")
	}
	if want := []string{"nas.lan", "203.0.113.10"}; !slices.Equal(fake.tls.Hosts, want) {
		t.Errorf("the edge was told %v", fake.tls.Hosts)
	}
}

// A configured certificate is the panel port's only one, and that of the
// apps at ports of the server.
func TestAConfiguredCertificateWinsOverTheEdges(t *testing.T) {
	ctx := context.Background()
	fake := &fakePanelEdge{certs: map[string]edge.ExportedCertificate{"203.0.113.10": exported(t, "203.0.113.10")}}
	own := exported(t, "panel.example.com")
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Panel.TLSCert, cfg.Panel.TLSKey = filepath.Join(dir, "panel.crt"), filepath.Join(dir, "panel.key")
	p := newPanelHosts(cfg, false, fake, &fakeCA{own: pairOf(t, exported(t, "localhost"))}, sharedAt("203.0.113.10"), documented, slog.New(slog.DiscardHandler))
	if _, err := p.tlsConfig(ctx); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("without the certificate the settings name: %v", err)
	}
	p.refresh(ctx)
	if len(p.certs) != 0 {
		t.Error("the panel fetched the edge's certificates")
	}
	if fake.tls.Certificate != "" {
		t.Error("the edge was told of a certificate the panel hasn't yet")
	}
	if err := errors.Join(os.WriteFile(cfg.Panel.TLSCert, []byte(own.Certificate), 0o600), os.WriteFile(cfg.Panel.TLSKey, []byte(own.Key), 0o600)); err != nil {
		t.Fatal(err)
	}
	conf, err := p.tlsConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if conf.GetCertificate != nil || len(conf.Certificates) != 1 || !conf.Certificates[0].Leaf.Equal(pairOf(t, own).Leaf) {
		t.Errorf("the panel's port = %+v", conf)
	}
	p.refresh(ctx)
	if fake.tls.Certificate != own.Certificate || len(fake.tls.Hosts) != 0 || len(fake.tls.At) != 0 {
		t.Errorf("the edge was told %v %v", fake.tls.Hosts, fake.tls.At)
	}
	// The edge still serves the panel at the address, on its own ports.
	if len(fake.routes) != 1 || !slices.Equal(fake.routes[0].Hosts, []string{"203.0.113.10"}) {
		t.Errorf("the panel's routes = %+v", fake.routes)
	}
}

// A panel that speaks plain HTTP fetches no certificates, and the apps at
// ports of the server have the one it would have of its own.
func TestAPanelOverHTTPHasACertificateForTheAppsPorts(t *testing.T) {
	ctx := context.Background()
	fake := &fakePanelEdge{certs: map[string]edge.ExportedCertificate{"203.0.113.10": exported(t, "203.0.113.10")}}
	cfg := config.Default()
	cfg.Panel.Insecure = true
	own := exported(t, "localhost")
	p := newPanelHosts(cfg, false, fake, &fakeCA{own: pairOf(t, own)}, sharedAt("203.0.113.10"), documented, slog.New(slog.DiscardHandler))
	p.refresh(ctx)
	if len(p.certs) != 0 {
		t.Error("the panel fetched the edge's certificates")
	}
	if fake.tls.Certificate != own.Certificate || len(fake.tls.Hosts) != 0 || len(fake.tls.At) != 0 {
		t.Errorf("the edge was told %v %v", fake.tls.Hosts, fake.tls.At)
	}
}

// While the server's certificate authority can't be used, the panel is
// there with the certificate it had last, or one that nobody signed.
func TestThePanelStartsWithoutItsAuthority(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.Paths.State = t.TempDir()
	cfg.Panel.Hostname = "panel.lan"
	ca := &fakeCA{fail: errors.New("the vault is locked")}
	p := newPanelHosts(cfg, false, &fakePanelEdge{}, ca, sharedAt("192.168.1.10"), documented, slog.New(slog.DiscardHandler))
	conf, err := p.tlsConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	served := func() *x509.Certificate {
		t.Helper()
		cert, err := conf.GetCertificate(&tls.ClientHelloInfo{ServerName: "panel.lan", Conn: arrivedAt("192.168.1.10:8443")})
		if err != nil {
			t.Fatal(err)
		}
		return cert.Leaf
	}
	first := served()
	if err := first.VerifyHostname("panel.lan"); err != nil {
		t.Error(err)
	}
	if again, err := storedCertificate(cfg); err != nil || !again.Leaf.Equal(first) {
		t.Errorf("it is another one the next time (%v)", err)
	}
	p.refresh(ctx)
	if !served().Equal(first) {
		t.Error("the panel lost its certificate")
	}
	ca.own, ca.fail = pairOf(t, exported(t, "panel.lan")), nil
	p.refresh(ctx)
	if !served().Equal(ca.own.Leaf) {
		t.Error("the panel doesn't have the authority's certificate")
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.own.Leaf.Equal(ca.own.Leaf) {
		t.Error("the apps at ports of the server don't have the authority's certificate")
	}
}

func sharedAt(ip string) func(context.Context) ([]capabilities.NetworkAddress, error) {
	return func(context.Context) ([]capabilities.NetworkAddress, error) {
		return []capabilities.NetworkAddress{address(ip, "", capabilities.AddressShared)}, nil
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
	key, err := secrets.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	box, err := secrets.NewBox(key)
	if err != nil {
		t.Fatal(err)
	}
	server := store.NewID("server")
	ca := ownca.New(ownca.Options{
		Secrets: secrets.NewMemory(box), Owner: func(context.Context) (store.ID, error) { return server, nil }, Dir: filepath.Join(dir, "tls"), Log: log,
	})
	p := newPanelHosts(cfg, false, link, ca, sharedAt("127.0.0.1"), func(netip.Addr) bool { return true }, log)
	conf, err := p.tlsConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	panel, err := tls.Listen("tcp", "127.0.0.1:0", conf)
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
	if leaf := handshake(); !leaf.Equal(ca.Certificate().Leaf) || e.Running() {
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
