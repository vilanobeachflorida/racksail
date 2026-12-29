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

	"github.com/caddyserver/caddy/v2/modules/caddytls"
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

// signTimeout is how long the panel has to sign a certificate.
const signTimeout = 20 * time.Second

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
	ctx, cancel := context.WithTimeout(ctx, signTimeout)
	defer cancel()
	request := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr.Raw})
	chain, err := e.ask(ctx, Question{Kind: AskSign, Name: names[0], Request: string(request)})
	if err == nil && chain == "" {
		err = errors.New("the panel answered without a certificate")
	}
	if err == nil {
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

// followLater has the edge look for outdated certificates: once the panel
// named another authority, or answers again after it didn't.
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
	for _, c := range caddytls.AllMatchingCertificates(subject) {
		if c.Leaf == nil || !slices.Contains(c.Names, subject) || now.After(c.Leaf.NotAfter) {
			continue
		}
		if c.Leaf.CheckSignatureFrom(ca) == nil {
			signed = true
		} else {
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
