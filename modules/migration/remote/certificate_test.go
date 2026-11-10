package remote

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func testCertificate(t testing.TB, name string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// What openssl s_client prints holds the server's certificate first, then
// the rest of its chain, among lines of its own.
func TestParseServerCertificate(t *testing.T) {
	server, chain := testCertificate(t, "mail.example.com"), testCertificate(t, "Example CA")
	out := "CONNECTED(00000003)\ndepth=0 CN = mail.example.com\n---\nCertificate chain\n" +
		"-----BEGIN EC PARAMETERS-----\nBggqhkjOPQMBBw==\n-----END EC PARAMETERS-----\n" +
		string(server) + string(chain) + "---\nServer certificate\nsubject=CN = mail.example.com\n"
	got, err := ParseServerCertificate([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, server) {
		t.Errorf("the certificate read is\n%s\nnot the server's\n%s", got, server)
	}
	if _, err := ParseServerCertificate([]byte("CONNECTED(00000003)\nno peer certificate available\n")); err == nil {
		t.Error("a server that showed no certificate gave one")
	}
	broken := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not DER")})
	if _, err := ParseServerCertificate(append(broken, server...)); err == nil {
		t.Error("a certificate that doesn't read was skipped for the next")
	}
}

func FuzzParseServerCertificate(f *testing.F) {
	f.Add(testCertificate(f, "mail.example.com"))
	f.Add([]byte("CONNECTED(00000003)\n-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		out, err := ParseServerCertificate(data)
		if err != nil {
			return
		}
		block, rest := pem.Decode(out)
		if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
			t.Fatalf("what came out isn't one certificate: %q", out)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			t.Fatalf("a certificate that doesn't read came out: %v", err)
		}
	})
}
