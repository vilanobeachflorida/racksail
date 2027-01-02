package ownca

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// server is a server whose name, network and clock a test sets.
type server struct {
	host   string
	search []string
	now    time.Time
	vault  secrets.Store
	dir    string
}

func newServer(t *testing.T, host string, search ...string) *server {
	t.Helper()
	key, err := secrets.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	box, err := secrets.NewBox(key)
	if err != nil {
		t.Fatal(err)
	}
	return &server{
		host: host, search: search, now: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC),
		vault: secrets.NewMemory(box), dir: filepath.Join(t.TempDir(), "tls"),
	}
}

var serverID = store.NewID("server")

// start is a panel that starts on the server.
func (s *server) start(t *testing.T, hostname string) *Service {
	t.Helper()
	return New(Options{
		Secrets: s.vault, Owner: func(context.Context) (store.ID, error) { return serverID, nil }, Dir: s.dir, Hostname: hostname,
		Host: func() (string, error) { return s.host, nil }, Search: func() []string { return s.search },
		Now: func() time.Time { return s.now }, Log: slog.New(slog.DiscardHandler),
	})
}

func refresh(t *testing.T, s *Service, addresses ...string) {
	t.Helper()
	var addrs []netip.Addr
	for _, a := range addresses {
		addrs = append(addrs, netip.MustParseAddr(a))
	}
	if err := s.Refresh(t.Context(), addrs); err != nil {
		t.Fatal(err)
	}
}

// device is a device that trusts the file it was given.
type device struct{ roots *x509.CertPool }

func trusting(t *testing.T, s *Service) device {
	t.Helper()
	_, file, err := s.File(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(file) {
		t.Fatalf("no certificate in %q", file)
	}
	return device{roots}
}

// opens says why a device's browser would warn about a certificate at a
// name or an address, and nil when it wouldn't.
func (d device) opens(cert *tls.Certificate, host string, now time.Time) error {
	between := x509.NewCertPool()
	for _, der := range cert.Certificate[1:] {
		if c, err := x509.ParseCertificate(der); err == nil {
			between.AddCert(c)
		}
	}
	_, err := cert.Leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: d.roots, Intermediates: between, CurrentTime: now})
	return err
}

func TestADeviceKeepsTrustingTheServer(t *testing.T) {
	srv := newServer(t, "Harbour", "lan", ".")
	s := srv.start(t, "panel.example.com")
	refresh(t, s, "192.168.1.20", "fe80::1", "2001:db8:1:2::20")
	d := trusting(t, s)
	for _, host := range []string{"localhost", "127.0.0.1", "::1", "harbour", "harbour.local", "harbour.lan", "panel.example.com", "192.168.1.20", "2001:db8:1:2::20"} {
		if err := d.opens(s.Certificate(), host, srv.now); err != nil {
			t.Errorf("at %s: %v", host, err)
		}
	}
	first := s.Certificate()
	refresh(t, s, "192.168.1.20", "2001:db8:1:2::20")
	refresh(t, s, "192.168.1.20")
	if s.Certificate() != first {
		t.Error("a new certificate although nothing is missing from the last")
	}

	// The server moves to another network, and an address changes within
	// the one it had.
	srv.search = []string{"home.arpa"}
	refresh(t, s, "10.4.0.9", "2001:db8:1:2:aaaa::1")
	for _, host := range []string{"harbour.home.arpa", "10.4.0.9", "2001:db8:1:2:aaaa::1", "panel.example.com"} {
		if err := d.opens(s.Certificate(), host, srv.now); err != nil {
			t.Errorf("after the move, at %s: %v", host, err)
		}
	}

	// The panel starts again, with the certificate it had.
	again := srv.start(t, "panel.example.com")
	refresh(t, again, "10.4.0.9")
	if !slices.EqualFunc(again.Certificate().Certificate, s.Certificate().Certificate, slices.Equal) {
		t.Error("another certificate after a restart")
	}

	// A year on, the certificate is renewed ahead of its end.
	srv.now = srv.now.Add(340 * 24 * time.Hour)
	refresh(t, again, "10.4.0.9")
	if left := again.Certificate().Leaf.NotAfter.Sub(srv.now); left < 300*24*time.Hour {
		t.Errorf("the certificate lasts another %s", left)
	}
	if err := d.opens(again.Certificate(), "10.4.0.9", srv.now); err != nil {
		t.Errorf("after the renewal: %v", err)
	}

	// Without its files, or with half of them, there is a new one.
	if err := os.Remove(filepath.Join(srv.dir, "panel.key")); err != nil {
		t.Fatal(err)
	}
	once := srv.start(t, "panel.example.com")
	refresh(t, once, "10.4.0.9")
	if err := d.opens(once.Certificate(), "10.4.0.9", srv.now); err != nil {
		t.Errorf("without its key's file: %v", err)
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(srv.dir, "panel.crt"), filepath.Join(srv.dir, "panel.key"))
	if err != nil || len(pair.Certificate) != 2 {
		t.Errorf("the files hold %d certificates (%v)", len(pair.Certificate), err)
	}
	if fi, err := os.Stat(filepath.Join(srv.dir, "panel.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the key's file: %v %v", fi, err)
	}
}

func TestTheAuthorityIsHeldToTheServer(t *testing.T) {
	srv := newServer(t, "harbour", "lan")
	s := srv.start(t, "panel.example.com")
	refresh(t, s, "192.168.1.20", "203.0.113.7", "2001:db8:1:2::20")
	d := trusting(t, s)
	st, _ := s.Status()
	if st.Name != "Racksail on harbour (2027-01-02)" || st.State != Valid || len(st.Uncovered) != 0 || !strings.Contains(strings.Join(st.Covers, " "), "203.0.113.7") {
		t.Errorf("status %+v", st)
	}
	// Whoever had its key could sign anything with it.
	for host, ok := range map[string]bool{
		"192.168.1.1": true, "router.lan": true, "nas.local": true, "harbour": true, "203.0.113.7": true, "x.panel.example.com": true,
		"example.com": false, "bank.example": false, "harbour.example": false, "lan.example": false, "elan": false, "8.8.8.8": false, "203.0.113.8": false,
		"2001:db8:1:3::1": false,
	} {
		cert, err := s.ca.issue([]string{host}, srv.now)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.opens(cert, host, srv.now); (err == nil) != ok {
			t.Errorf("a certificate for %s: %v", host, err)
		}
		if s.ca.permits(host) != ok {
			t.Errorf("permits(%s) = %v", host, !ok)
		}
	}
	// It vouches for servers only, and for no other authority's own.
	leaf := s.Certificate().Leaf
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: d.roots, CurrentTime: srv.now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}}); err == nil {
		t.Error("it signs programs")
	}
	if ca := s.ca.cert; !ca.PermittedDNSDomainsCritical || ca.MaxPathLen != 0 || !ca.MaxPathLenZero || ca.KeyUsage != x509.KeyUsageCertSign|x509.KeyUsageCRLSign {
		t.Errorf("critical %v, path length %d, usage %b", ca.PermittedDNSDomainsCritical, ca.MaxPathLen, ca.KeyUsage)
	}
}

// Whoever hands out names on the server learns which people reach the
// panel at.
func TestTheNamesAServerGoesBy(t *testing.T) {
	for _, c := range []struct {
		hostname, host string
		search, want   []string
	}{
		{host: "nas", search: []string{"lan", "Fritz.Box", "lan."}, want: []string{"nas", "nas.local", "nas.lan", "nas.fritz.box"}},
		{hostname: "Panel.example.com.", host: "web1.example.com", search: []string{"example.com"}, want: []string{"panel.example.com", "web1.example.com", "web1.local"}},
		{hostname: "localhost", host: "localhost", want: nil},
		{host: "bad name", want: nil},
	} {
		s := New(Options{Hostname: c.hostname, Host: func() (string, error) { return c.host, nil }, Search: func() []string { return c.search }})
		if got := s.ownNames(); !slices.Equal(got, c.want) {
			t.Errorf("%q, with the panel at %q, goes by %v, want %v", c.host, c.hostname, got, c.want)
		}
	}
	for _, c := range []struct {
		hostname, host string
		at, not        []string
	}{
		// Nobody tells the server what the router calls it.
		{
			hostname: "", host: "NAS",
			at:  []string{"nas", "nas.local", "nas.lan", "Nas.Fritz.Box", "nas.home.arpa.", "nas.home.lan", "*.lan", "*.fritz.box", "*.example.net", "nas.example.net"},
			not: []string{"photos.nas.local", "*.nas.local", "*.alice.test", "nas2.lan", "lan", "nas.example.com", "nas.example.org", "*.example.com", "nas.box", "x.example.net"},
		},
		{hostname: "panel.example.com", host: "media", at: []string{"media", "media.lan", "panel.example.com", "*.example.com"}, not: []string{"media.example.com", "example.com", "panel.lan"}},
	} {
		s := New(Options{Hostname: c.hostname, Host: func() (string, error) { return c.host, nil }, Search: func() []string { return []string{"example.net"} }})
		for want, names := range map[bool][]string{true: c.at, false: c.not} {
			for _, name := range names {
				if got := s.GoesBy(name); got != want {
					t.Errorf("%q, with the panel at %q, goes by %s: %v", c.host, c.hostname, name, got)
				}
			}
		}
	}
}

// A server may be called something people register names under.
func TestAServerNamedLikeADomain(t *testing.T) {
	for _, host := range []string{"media", "cloud", "com"} {
		s := newServer(t, host, "lan").start(t, "")
		refresh(t, s, "192.168.1.20")
		if s.ca.permits(host) || s.ca.permits("bank."+host) {
			t.Errorf("the authority of %s certifies every name in it", host)
		}
		st, _ := s.Status()
		if len(st.Uncovered) != 0 || !slices.Contains(st.Covers, host+".lan") || slices.Contains(st.Covers, host) {
			t.Errorf("%s: %+v", host, st)
		}
	}
}

func TestTheAuthorityStaysOnceADeviceHasIt(t *testing.T) {
	srv := newServer(t, "harbour")
	s := srv.start(t, "")
	// The network isn't up yet when a new server starts.
	refresh(t, s)
	before, _ := s.Status()
	refresh(t, s, "192.168.1.20")
	if now, _ := s.Status(); now.Fingerprint != before.Fingerprint {
		t.Error("a new authority for a private address")
	}
	srv.search = []string{"office.example.com"}
	refresh(t, s, "192.168.1.20", "203.0.113.7")
	now, _ := s.Status()
	if now.Fingerprint == before.Fingerprint || len(now.Uncovered) != 0 || !slices.Contains(now.Covers, "harbour.office.example.com") {
		t.Errorf("before anyone had it, it went on without a name: %+v", now)
	}

	d := trusting(t, s)
	name, _, err := s.File(t.Context())
	if err != nil || name != "racksail-harbour.crt" {
		t.Errorf("file %s, %v", name, err)
	}
	srv.search = []string{"other.example.com"}
	refresh(t, s, "192.168.1.20", "203.0.113.9")
	kept, _ := s.Status()
	if kept.Fingerprint != now.Fingerprint || !kept.Given.Equal(srv.now) || !slices.Equal(kept.Uncovered, []string{"harbour.other.example.com", "203.0.113.9"}) {
		t.Errorf("after someone had it: %+v", kept)
	}
	if err := d.opens(s.Certificate(), "192.168.1.20", srv.now); err != nil {
		t.Errorf("a name it can't certify took the others along: %v", err)
	}
	// Browsers don't warn where the panel has a public authority's.
	s.Elsewhere([]string{"harbour.other.example.com", "panel.example.com"})
	if st, _ := s.Status(); !slices.Equal(st.Uncovered, []string{"203.0.113.9"}) {
		t.Errorf("uncovered, with a public certificate for one: %v", st.Uncovered)
	}
	// The same after the panel started again.
	again := srv.start(t, "")
	refresh(t, again, "192.168.1.20", "203.0.113.9")
	if st, _ := again.Status(); st.Fingerprint != kept.Fingerprint || !st.Given.Equal(kept.Given) || len(st.Uncovered) != 2 {
		t.Errorf("after a restart: %+v", st)
	}

	again.Elsewhere([]string{"harbour.other.example.com"})
	if err := again.Replace(t.Context()); err != nil {
		t.Fatal(err)
	}
	again.Elsewhere(nil)
	fresh, _ := again.Status()
	if fresh.Fingerprint == kept.Fingerprint || !fresh.Given.IsZero() || len(fresh.Uncovered) != 0 {
		t.Errorf("replaced: %+v", fresh)
	}
	// It has what the server goes by now, and nothing it once did.
	if !slices.Contains(fresh.Covers, "harbour.other.example.com") || slices.Contains(fresh.Covers, "harbour.office.example.com") ||
		again.ca.permits("harbour.office.example.com") || again.ca.permits("203.0.113.7") {
		t.Errorf("replaced, it goes on for the names before: %v", fresh.Covers)
	}
	if err := d.opens(again.Certificate(), "192.168.1.20", srv.now); err == nil {
		t.Error("a device trusts the new authority without its file")
	}
	if err := trusting(t, again).opens(again.Certificate(), "203.0.113.9", srv.now); err != nil {
		t.Errorf("with the new file: %v", err)
	}

}

// The clock of a server may be wrong when it starts, until it has asked the
// network for the time. What devices trust outlasts that.
func TestAWrongClockTakesNothingAway(t *testing.T) {
	srv := newServer(t, "harbour", "lan")
	s := srv.start(t, "")
	refresh(t, s, "192.168.1.20")
	d := trusting(t, s)
	was, _ := s.Status()
	// The certificate was renewed since, and three years went by.
	srv.now = srv.now.Add(3 * 365 * 24 * time.Hour)
	refresh(t, s, "192.168.1.20", "192.168.1.21")
	srv.now = srv.now.Add(200 * 24 * time.Hour)
	refresh(t, s, "192.168.1.20", "192.168.1.21")
	own, right := s.Certificate(), srv.now
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		clock time.Time
		state State
	}{
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), Early},
		{was.NotAfter.Add(-24 * time.Hour), Ending},
		{time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), Ended},
	} {
		srv.now = c.clock
		again := srv.start(t, "")
		for range 2 {
			refresh(t, again, "192.168.1.20")
		}
		st, _ := again.Status()
		if st.Fingerprint != was.Fingerprint || !st.Given.Equal(was.Given) || st.State != c.state {
			t.Errorf("in %d there is another authority: %+v", c.clock.Year(), st)
		}
		if c.state != Early {
			continue
		}
		if !slices.EqualFunc(again.Certificate().Certificate, own.Certificate, slices.Equal) {
			t.Error("another certificate for the panel")
		}
		// The devices' clocks are right.
		hello := &tls.ClientHelloInfo{ServerName: "nas.fritz.box"}
		made := again.For(hello)
		if err := d.opens(made, "nas.fritz.box", right); err != nil {
			t.Errorf("a name the panel was asked for: %v", err)
		}
		if again.For(hello) != made {
			t.Error("another one each time")
		}
		chain, err := again.SignCertificate(request(t, key, nil, "photos.lan"))
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(chain)
		if leaf, err := x509.ParseCertificate(block.Bytes); err != nil || !leaf.NotBefore.Equal(own.Leaf.NotBefore) {
			t.Errorf("a site's certificate: %v", err)
		}
		// Its address changed meanwhile.
		refresh(t, again, "192.168.1.22")
		if err := d.opens(again.Certificate(), "192.168.1.22", right); err != nil {
			t.Errorf("at a new address: %v", err)
		}
	}
	srv.now = right
	back := srv.start(t, "")
	refresh(t, back, "192.168.1.20")
	if err := d.opens(back.Certificate(), "192.168.1.20", right); err != nil {
		t.Errorf("once the clock was right again: %v", err)
	}

	// One nobody has yet is made anew instead, also when it was the clock
	// it was made by that was wrong.
	srv = newServer(t, "harbour")
	srv.now = right.Add(5 * 365 * 24 * time.Hour)
	fresh := srv.start(t, "")
	refresh(t, fresh, "192.168.1.20")
	srv.now = right
	refresh(t, fresh, "192.168.1.20")
	if err := trusting(t, fresh).opens(fresh.Certificate(), "192.168.1.20", right); err != nil {
		t.Errorf("made while the clock was wrong: %v", err)
	}
	// A few hours off, as for a clock that is set to the local time, do no
	// harm.
	if err := trusting(t, fresh).opens(fresh.Certificate(), "192.168.1.20", right.Add(-14*time.Hour)); err != nil {
		t.Errorf("on a device that is behind: %v", err)
	}
}

// People reach a server at names and addresses it never hears of, and the
// apps at its ports have the panel's own certificate.
func TestTheNamesPeopleReachTheServerAt(t *testing.T) {
	srv := newServer(t, "harbour", "lan")
	s := srv.start(t, "")
	refresh(t, s, "192.168.1.20")
	d := trusting(t, s)
	hello := &tls.ClientHelloInfo{ServerName: "nas.fritz.box"}
	asked := s.For(hello)
	at := []netip.Addr{netip.MustParseAddr("192.168.1.20")}
	if err := s.Refresh(t.Context(), at, "NAS.fritz.box.", "10.8.0.1", "nas", "bank.example", "8.8.8.8", "photos album.lan", "", "harbour.lan"); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"nas.fritz.box", "10.8.0.1", "harbour.lan", "192.168.1.20"} {
		if err := d.opens(s.Certificate(), host, srv.now); err != nil {
			t.Errorf("at %s: %v", host, err)
		}
	}
	if s.For(hello) != asked {
		t.Error("the panel's port has another certificate for a name it had one for")
	}
	st, _ := s.Status()
	if len(st.Uncovered) != 0 || slices.ContainsFunc(st.Covers, func(h string) bool { return h == "nas" || h == "bank.example" || h == "8.8.8.8" }) {
		t.Errorf("%+v", st)
	}
	// None of them is one the authority is made for.
	if err := s.Replace(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.ca.permits("bank.example") || s.ca.permits("8.8.8.8") || !names(s.Certificate(), "10.8.0.1") {
		t.Error("a new authority is for names people only said")
	}
}

// Nobody is told that browsers warn where the panel has a certificate that
// its settings name.
func TestAConfiguredCertificateCoversEverything(t *testing.T) {
	srv := newServer(t, "harbour")
	opts := srv.start(t, "panel.example.com").opts
	opts.Configured = true
	s := New(opts)
	refresh(t, s, "192.168.1.20")
	trusting(t, s)
	refresh(t, s, "192.168.1.20", "203.0.113.9")
	if st, ok := s.Status(); !ok || st.Panel || len(st.Uncovered) != 0 {
		t.Errorf("%+v", st)
	}
}

// arrived is a connection that reached an address.
type arrived struct {
	net.Conn
	at string
}

func (a arrived) LocalAddr() net.Addr { return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(a.at)) }

func TestCertificatesForWhatThePanelIsAskedFor(t *testing.T) {
	srv := newServer(t, "harbour", "lan")
	s := srv.start(t, "")
	if cert := s.For(&tls.ClientHelloInfo{ServerName: "harbour.lan"}); cert != nil {
		t.Error("a certificate before there is an authority")
	}
	refresh(t, s, "192.168.1.20")
	d := trusting(t, s)
	for _, c := range []struct {
		name, at, host string
		own            bool
	}{
		{"harbour.lan", "192.168.1.20:8443", "harbour.lan", true},
		{"HARBOUR.LAN.", "192.168.1.20:8443", "harbour.lan", true},
		{"", "192.168.1.20:8443", "192.168.1.20", true},
		{"192.168.1.20", "192.168.1.20:8443", "192.168.1.20", true},
		// An address the panel hasn't heard of yet, and what a router
		// calls the server.
		{"", "10.8.0.1:8443", "10.8.0.1", false},
		{"", "[::ffff:10.8.0.1]:8443", "10.8.0.1", false},
		{"", "[fe80::7%eth0]:8443", "fe80::7", false},
		{"nas.fritz.box", "192.168.1.20:8443", "nas.fritz.box", false},
		{"nas", "192.168.1.20:8443", "", true},
		{"bank.example", "192.168.1.20:8443", "", true},
		{"*.lan", "192.168.1.20:8443", "", true},
	} {
		hello := &tls.ClientHelloInfo{ServerName: c.name, Conn: arrived{at: c.at}}
		cert := s.For(hello)
		if (cert == s.Certificate()) != c.own {
			t.Errorf("%q at %s: the panel's own: %v", c.name, c.at, !c.own)
		}
		if c.host != "" {
			if err := d.opens(cert, c.host, srv.now); err != nil {
				t.Errorf("%q at %s: %v", c.name, c.at, err)
			}
		}
		if s.For(hello) != cert {
			t.Errorf("%q at %s: another one the second time", c.name, c.at)
		}
	}
	for i := range 3 * maxOthers {
		s.For(&tls.ClientHelloInfo{ServerName: strings.Repeat("a", 1+i%50) + "." + strings.Repeat("b", 1+i/50) + ".lan"})
	}
	if n := len(s.others); n == 0 || n > maxOthers {
		t.Errorf("%d other certificates kept", n)
	}
	if err := s.Replace(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.others) != 0 {
		t.Error("certificates of the authority before are still kept")
	}
}

// Someone on the internet is shown a certificate for what they ask for, and
// learns nothing else of the server from it.
func TestStrangersLearnOnlyWhatTheyAskFor(t *testing.T) {
	srv := newServer(t, "harbour", "office.example.com")
	s := srv.start(t, "panel.example.com")
	if s.ForStranger("panel.example.com") != nil {
		t.Error("a certificate before there is an authority")
	}
	addresses := []string{"192.168.1.20", "203.0.113.10", "2001:db8:1:2::5"}
	refresh(t, s, addresses...)
	d := trusting(t, s)
	said := func(cert *tls.Certificate) []string {
		out := slices.Clone(cert.Leaf.DNSNames)
		for _, ip := range cert.Leaf.IPAddresses {
			out = append(out, ip.String())
		}
		return out
	}
	shown := map[string][]byte{}
	for _, c := range []struct {
		host, named string
	}{
		{"panel.example.com", "panel.example.com"},
		{"Panel.Example.com.", "panel.example.com"},
		{"203.0.113.10", "203.0.113.10"},
		{"::ffff:203.0.113.10", "203.0.113.10"},
		{"2001:db8:1:2::5", "2001:db8:1:2::5"},
		// Every private name is as good as any other, so whoever guesses
		// doesn't learn which the server goes by.
		{"harbour.local", "harbour.local"},
		{"nas.fritz.box", "nas.fritz.box"},
		{"", ""},
		{"bank.example", ""},
		{"198.51.100.7", ""},
		{"no name at all", ""},
	} {
		cert := s.ForStranger(c.host)
		if cert == nil || len(cert.Certificate) != 1 {
			t.Fatalf("for %q = %+v", c.host, cert)
		}
		if got := strings.Join(said(cert), " "); got != c.named {
			t.Errorf("for %q it names %q, want %q", c.host, got, c.named)
		}
		if err := d.opens(cert, c.named, srv.now); (err == nil) != (c.named != "") {
			t.Errorf("for %q a device that trusts the server says %v", c.host, err)
		}
		if !cert.Leaf.NotAfter.Equal(s.Certificate().Leaf.NotAfter) || !cert.Leaf.NotBefore.Equal(s.Certificate().Leaf.NotBefore) {
			t.Errorf("for %q it lasts from %v to %v", c.host, cert.Leaf.NotBefore, cert.Leaf.NotAfter)
		}
		hidden := [][]byte{[]byte("office.example.com"), {192, 168, 1, 20}}
		if c.named == "" {
			// Nor what the authority is called, which has the server's name.
			hidden = append(hidden, []byte("harbour"))
		}
		for _, secret := range hidden {
			if bytes.Contains(cert.Certificate[0], secret) {
				t.Errorf("for %q it tells %q", c.host, secret)
			}
		}
		shown[c.host] = cert.Certificate[0]
	}

	// A browser that was told to go on is not to warn again, so they stay
	// the same when the panel starts again, until it has another of its own.
	again := srv.start(t, "panel.example.com")
	refresh(t, again, addresses...)
	for host, der := range shown {
		if !bytes.Equal(again.ForStranger(host).Certificate[0], der) {
			t.Errorf("for %q there is another after a restart", host)
		}
	}
	if err := again.Replace(t.Context()); err != nil {
		t.Fatal(err)
	}
	for host, der := range shown {
		if bytes.Equal(again.ForStranger(host).Certificate[0], der) {
			t.Errorf("for %q the one of the authority before stays", host)
		}
	}
}

// request is a certificate request for names and addresses, with the key it
// is for.
func request(t *testing.T, key crypto.Signer, tweak func(*x509.CertificateRequest), hosts ...string) []byte {
	t.Helper()
	tmpl := &x509.CertificateRequest{}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	if tweak != nil {
		tweak(tmpl)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func ellipticKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestSitesOnPrivateNetworks(t *testing.T) {
	srv := newServer(t, "harbour", "lan")
	s := srv.start(t, "")
	key := ellipticKey(t)
	if _, err := s.SignCertificate(request(t, key, nil, "photos.lan")); !errors.Is(err, ErrNone) || s.Authority() != nil {
		t.Errorf("before there is an authority: %v", err)
	}
	refresh(t, s, "192.168.1.20")
	d := trusting(t, s)
	keyPEM, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	signed := func(req []byte) *tls.Certificate {
		t.Helper()
		chain, err := s.SignCertificate(req)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := tls.X509KeyPair(chain, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyPEM}))
		if err != nil {
			t.Fatal(err)
		}
		return &cert
	}
	for _, hosts := range [][]string{
		{"photos.lan"}, {"Photos.LAN"}, {"*.apps.lan"}, {"mail.harbour.home.arpa", "imap.harbour.home.arpa"}, {"harbour"}, {"192.168.1.20"},
		{strings.Repeat("a", 63) + ".lan"},
	} {
		cert := signed(request(t, key, nil, hosts...))
		for _, h := range hosts {
			if err := d.opens(cert, strings.ToLower(strings.Replace(h, "*", "any", 1)), srv.now); err != nil {
				t.Errorf("%s: %v", h, err)
			}
		}
		if n := len(cert.Leaf.DNSNames) + len(cert.Leaf.IPAddresses); n != len(hosts) || len(cert.Leaf.Subject.CommonName) > 64 {
			t.Errorf("%v: %d names, called %s", hosts, n, cert.Leaf.Subject.CommonName)
		}
		if last := cert.Leaf.NotAfter.Sub(srv.now); last != siteValidity {
			t.Errorf("%v: valid for %v", hosts, last)
		}
	}
	// Whatever else the request asks for doesn't count.
	greedy := signed(request(t, key, func(r *x509.CertificateRequest) {
		r.Subject = pkix.Name{CommonName: "bank.example"}
		r.EmailAddresses = []string{"admin@photos.lan"}
		r.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 19}, Critical: true, Value: []byte{0x30, 0x03, 0x01, 0x01, 0xff}}}
	}, "photos.lan")).Leaf
	if greedy.IsCA || greedy.KeyUsage != x509.KeyUsageDigitalSignature || !slices.Equal(greedy.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) || len(greedy.EmailAddresses) != 0 || greedy.Subject.CommonName != "photos.lan" {
		t.Errorf("a greedy request got a certificate for %s, authority: %v, %v, %v", greedy.Subject, greedy.IsCA, greedy.KeyUsage, greedy.EmailAddresses)
	}

	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	forged := request(t, key, nil, "photos.lan")
	block, _ := pem.Decode(forged)
	block.Bytes[len(block.Bytes)-1] ^= 1
	many := make([]string, maxNames+1)
	for i := range many {
		many[i] = strings.Repeat("a", 1+i%60) + "." + strings.Repeat("b", 1+i/60) + ".lan"
	}
	for what, req := range map[string][]byte{
		"a public name":               request(t, key, nil, "photos.lan", "bank.example"),
		"a public address":            request(t, key, nil, "8.8.8.8"),
		"a bare name of another host": request(t, key, nil, "nas"),
		"no name":                     request(t, key, nil),
		"too many names":              request(t, key, nil, many...),
		"no host name":                request(t, key, nil, "photos album.lan"),
		"another kind of key":         request(t, other, nil, "photos.lan"),
		"a signature that is off":     pem.EncodeToMemory(block),
		"a certificate":               s.Authority(),
		"nothing":                     nil,
	} {
		if chain, err := s.SignCertificate(req); err == nil {
			t.Errorf("%s got %s", what, chain)
		}
	}

	// A certificate never outlasts the authority.
	srv.now = srv.now.Add(validity - 40*24*time.Hour)
	if cert := signed(request(t, key, nil, "photos.lan")); cert.Leaf.NotAfter.After(s.ca.cert.NotAfter) {
		t.Errorf("it lasts until %v, the authority until %v", cert.Leaf.NotAfter, s.ca.cert.NotAfter)
	}
}

// brokenVault can't be read or written.
type brokenVault struct{ secrets.Store }

var errBroken = errors.New("the vault is broken")

func (brokenVault) Get(context.Context, secrets.Ref) ([]byte, error) { return nil, errBroken }
func (brokenVault) Put(context.Context, secrets.Ref, []byte) error   { return errBroken }

func TestWithoutItsKey(t *testing.T) {
	srv := newServer(t, "harbour")
	s := srv.start(t, "")
	refresh(t, s, "192.168.1.20")
	had := s.Certificate()
	good := srv.vault
	srv.vault = brokenVault{}
	broken := srv.start(t, "")
	if err := broken.Refresh(t.Context(), nil); !errors.Is(err, errBroken) {
		t.Errorf("refresh = %v", err)
	}
	if st, ok := broken.Status(); !ok || st.State != Unreadable || !st.Panel || st.Name != "" || broken.Certificate() != nil {
		t.Errorf("status = %+v, %v", st, ok)
	}
	if _, _, err := broken.File(t.Context()); !errors.Is(err, ErrNone) {
		t.Errorf("file = %v", err)
	}
	if err := broken.Replace(t.Context()); !errors.Is(err, errBroken) {
		t.Errorf("replace = %v", err)
	}
	if err := srv.start(t, "").Replace(t.Context()); !errors.Is(err, ErrNone) {
		t.Errorf("replace before the server's addresses are known = %v", err)
	}
	// The panel goes on with the certificate it had, and gets one of its
	// own when that is gone too.
	cert, err := Stored(srv.dir, []string{"harbour"}, srv.now)
	if err != nil || !slices.EqualFunc(cert.Certificate, had.Certificate, slices.Equal) {
		t.Errorf("stored: %v", err)
	}
	if cert, err = Stored(srv.dir, []string{"harbour"}, srv.now.Add(2*certValidity)); err != nil || len(cert.Certificate) != 1 || !names(cert, "harbour") || !names(cert, "127.0.0.1") {
		t.Errorf("once it ran out: %v", err)
	}
	// Devices trust the authority's again once it is back.
	srv.vault = good
	back := srv.start(t, "")
	refresh(t, back, "192.168.1.20")
	if err := trusting(t, s).opens(back.Certificate(), "192.168.1.20", srv.now); err != nil {
		t.Errorf("once the vault works again: %v", err)
	}
	if err := srv.vault.Put(t.Context(), secrets.NewRef(serverID, secretName), []byte(`{"certificate":"x","key":"y"}`)); err != nil {
		t.Fatal(err)
	}
	lost := srv.start(t, "")
	if err := lost.Refresh(t.Context(), nil); err == nil {
		t.Error("an authority that can't be read was replaced without a word")
	}
	if st, ok := lost.Status(); !ok || st.State != Unreadable {
		t.Errorf("status = %+v, %v", st, ok)
	}
	// Someone may have it replaced.
	if err := lost.Replace(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st, ok := lost.Status(); !ok || st.State != Valid {
		t.Errorf("replaced: %+v, %v", st, ok)
	}
	refresh(t, lost, "192.168.1.20")
	if err := trusting(t, lost).opens(lost.Certificate(), "192.168.1.20", srv.now); err != nil {
		t.Errorf("replaced: %v", err)
	}
}

func TestReadSearch(t *testing.T) {
	for in, want := range map[string]string{
		"nameserver 192.168.1.1\nsearch lan home.arpa\n":   "lan home.arpa",
		"# search example.com\ndomain fritz.box\n":         "fritz.box",
		"search .\nnameserver 127.0.0.53\noptions edns0\n": ".",
		"domain example.com\nsearch  lan\n":                "lan",
		"nameserver 192.168.1.1\nsearch\n":                 "",
		"":                                                 "",
	} {
		if got := strings.Join(readSearch(strings.NewReader(in)), " "); got != want {
			t.Errorf("%q: %q, not %q", in, got, want)
		}
	}
}

// The file is one certificate and no key.
func TestTheFile(t *testing.T) {
	s := newServer(t, "racksail").start(t, "")
	refresh(t, s)
	name, data, err := s.File(t.Context())
	if err != nil || name != "racksail.crt" {
		t.Fatalf("%s, %v", name, err)
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("the file: %q", data)
	}
	if st, _ := s.Status(); len(st.Fingerprint) != 95 || st.Fingerprint != s.ca.fingerprint() {
		t.Errorf("fingerprint %s", st.Fingerprint)
	}
}
