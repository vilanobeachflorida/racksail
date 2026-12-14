package web

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Certificates people upload, such as one bought from a commercial
// authority or one for a name no public authority can check, serve the
// names they are for on their account's sites, in place of the
// certificates the edge obtains, while they are valid. The reconciler
// installs each in /etc/racksail/certs, under the resource's ID, with a key
// only root and the edge may read, and the sites' routes name it in the
// edge's certificate TLS mode.

// CertificateSpec is a certificate someone uploaded, with its key.
type CertificateSpec struct {
	Name string `json:"name" minLength:"1" maxLength:"64" doc:"What you call the certificate, such as the name it is for" example:"shop.example.com"`
	// Chain is public, so it stays in the spec, where previews show it.
	Chain string `json:"chain" minLength:"1" maxLength:"65536" doc:"The certificate and the intermediate certificates that vouch for it, in PEM, the certificate first"`
	// Key is a reference to the resource's secret holding the PEM key.
	Key string `json:"key" doc:"The certificate's private key, in PEM, which is stored apart and never shown again"`
}

// CertificateStatus says what the installed certificate is for and until
// when, as its chain says, and which sites serve its names.
type CertificateStatus struct {
	store.Status
	Names       []string  `json:"names,omitempty" doc:"The names and addresses it is for"`
	NotBefore   time.Time `json:"notBefore,omitzero" doc:"When it starts being valid"`
	NotAfter    time.Time `json:"notAfter,omitzero" doc:"When it expires"`
	Issuer      string    `json:"issuer,omitempty" doc:"Who issued it"`
	Fingerprint string    `json:"fingerprint,omitempty" doc:"The SHA-256 fingerprint of the certificate"`
	// Installed names the files the edge reads, once they are there; the
	// fields above describe what is installed.
	Installed string `json:"installed,omitempty" doc:"The name it is installed under in /etc/racksail/certs, once it is installed"`
	// Sites are the account's sites that serve it, as their status says,
	// or a name it is for, which serve it while it is valid: those a
	// change to it reconciles.
	Sites []store.ID `json:"sites,omitempty" doc:"The account's sites that serve it, or a name it is for, and so serve it while it is valid"`
}

// ErrCertificateNameTaken refuses a second certificate of one name.
var ErrCertificateNameTaken = i18n.Define("web.certificate_name_taken", http.StatusConflict, "The account already has a certificate called {value}.")

// Certificate is web.certificate.
var Certificate = store.Define[CertificateSpec, CertificateStatus](store.KindInfo{
	Name: "web.certificate", Prefix: "cert", Scope: store.ScopeAccount,
	Title: "Certificate", Plural: "certificates",
	Description: "A certificate uploaded with its private key, such as one bought from a certificate authority. While it is valid, " +
		"the account's sites serve the names it is for with it, in place of the certificates the edge obtains for them.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, PerScope: true, Fold: true, Conflict: ErrCertificateNameTaken}},
	// What the sites serve changes with it.
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "shield-check", TitleField: "name",
		Columns: []store.Column{{Field: "status.names"}, {Field: "status.notAfter", Format: "date"}, {Field: "status.issuer"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":  {Order: 0},
			"chain": {Order: 1, Widget: "textarea", Placeholder: "-----BEGIN CERTIFICATE-----"},
			"key":   {Order: 2, Sensitive: true, Widget: "textarea", Placeholder: "-----BEGIN PRIVATE KEY-----"},
		},
	},
	// The chain and the key are all of it; the reconciler installs them
	// again from there.
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateCertificate)

// Limits of an uploaded chain: the certificates in it, and the names its
// certificate is for, as many as an archive's certificate item names.
const (
	maxChainCerts = 10
	maxCertNames  = 100
	maxChainBytes = 64 << 10
)

// certificateEdgeGroup may read uploaded keys: the edge serves them.
const certificateEdgeGroup = "racksail-edge"

// parseChain reads a PEM chain: its certificates, the first being the
// one it is.
func parseChain(chain string) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	rest := []byte(chain)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("it holds a %s; put only certificates here, and the key in its own field", strings.ToLower(block.Type))
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("a certificate in it can't be read: %v", err)
		}
		out = append(out, c)
	}
	switch {
	case len(out) == 0:
		return nil, errors.New("it holds no PEM certificate, which starts with -----BEGIN CERTIFICATE-----")
	case len(out) > maxChainCerts:
		return nil, fmt.Errorf("it holds %d certificates; a chain has at most %d", len(out), maxChainCerts)
	case len(strings.TrimSpace(string(rest))) > 0:
		return nil, errors.New("something after its last certificate isn't PEM")
	case out[0].IsCA:
		return nil, errors.New("its first certificate is an authority's; put the site's own certificate first")
	}
	switch n := len(certificateNames(out[0])); {
	case n == 0:
		return nil, errors.New("its first certificate names no host name or address a site can have")
	case n > maxCertNames:
		return nil, fmt.Errorf("its first certificate is for %d names; one here is for at most %d", n, maxCertNames)
	}
	return out, nil
}

// certificateNames are the names and addresses a certificate is for that
// a site can have, in lowercase.
func certificateNames(c *x509.Certificate) []string {
	var out []string
	for _, n := range c.DNSNames {
		n = strings.ToLower(strings.TrimSuffix(n, "."))
		if capabilities.ValidDNSName(n) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	for _, ip := range c.IPAddresses {
		if a, ok := netip.AddrFromSlice(ip); ok {
			if s := a.Unmap().String(); !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

func validateCertificate(ctx context.Context, obj, old *store.Object[CertificateSpec, CertificateStatus]) error {
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field("spec."+path, i18n.ErrBadValue, "reason", reason))
	}
	if strings.TrimSpace(obj.Spec.Name) != obj.Spec.Name || strings.ContainsFunc(obj.Spec.Name, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		bad("name", "use printable characters without spaces around them")
	}
	chain, err := parseChain(obj.Spec.Chain)
	switch {
	case err != nil:
		bad("chain", err.Error())
	case old == nil || old.Spec.Chain != obj.Spec.Chain:
		// One that expired is only refused as it comes: one kept since
		// stays, as the record of what the sites served.
		if leaf := chain[0]; time.Now().After(leaf.NotAfter) {
			bad("chain", "it expired on "+leaf.NotAfter.UTC().Format(time.DateOnly))
		}
	}
	if obj.Spec.Key == "" {
		bad("key", "give the certificate's private key")
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// installedName names an uploaded certificate's files in
// /etc/racksail/certs: its resource's ID.
func installedName(id store.ID) string { return string(id) }

// installedCertificate is the resource whose files an installed name
// names.
func installedCertificate(name string) store.ID { return store.ID(name) }

// checkKeyPair makes sure a key is the private key of a chain's
// certificate, as the edge needs it.
func checkKeyPair(chain string, key []byte) error {
	if _, err := tls.X509KeyPair([]byte(chain), key); err != nil {
		return i18n.Invalid(i18n.Field("spec.key", i18n.ErrBadValue, "reason", "it isn't the certificate's private key, in PEM"))
	}
	return nil
}

type certificateReconciler struct{ m *Module }

var _ reconcile.Notifier = (*certificateReconciler)(nil)

func (r *certificateReconciler) Kind() string { return Certificate.Name() }

// Plan removes the files of a certificate that goes, and refuses a key
// that isn't the certificate's before anything changes. Installing waits
// for Apply, since the step carries the key and plans are shown in
// previews.
func (r *certificateReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	obj, err := Certificate.Decode(req.Resource)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{agent.RemoveCertificate.Step(agent.CertNameInput{Name: installedName(obj.ID)})}}, nil
	}
	if _, err := parseChain(obj.Spec.Chain); err != nil {
		return reconcile.Plan{}, i18n.Invalid(i18n.Field("spec.chain", i18n.ErrBadValue, "reason", err.Error()))
	}
	if req.Secrets != nil {
		key, err := req.Secrets.Get(ctx, secrets.Ref(obj.Spec.Key))
		if err != nil {
			return reconcile.Plan{}, fmt.Errorf("the certificate's key: %w", err)
		}
		if err := checkKeyPair(obj.Spec.Chain, key); err != nil {
			return reconcile.Plan{}, err
		}
	}
	return reconcile.Plan{}, nil
}

// Apply installs the certificate with its key, and records what it
// installed and which sites serve its names.
func (r *certificateReconciler) Apply(ctx context.Context, req reconcile.Request, plan reconcile.Plan, ex reconcile.Executor) (any, error) {
	obj, err := Certificate.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := obj.Status
	now := time.Now()
	if obj.Deleted() {
		// The sites that serve it are found before its files go, so all of
		// them let it go at once, those that took it up since it last
		// changed included.
		sites, err := sitesFor(ctx, req.Read, obj.Scope, obj.ID, st.Names)
		if err != nil {
			return st, fmt.Errorf("finding the sites that serve it: %w", err)
		}
		st.Sites = sites
		err = reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, now)
		return st, err
	}
	fail := func(err error) (any, error) {
		_ = reconcile.ApplySteps(ctx, obj.Generation, reconcile.Plan{}, failedRun{err}, &st.Status, now)
		return st, err
	}
	chain, err := parseChain(obj.Spec.Chain)
	if err != nil {
		return fail(i18n.Invalid(i18n.Field("spec.chain", i18n.ErrBadValue, "reason", err.Error())))
	}
	if req.Secrets == nil {
		return fail(errors.New("the panel's secrets can't be read, so neither can the certificate's key"))
	}
	key, err := req.Secrets.Get(ctx, secrets.Ref(obj.Spec.Key))
	if err != nil {
		return fail(fmt.Errorf("the certificate's key: %w", err))
	}
	if err := checkKeyPair(obj.Spec.Chain, key); err != nil {
		return fail(err)
	}
	install := agent.InstallCertificate.Step(agent.CertificateInput{
		Name: installedName(obj.ID), Chain: []byte(obj.Spec.Chain), Key: key, Group: certificateEdgeGroup,
	})
	if err := reconcile.ApplySteps(ctx, obj.Generation, reconcile.Plan{Steps: []agent.Step{install}}, ex, &st.Status, now); err != nil {
		return st, err
	}
	leaf := chain[0]
	sum := sha256.Sum256(leaf.Raw)
	st.Names, st.NotBefore, st.NotAfter = certificateNames(leaf), leaf.NotBefore, leaf.NotAfter
	st.Issuer, st.Fingerprint, st.Installed = issuerName(leaf), hex.EncodeToString(sum[:]), installedName(obj.ID)
	// The sites that serve the names it was for before are among those
	// that serve it, so a chain for other names has them let it go.
	sites, err := sitesFor(ctx, req.Read, obj.Scope, obj.ID, st.Names)
	if err != nil {
		return st, fmt.Errorf("finding the sites that serve its names: %w", err)
	}
	st.Sites = sites
	return st, nil
}

// Notify has the sites that serve the certificate's names reconciled
// again when what is installed changes, comes or goes, so their routes
// take it up or let it go.
func (r *certificateReconciler) Notify(_ context.Context, before *store.Resource, applied json.RawMessage) []reconcile.Dependent {
	was, err := Certificate.Decode(before)
	if err != nil {
		return nil
	}
	var now CertificateStatus
	if err := json.Unmarshal(applied, &now); err != nil {
		return nil
	}
	if !was.Deleted() && was.Status.Installed == now.Installed && was.Status.Fingerprint == now.Fingerprint && slices.Equal(was.Status.Names, now.Names) {
		return nil
	}
	// When it starts and stops being valid may have changed too.
	r.m.certificatesChanged()
	var out []reconcile.Dependent
	for _, id := range append(slices.Clone(was.Status.Sites), now.Sites...) {
		if !slices.ContainsFunc(out, func(d reconcile.Dependent) bool { return d.ID == id }) {
			out = append(out, reconcile.Dependent{ID: id, Reason: "a certificate uploaded for its names changed"})
		}
	}
	return out
}

// issuerName is who issued a certificate, as people know it.
func issuerName(c *x509.Certificate) string {
	if c.Issuer.CommonName != "" {
		return c.Issuer.CommonName
	}
	if len(c.Issuer.Organization) > 0 {
		return c.Issuer.Organization[0]
	}
	return c.Issuer.String()
}

// sitesFor are the sites of an account that serve an uploaded
// certificate, as their status says, or any of the names it is for.
func sitesFor(ctx context.Context, rd store.Reader, scope store.Scope, cert store.ID, names []string) ([]store.ID, error) {
	var out []store.ID
	err := eachSite(ctx, rd, store.Query{Scope: &scope}, func(s *store.Object[SiteSpec, SiteStatus]) {
		if s.Deleted() {
			return
		}
		if slices.Contains(s.Status.Certificates, cert) ||
			slices.ContainsFunc(s.Status.Hosts, func(h string) bool { return coveringName(names, h) != "" }) ||
			slices.ContainsFunc(s.Spec.Domains, func(d SiteDomain) bool { return coveringName(names, d.Name) != "" }) {
			out = append(out, s.ID)
		}
	})
	return out, err
}

// coveringName is the one of names that covers host: the host itself, or
// a wildcard for one label in its place.
func coveringName(names []string, host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if slices.Contains(names, host) {
		return host
	}
	if _, parent, ok := strings.Cut(host, "."); ok && strings.Contains(parent, ".") && slices.Contains(names, "*."+parent) {
		return "*." + parent
	}
	return ""
}

// certificatesChanged wakes followCertificates.
func (m *Module) certificatesChanged() {
	select {
	case m.certificates <- struct{}{}:
	default:
	}
}

// followCertificates has an account's sites reconciled when one of its
// uploaded certificates becomes valid and when it expires, so the names
// it covers change certificates then, rather than at the sites' next
// resync. A turn missed while the panel was down is the startup resync's.
func (m *Module) followCertificates(ctx context.Context, enqueue func(store.ID, string)) {
	since := time.Now()
	for {
		now := time.Now()
		wait := housekeepingEvery
		if svc := m.svc(); svc != nil && svc.Store != nil {
			next, err := certificateTurns(ctx, svc.Store, since, now, enqueue)
			switch {
			case err != nil && ctx.Err() == nil:
				// The turns since then are looked for again.
				m.log().Warn("following when uploaded certificates start and stop being valid", "error", err)
				wait = time.Minute
			case err == nil:
				since = now
				if !next.IsZero() {
					wait = min(wait, next.Sub(now))
				}
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-m.certificates:
			timer.Stop()
		}
	}
}

// certificateTurns has the sites reconciled whose names an uploaded
// certificate covers that became valid or expired after since and by now,
// and returns when the next one does, or zero when none will.
func certificateTurns(ctx context.Context, rd store.Reader, since, now time.Time, enqueue func(store.ID, string)) (time.Time, error) {
	var next time.Time
	q := store.Query{Kind: Certificate.Name(), Limit: store.MaxLimit}
	for {
		page, cursor, err := Certificate.List(ctx, rd, q)
		if err != nil {
			return time.Time{}, err
		}
		for _, c := range page {
			st := c.Status
			if c.Deleted() || st.Installed == "" {
				continue
			}
			for _, turn := range []struct {
				at     time.Time
				reason string
			}{
				{st.NotBefore, "a certificate uploaded for its names became valid"},
				{st.NotAfter, "a certificate uploaded for its names expired"},
			} {
				switch {
				case turn.at.After(since) && !turn.at.After(now):
					sites, err := sitesFor(ctx, rd, c.Scope, c.ID, st.Names)
					if err != nil {
						return time.Time{}, err
					}
					for _, id := range sites {
						enqueue(id, turn.reason)
					}
				case turn.at.After(now) && (next.IsZero() || turn.at.Before(next)):
					next = turn.at
				}
			}
		}
		if cursor == "" {
			return next, nil
		}
		q.Cursor = cursor
	}
}

// installedCert is an uploaded certificate the edge has, which a site's
// routes may name.
type installedCert struct {
	Installed string
	Names     []string
	NotAfter  time.Time
}

// accountCertificates are the installed certificates of an account that
// are valid now. What is installed stays while a later change to it
// fails, and goes once the certificate is being deleted.
func accountCertificates(ctx context.Context, rd store.Reader, scope store.Scope, now time.Time) ([]installedCert, error) {
	var out []installedCert
	q := store.Query{Kind: Certificate.Name(), Scope: &scope, Limit: store.MaxLimit}
	for {
		page, next, err := Certificate.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, c := range page {
			st := c.Status
			if c.Deleted() || st.Installed == "" || now.Before(st.NotBefore) || !now.Before(st.NotAfter) {
				continue
			}
			out = append(out, installedCert{Installed: st.Installed, Names: st.Names, NotAfter: st.NotAfter})
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// certificateFor is the installed certificate that serves host, the one
// that lasts longest among those for it, or "" for none.
func certificateFor(certs []installedCert, host string) string {
	best := -1
	for i, c := range certs {
		if coveringName(c.Names, host) == "" {
			continue
		}
		if best < 0 || c.NotAfter.After(certs[best].NotAfter) || (c.NotAfter.Equal(certs[best].NotAfter) && c.Installed < certs[best].Installed) {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	return certs[best].Installed
}

// byCertificate splits hosts into those an uploaded certificate serves,
// by the certificate's installed name, and the rest.
func byCertificate(certs []installedCert, hosts []string) (rest []string, uploaded map[string][]string) {
	for _, h := range hosts {
		name := certificateFor(certs, h)
		if name == "" {
			rest = append(rest, h)
			continue
		}
		if uploaded == nil {
			uploaded = map[string][]string{}
		}
		uploaded[name] = append(uploaded[name], h)
	}
	return rest, uploaded
}

// uploadedTLS is how routes serve names with an uploaded certificate.
func uploadedTLS(installed string) edge.TLS {
	return edge.TLS{Mode: edge.TLSCertificate, Certificate: installed}
}

// servedCertificates are the uploaded certificates of certs that routes
// serve names with, by their resources' IDs.
func servedCertificates(certs []installedCert, routes []edge.Route) []store.ID {
	var out []store.ID
	for _, rt := range routes {
		if rt.TLS.Mode != edge.TLSCertificate || !slices.ContainsFunc(certs, func(c installedCert) bool { return c.Installed == rt.TLS.Certificate }) {
			continue
		}
		if id := installedCertificate(rt.TLS.Certificate); !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}
