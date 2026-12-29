package edge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/caddyserver/certmagic"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A bundle route has one certificate for every one of its hosts. certmagic
// keeps certificates name by name, so the edge obtains and renews these
// itself, with the issuers and storage of Caddy's configuration: services
// other than the edge that answer on those names, such as mail's IMAP and
// SMTP, read one certificate (RouteCertificate), and the edge serves the
// route with it too.

// bundle is a bundle route's certificate as the keeper has it.
type bundle struct {
	key   string
	owner store.ID
	hosts []string
	// storage is where the certificate is kept, by its hosts, so a route
	// that comes back with the same hosts finds the one it had.
	storage string

	busy   bool
	cancel context.CancelFunc

	cert    *tls.Certificate
	certPEM []byte
	keyPEM  []byte
	local   bool
	status  string
	err     string
}

// bundleMeta is what the edge keeps beside a bundle's certificate.
type bundleMeta struct {
	Hosts []string `json:"hosts"`
	// Local says the edge's local CA issued it, or the server's own.
	Local bool `json:"local,omitempty"`
}

// bundleStorage is where the certificate for a set of hosts is kept.
func bundleStorage(hosts []string) string {
	sum := sha256.Sum256([]byte(strings.Join(hosts, "\n")))
	return path.Join(bundlesDir, hex.EncodeToString(sum[:16]))
}

// bundlesDir holds every bundle's certificate in Caddy's storage.
const bundlesDir = "racksail/bundles"

// Retries of a bundle that couldn't be obtained wait longer each time.
const (
	bundleRetryMin = time.Minute
	bundleRetryMax = time.Hour
)

// bundleHosts returns a bundle route's hosts, lowercased, sorted and once
// each.
func bundleHosts(r Route) []string {
	hosts := make([]string, 0, len(r.Hosts))
	for _, h := range r.Hosts {
		hosts = append(hosts, strings.ToLower(h))
	}
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

// wantedBundles returns the bundle routes' hosts by route.
func wantedBundles(routes []Route) map[string]Route {
	out := map[string]Route{}
	for _, r := range routes {
		if r.tlsMode() == TLSBundle {
			out[r.key()] = r
		}
	}
	return out
}

// syncBundles starts keeping the certificates of new bundle routes and
// stops keeping those no longer routed. A bundle whose hosts changed starts
// over. The caller holds k.mu; magic is the configuration in use, nil while
// Caddy doesn't run, and fresh says it replaced another.
func (k *certKeeper) syncBundles(routes []Route, magic *certmagic.Config, fresh bool) {
	want := wantedBundles(routes)
	for key, b := range k.bundles {
		r, ok := want[key]
		if ok && slices.Equal(bundleHosts(r), b.hosts) && !fresh {
			continue
		}
		if b.cancel != nil {
			b.cancel()
		}
		if ok && slices.Equal(bundleHosts(r), b.hosts) {
			// Caddy started over: the certificate stays served while the
			// work starts again with the new configuration.
			k.bundles[key] = &bundle{key: key, owner: b.owner, hosts: b.hosts, storage: b.storage,
				cert: b.cert, certPEM: b.certPEM, keyPEM: b.keyPEM, local: b.local, status: b.status, err: b.err}
			continue
		}
		delete(k.bundles, key)
	}
	for key, r := range want {
		if _, ok := k.bundles[key]; ok {
			continue
		}
		hosts := bundleHosts(r)
		k.bundles[key] = &bundle{key: key, owner: r.Owner, hosts: hosts, storage: bundleStorage(hosts), status: CertObtaining}
	}
	if magic == nil {
		return
	}
	for _, b := range k.bundles {
		k.workOn(b, magic)
	}
}

// workOn has a bundle loaded from storage, or obtained or renewed when it
// is missing or due, retrying until that works or the bundle is no longer
// routed. The caller holds k.mu.
func (k *certKeeper) workOn(b *bundle, magic *certmagic.Config) {
	if b.busy {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.busy, b.cancel = true, cancel
	go func() {
		var obtained bool
		defer func() {
			k.mu.Lock()
			b.busy = false
			k.mu.Unlock()
			cancel()
			if obtained {
				// The server's own authority may have changed meanwhile,
				// which the next look at the bundle finds.
				k.wake()
			}
		}()
		wait := bundleRetryMin
		for {
			var err error
			obtained, err = k.ensureBundle(ctx, magic, b)
			if err == nil || ctx.Err() != nil {
				return
			}
			k.e.log.Warn("obtaining a certificate for a bundle route", "route", b.key, "hosts", b.hosts, "error", err)
			k.noteBundle(b, CertFailed, err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(wait*2, bundleRetryMax)
		}
	}()
}

// noteBundle records how a bundle's certificate stands.
func (k *certKeeper) noteBundle(b *bundle, status, msg string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	b.status, b.err = status, msg
}

// ensureBundle loads a bundle's certificate from storage, and obtains a
// new one when there is none, it doesn't name every host or it is due for
// renewal. Only one edge obtains the certificate for a set of hosts at a
// time; another waits and finds it stored.
func (k *certKeeper) ensureBundle(ctx context.Context, magic *certmagic.Config, b *bundle) (obtained bool, err error) {
	if k.loadBundle(ctx, magic, b, false) {
		return false, nil
	}
	if err := magic.Storage.Lock(ctx, b.storage); err != nil {
		return false, fmt.Errorf("waiting for the certificate's lock: %w", err)
	}
	defer func() {
		if err := magic.Storage.Unlock(context.WithoutCancel(ctx), b.storage); err != nil {
			k.e.log.Warn("releasing a bundle certificate's lock", "route", b.key, "error", err)
		}
	}()
	// Another edge, or this one for another route with the same hosts,
	// may have obtained it while this one waited.
	if k.loadBundle(ctx, magic, b, false) {
		return false, nil
	}
	k.mu.Lock()
	if b.cert == nil {
		b.status = CertObtaining
	}
	k.mu.Unlock()
	certPEM, keyPEM, local, err := issueBundle(ctx, magic, b.hosts)
	if err != nil {
		return false, err
	}
	meta, err := json.Marshal(bundleMeta{Hosts: b.hosts, Local: local})
	if err != nil {
		return false, err
	}
	for name, data := range map[string][]byte{"privkey.pem": keyPEM, "fullchain.pem": certPEM, "bundle.json": meta} {
		if err := magic.Storage.Store(ctx, path.Join(b.storage, name), data); err != nil {
			return false, fmt.Errorf("keeping the certificate: %w", err)
		}
	}
	if !k.loadBundle(ctx, magic, b, true) {
		return false, errors.New("the certificate just obtained couldn't be loaded")
	}
	k.e.log.Info("obtained a certificate for a bundle route", "route", b.key, "hosts", b.hosts)
	return true, nil
}

// loadBundle loads a bundle's certificate from storage for handshakes and
// exports, and reports whether it is the one to keep: it names every host
// and isn't due for renewal, or, with fresh, it loaded at all. A
// certificate that is due but still valid is served until its replacement
// arrives.
func (k *certKeeper) loadBundle(ctx context.Context, magic *certmagic.Config, b *bundle, fresh bool) bool {
	certPEM, err := magic.Storage.Load(ctx, path.Join(b.storage, "fullchain.pem"))
	if err != nil {
		return false
	}
	keyPEM, err := magic.Storage.Load(ctx, path.Join(b.storage, "privkey.pem"))
	if err != nil {
		return false
	}
	var meta bundleMeta
	if raw, err := magic.Storage.Load(ctx, path.Join(b.storage, "bundle.json")); err == nil {
		json.Unmarshal(raw, &meta)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		k.e.log.Warn("a kept bundle certificate doesn't load", "route", b.key, "error", err)
		return false
	}
	leaf := cert.Leaf
	if leaf == nil {
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return false
		}
		cert.Leaf = leaf
	}
	now := k.now()
	if now.After(leaf.NotAfter) {
		return false
	}
	covers := true
	for _, h := range b.hosts {
		if leaf.VerifyHostname(h) != nil {
			covers = false
		}
	}
	if !covers {
		return false
	}
	replace := due(leaf, now) || meta.Local && k.outdated(leaf, b.hosts...)
	k.mu.Lock()
	defer k.mu.Unlock()
	b.cert, b.certPEM, b.keyPEM, b.local = &cert, certPEM, keyPEM, meta.Local
	if fresh || !replace {
		b.status, b.err = CertValid, ""
		return true
	}
	return false
}

// issueBundle obtains a certificate for every host from the first of the
// configuration's issuers that takes them all, as certmagic tries its
// issuers for one name, and returns it with its new key.
func issueBundle(ctx context.Context, magic *certmagic.Config, hosts []string) (certPEM, keyPEM []byte, local bool, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, false, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: hosts}, key)
	if err != nil {
		return nil, nil, false, err
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return nil, nil, false, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, false, err
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	var tried []error
	for _, iss := range magic.Issuers {
		if pc, ok := iss.(certmagic.PreChecker); ok {
			if err := pc.PreCheck(ctx, hosts, false); err != nil {
				tried = append(tried, err)
				continue
			}
		}
		issued, err := iss.Issue(ctx, csr)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, false, ctx.Err()
			}
			tried = append(tried, err)
			continue
		}
		_, local = iss.(*caddyLocalIssuer)
		return issued.Certificate, keyPEM, local, nil
	}
	if len(tried) == 0 {
		return nil, nil, false, errors.New("no issuer is configured")
	}
	return nil, nil, false, fmt.Errorf("no issuer could certify %s: %w", strings.Join(hosts, ", "), errors.Join(tried...))
}

// renewBundles has every kept bundle checked, which renews those that are
// due, and removes the stored certificates of hosts no route has any more
// once they expired.
func (k *certKeeper) renewBundles(ctx context.Context) {
	k.mu.Lock()
	magic := k.magic
	kept := map[string]bool{}
	if magic != nil {
		for _, b := range k.bundles {
			kept[b.storage] = true
			k.workOn(b, magic)
		}
	}
	k.mu.Unlock()
	if magic == nil {
		return
	}
	dirs, err := magic.Storage.List(ctx, bundlesDir, false)
	if err != nil {
		return
	}
	for _, dir := range dirs {
		if kept[dir] {
			continue
		}
		certPEM, err := magic.Storage.Load(ctx, path.Join(dir, "fullchain.pem"))
		if err == nil {
			if leaf, err := leafOf(certPEM); err == nil && k.now().Before(leaf.NotAfter) {
				continue
			}
		}
		if err := magic.Storage.Delete(ctx, dir); err != nil {
			k.e.log.Warn("removing an expired bundle certificate", "storage", dir, "error", err)
		}
	}
}

// bundleCert is the certificate a bundle route is served with, nil until
// there is one.
func (k *certKeeper) bundleCert(key string) *tls.Certificate {
	k.mu.Lock()
	defer k.mu.Unlock()
	if b, ok := k.bundles[key]; ok {
		return b.cert
	}
	return nil
}

// bundleCertificates describes the bundle routes' certificates.
func (k *certKeeper) bundleCertificates() []Certificate {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	out := make([]Certificate, 0, len(k.bundles))
	for _, b := range k.bundles {
		c := Certificate{
			Subject: b.hosts[0], Bundle: b.key, Names: slices.Clone(b.hosts), Source: sourceOf(k.magic, b.hosts...),
			Status: b.status, Error: b.err, Owners: []store.ID{b.owner},
		}
		switch {
		case b.cert != nil && b.local:
			c.Source = "local"
		case b.cert != nil:
			c.Source = "acme"
		}
		if b.cert != nil && b.cert.Leaf != nil {
			leaf := b.cert.Leaf
			c.Issuer, c.NotBefore, c.NotAfter = leaf.Issuer.CommonName, leaf.NotBefore, leaf.NotAfter
			if now.After(leaf.NotAfter) {
				c.Status = CertExpired
			}
		}
		out = append(out, c)
	}
	return out
}

// RouteCertificate returns the certificate and key of a bundle route, for
// the services that answer on its hosts, as the table has the route now.
// fs.ErrNotExist says there is none for its hosts yet, or no such route.
func (e *Edge) RouteCertificate(ctx context.Context, owner store.ID, route string) (ExportedCertificate, error) {
	routes, _ := e.table.Routes(ctx)
	i := slices.IndexFunc(routes, func(r Route) bool { return r.Owner == owner && r.ID == route && r.tlsMode() == TLSBundle })
	if i < 0 {
		return ExportedCertificate{}, fmt.Errorf("no bundle route %s of %s: %w", route, owner, fs.ErrNotExist)
	}
	hosts := bundleHosts(routes[i])
	k := e.keeper
	k.mu.Lock()
	defer k.mu.Unlock()
	b, ok := k.bundles[routes[i].key()]
	if !ok || b.cert == nil || !slices.Equal(b.hosts, hosts) {
		return ExportedCertificate{}, fmt.Errorf("the certificate for %s isn't there yet: %w", strings.Join(hosts, ", "), fs.ErrNotExist)
	}
	return ExportedCertificate{Certificate: string(b.certPEM), Key: string(b.keyPEM)}, nil
}
