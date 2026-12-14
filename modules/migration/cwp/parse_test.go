package cwp

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseVhosts(t *testing.T) {
	v := ParseVhosts([]byte(`<VirtualHost 1.2.3.4:80>
 ServerName Example.com
 ServerAlias www.example.com example.org:80 *.example.com
 DocumentRoot "/home/a/public_html"
 <FilesMatch \.php$>
  SetHandler "proxy:unix:/opt/alt/php-fpm82/usr/var/sockets/a.sock|fcgi://localhost"
 </FilesMatch>
</VirtualHost>
<VirtualHost 1.2.3.4:443>
 ServerName example.com
 ServerAlias secure.example.com
</VirtualHost>
<VirtualHost 1.2.3.4:80>
 DocumentRoot /nowhere
</VirtualHost>`))
	if len(v) != 1 || v[0].Name != "example.com" || v[0].Root != "/home/a/public_html" || v[0].PHP != "8.2" ||
		!slices.Equal(v[0].Aliases, []string{"www.example.com", "example.org", "*.example.com", "secure.example.com"}) {
		t.Errorf("vhosts = %+v", v)
	}
}

func TestSmallParsers(t *testing.T) {
	users := ParseFTPUsers([]byte("u@example.com:$6$x$y:1001:1001::/home/a/public_html/./::::\nbad\nv:h:x:1::/home/b\nw:h:1002:1::relative\n"))
	if len(users) != 1 || users[0].Home != "/home/a/public_html" || users[0].UID != 1001 {
		t.Errorf("FTP users = %+v", users)
	}
	if got := ParsePasswd([]byte("root:x:0:0:root:/root:/bin/bash\nacme:x:1001:1001::/home/acme:/bin/bash\nshort:x\n")); got[1001] != "acme" || len(got) != 2 {
		t.Errorf("passwd = %v", got)
	}
	if ParseVersion([]byte(`$version = "0.9.8.1184";`)) != "0.9.8.1184" || ParsePHPVersion([]byte("PHP 7.4.33 (cli)")) != "7.4" {
		t.Error("versions don't read")
	}
	if got := Privileges([]string{"Y", "Y", "Y", "Y", "N", "N", "N", "N", "N", "N", "N", "N", "N", "N", "N", "N", "N", "N", "N"}); !slices.Equal(got, []string{"SELECT", "INSERT", "UPDATE", "DELETE"}) {
		t.Errorf("privileges = %v", got)
	}
	if db, ok := unescapeDB(`acme\_wp`); !ok || db != "acme_wp" {
		t.Errorf("db = %q", db)
	}
	if _, ok := unescapeDB("acme%"); ok {
		t.Error("a pattern was read as a database")
	}
	if WordPressDatabase([]byte("define( 'DB_NAME', \"acme_wp\" );")) != "acme_wp" {
		t.Error("WordPress's database wasn't found")
	}
}

func FuzzParseVhosts(f *testing.F) {
	f.Add([]byte("<VirtualHost *:80>\nServerName a.example\nDocumentRoot /x\nSetHandler proxy:unix:/opt/alt/php-fpm81/a.sock\n</VirtualHost>\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, v := range ParseVhosts(data) {
			if v.Name == "" || v.Root != "" && v.Root[0] != '/' {
				t.Fatalf("vhost %+v", v)
			}
		}
	})
}

func FuzzParseFTPUsers(f *testing.F) {
	f.Add([]byte("u:h:1:1::/home/u/./::\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, u := range ParseFTPUsers(data) {
			if u.Login == "" || u.UID < 0 || u.Home == "" || u.Home[0] != '/' {
				t.Fatalf("user %+v", u)
			}
		}
		ParsePasswd(data)
	})
}

func FuzzParseCertificate(f *testing.F) {
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if c, ok := ParseCertificate(data); ok && len(c.Hosts) == 0 {
			t.Fatal("a certificate for no names came out")
		}
		WordPressDatabase(data)
		ParseVersion(data)
		ParsePHPVersion(data)
	})
}

func FuzzPrivileges(f *testing.F) {
	f.Add("acme\\_wp", "Y,N,Y")
	f.Fuzz(func(t *testing.T, db, cols string) {
		if out, ok := unescapeDB(db); ok && len(out) > len(db) {
			t.Fatalf("%q unescaped to %q", db, out)
		}
		var list []string
		for i := 0; i < len(cols); i++ {
			list = append(list, cols[i:i+1])
		}
		for _, p := range Privileges(list) {
			if p == "GRANT OPTION" {
				t.Fatal("GRANT OPTION came over")
			}
		}
	})
}

// issued is a certificate and the key it was made with.
type issued struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
	pem  string
}

// issue makes a certificate for name, signed by parent, or by itself when
// parent is nil: an authority's when ca, and otherwise a site's, for name
// and its www.
func issue(t *testing.T, name string, ca bool, parent *issued) *issued {
	t.Helper()
	sum := sha256.Sum256([]byte("issue " + name))
	key := ed25519.NewKeyFromSeed(sum[:])
	tmpl := &x509.Certificate{
		SerialNumber: new(big.Int).SetBytes(sum[:8]), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 3, 0), BasicConstraintsValid: true, IsCA: ca,
	}
	if ca {
		tmpl.KeyUsage = x509.KeyUsageCertSign
	} else {
		tmpl.KeyUsage, tmpl.DNSNames = x509.KeyUsageDigitalSignature, []string{name, "www." + name}
	}
	signer, signerKey := tmpl, key
	if parent != nil {
		signer, signerKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(nil, tmpl, signer, key.Public(), signerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &issued{cert: cert, key: key, pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// The chain a site serves is its certificate and the authorities of
// CWP's bundle on the way to a root, in that order, whatever order the
// bundle lists them in and whatever else it holds, without the root
// itself, which browsers have.
func TestChain(t *testing.T) {
	root := issue(t, "Racksail Test Root", true, nil)
	mid := issue(t, "Racksail Test CA", true, root)
	leaf := issue(t, "shop.racksail.com", false, mid)
	other := issue(t, "Another CA", true, issue(t, "Another Root", true, nil))
	for _, c := range []struct {
		name         string
		cert, bundle string
		want         []*issued
	}{
		{"a bundle of the authorities", leaf.pem, mid.pem + root.pem, []*issued{leaf, mid}},
		{"a bundle from the root down", leaf.pem, root.pem + "\n" + mid.pem, []*issued{leaf, mid}},
		{"a bundle with the certificate too", leaf.pem, leaf.pem + mid.pem, []*issued{leaf, mid}},
		{"a certificate with its chain", leaf.pem + mid.pem, mid.pem, []*issued{leaf, mid}},
		{"another authority's bundle", leaf.pem, other.pem, []*issued{leaf}},
		{"no bundle", leaf.pem, "", []*issued{leaf}},
		{"text around the bundle's certificates", leaf.pem, "subject=CN = Racksail Test CA\n" + mid.pem + "# the end\n", []*issued{leaf, mid}},
		{"no certificate", "", mid.pem, nil},
	} {
		var want strings.Builder
		for _, w := range c.want {
			want.WriteString(w.pem)
		}
		if got := Chain([]byte(c.cert), []byte(c.bundle)); got != want.String() {
			t.Errorf("%s: the chain is\n%s", c.name, got)
		}
	}
}

func FuzzChain(f *testing.F) {
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"), []byte(""))
	f.Fuzz(func(t *testing.T, cert, bundle []byte) {
		chain := Chain(cert, bundle)
		if chain == "" {
			return
		}
		n := 0
		for rest := []byte(chain); ; n++ {
			var b *pem.Block
			if b, rest = pem.Decode(rest); b == nil {
				if len(rest) > 0 {
					t.Fatalf("something after the chain's certificates: %q", rest)
				}
				break
			}
			if b.Type != "CERTIFICATE" {
				t.Fatalf("the chain holds a %s", b.Type)
			}
		}
		if n == 0 || n > maxChain {
			t.Fatalf("the chain holds %d certificates", n)
		}
	})
}
