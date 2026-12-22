package mail

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// mailGroup is the group Cyrus runs with, which reads the mail server's
// keys. Postfix reads them as root.
const mailGroup = "mail"

// How long a certificate the mail server makes for itself lasts, and how
// much of that is left when it makes the next.
const (
	ownCertificateLife = 10 * 365 * 24 * time.Hour
	ownCertificateLeft = 30 * 24 * time.Hour
)

// OwnCertificateInput says what the certificate is for.
type OwnCertificateInput struct {
	Hostname string `json:"hostname" doc:"The mail server's hostname"`
}

// Validate implements agent.Input.
func (in OwnCertificateInput) Validate() error {
	if !mailauth.ValidDomain(in.Hostname) {
		return fmt.Errorf("%q isn't a hostname: %w", in.Hostname, system.ErrInvalid)
	}
	return nil
}

// EnsureOwnCertificate keeps the certificate the mail server presents
// until the edge has one for its hostname. It is self-signed, which is
// enough for other mail servers: they encrypt without asking who signed
// it. Debian has one too, from ssl-cert, but that package is only there
// when something else needs it, and Cyrus isn't allowed to read its key.
var EnsureOwnCertificate = agent.Register(agent.Def[OwnCertificateInput, agent.Result]{
	Name:    "mail.EnsureOwnCertificate",
	Summary: "Make the mail server's own certificate",
	Description: "Makes a self-signed certificate for the mail server's hostname, which it presents until the edge has one. " +
		"Nothing happens while the one it made before is for the same hostname and has a month left.",
	Effects: func(in OwnCertificateInput) []system.Effect {
		return []system.Effect{{Type: system.EffectCertificate, Action: "install", Target: render.OwnCertificate, Detail: in.Hostname}}
	},
	Run: func(ctx context.Context, env *agent.Env, in OwnCertificateInput) (agent.Result, error) {
		now := time.Now()
		if ownCertificateStands(ctx, env.System.Files, in.Hostname, now) {
			return agent.Unchanged(), nil
		}
		res := agent.Changed(system.Effect{Type: system.EffectCertificate, Action: "install", Target: render.OwnCertificate, Detail: in.Hostname})
		if env.Check {
			return res, nil
		}
		chain, key, err := selfSigned(in.Hostname, now)
		if err != nil {
			return agent.Result{}, err
		}
		return res, env.System.Certs.Install(ctx, render.OwnCertificate, chain, key, system.Owner{Group: mailGroup})
	},
})

// ownCertificateStands reports whether the certificate made before still
// does: it has its key, which Cyrus can read, it is for the hostname, and
// it lasts a while yet.
func ownCertificateStands(ctx context.Context, files system.Files, hostname string, now time.Time) bool {
	chain, err := files.ReadFile(ctx, render.OwnChain, 1<<20)
	if err != nil {
		return false
	}
	key, err := files.ReadFile(ctx, render.OwnKey, 64<<10)
	if err != nil {
		return false
	}
	info, err := files.Stat(ctx, render.OwnKey)
	if err != nil || info.Group != mailGroup || info.Perm()&0o040 == 0 {
		return false
	}
	pair, err := tls.X509KeyPair(chain, key)
	if err != nil {
		return false
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	return err == nil && slices.Equal(leaf.DNSNames, []string{hostname}) && !now.Before(leaf.NotBefore) && leaf.NotAfter.Sub(now) > ownCertificateLeft
}

// selfSigned makes a key and a certificate it signs itself, in PEM.
func selfSigned(hostname string, now time.Time) (chain, key []byte, err error) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(ownCertificateLife),
		DNSNames:              []string{hostname},
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	// A common name has room for 64 characters, and mail programs show it.
	if len(hostname) <= 64 {
		tmpl.Subject = pkix.Name{CommonName: hostname}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &private.PublicKey, private)
	if err != nil {
		return nil, nil, err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), nil
}
