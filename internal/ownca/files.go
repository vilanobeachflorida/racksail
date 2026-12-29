package ownca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// files are where a directory has the panel's certificate, with the
// authority's behind it, and its key.
func files(dir string) (cert, key string) {
	return filepath.Join(dir, "panel.crt"), filepath.Join(dir, "panel.key")
}

// save keeps the panel's certificate and its key. A server that runs from
// a USB stick takes them along once the certificate changed, so that comes
// last.
func save(dir string, cert *tls.Certificate) error {
	key, err := keyPEM(cert.PrivateKey)
	if err != nil {
		return err
	}
	var chain []byte
	for _, der := range cert.Certificate {
		chain = append(chain, certificatePEM(der)...)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	certFile, keyFile := files(dir)
	if err := writeFile(keyFile, key, 0o600); err != nil {
		return err
	}
	return writeFile(certFile, chain, 0o644)
}

// writeFile replaces a file, so that a crash leaves the old one or the new.
func writeFile(name string, data []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = f.Chmod(mode)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

// Stored is the certificate the panel last had, or, without one that still
// works, one signed by nobody else for this machine by itself and hosts:
// for when the authority is out of reach. One that isn't valid yet says
// that the clock is wrong, which it won't be for long.
func Stored(dir string, hosts []string, now time.Time) (*tls.Certificate, error) {
	if cert, err := tls.LoadX509KeyPair(files(dir)); err == nil && now.Before(cert.Leaf.NotAfter) {
		return &cert, nil
	}
	cert, err := selfSigned(slices.Concat([]string{"localhost", "127.0.0.1", "::1"}, hosts), now)
	if err != nil {
		return nil, err
	}
	return cert, save(dir, cert)
}

func selfSigned(hosts []string, now time.Time) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl, err := serverCertificate(hosts, now)
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}
