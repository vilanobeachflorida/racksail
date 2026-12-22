package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Once the edge's certificate for the mail hostname is installed, the mail
// server, which the certificate's reconciler has reconciled again at once,
// names it in Postfix's and Cyrus's settings. A domain or a mailbox
// reconciled in between keeps to the certificate the server chose, even
// when the server's reconcile failed part way, so no resync takes the
// change for drift.
func TestTheEdgesCertificateTakesOver(t *testing.T) {
	ctx := context.Background()
	certs := capabilitiestest.NewCertificates()
	e := modulestest.New(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{
		capabilities.Core: {capabilities.Certificates.Provide(certs)},
	}}, append(standIns(capabilitiestest.NewDNS("example.com")), New())...)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	u := &mailUse{}
	e.MustApply(t, changeset.Request{Title: "Set up mail", Changes: u.changes(t, e)})
	server := func() *store.Object[ServerSpec, ServerStatus] {
		t.Helper()
		srv, err := serverOf(ctx, e.Store)
		if err != nil || srv == nil {
			t.Fatalf("no mail server: %v", err)
		}
		return srv
	}
	srv := server()
	if c := srv.Status.Certificate; c.Trusted || c.Chain != render.OwnChain {
		t.Fatalf("before the edge has a certificate, the server's is %+v", c)
	}
	// names reports whether Postfix's and Cyrus's settings name a chain.
	names := func(chain string) bool {
		return strings.Contains(string(readFile(t, e, render.PostfixDir+"/main.cf")), chain) &&
			strings.Contains(string(readFile(t, e, render.IMAPDConf)), chain)
	}
	resync := func(ids ...store.ID) {
		t.Helper()
		for _, id := range ids {
			if err := e.Runner.Resync(ctx, id); err != nil {
				t.Fatalf("resyncing %s: %v", id, err)
			}
		}
	}
	if !names(render.OwnChain) {
		t.Fatal("the settings don't name the server's own certificate")
	}
	if own, err := e.Machine.Backend().Certs.Get(ctx, render.OwnCertificate); err != nil || !slices.Equal(own.DNSNames, []string{srv.Status.Hostname}) {
		t.Errorf("the certificate the settings name is %+v, %v; want one for %s", own, err, srv.Status.Hostname)
	}

	// The edge's certificate is installed, as its reconciler does.
	const chain, key = "/etc/racksail/certs/mail/fullchain.pem", "/etc/racksail/certs/mail/privkey.pem"
	files := e.Machine.Backend().Files
	for _, dir := range []string{"/etc/racksail", "/etc/racksail/certs", "/etc/racksail/certs/mail"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	for _, f := range []string{chain, key} {
		if err := files.WriteFile(ctx, f, []byte("-----BEGIN TEST-----\n"), 0o640, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	certs.Issue(certName, time.Now().Add(90*24*time.Hour), "")
	resync(u.domain, u.mailbox)
	if !names(render.OwnChain) {
		t.Error("a resync of a domain or a mailbox put the edge's certificate in before the server did")
	}

	// The server's reconcile fails once both settings name it.
	e.Machine.FailNext("units.kill", "cyrus-imapd.service", errors.New("cyrus is busy"))
	if err := e.Runner.Reconcile(ctx, srv.ID, nil); err == nil {
		t.Fatal("the server's reconcile didn't fail")
	}
	if !names(chain) {
		t.Fatal("the server's settings don't name the edge's certificate")
	}
	if c := server().Status.Certificate; !c.Trusted || c.Chain != chain || c.Key != key || c.NotAfter.IsZero() {
		t.Errorf("after a reconcile that failed part way, the server's certificate is %+v", c)
	}
	resync(u.domain, u.mailbox)
	if !names(chain) {
		t.Error("a resync of a domain or a mailbox put the server's own certificate back")
	}

	if err := e.Runner.Reconcile(ctx, srv.ID, nil); err != nil {
		t.Fatal(err)
	}
	if st := server().Status; st.Phase != store.PhaseReady || !st.Certificate.Trusted {
		t.Errorf("once the server is reconciled again, its status is %+v", st)
	}
	resync(u.domain, u.mailbox, srv.ID)

	// The edge renews it in the same files. Debian's unit of Cyrus can't
	// be reloaded, so the edge isn't asked to: the server's reconcile has
	// Cyrus read the new one, without ending anyone's connection.
	for _, req := range certs.Requests() {
		if slices.Contains(req.Reload, cyrusUnit) || !slices.Contains(req.Reload, postfixUnit) {
			t.Errorf("a new certificate reloads %v", req.Reload)
		}
	}
	restarts, signals := cyrusCalls(e.Machine)
	certs.Issue(certName, time.Now().Add(150*24*time.Hour), "")
	resync(u.domain, u.mailbox)
	if r, s := cyrusCalls(e.Machine); r != restarts || s != signals {
		t.Errorf("a domain or a mailbox restarted Cyrus %d times and signaled it %d times over the server's certificate", r-restarts, s-signals)
	}
	if err := e.Runner.Reconcile(ctx, srv.ID, nil); err != nil {
		t.Fatal(err)
	}
	if r, s := cyrusCalls(e.Machine); r != restarts || s != signals+1 {
		t.Errorf("a renewed certificate restarted Cyrus %d times and signaled it %d times, want one signal", r-restarts, s-signals)
	}
	resync(u.domain, u.mailbox, srv.ID)
	if r, s := cyrusCalls(e.Machine); r != restarts || s != signals+1 {
		t.Errorf("nothing new restarted Cyrus %d times and signaled it %d times", r-restarts, s-signals-1)
	}
	if n := e.Runner.Stats().Drift; n != 0 {
		t.Errorf("%d reconciles were taken for drift", n)
	}
}

// The certificate the mail server makes for itself is for its hostname,
// and Cyrus can read its key. It stays as it is until it no longer does.
func TestEnsureOwnCertificate(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "mail"})
	c := agent.NewLocal(m.Backend(), nil)
	files, certs := m.Backend().Files, m.Backend().Certs
	ensure := func(hostname string, check bool) bool {
		t.Helper()
		res, err := EnsureOwnCertificate.Call(ctx, c, OwnCertificateInput{Hostname: hostname}, agent.CallOptions{Check: check})
		if err != nil {
			t.Fatal(err)
		}
		return res.Changed
	}
	const host = "mail.example.net"
	if !ensure(host, true) {
		t.Error("a check found nothing to do without a certificate")
	}
	if _, err := certs.Get(ctx, render.OwnCertificate); err == nil {
		t.Fatal("a check made a certificate")
	}
	if !ensure(host, false) || ensure(host, false) || ensure(host, true) {
		t.Error("the certificate isn't made once")
	}
	info, err := certs.Get(ctx, render.OwnCertificate)
	if err != nil || info.Subject != "CN="+host || info.Issuer != info.Subject || !slices.Equal(info.DNSNames, []string{host}) || time.Until(info.NotAfter) < 9*365*24*time.Hour {
		t.Errorf("the certificate is %+v, %v", info, err)
	}
	chain, _ := files.ReadFile(ctx, render.OwnChain, 0)
	key, err := files.ReadFile(ctx, render.OwnKey, 0)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(chain, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.VerifyHostname(host) != nil || leaf.IsCA {
		t.Errorf("the certificate doesn't stand for %s, or signs others: %v", host, err)
	}
	if st, err := files.Stat(ctx, render.OwnKey); err != nil || st.Owner != "root" || st.Group != mailGroup || st.Perm() != 0o640 {
		t.Errorf("its key is %v %s:%s, %v", st.Perm(), st.Owner, st.Group, err)
	}

	short, shortKey, err := selfSigned(host, time.Now().Add(-ownCertificateLife+ownCertificateLeft/2))
	if err != nil {
		t.Fatal(err)
	}
	for what, spoil := range map[string]func() error{
		"one that ends soon": func() error {
			return certs.Install(ctx, render.OwnCertificate, short, shortKey, system.Owner{Group: mailGroup})
		},
		"one without its key": func() error { return files.Remove(ctx, render.OwnKey) },
		"one with another's key": func() error {
			return files.WriteFile(ctx, render.OwnKey, shortKey, 0o640, system.Owner{Group: mailGroup})
		},
		"one whose key Cyrus can't read":     func() error { return files.Chmod(ctx, render.OwnKey, 0o600) },
		"one whose key is of no one's group": func() error { return files.Chown(ctx, render.OwnKey, system.Owner{}) },
	} {
		if err := spoil(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !ensure(host, false) || ensure(host, false) {
			t.Errorf("%s stayed, or didn't make way for one that stands", what)
		}
	}
	if !ensure("mail.example.org", false) {
		t.Error("a certificate for another hostname stayed")
	}
	if info, err := certs.Get(ctx, render.OwnCertificate); err != nil || !slices.Equal(info.DNSNames, []string{"mail.example.org"}) {
		t.Errorf("for the new hostname the certificate is %+v, %v", info, err)
	}
	if _, err := EnsureOwnCertificate.Call(ctx, c, OwnCertificateInput{Hostname: "not a host"}, agent.CallOptions{}); err == nil {
		t.Error("a certificate for something that isn't a hostname was made")
	}
	// A name too long for a certificate's common name still gets one.
	long := strings.Repeat("a", 40) + "." + strings.Repeat("b", 40) + ".example.net"
	if !ensure(long, false) {
		t.Error("a long hostname got no certificate")
	}
	if info, err := certs.Get(ctx, render.OwnCertificate); err != nil || info.Subject != "" || !slices.Equal(info.DNSNames, []string{long}) {
		t.Errorf("for a long hostname the certificate is %+v, %v", info, err)
	}
}
