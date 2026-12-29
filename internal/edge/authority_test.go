package edge

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/ownca"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ownAuthority is the certificate authority of a server called harbour, as
// its panel keeps it.
func ownAuthority(t *testing.T) *ownca.Service {
	t.Helper()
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
		Secrets: secrets.NewMemory(box), Owner: func(context.Context) (store.ID, error) { return server, nil }, Dir: t.TempDir(),
		Host: func() (string, error) { return "harbour", nil }, Search: func() []string { return []string{"lan"} },
		Log: slog.New(slog.DiscardHandler),
	})
	if err := ca.Refresh(t.Context(), []netip.Addr{netip.MustParseAddr("192.168.1.20")}); err != nil {
		t.Fatal(err)
	}
	return ca
}

// panelWith is how a panel with a certificate of the authority's serves
// itself.
func panelWith(t *testing.T, ca *ownca.Service) PanelTLS {
	t.Helper()
	told, err := NewPanelTLS(*ca.Certificate(), ca.Authority(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return told
}

// trusts is a device that trusts an authority and nothing else.
func trusts(t *testing.T, ca *ownca.Service) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca.Authority()) {
		t.Fatal("the authority has no certificate")
	}
	return pool
}

// opens says why a device's browser would warn about a name the edge
// serves, and nil when it wouldn't.
func (te *testEdge) opens(roots *x509.CertPool, name string) error {
	_, addr := te.Addrs()
	conf := &tls.Config{RootCAs: roots, ServerName: name}
	if net.ParseIP(name) != nil {
		// Browsers name no address they reach.
		conf = &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(st tls.ConnectionState) error {
			between := x509.NewCertPool()
			for _, c := range st.PeerCertificates[1:] {
				between.AddCert(c)
			}
			_, err := st.PeerCertificates[0].Verify(x509.VerifyOptions{DNSName: name, Roots: roots, Intermediates: between})
			return err
		}}
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, conf)
	if err != nil {
		return err
	}
	return conn.Close()
}

// looked waits until the edge looked for outdated certificates.
func (te *testEdge) looked(t *testing.T) {
	t.Helper()
	eventually(t, "the edge's look at its certificates", func() error {
		te.keeper.mu.Lock()
		defer te.keeper.mu.Unlock()
		if te.keeper.unfollowed {
			return errors.New("it is still to come")
		}
		return nil
	})
}

// eventually waits until check has nothing to say any more.
func eventually(t *testing.T, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func respond(id string, tls TLS, hosts ...string) Route {
	return Route{ID: id, Hosts: hosts, TLS: tls, Handler: Handler{Type: HandleRespond, Body: id}}
}

// A device that trusts the server's own authority opens the sites on
// private networks without a warning, by whatever kind of name, also after
// the server got another authority.
func TestTheServersAuthorityCertifiesPrivateNames(t *testing.T) {
	ctx := t.Context()
	te := startEdge(t, Options{}, func(e *Edge) { e.purgeDelay = 20 * time.Millisecond })
	ca := ownAuthority(t)
	answers := &Answers{}
	answers.SetSigner(ca)
	link := NewLink(ctx, LinkOptions{Client: te.admin, Responder: answers, Signs: true, Log: slog.New(slog.DiscardHandler)})
	defer link.Close()
	if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	owner := store.NewID("site")
	if err := link.SetRoutes(ctx, owner, []Route{
		respond("nas", TLS{}, "nas.lan"), respond("apps", TLS{}, "*.apps.lan"), respond("here", TLS{}, "127.0.0.1"),
		respond("mail", TLS{Mode: TLSBundle}, "mail.lan", "imap.lan"),
		// The authority vouches for no name that could be anybody's.
		respond("bare", TLS{}, "nas"),
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	names := []string{"nas.lan", "photos.apps.lan", "127.0.0.1", "mail.lan", "imap.lan"}
	device := trusts(t, ca)
	for _, name := range names {
		eventually(t, name, func() error { return te.opens(device, name) })
	}
	eventually(t, "nas", func() error { return te.opens(te.localRoots(t), "nas") })
	if err := te.opens(device, "nas"); err == nil {
		t.Error("the authority certified a name that could be anybody's")
	}
	// What was signed lasts, and the list says who signed it.
	certs := te.Certificates(ctx)
	issuers := map[string]string{}
	for _, c := range certs {
		issuers[c.Subject] = c.Source + " " + c.Issuer
		if lasts := c.NotAfter.Sub(c.NotBefore); c.Subject != "nas" && lasts < 80*24*time.Hour {
			t.Errorf("%s is certified for %v", c.Subject, lasts)
		}
	}
	for _, s := range []string{"nas.lan", "*.apps.lan", "127.0.0.1", "imap.lan"} {
		if !strings.HasPrefix(issuers[s], "local Racksail on harbour (") {
			t.Errorf("%s comes from %q", s, issuers[s])
		}
	}
	if !IssuedByLocalCA(strings.TrimPrefix(issuers["nas"], "local ")) {
		t.Errorf("nas comes from %q", issuers["nas"])
	}
	loads := te.Loads()

	// Somebody makes a new authority. Its file opens them all, and the
	// one before none.
	if err := ca.Replace(ctx); err != nil {
		t.Fatal(err)
	}
	if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	next := trusts(t, ca)
	for _, name := range names {
		eventually(t, name+" after the change", func() error { return te.opens(next, name) })
		if err := te.opens(device, name); err == nil {
			t.Errorf("%s still has a certificate of the authority before", name)
		}
	}
	// Once or twice for what changed at about the same time.
	if n := te.Loads() - loads; n < 1 || n > 2*len(names) {
		t.Errorf("Caddy was reloaded %d times", n)
	}
	eventually(t, "the names whose certificates changed", func() error {
		if left := te.keeper.supersededSubjects(); len(left) > 0 {
			return fmt.Errorf("Caddy is still to drop those of %v", left)
		}
		return nil
	})

	// Services beside the edge get the same certificate.
	exported, err := te.RouteCertificate(ctx, owner, "mail")
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair([]byte(exported.Certificate), []byte(exported.Key))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pair.Leaf.Verify(x509.VerifyOptions{DNSName: "imap.lan", Roots: next}); err != nil {
		t.Errorf("mail's certificate: %v", err)
	}
	// The server itself trusts what these names lead to when it visits them.
	v, err := te.Visit(ctx, "nas.lan")
	if err != nil {
		t.Fatal(err)
	}
	visitor := x509.NewCertPool()
	visitor.AppendCertsFromPEM([]byte(v.LocalRoot))
	for _, name := range []string{"nas.lan", "nas"} {
		if err := te.opens(visitor, name); err != nil {
			t.Errorf("visiting %s: %v", name, err)
		}
	}
}

// Names certified as somebody opens them follow the authority too: that of
// a route certified on demand, such as a site's temporary address, and one
// opened before its wildcard had a certificate. So does a name that got a
// route of its own later, under a wildcard Caddy keeps already.
func TestNamesSomebodyOpensFollowTheAuthority(t *testing.T) {
	ctx := t.Context()
	te := startEdge(t, Options{}, func(e *Edge) { e.purgeDelay = 20 * time.Millisecond })
	ca := ownAuthority(t)
	slow := slowSigner{Signer: ca, only: "*.apps.lan", asked: make(chan struct{}, 10), may: make(chan struct{})}
	answers := &Answers{}
	answers.SetSigner(slow)
	link := NewLink(ctx, LinkOptions{Client: te.admin, Responder: answers, Signs: true, Log: slog.New(slog.DiscardHandler)})
	defer link.Close()
	if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	if err := link.SetRoutes(ctx, store.NewID("site"), []Route{
		respond("apps", TLS{}, "*.apps.lan"), respond("temporary", TLS{Mode: TLSOnDemand}, "shop.temporary.lan"),
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	slow.signed(t)
	device := trusts(t, ca)
	names := []string{"photos.apps.lan", "shop.temporary.lan"}
	for _, name := range names {
		eventually(t, name, func() error { return te.opens(device, name) })
	}
	close(slow.may)
	certified := func(subject string) {
		t.Helper()
		eventually(t, "the certificate of "+subject, func() error {
			if !slices.ContainsFunc(te.Certificates(ctx), func(c Certificate) bool { return c.Subject == subject && c.Status == CertValid }) {
				return errors.New("it isn't there")
			}
			return nil
		})
	}
	certified("*.apps.lan")
	if err := link.SetRoutes(ctx, store.NewID("app"), []Route{respond("notes", TLS{}, "notes.apps.lan")}); err != nil {
		t.Fatal(err)
	}
	certified("notes.apps.lan")
	names = append(names, "notes.apps.lan")
	// One whose route goes again is still served with the wildcard's others.
	gone := store.NewID("app")
	if err := link.SetRoutes(ctx, gone, []Route{respond("wiki", TLS{}, "wiki.apps.lan")}); err != nil {
		t.Fatal(err)
	}
	certified("wiki.apps.lan")
	if err := link.DeleteRoutes(ctx, gone); err != nil {
		t.Fatal(err)
	}
	eventually(t, "wiki.apps.lan without its route", func() error {
		te.keeper.mu.Lock()
		defer te.keeper.mu.Unlock()
		if te.keeper.kept["wiki.apps.lan"] != nil {
			return errors.New("it is still kept")
		}
		return nil
	})
	names = append(names, "wiki.apps.lan")

	if err := ca.Replace(ctx); err != nil {
		t.Fatal(err)
	}
	if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	next := trusts(t, ca)
	for _, name := range names {
		eventually(t, name+" after the change", func() error { return te.opens(next, name) })
	}
}

// What an earlier run of the edge stored for a name somebody opened isn't
// served to anyone once it is outdated.
func TestStoredCertificatesOfAFormerAuthority(t *testing.T) {
	ctx := t.Context()
	ca := ownAuthority(t)
	answers := &Answers{}
	answers.SetSigner(ca)
	run := func(te *testEdge) *Link {
		t.Helper()
		link := NewLink(ctx, LinkOptions{Client: te.admin, Responder: answers, Signs: true, Log: slog.New(slog.DiscardHandler)})
		if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
			t.Fatal(err)
		}
		if err := link.SetRoutes(ctx, store.NewID("site"), []Route{respond("temporary", TLS{Mode: TLSOnDemand}, "shop.temporary.lan")}); err != nil {
			t.Fatal(err)
		}
		te.waitRunning(t, true)
		eventually(t, "the panel's answers", func() error {
			if !te.answered() {
				return errors.New("it doesn't answer yet")
			}
			return nil
		})
		if err := te.opens(trusts(t, ca), "shop.temporary.lan"); err != nil {
			t.Fatal(err)
		}
		return link
	}
	te := startEdge(t, Options{})
	run(te).Close()
	te.stop()
	if err := ca.Replace(ctx); err != nil {
		t.Fatal(err)
	}
	again := startEdge(t, Options{StateDir: te.opts.StateDir})
	defer run(again).Close()

	// One Caddy has already stays where it is, since renewing it takes it.
	if err := ca.Replace(ctx); err != nil {
		t.Fatal(err)
	}
	if err := again.admin.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	_, magic := again.tls()
	again.keeper.visit(ctx, "shop.temporary.lan")
	if _, _, _, err := storedCertificate(ctx, magic, "shop.temporary.lan"); err != nil {
		t.Error(err)
	}
}

// refuser is a panel that signs nothing.
type refuser struct{}

func (refuser) SignCertificate([]byte) ([]byte, error) { return nil, errors.New("no") }

// A name somebody opens that the panel doesn't sign for has the local CA's
// certificate, and isn't dropped again and again for that.
func TestNamesThePanelDoesntSignFor(t *testing.T) {
	ctx := t.Context()
	te := startEdge(t, Options{}, func(e *Edge) { e.purgeDelay = 20 * time.Millisecond })
	ca := ownAuthority(t)
	answers := &Answers{}
	answers.SetSigner(refuser{})
	link := NewLink(ctx, LinkOptions{Client: te.admin, Responder: answers, Signs: true, Log: slog.New(slog.DiscardHandler)})
	defer link.Close()
	if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	if err := link.SetRoutes(ctx, store.NewID("site"), []Route{respond("temporary", TLS{Mode: TLSOnDemand}, "shop.temporary.lan")}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	open := func() error { return te.opens(te.localRoots(t), "shop.temporary.lan") }
	eventually(t, "the local CA's certificate", open)
	loads := te.Loads()
	if err := ca.Replace(ctx); err != nil {
		t.Fatal(err)
	}
	if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "another try after the change", func() error {
		if te.Loads() == loads {
			return errors.New("the certificate wasn't dropped")
		}
		return open()
	})
	for range 20 {
		// The edge looks at its certificates for other reasons too.
		te.keeper.followLater()
		if err := open(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := te.Loads() - loads; n > 2 {
		t.Errorf("Caddy was reloaded %d times", n)
	}
}

// slowSigner signs at once, and hands out what it signed once it may. With
// only set, it does so for that name alone and hands out the rest at once.
type slowSigner struct {
	Signer
	only       string
	asked, may chan struct{}
}

func (s slowSigner) SignCertificate(request []byte) ([]byte, error) {
	chain, err := s.Signer.SignCertificate(request)
	if s.only != "" {
		block, _ := pem.Decode(request)
		if csr, err := x509.ParseCertificateRequest(block.Bytes); err != nil || !slices.Contains(csr.DNSNames, s.only) {
			return chain, err
		}
	}
	s.asked <- struct{}{}
	<-s.may
	return chain, err
}

// signed waits until it signed something.
func (s slowSigner) signed(t *testing.T) {
	t.Helper()
	select {
	case <-s.asked:
	case <-time.After(20 * time.Second):
		t.Fatal("nobody asked for a certificate")
	}
}

// What an authority signed while it was replaced comes from the one before,
// which no device trusts any more, so the name is certified once more.
func TestAuthorityReplacedWhileItSigns(t *testing.T) {
	for what, route := range map[string]Route{
		"one name": respond("nas", TLS{}, "nas.lan"), "names together": respond("mail", TLS{Mode: TLSBundle}, "nas.lan", "imap.lan"),
		"a name somebody opens": respond("temporary", TLS{Mode: TLSOnDemand}, "nas.lan"),
	} {
		t.Run(what, func(t *testing.T) { testAuthorityReplacedWhileItSigns(t, route) })
	}
}

func testAuthorityReplacedWhileItSigns(t *testing.T, route Route) {
	ctx := t.Context()
	te := startEdge(t, Options{}, func(e *Edge) { e.purgeDelay = 20 * time.Millisecond })
	ca := ownAuthority(t)
	answers := &Answers{}
	link := NewLink(ctx, LinkOptions{Client: te.admin, Responder: answers, Signs: true, Log: slog.New(slog.DiscardHandler)})
	defer link.Close()
	if route.TLS.Mode == TLSOnDemand {
		go func() {
			for ctx.Err() == nil {
				te.opens(x509.NewCertPool(), "nas.lan")
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}
	owner := store.NewID("site")
	replaced := func(when string, sign func()) {
		t.Helper()
		slow := slowSigner{Signer: ca, asked: make(chan struct{}, 10), may: make(chan struct{})}
		answers.SetSigner(slow)
		sign()
		slow.signed(t)
		if err := ca.Replace(ctx); err != nil {
			t.Fatal(err)
		}
		if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
			t.Fatal(err)
		}
		te.looked(t)
		close(slow.may)
		device := trusts(t, ca)
		eventually(t, "replaced while it is "+when, func() error { return te.opens(device, "nas.lan") })
	}
	if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	replaced("obtained", func() {
		if err := link.SetRoutes(ctx, owner, []Route{route}); err != nil {
			t.Fatal(err)
		}
	})
	replaced("renewed", func() {
		if err := ca.Replace(ctx); err != nil {
			t.Fatal(err)
		}
		if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
			t.Fatal(err)
		}
	})
}

// While the panel doesn't answer, a new name's certificate comes from the
// local CA, until the panel signs a better one. What the server's own
// authority signed before isn't given up for that.
func TestTheLocalCAStandsInForThePanel(t *testing.T) {
	ctx := t.Context()
	te := startEdge(t, Options{}, func(e *Edge) { e.purgeDelay = 20 * time.Millisecond })
	ca := ownAuthority(t)
	device := trusts(t, ca)
	if err := te.admin.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	owner := store.NewID("site")
	if err := te.admin.SetRoutes(ctx, owner, []Route{respond("nas", TLS{}, "nas.lan"), respond("mail", TLS{Mode: TLSBundle}, "mail.lan", "imap.lan")}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	names := []string{"nas.lan", "imap.lan"}
	for _, name := range names {
		eventually(t, name, func() error { return te.opens(te.localRoots(t), name) })
	}

	answers := &Answers{}
	answers.SetSigner(ca)
	panel, stop := context.WithCancel(ctx)
	defer stop()
	answered := make(chan error, 1)
	go func() { answered <- AnswerQuestions(panel, te.admin, answers, slog.New(slog.DiscardHandler)) }()
	for _, name := range names {
		eventually(t, name+" once the panel answers", func() error { return te.opens(device, name) })
	}

	stop()
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	te.questions.mu.Lock()
	te.questions.now = func() time.Time { return time.Now().Add(2 * pollGrace) }
	te.questions.mu.Unlock()
	if te.answered() {
		t.Fatal("the panel still counts as answering")
	}
	eventually(t, "the renewal without the panel", func() error {
		// The one before may still be ending, which this one waits for.
		if !te.keeper.renew("nas.lan", true) {
			t.Fatal("nas.lan isn't kept")
		}
		i := slices.IndexFunc(te.Certificates(ctx), func(c Certificate) bool { return c.Subject == "nas.lan" && c.Status == CertFailed })
		if i < 0 {
			return errors.New("it didn't fail")
		}
		return nil
	})
	for _, name := range names {
		if err := te.opens(device, name); err != nil {
			t.Errorf("%s while the panel is away: %v", name, err)
		}
	}
}

// A panel that restarts may miss that somebody opens a name. The local CA
// certifies that then, and the server's own authority once the panel is back.
func TestTheLocalCAStandsInWhileThePanelRestarts(t *testing.T) {
	ctx := t.Context()
	te := startEdge(t, Options{}, func(e *Edge) { e.purgeDelay, e.signWithin = 20*time.Millisecond, 500*time.Millisecond })
	ca := ownAuthority(t)
	device := trusts(t, ca)
	if err := te.admin.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, store.NewID("site"), []Route{respond("temporary", TLS{Mode: TLSOnDemand}, "shop.temporary.lan", "blog.temporary.lan")}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	answers := &Answers{}
	answers.SetSigner(ca)
	starts := func() (stops func()) {
		panel, stop := context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			AnswerQuestions(panel, te.admin, answers, slog.New(slog.DiscardHandler))
		}()
		return func() { stop(); <-stopped }
	}
	stops := starts()
	eventually(t, "a name while the panel answers", func() error { return te.opens(device, "shop.temporary.lan") })
	stops()
	eventually(t, "a name while it restarts", func() error { return te.opens(te.localRoots(t), "blog.temporary.lan") })
	defer starts()()
	eventually(t, "that name once it is back", func() error { return te.opens(device, "blog.temporary.lan") })
}

// lateSigner refuses the first request once it may, and signs the others.
type lateSigner struct {
	Signer
	first      *atomic.Bool
	asked, may chan struct{}
}

func (s lateSigner) SignCertificate(request []byte) ([]byte, error) {
	if s.first.CompareAndSwap(false, true) {
		close(s.asked)
		<-s.may
		return nil, errors.New("too late")
	}
	return s.Signer.SignCertificate(request)
}

// A certificate that was still being made when the edge looked for outdated
// ones is looked at once it is there.
func TestCertificatesStillBeingMadeAreLookedAtLater(t *testing.T) {
	ctx := t.Context()
	te := startEdge(t, Options{}, func(e *Edge) { e.purgeDelay, e.signWithin = 20*time.Millisecond, time.Second })
	ca := ownAuthority(t)
	late := lateSigner{Signer: ca, first: &atomic.Bool{}, asked: make(chan struct{}), may: make(chan struct{})}
	answers := &Answers{}
	answers.SetSigner(late)
	link := NewLink(ctx, LinkOptions{Client: te.admin, Responder: answers, Signs: true, Log: slog.New(slog.DiscardHandler)})
	defer link.Close()
	if err := link.SetPanelTLS(ctx, panelWith(t, ca)); err != nil {
		t.Fatal(err)
	}
	if err := link.SetRoutes(ctx, store.NewID("site"), []Route{respond("temporary", TLS{Mode: TLSOnDemand}, "shop.temporary.lan")}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		te.opens(x509.NewCertPool(), "shop.temporary.lan")
	}()
	<-late.asked
	te.keeper.changed()
	te.looked(t)
	close(late.may)
	<-opened
	device := trusts(t, ca)
	eventually(t, "the certificate made after that", func() error { return te.opens(device, "shop.temporary.lan") })

	// One that got none isn't waited for forever.
	te.keeper.mu.Lock()
	te.keeper.visited["lost.lan"] = visit{at: time.Now().Add(-time.Minute)}
	te.keeper.mu.Unlock()
	if te.keeper.lookAt("lost.lan") {
		t.Error("a certificate that was never made is still waited for")
	}
}

// requestFor is a certificate request for names and addresses.
func requestFor(t *testing.T, names ...string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	req := &x509.CertificateRequest{}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			req.IPAddresses = append(req.IPAddresses, ip)
		} else {
			req.DNSNames = append(req.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, req, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

// Someone who takes over the edge can't have the server's own authority
// certify what the panel never had the edge serve, such as the router of
// the people whose devices trust it.
func TestTheEdgeGetsNoCertificatesForWhatItDoesntServe(t *testing.T) {
	ctx := t.Context()
	te := startEdge(t, Options{Dev: true})
	answers := &Answers{}
	answers.SetSigner(&signer{answer: "signed"})
	answers.ApproveNames(func(_ context.Context, name string) (bool, error) { return name == "customer.lan", nil })
	panel, err := PanelRouteAt([]string{"panel.lan"}, "127.0.0.1:1", "", true)
	if err != nil {
		t.Fatal(err)
	}
	link := NewLink(ctx, LinkOptions{Client: te.admin, Responder: answers, Panel: &panel, Signs: true, Log: slog.New(slog.DiscardHandler)})
	defer link.Close()
	site, app := store.NewID("site"), store.NewID("app")
	if err := link.SetRoutes(ctx, site, []Route{respond("nas", TLS{}, "nas.lan", "192.168.1.20")}); err != nil {
		t.Fatal(err)
	}
	if err := link.SetRoutes(ctx, app, []Route{respond("apps", TLS{}, "*.apps.lan"), respond("rest", TLS{Mode: TLSOff}, CatchAll)}); err != nil {
		t.Fatal(err)
	}
	r := linkResponder{answers, link}
	for _, names := range [][]string{{"nas.lan"}, {"NAS.lan"}, {"192.168.1.20"}, {"*.apps.lan"}, {"photos.apps.lan"}, {"panel.lan"}, {"nas.lan", "photos.apps.lan"}} {
		if got, err := r.SignCertificate(ctx, requestFor(t, names...)); err != nil || got != "signed" {
			t.Errorf("%v: %q, %v", names, got, err)
		}
	}
	// Nor for a site of another server's, though the panel lets that have
	// its certificate.
	for _, names := range [][]string{{"router.lan"}, {"nas.lan", "router.lan"}, {"customer.lan"}, {"192.168.1.1"}, {"a.photos.apps.lan"}, {"apps.lan"}, {"*.lan"}, {"*.nas.lan"}} {
		if got, err := r.SignCertificate(ctx, requestFor(t, names...)); !errors.Is(err, ErrDenied) {
			t.Errorf("%v: %q, %v", names, got, err)
		}
	}
	for _, request := range []string{"", "request", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: []byte("no")}))} {
		if got, err := r.SignCertificate(ctx, request); err == nil {
			t.Errorf("%q: %q", request, got)
		}
	}
	// The edge of another server gets none, not even for its own sites.
	theirs := NewLink(ctx, LinkOptions{Client: te.admin, Responder: answers, Log: slog.New(slog.DiscardHandler)})
	defer theirs.Close()
	if err := theirs.SetRoutes(ctx, site, []Route{respond("nas", TLS{}, "nas.lan", "192.168.1.20")}); err != nil {
		t.Fatal(err)
	}
	if got, err := (linkResponder{answers, theirs}).SignCertificate(ctx, requestFor(t, "nas.lan")); !errors.Is(err, ErrNoSigner) {
		t.Errorf("for another server's edge: %q, %v", got, err)
	}
	// Once a route is gone, so is its name.
	if err := link.DeleteRoutes(ctx, site); err != nil {
		t.Fatal(err)
	}
	if got, err := r.SignCertificate(ctx, requestFor(t, "nas.lan")); !errors.Is(err, ErrDenied) {
		t.Errorf("after its route went: %q, %v", got, err)
	}
}

// The edge keeps which authority the server has for its next start, and
// takes none that isn't one.
func TestTheEdgeKeepsTheServersAuthority(t *testing.T) {
	ctx := t.Context()
	ca := ownAuthority(t)
	te := startEdge(t, Options{Dev: true})
	told := panelWith(t, ca)
	broken := told
	broken.Authority = "no certificate"
	if err := te.admin.SetPanelTLS(ctx, broken); err == nil {
		t.Error("the edge took an authority that isn't a certificate")
	}
	if err := te.admin.SetPanelTLS(ctx, told); err != nil {
		t.Fatal(err)
	}
	dir := te.opts.StateDir
	te.stop()
	again := startEdge(t, Options{Dev: true, StateDir: dir})
	eventually(t, "the edge after a restart", func() error {
		block, _ := pem.Decode(ca.Authority())
		if has := again.authority(); has == nil || !bytes.Equal(has.Raw, block.Bytes) {
			return errors.New("it doesn't know the authority")
		}
		return nil
	})
}

// Caddy has nowhere to keep certificates while it is stopped. Someone who
// opens a port of the edge's right then doesn't end it.
func TestCertificatesWithoutCaddy(t *testing.T) {
	startEdge(t, Options{Dev: true}).stop()
	if cert := loadedCertificate("nas.lan", time.Now()); cert != nil {
		t.Errorf("it has %v", cert.Leaf.DNSNames)
	}
}
