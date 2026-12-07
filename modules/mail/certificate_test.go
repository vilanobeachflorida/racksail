package mail

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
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
	if c := srv.Status.Certificate; c.Trusted || c.Chain != render.SnakeoilChain {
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
	if !names(render.SnakeoilChain) {
		t.Fatal("the settings don't name the server's own certificate")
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
	if !names(render.SnakeoilChain) {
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
	if n := e.Runner.Stats().Drift; n != 0 {
		t.Errorf("%d reconciles were taken for drift", n)
	}
}
