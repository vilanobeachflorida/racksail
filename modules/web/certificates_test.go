package web

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// testCert is a certificate an authority of the test's issued, in PEM,
// with its key.
type testCert struct {
	chain, key string
}

// issue makes a certificate for names, valid from notBefore to notAfter,
// with the authority's certificate after it in the chain.
func issue(t *testing.T, names []string, notBefore, notAfter time.Time) testCert {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Authority"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: notBefore.Add(-time.Hour), NotAfter: notAfter.Add(time.Hour), KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: names[0]}, NotBefore: notBefore, NotAfter: notAfter,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			leaf.IPAddresses = append(leaf.IPAddresses, ip)
		} else {
			leaf.DNSNames = append(leaf.DNSNames, n)
		}
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	chain := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})) + string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	return testCert{chain: chain, key: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))}
}

// valid is a certificate for names that is valid for a year.
func valid(t *testing.T, names ...string) testCert {
	t.Helper()
	return issue(t, names, time.Now().Add(-time.Hour), time.Now().AddDate(1, 0, 0))
}

// upload makes an uploaded certificate in the test's account.
func (e *testEnv) upload(t *testing.T, name string, c testCert) *store.Object[CertificateSpec, CertificateStatus] {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Upload " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Certificate.Name(), Scope: e.scope,
		Spec: modulestest.JSON(t, CertificateSpec{Name: name, Chain: c.chain}), Secrets: map[string]string{"key": c.key},
	}}})
	return e.certificate(t, cs.Changes[0].ID)
}

func (e *testEnv) certificate(t *testing.T, id store.ID) *store.Object[CertificateSpec, CertificateStatus] {
	t.Helper()
	r, err := e.Store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := Certificate.Decode(r)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// tlsOf says how the site's routes serve each host: the uploaded
// certificate's name, or the mode.
func tlsOf(routes []edge.Route) map[string]string {
	out := map[string]string{}
	for _, r := range routes {
		for _, h := range r.Hosts {
			how := string(r.TLS.Mode)
			if r.TLS.Mode == edge.TLSCertificate {
				how = r.TLS.Certificate
			}
			if was, ok := out[h]; ok && was != how {
				how = was + "," + how
			}
			out[h] = how
		}
	}
	return out
}

// A certificate uploaded for a site's names is installed for the edge,
// and the site's routes serve those names with it, its temporary address
// with the edge's own, until it goes.
func TestAnUploadedCertificateServesASitesNames(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, WWW: WWWApex, Stack: StackStatic}, nil)
	other := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.org"}}, Stack: StackStatic}, nil)

	c := e.upload(t, "Shop", valid(t, "shop.example.com", "www.shop.example.com"))
	if c.Status.Phase != store.PhaseReady {
		t.Fatalf("the certificate is %s: %s", c.Status.Phase, c.Status.Message)
	}
	dir := path.Join(system.CertsDir, string(c.ID))
	if c.Status.Installed != string(c.ID) || !e.exists(path.Join(dir, "fullchain.pem")) || !e.exists(path.Join(dir, "privkey.pem")) {
		t.Fatalf("installed as %q; files there: %v", c.Status.Installed, e.exists(dir))
	}
	if !slices.Equal(c.Status.Names, []string{"shop.example.com", "www.shop.example.com"}) || c.Status.Issuer != "Test Authority" ||
		len(c.Status.Fingerprint) != 64 || c.Status.NotAfter.IsZero() {
		t.Errorf("the status says %+v", c.Status)
	}
	if !slices.Equal(c.Status.Sites, []store.ID{s.ID}) {
		t.Errorf("the sites that serve its names are %v, not %s alone", c.Status.Sites, s.ID)
	}
	key, err := e.Machine.Backend().Files.Stat(ctx, path.Join(dir, "privkey.pem"))
	if err != nil || key.Mode&0o077 != 0o040 || key.Group != certificateEdgeGroup {
		t.Errorf("the key is %v %s, %v; only root and the edge read it", key.Mode, key.Group, err)
	}

	// The certificate's reconcile has the site reconciled again.
	before := e.storedCertificate(t, c.ID, func(st *CertificateStatus) { st.Installed, st.Fingerprint = "", "" })
	deps := (&certificateReconciler{m: e.mod}).Notify(ctx, before, modulestest.JSON(t, c.Status))
	if len(deps) != 1 || deps[0].ID != s.ID {
		t.Fatalf("the reconcile names %v to reconcile again", deps)
	}
	if err := e.Runner.Resync(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	got := tlsOf(e.edge.routesOf(s.ID))
	if got["shop.example.com"] != string(c.ID) {
		t.Errorf("shop.example.com is served with %q, not the uploaded certificate: %v", got["shop.example.com"], got)
	}
	for host, how := range got {
		if !strings.HasSuffix(host, "shop.example.com") && how == string(c.ID) {
			t.Errorf("%s, the temporary address, is served with the uploaded certificate", host)
		}
	}
	if len(got) < 2 {
		t.Errorf("the site serves only %v, and no temporary address", got)
	}
	if err := e.Runner.Resync(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	for host, how := range tlsOf(e.edge.routesOf(other.ID)) {
		if how == string(c.ID) {
			t.Errorf("another site's %s is served with it", host)
		}
	}

	// Once it goes, so do its files, and the site serves its names with
	// the edge's own certificates.
	cur := e.certificate(t, c.ID)
	e.MustApply(t, changeset.Request{Title: "Delete Shop", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Certificate.Name(), ID: c.ID, Revision: cur.Revision,
	}}})
	if e.exists(dir) {
		t.Error("the certificate's files stayed")
	}
	deps = (&certificateReconciler{m: e.mod}).Notify(ctx, e.deleted(t, cur), modulestest.JSON(t, cur.Status))
	if len(deps) != 1 || deps[0].ID != s.ID {
		t.Fatalf("deleting it names %v to reconcile again", deps)
	}
	if err := e.Runner.Resync(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	for host, how := range tlsOf(e.edge.routesOf(s.ID)) {
		if how == string(c.ID) {
			t.Errorf("%s is still served with the certificate that went", host)
		}
	}
}

// A certificate's status lists every site that serves it, those that took
// it up after it last changed included, so replacing it with one for
// other names, or deleting it, has them all let it go at once, through
// the queue, rather than at their next resync.
func TestSitesThatTookACertificateUpLetItGo(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(run, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	wait := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait("the first pass of the queue", func() bool {
		st := e.Runner.Stats()
		return st.Resyncs > 0 && st.Queued == 0 && st.Running == 0
	})

	c := e.upload(t, "Shop", valid(t, "shop.example.com", "blog.example.com"))
	if len(c.Status.Sites) != 0 {
		t.Fatalf("before any site, the certificate lists %v", c.Status.Sites)
	}
	// One site is made after the upload, another gains one of its names.
	late := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic}, nil)
	grown := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.org"}}, Stack: StackStatic}, nil)
	e.update(t, grown.ID, func(s *SiteSpec) { s.Domains = append(s.Domains, SiteDomain{Name: "blog.example.com"}) })
	served := func(site store.ID, host string) string { return tlsOf(e.edge.routesOf(site))[host] }
	if served(late.ID, "shop.example.com") != string(c.ID) || served(grown.ID, "blog.example.com") != string(c.ID) {
		t.Fatalf("the sites serve %q and %q", served(late.ID, "shop.example.com"), served(grown.ID, "blog.example.com"))
	}
	lists := func(want ...store.ID) func() bool {
		return func() bool {
			got := slices.Clone(e.certificate(t, c.ID).Status.Sites)
			slices.Sort(got)
			slices.Sort(want)
			return slices.Equal(got, want)
		}
	}
	wait("the certificate to list the sites that took it up", lists(late.ID, grown.ID))
	for _, id := range []store.ID{late.ID, grown.ID} {
		if got := e.site(t, id).Status.Certificates; !slices.Equal(got, []store.ID{c.ID}) {
			t.Errorf("%s says it serves %v", id, got)
		}
	}

	// Replaced with one for other names, it no longer serves theirs.
	other := valid(t, "other.example.net")
	cur := e.certificate(t, c.ID)
	e.MustApply(t, changeset.Request{Title: "Replace Shop", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Certificate.Name(), ID: c.ID, Revision: cur.Revision,
		Spec: modulestest.JSON(t, CertificateSpec{Name: "Shop", Chain: other.chain}), Secrets: map[string]string{"key": other.key},
	}}})
	wait("the sites to let the replaced certificate go", func() bool {
		return served(late.ID, "shop.example.com") != string(c.ID) && served(grown.ID, "blog.example.com") != string(c.ID)
	})
	wait("the certificate to list no site", lists())

	// For their names again, they take it up; deleted, they let it go.
	again := valid(t, "shop.example.com", "blog.example.com")
	cur = e.certificate(t, c.ID)
	e.MustApply(t, changeset.Request{Title: "Replace Shop again", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Certificate.Name(), ID: c.ID, Revision: cur.Revision,
		Spec: modulestest.JSON(t, CertificateSpec{Name: "Shop", Chain: again.chain}), Secrets: map[string]string{"key": again.key},
	}}})
	wait("the sites to take the certificate up again", func() bool {
		return served(late.ID, "shop.example.com") == string(c.ID) && served(grown.ID, "blog.example.com") == string(c.ID)
	})
	cur = e.certificate(t, c.ID)
	e.MustApply(t, changeset.Request{Title: "Delete Shop", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Certificate.Name(), ID: c.ID, Revision: cur.Revision,
	}}})
	wait("the sites to let the deleted certificate go", func() bool {
		return served(late.ID, "shop.example.com") != string(c.ID) && served(grown.ID, "blog.example.com") != string(c.ID)
	})
	wait("the sites to say they serve no certificate", func() bool {
		return len(e.site(t, late.ID).Status.Certificates) == 0 && len(e.site(t, grown.ID).Status.Certificates) == 0
	})
}

// storedCertificate is a certificate as it was stored, with its status
// changed as given, as a reconcile reads it before applying.
func (e *testEnv) storedCertificate(t *testing.T, id store.ID, change func(*CertificateStatus)) *store.Resource {
	t.Helper()
	r, err := e.Store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := Certificate.Decode(r)
	if err != nil {
		t.Fatal(err)
	}
	change(&obj.Status)
	r.Status = modulestest.JSON(t, obj.Status)
	return r
}

// deleted is a certificate as a reconcile of its deletion reads it.
func (e *testEnv) deleted(t *testing.T, c *store.Object[CertificateSpec, CertificateStatus]) *store.Resource {
	t.Helper()
	now := time.Now()
	return &store.Resource{ID: c.ID, Kind: Certificate.Name(), Scope: c.Scope, Spec: modulestest.JSON(t, c.Spec),
		Status: modulestest.JSON(t, c.Status), DeletedAt: &now}
}

// A certificate is refused, before anything changes, when its key isn't
// its own, when it expired or when what is given isn't a site's
// certificate.
func TestUploadedCertificatesAreChecked(t *testing.T) {
	e := newTestEnv(t)
	good := valid(t, "shop.example.com")
	stranger := valid(t, "shop.example.com")
	expired := issue(t, []string{"shop.example.com"}, time.Now().AddDate(-1, 0, 0), time.Now().Add(-time.Hour))
	caOnly := good.chain[strings.Index(good.chain, "-----END CERTIFICATE-----")+len("-----END CERTIFICATE-----\n"):]
	for _, c := range []struct {
		name, chain, key, want string
	}{
		{"another key", good.chain, stranger.key, "isn't the certificate's private key"},
		{"expired", expired.chain, expired.key, "it expired on"},
		{"a key as the chain", good.key, good.key, "put only certificates here"},
		{"the authority alone", caOnly, good.key, "an authority's"},
		{"nothing", "hello", good.key, "no PEM certificate"},
		{"no key", good.chain, "", "give the certificate's private key"},
	} {
		t.Run(c.name, func(t *testing.T) {
			secrets := map[string]string{"key": c.key}
			if c.key == "" {
				secrets = nil
			}
			cs, err := e.Submit(t, changeset.Request{Title: "Upload", Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: Certificate.Name(), Scope: e.scope,
				Spec: modulestest.JSON(t, CertificateSpec{Name: c.name, Chain: c.chain}), Secrets: secrets,
			}}})
			msg := ""
			switch {
			case err != nil:
				msg = err.Error()
				if b, mErr := json.Marshal(err); mErr == nil {
					msg += string(b)
				}
			case cs.State == changeset.StateApplied:
				t.Fatal("it was taken")
			default:
				msg = cs.Error
			}
			if !strings.Contains(msg, c.want) {
				t.Errorf("refused with %q, not %q", msg, c.want)
			}
		})
	}
}

// Of the uploaded certificates for a name, the one that lasts longest
// serves it, a wildcard serves names one label below, and the rest stay
// with the edge's own.
func TestTheLongestLastingCertificateServesAName(t *testing.T) {
	now := time.Now()
	certs := []installedCert{
		{Installed: "cert_short", Names: []string{"shop.example.com"}, NotAfter: now.AddDate(0, 1, 0)},
		{Installed: "cert_long", Names: []string{"shop.example.com", "*.example.com"}, NotAfter: now.AddDate(1, 0, 0)},
		{Installed: "cert_addr", Names: []string{"192.0.2.7"}, NotAfter: now.AddDate(0, 2, 0)},
	}
	rest, uploaded := byCertificate(certs, []string{"shop.example.com", "blog.example.com", "a.b.example.com", "example.com", "192.0.2.7", "shop.example.org"})
	if !slices.Equal(rest, []string{"a.b.example.com", "example.com", "shop.example.org"}) {
		t.Errorf("the edge's own serve %v", rest)
	}
	if !slices.Equal(uploaded["cert_long"], []string{"shop.example.com", "blog.example.com"}) || !slices.Equal(uploaded["cert_addr"], []string{"192.0.2.7"}) || len(uploaded) != 2 {
		t.Errorf("uploaded certificates serve %v", uploaded)
	}
}

// The sites whose names an uploaded certificate covers are reconciled when
// it becomes valid and when it expires, as the sites judge it then, and
// a certificate that changes has the times looked for again at once.
func TestSitesTakeUpAndLetGoOfUploadedCertificatesOnTime(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	shop := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic}, nil)
	blog := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.org"}}, Stack: StackStatic}, nil)
	now := time.Now()
	later := e.upload(t, "Later", issue(t, []string{"shop.example.com"}, now.Add(time.Hour), now.Add(2*time.Hour)))
	yearly := e.upload(t, "Yearly", valid(t, "blog.example.org"))
	from, until := later.Status.NotBefore, later.Status.NotAfter
	if from.IsZero() || until.IsZero() || yearly.Status.NotAfter.IsZero() {
		t.Fatalf("the certificates' statuses lack their times: %+v, %+v", later.Status, yearly.Status)
	}

	type queued struct {
		site   store.ID
		reason string
	}
	turns := func(since, at time.Time) ([]queued, time.Time) {
		t.Helper()
		var got []queued
		next, err := certificateTurns(ctx, e.Store, since, at, func(id store.ID, reason string) { got = append(got, queued{id, reason}) })
		if err != nil {
			t.Fatal(err)
		}
		return got, next
	}
	if got, next := turns(now, now); len(got) != 0 || !next.Equal(from) {
		t.Errorf("before anything turns: %v, next at %v rather than %v", got, next, from)
	}
	got, next := turns(now, from)
	if want := []queued{{shop.ID, "a certificate uploaded for its names became valid"}}; !slices.Equal(got, want) || !next.Equal(until) {
		t.Errorf("when one becomes valid: %v, next at %v; want %v, next at %v", got, next, want, until)
	}
	got, next = turns(from, until)
	if want := []queued{{shop.ID, "a certificate uploaded for its names expired"}}; !slices.Equal(got, want) || !next.Equal(yearly.Status.NotAfter) {
		t.Errorf("when it expires: %v, next at %v; want %v, next at %v", got, next, want, yearly.Status.NotAfter)
	}
	// The sites judge it at those times as the turns do.
	for _, c := range []struct {
		at     time.Time
		serves bool
	}{{from.Add(-time.Nanosecond), false}, {from, true}, {until.Add(-time.Nanosecond), true}, {until, false}} {
		certs, err := accountCertificates(ctx, e.Store, e.scope, c.at)
		if err != nil {
			t.Fatal(err)
		}
		if serves := certificateFor(certs, "shop.example.com") == later.Status.Installed; serves != c.serves {
			t.Errorf("at %v the certificate serves shop.example.com: %v", c.at, serves)
		}
	}
	if got, _ := turns(until, until.Add(time.Hour)); len(got) != 0 {
		t.Errorf("nothing turned and %v were reconciled", got)
	}
	if got, _ := turns(yearly.Status.NotAfter.Add(-time.Second), yearly.Status.NotAfter); len(got) != 1 || got[0].site != blog.ID {
		t.Errorf("when the other expires: %v", got)
	}
}

// A site is reconciled as soon as its uploaded certificate expires, the
// follower having looked again when the certificate was installed rather
// than sleeping through it.
func TestAnExpiringCertificatesSiteIsReconciledThen(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newTestEnv(t)
	shop := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic}, nil)
	// A follower of its own, with nothing to follow yet, sleeps for long.
	m := New()
	m.setServices(e.Services)
	queued := make(chan store.ID, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.followCertificates(ctx, func(id store.ID, _ string) { queued <- id })
	}()
	c := e.upload(t, "Brief", issue(t, []string{"shop.example.com"}, time.Now().Add(-time.Hour), time.Now().Add(2*time.Second)))
	// As the certificate's reconcile tells the module once it is stored.
	before := e.storedCertificate(t, c.ID, func(st *CertificateStatus) { st.Installed, st.Fingerprint = "", "" })
	(&certificateReconciler{m: m}).Notify(ctx, before, modulestest.JSON(t, c.Status))
	select {
	case id := <-queued:
		if id != shop.ID {
			t.Errorf("%s was reconciled, not the site", id)
		}
		if time.Now().Before(c.Status.NotAfter) {
			t.Errorf("the site was reconciled before its certificate expired at %v", c.Status.NotAfter)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the site wasn't reconciled when its certificate expired at %v", c.Status.NotAfter)
	}
	cancel()
	<-done
}

// An uploaded certificate travels in the account's archive as a
// certificate item with its chain and key, and comes back from it.
func TestUploadedCertificatesTravelInArchives(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	c := valid(t, "shop.example.com")
	up := e.upload(t, "Shop", c)
	r, err := e.Store.Get(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	arch := accountArchive{m: e.mod}
	exp, err := arch.Export(ctx, e.Store, r, "/srv/racksail/exports/x")
	if err != nil {
		t.Fatal(err)
	}
	if len(exp.Items) != 1 || exp.Items[0].Type != capabilities.ItemCertificate || exp.Items[0].Resource != up.ID ||
		!slices.Equal(exp.Items[0].Certificate.Hosts, []string{"shop.example.com"}) || exp.Items[0].Validate() != nil {
		t.Fatalf("exported %+v", exp.Items)
	}
	if len(exp.Contents) != 1 || exp.Contents[0].Name != "pem" || exp.Contents[0].Format != capabilities.FormatPEM || len(exp.Steps) != 2 {
		t.Errorf("the chain goes in %+v by %d steps", exp.Contents, len(exp.Steps))
	}
	if len(exp.Secrets) != 1 || exp.Secrets[0].Name != "key" || exp.Secrets[0].Value != c.key {
		t.Errorf("the key travels as %+v", exp.Secrets)
	}

	// Into another account, from the archive's resources.
	other, _ := e.account(t)
	plan, err := arch.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: other, Items: exp.Items, Secrets: exp.Secrets,
		Resources: map[store.ID]capabilities.ArchivedResource{up.ID: {ID: up.ID, Kind: Certificate.Name(), Spec: r.Spec}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || len(plan.Skipped) != 0 {
		t.Fatalf("the import makes %+v, skipping %+v", plan.Changes, plan.Skipped)
	}
	ch := plan.Changes[0]
	var spec CertificateSpec
	if err := json.Unmarshal(ch.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if ch.Kind != Certificate.Name() || ch.Scope != other || spec.Name != "Shop" || spec.Chain != c.chain || ch.Secrets["key"] != c.key || plan.IDs[exp.Items[0].Key] != ch.ID {
		t.Errorf("the import makes %+v %+v", ch, spec)
	}
	cs := e.MustApply(t, changeset.Request{Title: "Import", Changes: plan.Changes})
	if got := e.certificate(t, cs.Changes[0].ID); got.Status.Phase != store.PhaseReady || got.Scope != other {
		t.Errorf("the imported certificate is %s in %v: %s", got.Status.Phase, got.Scope, got.Status.Message)
	}

	// Into the same account again, under a name of its own.
	plan, err = arch.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: e.scope, Items: exp.Items, Secrets: exp.Secrets,
		Resources: map[store.ID]capabilities.ArchivedResource{up.ID: {ID: up.ID, Kind: Certificate.Name(), Spec: r.Spec}},
	})
	if err != nil || len(plan.Changes) != 1 {
		t.Fatalf("importing it again: %+v, %v", plan, err)
	}
	if err := json.Unmarshal(plan.Changes[0].Spec, &spec); err != nil || spec.Name != "Shop (2)" {
		t.Errorf("the second one is called %q", spec.Name)
	}
}

// A certificate another panel had comes over with its chain from the
// data the migration copied here and its key from what it read; one that
// can't serve its names here stays behind, saying why.
func TestMigratedCertificatesComeOver(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	c := valid(t, "demo.example.com", "www.demo.example.com")
	stranger := valid(t, "demo.example.com")
	expired := issue(t, []string{"old.example.com"}, time.Now().AddDate(-1, 0, 0), time.Now().Add(-time.Hour))
	staged := "/srv/racksail/migration/mig_test/demo/certificate-demo.example.com/pem.pem"
	write := func(p, content string) {
		t.Helper()
		if _, err := agent.EnsureDir.Call(ctx, e.Agent, agent.EnsureDirInput{Path: path.Dir(p), Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := agent.WriteFile.Call(ctx, e.Agent, agent.WriteFileInput{Path: p, Content: []byte(content), Mode: 0o600}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	write(staged, c.chain)
	write("/srv/racksail/migration/mig_test/demo/old.pem", expired.chain)
	item := func(host string) capabilities.ArchiveItem {
		return capabilities.ArchiveItem{
			Type: capabilities.ItemCertificate, Key: "certificate:" + host, Title: host,
			Certificate: &capabilities.CertificateItem{Hosts: []string{host}},
			Data:        []capabilities.ItemData{{Name: "pem", Type: capabilities.ContentCertificate, Format: capabilities.FormatPEM}},
		}
	}
	req := capabilities.ArchiveImport{
		Scope: e.scope,
		Items: []capabilities.ArchiveItem{item("demo.example.com"), item("nokey.example.com"), item("old.example.com"), item("nochain.example.com")},
		Data: []capabilities.ImportData{
			{Item: "certificate:demo.example.com", Name: "pem", Type: capabilities.ContentCertificate, Format: capabilities.FormatPEM, Path: staged},
			{Item: "certificate:nokey.example.com", Name: "pem", Type: capabilities.ContentCertificate, Format: capabilities.FormatPEM, Path: staged},
			{Item: "certificate:old.example.com", Name: "pem", Type: capabilities.ContentCertificate, Format: capabilities.FormatPEM, Path: "/srv/racksail/migration/mig_test/demo/old.pem"},
		},
		Secrets: []capabilities.ArchiveSecret{
			{Item: "certificate:demo.example.com", Name: "key", Value: c.key},
			{Item: "certificate:old.example.com", Name: "key", Value: expired.key},
			{Item: "certificate:nochain.example.com", Name: "key", Value: c.key},
		},
	}
	plan, err := accountArchive{m: e.mod}.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.IDs["certificate:demo.example.com"] != plan.Changes[0].ID || plan.Changes[0].Secrets["key"] != c.key {
		t.Fatalf("the import makes %+v", plan.Changes)
	}
	why := map[string]string{}
	for _, s := range plan.Skipped {
		why[s.Key] = s.Reason
	}
	for key, want := range map[string]string{
		"certificate:nokey.example.com":   "private key didn't come with it",
		"certificate:old.example.com":     "expired on",
		"certificate:nochain.example.com": "chain didn't come with it",
	} {
		if !strings.Contains(why[key], want) {
			t.Errorf("%s stays behind because %q, not %q", key, why[key], want)
		}
	}
	cs := e.MustApply(t, changeset.Request{Title: "Import", Changes: plan.Changes})
	if got := e.certificate(t, cs.Changes[0].ID); got.Status.Phase != store.PhaseReady || got.Spec.Name != "demo.example.com" {
		t.Errorf("the migrated certificate %q is %s: %s", got.Spec.Name, got.Status.Phase, got.Status.Message)
	}

	// Under a renamed domain, or with another certificate's key, it stays
	// behind.
	req.Items, req.Data = req.Items[:1], req.Data[:1]
	req.Domains = map[string]string{"demo.example.com": "demo.example.net"}
	plan, err = accountArchive{m: e.mod}.Import(ctx, e.Store, req)
	if err != nil || len(plan.Changes) != 0 || len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0].Reason, "comes over as demo.example.net") {
		t.Errorf("under a renamed domain: %+v, %v", plan, err)
	}
	req.Domains = nil
	req.Secrets = []capabilities.ArchiveSecret{{Item: "certificate:demo.example.com", Name: "key", Value: stranger.key}}
	plan, err = accountArchive{m: e.mod}.Import(ctx, e.Store, req)
	if err != nil || len(plan.Changes) != 0 || len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0].Reason, "isn't its own") {
		t.Errorf("with another key: %+v, %v", plan, err)
	}

	// A source that keeps a certificate in one file with its key sends its
	// chain with the key, and nothing is copied.
	sent := valid(t, "sent.example.com")
	req.Items = []capabilities.ArchiveItem{{Type: capabilities.ItemCertificate, Key: "certificate:sent.example.com", Title: "sent.example.com",
		Certificate: &capabilities.CertificateItem{Hosts: []string{"sent.example.com"}}}}
	req.Data = nil
	req.Secrets = []capabilities.ArchiveSecret{
		{Item: "certificate:sent.example.com", Name: "key", Value: sent.key},
		{Item: "certificate:sent.example.com", Name: "chain", Value: sent.chain},
	}
	plan, err = accountArchive{m: e.mod}.Import(ctx, e.Store, req)
	if err != nil || len(plan.Changes) != 1 || len(plan.Skipped) != 0 {
		t.Fatalf("with its chain among the secrets: %+v, %v", plan, err)
	}
	var spec CertificateSpec
	if err := json.Unmarshal(plan.Changes[0].Spec, &spec); err != nil || spec.Chain != sent.chain || plan.Changes[0].Secrets["key"] != sent.key {
		t.Errorf("the certificate sent with its key = %+v, %v", spec, err)
	}
}
