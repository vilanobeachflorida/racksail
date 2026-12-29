package edge

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/caddyserver/certmagic"

	"github.com/vilanobeachflorida/racksail/internal/ownca"
)

// No public CA certifies private names, such as nas.lan. The server's own
// certificate authority does, the one that signs the panel's certificate,
// so a device that trusts the panel opens these sites without a warning
// too. Its key never leaves the panel: the edge makes the key of each
// certificate and asks the panel to sign. The edge's local CA, which no
// device trusts, stands in for it while the panel doesn't answer, and for
// names the authority may not certify.

// authority is the server's own certificate authority by its certificate,
// nil while the panel hasn't named one.
func (e *Edge) authority() *x509.Certificate {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.panel == nil {
		return nil
	}
	return e.panel.authority
}

// permitted reports whether an authority may certify every one of names.
func permitted(ca *x509.Certificate, names []string) bool {
	return !slices.ContainsFunc(names, func(n string) bool { return !ownca.Permits(ca, n) })
}

// Issue implements certmagic.Issuer.
func (iss *caddyLocalIssuer) Issue(ctx context.Context, csr *x509.CertificateRequest) (*certmagic.IssuedCertificate, error) {
	if iss.Kind == issuePrivate {
		chain, err := iss.edge.sign(ctx, csr)
		if err != nil {
			return nil, err
		}
		if chain != "" {
			return &certmagic.IssuedCertificate{Certificate: []byte(chain)}, nil
		}
	}
	return iss.InternalIssuer.Issue(ctx, csr)
}

// sign has the server's own authority sign a request, and returns nothing
// when that is up to the local CA. An error says that the panel didn't sign
// and that the names have a certificate worth keeping until it does.
func (e *Edge) sign(ctx context.Context, csr *x509.CertificateRequest) (string, error) {
	names := slices.Clone(csr.DNSNames)
	for _, ip := range csr.IPAddresses {
		names = append(names, ip.String())
	}
	ca := e.authority()
	if ca == nil || len(names) == 0 || !permitted(ca, names) {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, e.signWithin)
	defer cancel()
	request := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr.Raw})
	chain, err := e.ask(ctx, Question{Kind: AskSign, Name: names[0], Request: string(request)})
	if err == nil && chain == "" {
		err = errors.New("the panel answered without a certificate")
	}
	if err == nil {
		if now := e.authority(); now != nil && !now.Equal(ca) {
			if leaf, err := leafOf([]byte(chain)); err == nil && leaf.CheckSignatureFrom(now) != nil {
				// The server got another authority since the panel was asked.
				return e.sign(ctx, csr)
			}
		}
		return chain, nil
	}
	if has := e.keeper.inUse(names); has != nil && (has.CheckSignatureFrom(ca) == nil || !due(has, e.keeper.now())) {
		return "", fmt.Errorf("the server's own certificate authority: %w", err)
	}
	e.log.Warn("the edge's local CA certifies names the server's own authority should", "names", names, "error", err)
	return "", nil
}

// due reports whether a certificate has less than a third of its lifetime
// left, which is when certmagic renews it.
func due(leaf *x509.Certificate, now time.Time) bool {
	return leaf.NotAfter.Sub(now) < leaf.NotAfter.Sub(leaf.NotBefore)/3
}

// inUse is the certificate the edge serves names with together, nil when it
// has none that is valid.
func (k *certKeeper) inUse(names []string) *x509.Certificate {
	now := k.now()
	k.mu.Lock()
	for _, b := range k.bundles {
		if b.cert != nil && slices.Equal(b.hosts, names) && now.Before(b.cert.Leaf.NotAfter) {
			k.mu.Unlock()
			return b.cert.Leaf
		}
	}
	k.mu.Unlock()
	if len(names) != 1 {
		return nil
	}
	if cert := loadedCertificate(names[0], now); cert != nil {
		return cert.Leaf
	}
	return nil
}

// outdated reports whether the server's own authority is to certify private
// names anew: it may, the panel answers, and the certificate they have came
// from elsewhere. That is the local CA, or an authority the server had
// before.
func (k *certKeeper) outdated(leaf *x509.Certificate, names ...string) bool {
	ca := k.e.authority()
	return ca != nil && leaf.CheckSignatureFrom(ca) != nil && permitted(ca, names) && k.e.answered()
}

// changed notes that certificates may be outdated from now on: the panel
// named another authority, or answers again after it didn't.
func (k *certKeeper) changed() {
	k.mu.Lock()
	k.changes++
	k.mu.Unlock()
	k.followLater()
}

// followLater has the edge look for outdated certificates.
func (k *certKeeper) followLater() {
	k.mu.Lock()
	k.unfollowed = true
	k.mu.Unlock()
	k.wake()
}

// wake has the edge see to what the keeper noted.
func (k *certKeeper) wake() {
	select {
	case k.woken <- struct{}{}:
	default:
	}
}

// follow has outdated certificates replaced, if something changed since the
// last time.
func (k *certKeeper) follow() {
	k.mu.Lock()
	magic, unfollowed := k.magic, k.unfollowed
	subjects := slices.Collect(maps.Keys(k.kept))
	if magic != nil && unfollowed {
		k.unfollowed = false
		for _, b := range k.bundles {
			if b.cert != nil && b.local && k.outdated(b.cert.Leaf, b.hosts...) {
				k.workOn(b, magic)
			}
		}
	}
	k.mu.Unlock()
	if magic == nil || !unfollowed || k.e.authority() == nil || !k.e.answered() {
		return
	}
	private := slices.IndexFunc(magic.Issuers, func(i certmagic.Issuer) bool {
		iss, ok := i.(*caddyLocalIssuer)
		return ok && iss.Kind == issuePrivate
	})
	if private < 0 {
		return
	}
	k.followVisited()
	_, takes := issuerSource(magic.Issuers[private])
	for _, s := range subjects {
		if !takes(s) || k.underWay(s) {
			continue
		}
		certPEM, _, _, err := storedCertificate(context.Background(), magic, s)
		if err != nil {
			continue
		}
		if leaf, err := leafOf(certPEM); err == nil && k.outdated(leaf, s) {
			k.renew(s, true)
		}
	}
}

// underWay reports whether a subject's certificate is being obtained or
// renewed. If so, the edge looks for outdated ones again once it is there.
func (k *certKeeper) underWay(subject string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	ks := k.kept[subject]
	if ks == nil || !ks.busy {
		return false
	}
	ks.missed = true
	return true
}

// supersede notes that a subject has a certificate from the server's own
// authority while Caddy still has one from elsewhere too, which it would go
// on serving until that is due. A reload that leaves the subject out drops
// both, and the first handshake after it loads the new one.
func (k *certKeeper) supersede(subject string) {
	ca := k.e.authority()
	if ca == nil {
		return
	}
	now := k.now()
	var signed, elsewhere bool
	for _, leaf := range loadedFor(subject) {
		switch {
		case now.After(leaf.NotAfter):
		case leaf.CheckSignatureFrom(ca) == nil:
			signed = true
		default:
			elsewhere = true
		}
	}
	if !signed || !elsewhere {
		return
	}
	k.mu.Lock()
	k.superseded[subject], k.purge = true, true
	k.mu.Unlock()
	k.wake()
}

// loadedFor are the certificates Caddy has for a subject itself, rather
// than for a wildcard it comes under.
func loadedFor(subject string) []*x509.Certificate {
	var leaves []*x509.Certificate
	for _, c := range loadedCertificates(subject) {
		if c.Leaf != nil && slices.Contains(c.Names, subject) {
			leaves = append(leaves, c.Leaf)
		}
	}
	return leaves
}

// visit is called when somebody opens a name Caddy has no certificate for,
// before it looks for one in storage or has one made. The keeper notes the
// private names it doesn't keep, such as a site's temporary address or a
// name whose wildcard has no certificate yet, and removes an outdated
// certificate from storage, so that another is made.
func (k *certKeeper) visit(ctx context.Context, name string) {
	_, magic := k.e.tls()
	if magic == nil || !k.e.takes(issuePrivate, name, k.e.Settings().CA != "") {
		return
	}
	if len(loadedFor(name)) > 0 {
		// It has one that is due, and renewing that takes what storage has.
		return
	}
	k.mu.Lock()
	kept := k.kept[name] != nil
	if !kept {
		k.visited[name] = visit{at: k.now(), changes: k.changes}
	}
	k.mu.Unlock()
	if kept {
		return
	}
	k.forgetting.Lock()
	defer k.forgetting.Unlock()
	certPEM, _, issuer, err := storedCertificate(ctx, magic, name)
	if err != nil {
		return
	}
	if iss, ok := issuer.(*caddyLocalIssuer); !ok || iss.Kind != issuePrivate {
		return
	}
	if leaf, err := leafOf(certPEM); err != nil || !k.outdated(leaf, name) {
		return
	}
	if err := magic.Storage.Delete(ctx, certmagic.StorageKeys.CertsSitePrefix(issuer.IssuerKey(), name)); err != nil {
		k.e.log.Warn("removing an outdated certificate", "subject", name, "error", err)
	}
}

// followVisited looks at the certificates of the names somebody opened, each
// once after every change, so that names the panel doesn't sign for even so
// aren't dropped over and over. Those that are still being made have their
// turn once they should be there.
func (k *certKeeper) followVisited() {
	k.mu.Lock()
	var names []string
	for n, v := range k.visited {
		if v.changes != k.changes {
			names = append(names, n)
		}
	}
	k.mu.Unlock()
	making := false
	for _, n := range names {
		making = k.lookAt(n) || making
	}
	if making {
		time.AfterFunc(k.e.signWithin, k.followLater)
	}
}

// lookAt has Caddy drop the certificate of a name somebody opened if it is
// outdated. The next one who opens it has another made. It reports whether
// the name has none yet because that is still being made.
func (k *certKeeper) lookAt(name string) (making bool) {
	k.mu.Lock()
	changes := k.changes
	k.mu.Unlock()
	now, leaves := k.now(), loadedFor(name)
	outdated := slices.ContainsFunc(leaves, func(leaf *x509.Certificate) bool { return !now.After(leaf.NotAfter) && k.outdated(leaf, name) })
	k.mu.Lock()
	defer k.mu.Unlock()
	v := k.visited[name]
	switch {
	case k.kept[name] != nil:
		delete(k.visited, name)
	case len(leaves) == 0:
		return now.Sub(v.at) < 2*k.e.signWithin
	default:
		v.changes = changes
		k.visited[name] = v
		if outdated {
			k.superseded[name], k.purge = true, true
			k.wake()
		}
	}
	return false
}

// supersededSubjects are the subjects whose certificates Caddy is to drop
// the next time it reloads.
func (k *certKeeper) supersededSubjects() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Sorted(maps.Keys(k.superseded))
}

// dropped notes that Caddy reloaded without subjects.
func (k *certKeeper) dropped(subjects []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, s := range subjects {
		delete(k.superseded, s)
	}
}
