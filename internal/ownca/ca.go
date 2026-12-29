// Package ownca is the server's own certificate authority. It signs the
// certificate the panel serves where no public authority certifies it, as
// at an address on a home network, so that a device that is told once to
// trust the server goes on doing so while its certificates, names and
// addresses change.
//
// People put the authority among those their devices trust, so it can do
// no more than it has to: it certifies the server's own names and
// addresses, names that lead somewhere on private networks only, and
// private addresses. Browsers hold it to that, so not even someone who has
// its key can pass for a site on the internet.
package ownca

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
)

// How long the authority and its certificates last. Devices trust an
// authority people add themselves for as long as it says, and take its
// certificates when they last no more than 825 days. Those of sites are
// renewed by the edge once a third of their time is left.
const (
	validity     = 10 * 365 * 24 * time.Hour
	certValidity = 365 * 24 * time.Hour
	siteValidity = 90 * 24 * time.Hour
	renewBefore  = 30 * 24 * time.Hour
)

// privateDomains are the domains whose names lead somewhere on private
// networks only: the ones set aside for that, and the ones home routers and
// companies use although nobody has.
var privateDomains = []string{
	"localhost", "local", "home.arpa", "internal", "test",
	"lan", "home", "localdomain", "intranet", "private", "corp", "fritz.box",
}

// privateNetworks hold the addresses that mean something on private
// networks only, or on the device itself.
var privateNetworks = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
}

// authority is a certificate authority with its key.
type authority struct {
	cert *x509.Certificate
	key  crypto.Signer
}

// newAuthority makes an authority for the server called name, which may
// certify hosts besides what is private anyway.
func newAuthority(name string, hosts []string, now time.Time) (*authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	domains, networks := limits(hosts)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		// The name is what people find among their device's certificates.
		Subject:   pkix.Name{CommonName: "Racksail on " + name, Organization: []string{"Racksail"}},
		NotBefore: now.Add(-time.Hour),
		NotAfter:  now.Add(validity),
		KeyUsage:  x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		// It vouches for servers, not for programs or mail.
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		// Nothing but the certificates of servers comes beneath it.
		MaxPathLenZero:              true,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         domains,
		PermittedIPRanges:           networks,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &authority{cert: cert, key: key}, nil
}

// limits are the domains and networks an authority for hosts certifies.
func limits(hosts []string) ([]string, []*net.IPNet) {
	domains, networks := slices.Clone(privateDomains), slices.Clone(privateNetworks)
	for _, h := range hosts {
		addr, err := netip.ParseAddr(h)
		switch {
		case err != nil && !inDomains(domains, h) && certifiable(h):
			domains = append(domains, h)
		case err == nil && !inNetworks(networks, addr):
			// An IPv6 address changes within its network, which is this
			// server's alone.
			bits := 32
			if addr.Is6() {
				bits = 64
			}
			if p, err := addr.Prefix(bits); err == nil {
				networks = append(networks, p)
			}
		}
	}
	ranges := make([]*net.IPNet, len(networks))
	for i, p := range networks {
		ranges[i] = &net.IPNet{IP: p.Addr().AsSlice(), Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen())}
	}
	return domains, ranges
}

// certifiable reports whether an authority may be allowed a name outside
// the private domains. One that is allowed a name is allowed every name
// that ends in it, so a server called media, a domain anyone can register
// names under, isn't certified by that name alone.
func certifiable(name string) bool {
	suffix, icann := publicsuffix.PublicSuffix(name)
	return suffix != name || !icann && !strings.Contains(name, ".")
}

func inDomains(domains []string, name string) bool {
	return slices.ContainsFunc(domains, func(d string) bool { return name == d || strings.HasSuffix(name, "."+d) })
}

func inNetworks(networks []netip.Prefix, addr netip.Addr) bool {
	return slices.ContainsFunc(networks, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// permits reports whether the authority may certify a name or an address.
func (a *authority) permits(host string) bool { return Permits(a.cert, host) }

// Permits reports whether an authority made here, by its certificate, may
// certify a name, the names a wildcard stands for or an address.
func Permits(ca *x509.Certificate, host string) bool {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return inDomains(ca.PermittedDNSDomains, host)
	}
	return slices.ContainsFunc(ca.PermittedIPRanges, func(n *net.IPNet) bool { return n.Contains(addr.AsSlice()) })
}

// lasts reports whether the authority is valid at a moment, and goes on to
// be for a while.
func (a *authority) lasts(now time.Time) bool { return current(a.cert, now) }

// current reports whether a certificate is valid and needs no renewal yet.
func current(cert *x509.Certificate, now time.Time) bool {
	return !now.Before(cert.NotBefore) && now.Before(cert.NotAfter.Add(-renewBefore))
}

// issue signs a certificate for hosts, with a key of its own. A single one
// the authority may not certify would have browsers refuse it for all.
func (a *authority) issue(hosts []string, now time.Time) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl, err := serverCertificate(hosts, now)
	if err != nil {
		return nil, err
	}
	der, err := a.sign(tmpl, &key.PublicKey)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	// The authority comes along, so that whoever trusts what the panel's
	// file holds, as the racksail command does, trusts what follows it too.
	return &tls.Certificate{Certificate: [][]byte{der, a.cert.Raw}, PrivateKey: key, Leaf: leaf}, nil
}

// sign certifies a key as a template says, for no longer than the
// authority itself lasts.
func (a *authority) sign(tmpl *x509.Certificate, key crypto.PublicKey) ([]byte, error) {
	if tmpl.NotBefore.Before(a.cert.NotBefore) {
		tmpl.NotBefore = a.cert.NotBefore
	}
	if tmpl.NotAfter.After(a.cert.NotAfter) {
		tmpl.NotAfter = a.cert.NotAfter
	}
	return x509.CreateCertificate(rand.Reader, tmpl, a.cert, key, a.key)
}

// issued reports whether the authority signed a certificate.
func (a *authority) issued(cert *tls.Certificate) bool {
	return len(cert.Certificate) == 2 && bytes.Equal(cert.Certificate[1], a.cert.Raw)
}

// certPEM is the authority's certificate, the file devices get.
func (a *authority) certPEM() []byte { return certificatePEM(a.cert.Raw) }

// fingerprint is the SHA-256 of the authority's certificate, the way
// devices show it.
func (a *authority) fingerprint() string {
	sum := sha256.Sum256(a.cert.Raw)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(pairs, ":")
}

// serverCertificate is the template of a certificate for hosts.
func serverCertificate(hosts []string, now time.Time) (*x509.Certificate, error) {
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Racksail panel", Organization: []string{"Racksail"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(certValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	return tmpl, nil
}

func newSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

func certificatePEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// keyPEM renders a private key made here.
func keyPEM(key crypto.PrivateKey) ([]byte, error) {
	k, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("the key is a %T", key)
	}
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// readAuthority reads an authority from PEM.
func readAuthority(cert, key []byte) (*authority, error) {
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, err
	}
	signer, ok := pair.PrivateKey.(crypto.Signer)
	if !ok || !pair.Leaf.IsCA {
		return nil, errors.New("it isn't a certificate authority")
	}
	return &authority{cert: pair.Leaf, key: signer}, nil
}
