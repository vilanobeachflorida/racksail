package edge

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddytls"
	"github.com/caddyserver/certmagic"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// PanelTLS is how the panel serves itself on its own port. The edge serves
// the routes at ports of their own the same way, so a browser that trusts
// the panel, or was told to go on to it all the same, does what is beside
// it too.
type PanelTLS struct {
	// Certificate and Key are the panel's own, in PEM, the leaf first.
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
	// Hosts are the names and addresses the panel serves the certificate
	// the edge keeps for them at, when it has one, in place of its own.
	Hosts []string `json:"hosts,omitempty"`
	// At is the one of Hosts a connection without a name is for, by the
	// server's address it arrives at.
	At map[netip.Addr]string `json:"at,omitempty"`
	// Authority is the certificate of the server's own certificate
	// authority, in PEM, which signs those of private names too.
	Authority string `json:"authority,omitempty"`
	// Strangers are the certificates for people on the internet in place of
	// the panel's own, which tells them more of the server than what they
	// asked for: in PEM and with the same key, one for each name or address
	// they may ask for, and the one for everything else last.
	Strangers []string `json:"strangers,omitempty"`
}

// NewPanelTLS is how a panel with a certificate of its own serves itself, on
// a server whose own certificate authority has the certificate authority,
// in PEM. Strangers are its certificates for people on the internet, which
// have the key of its own.
func NewPanelTLS(own tls.Certificate, authority []byte, hosts []string, at map[netip.Addr]string, strangers ...*tls.Certificate) (PanelTLS, error) {
	key, err := x509.MarshalPKCS8PrivateKey(own.PrivateKey)
	if err != nil {
		return PanelTLS{}, fmt.Errorf("the panel's key: %w", err)
	}
	t := PanelTLS{
		Certificate: chainPEM(&own), Key: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})),
		Hosts: slices.Clone(hosts), At: maps.Clone(at), Authority: string(authority),
	}
	for _, cert := range strangers {
		t.Strangers = append(t.Strangers, chainPEM(cert))
	}
	return t, nil
}

// chainPEM is a certificate with those that follow it, in PEM.
func chainPEM(cert *tls.Certificate) string {
	var chain strings.Builder
	for _, der := range cert.Certificate {
		chain.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	return chain.String()
}

func (t PanelTLS) equal(o PanelTLS) bool {
	return t.Certificate == o.Certificate && t.Key == o.Key && t.Authority == o.Authority && slices.Equal(t.Hosts, o.Hosts) && maps.Equal(t.At, o.At) &&
		slices.Equal(t.Strangers, o.Strangers)
}

// PanelSubject is the name or address a connection to the panel asks for:
// the name the client sent or, for a client that reached an address and so
// sends none, what at says that address is for.
func PanelSubject(hello *tls.ClientHelloInfo, at map[netip.Addr]string) string {
	name := strings.TrimSuffix(strings.ToLower(hello.ServerName), ".")
	if name == "" {
		if hello.Conn == nil {
			return ""
		}
		// Someone on a private network reached the private address itself.
		// Whoever comes from elsewhere came through the NAT in front of it,
		// at the public one.
		reached := addressOf(hello.Conn.LocalAddr())
		if reached.IsPrivate() && addressOf(hello.Conn.RemoteAddr()).IsPrivate() {
			return reached.String()
		}
		subject, known := at[reached]
		if !known && system.PublicAddress(reached) {
			return reached.String()
		}
		return subject
	}
	// Some clients send the address they reached as a name.
	if addr, err := netip.ParseAddr(name); err == nil {
		return addr.Unmap().String()
	}
	return name
}

// Caller is the address a connection comes from, or none when that isn't
// known.
func Caller(hello *tls.ClientHelloInfo) netip.Addr {
	if hello.Conn == nil {
		return netip.Addr{}
	}
	return addressOf(hello.Conn.RemoteAddr())
}

// addressOf is the address of one end of a TCP connection, without its
// port.
func addressOf(end net.Addr) netip.Addr {
	if tcp, ok := end.(*net.TCPAddr); ok {
		return tcp.AddrPort().Addr().Unmap()
	}
	return netip.Addr{}
}

// panelTLS is a PanelTLS with its certificates read.
type panelTLS struct {
	PanelTLS
	own       tls.Certificate
	strangers []tls.Certificate
	// authority is the server's own, nil when it has none.
	authority *x509.Certificate
	// kept says that panelFile holds it.
	kept bool
}

func readPanelTLS(t PanelTLS) (*panelTLS, error) {
	own, err := tls.X509KeyPair([]byte(t.Certificate), []byte(t.Key))
	if err != nil {
		return nil, fmt.Errorf("the panel's certificate: %w", err)
	}
	p := &panelTLS{PanelTLS: t, own: own}
	for _, c := range t.Strangers {
		cert, err := tls.X509KeyPair([]byte(c), []byte(t.Key))
		if err != nil {
			return nil, fmt.Errorf("the panel's certificate for people on the internet: %w", err)
		}
		p.strangers = append(p.strangers, cert)
	}
	if t.Authority != "" {
		if p.authority, err = leafOf([]byte(t.Authority)); err != nil {
			return nil, fmt.Errorf("the server's certificate authority: %w", err)
		}
	}
	return p, nil
}

// SetPanelTLS says how the panel serves itself, for the routes at ports of
// their own. The edge keeps it with its state, so those ports work again
// after a restart before the panel gets in touch.
func (e *Edge) SetPanelTLS(_ context.Context, t PanelTLS) error {
	p, err := readPanelTLS(t)
	if err != nil {
		return err
	}
	e.mu.Lock()
	same := e.panel != nil && e.panel.kept && e.panel.equal(t)
	another := e.panel == nil || e.panel.Authority != t.Authority
	if !same {
		e.panel = p
	}
	e.mu.Unlock()
	if same {
		return nil
	}
	if another {
		e.keeper.changed()
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(e.opts.StateDir, panelFile), data, 0o600); err != nil {
		return err
	}
	e.mu.Lock()
	p.kept = true
	e.mu.Unlock()
	return nil
}

// restorePanelTLS loads what SetPanelTLS kept in an earlier run, unless the
// panel said something newer before the edge ran.
func (e *Edge) restorePanelTLS() error {
	data, err := os.ReadFile(filepath.Join(e.opts.StateDir, panelFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var t PanelTLS
	if err := json.Unmarshal(data, &t); err != nil {
		return err
	}
	p, err := readPanelTLS(t)
	if err != nil {
		return err
	}
	p.kept = true
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.panel == nil {
		e.panel = p
	}
	return nil
}

// portCertificate is the certificate of a connection to a port of a
// route's own: the one the panel's port would answer it with.
func (e *Edge) portCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	e.mu.Lock()
	p := e.panel
	e.mu.Unlock()
	if p == nil {
		return nil, errNoPanelTLS
	}
	subject := PanelSubject(hello, p.At)
	if slices.Contains(p.Hosts, subject) {
		if cert := loadedCertificate(subject, time.Now()); cert != nil {
			return cert, nil
		}
	}
	if last := len(p.strangers) - 1; last >= 0 && e.opts.Stranger != nil && e.opts.Stranger(Caller(hello)) {
		for i := range last {
			if p.strangers[i].Leaf.VerifyHostname(subject) == nil {
				return &p.strangers[i], nil
			}
		}
		return &p.strangers[last], nil
	}
	return &p.own, nil
}

// loadedCertificate is the certificate the edge keeps for a subject and
// serves it with on 443, the longest-lasting one when there are several.
func loadedCertificate(subject string, now time.Time) *tls.Certificate {
	var best *tls.Certificate
	for _, c := range loadedCertificates(subject) {
		if c.Leaf != nil && now.Before(c.Leaf.NotAfter) && (best == nil || c.Leaf.NotAfter.After(best.Leaf.NotAfter)) {
			best = &c.Certificate
		}
	}
	return best
}

// loadedCertificates are all those Caddy could serve a subject with.
func loadedCertificates(subject string) (certs []certmagic.Certificate) {
	// It has nowhere to keep any before it runs and once it has stopped,
	// and panics when asked then.
	defer func() {
		if recover() != nil {
			certs = nil
		}
	}()
	return caddytls.AllMatchingCertificates(subject)
}
