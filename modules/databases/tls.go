package databases

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// TLSCert and TLSKey are the certificate and key an SQL server that takes
// remote clients offers them.
func (s ServerRef) TLSCert() string { return s.ConfigDir() + "/tls.crt" }
func (s ServerRef) TLSKey() string  { return s.ConfigDir() + "/tls.key" }

// remoteTLS reports whether a server takes remote clients over TLS alone,
// with a certificate of the agent's making: SQL servers listening on every
// address do, as their clients' traffic would otherwise cross the network
// as it is. PostgreSQL's rules ask for it, and MySQL-family servers ask it
// of their users' remote hosts.
func (c ServerConfig) remoteTLS() bool {
	return c.Server.engine().sql() && c.Remote && c.Server.Port > 0
}

// tlsValidity is how long a server's certificate lasts; clients that check
// it are given the certificate itself, which a new one would replace.
const tlsValidity = 10 * 365 * 24 * time.Hour

// selfSigned makes a certificate for a server, named for the machine, and
// its key, in PEM.
func selfSigned(server, host string, now time.Time) (cert, key []byte, err error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host, Organization: []string{"Racksail database server " + server}},
		NotBefore:    now.Add(-time.Hour), NotAfter: now.Add(tlsValidity),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{host},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		return nil, nil, err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), nil
}

// ensureTLS makes a server's certificate and key when it has none: the
// key readable by the server's group alone, as PostgreSQL asks of a key
// root owns. It returns what it would write.
func ensureTLS(ctx context.Context, env *agent.Env, s ServerRef) ([]system.Effect, error) {
	files := env.System.Files.Beneath(configRoot)
	_, certErr := files.Stat(ctx, s.TLSCert())
	_, keyErr := files.Stat(ctx, s.TLSKey())
	if certErr == nil && keyErr == nil {
		return nil, nil
	}
	for _, err := range []error{certErr, keyErr} {
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return nil, err
		}
	}
	effects := []system.Effect{
		{Type: system.EffectFile, Action: "write", Target: s.TLSCert(), Detail: "certificate for remote clients"},
		{Type: system.EffectFile, Action: "write", Target: s.TLSKey(), Detail: "its key"},
	}
	if env.Check {
		return effects, nil
	}
	facts, err := env.System.Facts.Facts(ctx)
	if err != nil {
		return nil, err
	}
	host := facts.Hostname
	if host == "" {
		host = "localhost"
	}
	cert, key, err := selfSigned(s.Name, host, time.Now())
	if err != nil {
		return nil, err
	}
	if err := ensureDirs(ctx, env.System.Files, system.ConfigDir, s.ConfigDir(), 0o755); err != nil {
		return nil, err
	}
	if err := files.WriteFile(ctx, s.TLSKey(), key, 0o640, system.Owner{Group: s.OSUser()}); err != nil {
		return nil, err
	}
	return effects, files.WriteFile(ctx, s.TLSCert(), cert, 0o644, system.Owner{})
}
