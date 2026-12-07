package migration

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"embed"
	"encoding/pem"
	"io/fs"
	"math/big"
	"path"
	"strings"
	"time"
)

//go:embed all:cpanel
var cpanelTree embed.FS

// CPanelBackup is the archive a cPanel server makes of its account acme,
// laid out as the tree under cpanel/cpmove-acme, with a certificate for
// example.com, the CA bundle beside it and its key under sslcerts/ and
// sslkeys/, and an expired certificate for old.example.org whose key
// isn't there. The archive's files are under top: cpmove-acme as pkgacct
// names it, or a name such as backup-11.17.2026_01-00-00_acme as the
// backups an account makes from cPanel are named. With homeTar, the
// account's home directory is in homedir.tar, as pkgacct packs it;
// otherwise it is under homedir/, as the backups cPanel makes for an
// account lay it out.
func CPanelBackup(top string, homeTar bool) []byte {
	return CPanelBackupWith(top, homeTar, nil)
}

// CPanelBackupWith is CPanelBackup with files added or replaced, by their
// paths below the top directory, those of the home below homedir/.
func CPanelBackupWith(top string, homeTar bool, changes map[string]string) []byte {
	return cpanelArchive(top, homeTar, cpanelAccount(changes))
}

// cpanelAccount is the account CPanelBackup lays out with changes, by the
// paths below its top directory: a path ending in / is a directory.
func cpanelAccount(changes map[string]string) map[string]string {
	tree := map[string]string{}
	err := fs.WalkDir(cpanelTree, "cpanel/cpmove-acme", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, "cpanel/cpmove-acme/")
		body, err := cpanelTree.ReadFile(p)
		if err != nil {
			return err
		}
		if path.Base(rel) == ".keep" {
			rel, body = path.Dir(rel)+"/", nil
		}
		// Go can't embed names with colons, so the tree spells the
		// colons of mail files' flags as exclamation marks.
		tree[strings.ReplaceAll(rel, "!2,", ":2,")] = string(body)
		return nil
	})
	if err != nil {
		panic(err)
	}
	cert, key := CPanelCertificate("example.com", []string{"example.com", "www.example.com"}, time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC), 1)
	tree["sslcerts/example_com_a1b2c_d3e4f_1798761599_0123456789abcdef.crt"] = cert
	tree["sslcerts/example_com_a1b2c_d3e4f_1798761599_0123456789abcdef.cabundle"] = CPanelAuthority("Example Intermediate CA", 3)
	tree["sslkeys/a1b2c_d3e4f_0123456789abcdef.key"] = key
	expired, _ := CPanelCertificate("old.example.org", []string{"old.example.org"}, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 2)
	tree["sslcerts/old_example_org_f00ba_r1234_1577836800_fedcba9876543210.crt"] = expired
	for rel, body := range changes {
		tree[rel] = body
	}
	return tree
}

// CPanelAuthority is a certificate authority named name, in PEM, as the
// CA bundle cPanel keeps beside a certificate in sslcerts/ holds those
// that signed it.
func CPanelAuthority(name string, seed byte) string {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(int64(seed)),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, priv.Public(), priv)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// cpanelArchive packs an account's tree into its archive, below top.
func cpanelArchive(top string, homeTar bool, tree map[string]string) []byte {
	files := map[string]string{}
	home := map[string]string{}
	for rel, body := range tree {
		if h, ok := strings.CutPrefix(rel, "homedir/"); ok && homeTar {
			home[h] = body
			continue
		}
		files[top+"/"+rel] = body
	}
	if homeTar {
		files[top+"/homedir.tar"] = string(packTar(home))
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(packTar(files)); err != nil {
		panic(err)
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// CPanelCertificate is a self-signed certificate for names, valid until
// notAfter, and its key, both PEM encoded, made from seed so that they
// are the same every time.
func CPanelCertificate(name string, names []string, notAfter time.Time, seed byte) (string, string) {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(int64(seed)),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     names,
		NotBefore:    notAfter.AddDate(-1, 0, 0),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, priv.Public(), priv)
	if err != nil {
		panic(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
}
