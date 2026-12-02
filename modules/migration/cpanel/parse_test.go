package cpanel

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// fixture reads a file of the synthetic cpmove archive.
func fixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "test", "fixtures", "migration", "cpanel", "cpmove-acme", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseUserFile(t *testing.T) {
	u := ParseUserFile(fixture(t, "cp/acme"))
	if u.User != "acme" || u.Domain != "example.com" || u.Plan != "Business" || u.Email != "owner@example.com" || u.Suspended {
		t.Fatalf("user file: %+v", u)
	}
	if !slices.Equal(u.Domains, []string{"example.net", "example.org"}) {
		t.Fatalf("domains: %v", u.Domains)
	}
	if u.Limits["MAXPOP"] != 50 || u.Limits["MAXSQL"] != 10 || u.Limits["BWLIMIT"] != 10240 {
		t.Fatalf("limits: %v", u.Limits)
	}
	if s := ParseUserFile([]byte("USER=old\nSUSPENDED=1\nMAXPOP=unlimited\n")); !s.Suspended || len(s.Limits) != 0 {
		t.Fatalf("suspended, unlimited: %+v", s)
	}
}

func TestParseUserdata(t *testing.T) {
	m, err := ParseMain(fixture(t, "userdata/main"))
	if err != nil {
		t.Fatal(err)
	}
	if m.MainDomain != "example.com" || m.Addons["example.net"] != "net.example.com" ||
		!slices.Equal(m.Parked, []string{"example.org"}) || !slices.Equal(m.Subdomains, []string{"net.example.com", "shop.example.com"}) {
		t.Fatalf("main: %+v", m)
	}
	v, err := ParseVhost(fixture(t, "userdata/example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if v.ServerName != "example.com" || v.DocumentRoot != "/home/acme/public_html" || v.Home != "/home/acme" || v.User != "acme" || v.PHP != "8.1" {
		t.Fatalf("vhost: %+v", v)
	}
	if !slices.Contains(v.Aliases, "www.example.com") || !slices.Contains(v.Aliases, "example.org") {
		t.Fatalf("aliases: %v", v.Aliases)
	}
	shop, err := ParseVhost(fixture(t, "userdata/shop.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if shop.PHP != "" {
		t.Fatalf("inherited PHP: %q", shop.PHP)
	}
	if _, err := ParseMain([]byte("main_domain: [unclosed")); err == nil {
		t.Fatal("broken YAML read")
	}
}

func TestPHPVersion(t *testing.T) {
	for in, want := range map[string]string{
		"ea-php81": "8.1", "ea-php74": "7.4", "ea-php56": "5.6", "ea-php80": "8.0",
		"alt-php82": "8.2", "inherit": "", "": "", "php": "", "ea-php8": "",
	} {
		if got := PHPVersion(in); got != want {
			t.Errorf("PHPVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseValiases(t *testing.T) {
	va := ParseValiases("example.com", fixture(t, "va/example.com"))
	if va.CatchAll != "jo@example.com" {
		t.Fatalf("catch-all: %q", va.CatchAll)
	}
	var billing []string
	for _, f := range va.Forwarders {
		if f.Address == "billing@example.com" {
			billing = append(billing, f.Destinations...)
		}
		if f.Address == "pipe@example.com" && len(f.Destinations) > 0 {
			t.Fatalf("a pipe forwards: %+v", f)
		}
	}
	if !slices.Contains(billing, "accounts@outside.example") || !slices.Contains(billing, "jo@example.com") {
		t.Fatalf("billing: %v in %+v", billing, va.Forwarders)
	}
	kinds := map[string]DestinationKind{}
	for _, sk := range va.Skipped {
		kinds[sk.Address] = sk.Kind
	}
	want := map[string]DestinationKind{"pipe@example.com": DestProgram, "sales@example.com": DestAutoreply, "owner@example.com": DestUser}
	if !maps.Equal(kinds, want) {
		t.Fatalf("skipped: %+v", va.Skipped)
	}
	// sales keeps its mail and gets its automatic reply, which forwards
	// nothing.
	if slices.ContainsFunc(va.Forwarders, func(f Forwarder) bool { return f.Address == "sales@example.com" }) {
		t.Fatalf("sales forwards: %+v", va.Forwarders)
	}
	for d, kind := range map[string]DestinationKind{"/var/mail/acme": DestFile, "|/usr/bin/procmail": DestProgram, "root": DestUser, "@@": DestOther, autorespond + " jo@example.com /home/acme/.autorespond": DestAutoreply} {
		if got := destinationKind(d); got != kind {
			t.Errorf("destinationKind(%q) = %s, want %s", d, got, kind)
		}
	}
	if fail := ParseValiases("example.net", fixture(t, "va/example.net")); fail.CatchAll != "" || len(fail.Forwarders) != 0 {
		t.Fatalf("failing catch-all: %+v", fail)
	}
}

func TestParseMailAccounts(t *testing.T) {
	if got := ParseMailPasswd(fixture(t, "homedir/etc/example.com/passwd")); !slices.Equal(got, []string{"jo", "sales"}) {
		t.Fatalf("mailboxes: %v", got)
	}
	shadow := ParseShadow(fixture(t, "homedir/etc/example.com/shadow"))
	if !strings.HasPrefix(shadow["jo"], "$6$saltsalt$") {
		t.Fatalf("jo's hash: %q", shadow["jo"])
	}
	if h, ok := shadow["sales"]; ok && strings.HasPrefix(h, "$") {
		t.Fatalf("a locked password reads as a hash: %q", h)
	}
	quota := ParseQuota(fixture(t, "homedir/etc/example.com/quota"))
	if quota["jo"] != 1073741824 || quota["sales"] != 0 {
		t.Fatalf("quota: %v", quota)
	}
}

func TestParseGrants(t *testing.T) {
	users, grants, warnings := ParseGrants(fixture(t, "mysql.sql"))
	hashes := map[string]string{}
	for _, u := range users {
		hashes[u.User+"@"+u.Host] = u.Hash
	}
	if hashes["acme_wp@localhost"] != "*02C9A294B198A7CA52D0A0069FC975EB6A1AB7B7" || hashes["acme_wp@%"] == "" ||
		hashes["acme_shop@localhost"] != "*85D2306085AEF16F9749D85E6EEF83447459765A" {
		t.Fatalf("users: %v", hashes)
	}
	var shop []string
	for _, g := range grants {
		if g.User == "acme_shop" && g.Database == "acme_shop" {
			shop = append(shop, g.Privileges...)
		}
		if g.Database == "acme_%" {
			t.Fatalf("a grant on a pattern came over: %+v", g)
		}
	}
	if !slices.Equal(shop, []string{"SELECT", "INSERT", "UPDATE", "DELETE"}) {
		t.Fatalf("acme_shop's privileges: %v", shop)
	}
	wp := false
	for _, g := range grants {
		if g.User == "acme_wp" && g.Database == "acme_wp" && slices.Equal(g.Privileges, []string{"ALL"}) {
			wp = true
		}
	}
	if !wp {
		t.Fatalf("acme_wp's grant: %+v", grants)
	}
	if len(warnings) < 2 {
		t.Fatalf("the grants on a pattern and a table aren't warned of: %v", warnings)
	}
}

func TestParseFTPPasswd(t *testing.T) {
	got := ParseFTPPasswd("acme", fixture(t, "proftpdpasswd"))
	var logins []string
	for _, a := range got {
		logins = append(logins, a.Login)
	}
	if !slices.Equal(logins, []string{"designer@example.com", "outside@example.com"}) {
		t.Fatalf("logins: %v", logins)
	}
	if got[0].Home != "/home/acme/public_html/designer" || !strings.HasPrefix(got[0].Hash, "$6$ftpsalt01$") {
		t.Fatalf("designer: %+v", got[0])
	}
}

func TestParseAutoresponder(t *testing.T) {
	a, err := ParseAutoresponder(fixture(t, "homedir/.autorespond/sales@example.com"), fixture(t, "homedir/.autorespond/sales@example.com.json"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Subject != "We're away" || !strings.Contains(a.Body, "back on Monday") || !strings.Contains(a.From, "Sales") {
		t.Fatalf("reply: %+v", a)
	}
	if !a.Start.Equal(time.Unix(1767225600, 0)) || !a.Stop.Equal(time.Unix(1893456000, 0)) {
		t.Fatalf("dates: %v %v", a.Start, a.Stop)
	}
	plain, err := ParseAutoresponder(fixture(t, "homedir/.autorespond/gone@example.com"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain.Subject != "Gone" || !plain.Start.IsZero() || !plain.Stop.IsZero() {
		t.Fatalf("reply without settings: %+v", plain)
	}
}

func TestParseCertificatesAndKeys(t *testing.T) {
	cert, key := certificateFixture(t, "example.com")
	certs := ParseCertificates(cert)
	if len(certs) != 1 || !slices.Contains(certs[0].Hosts, "www.example.com") || certs[0].NotAfter.Year() != 2036 {
		t.Fatalf("certificates: %+v", certs)
	}
	if strings.Contains(string(certs[0].Chain), "PRIVATE KEY") {
		t.Fatal("a chain holds a key")
	}
	pemKey, public, ok := ParseKey(key)
	if !ok || !strings.Contains(string(pemKey), "PRIVATE KEY") || string(public) != string(certs[0].public) {
		t.Fatalf("key: %v", ok)
	}
	if _, _, ok := ParseKey([]byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n")); ok {
		t.Fatal("a broken key reads")
	}
	if got := ParseCertificates([]byte("not PEM")); len(got) != 0 {
		t.Fatalf("not PEM: %+v", got)
	}
}

// A CA bundle's certificates follow the chain's, those it has already
// and whatever isn't a certificate left out, up to 20 in all.
func TestWithBundle(t *testing.T) {
	cert, key := certificateFixture(t, "example.com")
	ca := []byte(fixtures.CPanelAuthority("Example Intermediate CA", 3))
	root := []byte(fixtures.CPanelAuthority("Example Root CA", 4))
	chain := ParseCertificates(cert)[0].Chain
	names := func(data []byte) []string {
		var out []string
		for rest := data; ; {
			var b *pem.Block
			if b, rest = pem.Decode(rest); b == nil {
				return out
			}
			c, err := x509.ParseCertificate(b.Bytes)
			if b.Type != "CERTIFICATE" || err != nil {
				t.Fatalf("a chain holds a %s", b.Type)
			}
			out = append(out, c.Subject.CommonName)
		}
	}
	bundle := slices.Concat(ca, key, cert, []byte("junk\n"), ca, root)
	if got := names(WithBundle(chain, bundle)); !slices.Equal(got, []string{"example.com", "Example Intermediate CA", "Example Root CA"}) {
		t.Errorf("the chain with its bundle: %v", got)
	}
	if got := WithBundle(chain, nil); string(got) != string(chain) {
		t.Errorf("the chain without a bundle: %q", got)
	}
	var many []byte
	for i := range 30 {
		many = append(many, fixtures.CPanelAuthority(fmt.Sprintf("Authority %d", i), byte(10+i))...)
	}
	if got := names(WithBundle(chain, many)); len(got) != maxChain || got[0] != "example.com" {
		t.Errorf("a chain with a bundle of 30: %d certificates", len(got))
	}
}

// certificateFixture is the certificate and key for name that the
// synthetic archive holds.
func certificateFixture(t testing.TB, name string) (cert, key []byte) {
	t.Helper()
	files := readTarGz(t, fixtures.CPanelBackup("cpmove-acme", true))
	for n, body := range files {
		if strings.HasPrefix(n, "cpmove-acme/sslcerts/"+strings.ReplaceAll(name, ".", "_")) && strings.HasSuffix(n, ".crt") {
			cert = body
		}
		if strings.HasPrefix(n, "cpmove-acme/sslkeys/") {
			key = body
		}
	}
	if cert == nil || key == nil {
		t.Fatalf("no certificate for %s in the archive", name)
	}
	return cert, key
}

func TestArchiveFiles(t *testing.T) {
	if v := ParseArchiveVersion(fixture(t, "version")); v != "10" {
		t.Fatalf("version: %q", v)
	}
	if q := ParseQuotaFile(fixture(t, "quota")); q != 10240<<20 {
		t.Fatalf("quota: %d", q)
	}
	// cPanel keeps the quota in bytes, and older servers in MiB.
	if q := ParseQuotaFile([]byte("10737418240\n")); q != 10<<30 {
		t.Fatalf("a quota in bytes: %d", q)
	}
	if h := ParseHomedirPaths([]byte("\n/home2/acme\n/home/acme\n")); h != "/home2/acme" {
		t.Fatalf("home: %q", h)
	}
	if h := ParseHomedirPaths([]byte("home/acme\n/home/../etc\n")); h != "" {
		t.Fatalf("home from what isn't a clean absolute path: %q", h)
	}
	if got := ParseDomainForwards([]byte("# forwards\nexample.com: Example.ORG\nexample.net\nnot a domain\n")); !slices.Equal(got, []string{"example.org", "example.net"}) {
		t.Fatalf("domain forwards: %v", got)
	}
	if HasFilters([]byte("# Exim filter - auto-generated by cPanel.\n#\n\n")) || !HasFilters([]byte("# Exim filter\nif $header_subject: contains \"SPAM\" then save \"/dev/null\" endif\n")) {
		t.Fatal("filters read wrong")
	}
	if c := CreateCharset(fixture(t, "mysql/acme_wp.create")); c != "utf8mb4" {
		t.Fatalf("charset: %q", c)
	}
	if engine, version := DumpEngine(fixture(t, "mysql/acme_wp.sql")); engine != "mariadb" || version != "10.6" {
		t.Fatalf("engine: %q %q", engine, version)
	}
}

// pkgacct's master log says it finished on a line of its own, as JSON
// entries with what it printed, a line printed in parts among them, or as
// the lines themselves.
func TestParsePkgacctLog(t *testing.T) {
	serialized := `{"contents":"pkgacct started.\n","partial":0,"timestamp":1700000000,"pid":1,"indent":0,"type":"out"}
{"contents":"Copying Reseller Config...","partial":1,"timestamp":1700000001,"pid":1,"indent":0,"type":"out"}
{"contents":"Done\n","partial":0,"timestamp":1700000002,"pid":1,"indent":0,"type":"out"}
`
	if st := ParsePkgacctLog(serialized); st.Done || st.Last != "Copying Reseller Config...Done" {
		t.Fatalf("a running session: %+v", st)
	}
	if st := ParsePkgacctLog(serialized + `{"contents":"pkgacct completed\n","partial":0}` + "\n"); !st.Done {
		t.Fatalf("a finished session: %+v", st)
	}
	if st := ParsePkgacctLog(serialized + `{"contents":"Copying homedir...","partial":1}` + "\n"); st.Done || st.Last != "Copying homedir..." {
		t.Fatalf("a session packing the home: %+v", st)
	}
	if st := ParsePkgacctLog(serialized + `{"contents":"pkgacct completed","partial":1}` + "\n"); st.Done {
		t.Fatalf("a session still printing a line: %+v", st)
	}
	if st := ParsePkgacctLog("pkgacct started.\nCopying homedir...\npkgacct completed\n"); !st.Done {
		t.Fatalf("a finished session's plain log: %+v", st)
	}
	if st := ParsePkgacctLog("pkgacct started.\nnot pkgacct completed yet\n"); st.Done {
		t.Fatalf("a line that only mentions it: %+v", st)
	}
}

func FuzzParseUserFile(f *testing.F) {
	f.Add(fixture(f, "cp/acme"))
	f.Add([]byte("USER=a\nDNS=\nDNS1=x\nMAXPOP=-1\nSUSPENDED=yes\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		u := ParseUserFile(data)
		for k := range u.Limits {
			if !slices.Contains(limitKeys, k) {
				t.Fatalf("limit %q", k)
			}
		}
	})
}

func FuzzParseUserdata(f *testing.F) {
	f.Add(fixture(f, "userdata/main"))
	f.Add(fixture(f, "userdata/example.com"))
	f.Add([]byte("addon_domains: [1, 2]\nserveralias: 5\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseMain(data)
		_, _ = ParseVhost(data)
	})
}

func FuzzPHPVersion(f *testing.F) {
	for _, s := range []string{"ea-php81", "alt-php74", "inherit", "ea-php000099"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v := PHPVersion(s)
		if v != "" && strings.Count(v, ".") != 1 {
			t.Fatalf("PHPVersion(%q) = %q", s, v)
		}
	})
}

func FuzzParseValiases(f *testing.F) {
	f.Add(fixture(f, "va/example.com"))
	f.Add(fixture(f, "va/example.net"))
	f.Add([]byte("a@x: \"|prog\", /file, :blackhole:, b@y\n*: :fail:\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		va := ParseValiases("example.com", data)
		for _, fw := range va.Forwarders {
			for _, d := range fw.Destinations {
				if strings.HasPrefix(d, "|") || strings.HasPrefix(d, "/") {
					t.Fatalf("destination %q", d)
				}
			}
		}
	})
}

func FuzzParseMailAccounts(f *testing.F) {
	f.Add(fixture(f, "homedir/etc/example.com/passwd"))
	f.Add(fixture(f, "homedir/etc/example.com/shadow"))
	f.Add(fixture(f, "homedir/etc/example.com/quota"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_ = ParseMailPasswd(data)
		_ = ParseShadow(data)
		for _, q := range ParseQuota(data) {
			if q < 0 {
				t.Fatalf("quota %d", q)
			}
		}
	})
}

func FuzzParseGrants(f *testing.F) {
	f.Add(fixture(f, "mysql.sql"))
	f.Add([]byte("GRANT ALL ON `a\\_b`.* TO 'u'@'h' IDENTIFIED BY PASSWORD 'x';\nCREATE USER 'v'@'%' IDENTIFIED WITH caching_sha2_password AS '$A$005$y';"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, grants, _ := ParseGrants(data)
		for _, g := range grants {
			if strings.ContainsAny(g.Database, "%`") {
				t.Fatalf("grant on %q", g.Database)
			}
		}
	})
}

func FuzzParseFTPPasswd(f *testing.F) {
	f.Add(fixture(f, "proftpdpasswd"))
	f.Add([]byte("a:b:c\n::::::\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, a := range ParseFTPPasswd("acme", data) {
			if a.Login == "acme" || a.Login == "ftp" {
				t.Fatalf("login %q", a.Login)
			}
		}
	})
}

func FuzzParseAutoresponder(f *testing.F) {
	f.Add(fixture(f, "homedir/.autorespond/sales@example.com"), fixture(f, "homedir/.autorespond/sales@example.com.json"))
	f.Add([]byte("Subject: x\n\n"), []byte(`{"start":"1e400","stop":-1}`))
	f.Fuzz(func(t *testing.T, message, settings []byte) {
		_, _ = ParseAutoresponder(message, settings)
	})
}

func FuzzParseCertificates(f *testing.F) {
	cert, key := certificateFixture(f, "example.com")
	f.Add(cert)
	f.Add(key)
	f.Add(append(append([]byte{}, cert...), key...))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, c := range ParseCertificates(data) {
			if strings.Contains(string(c.Chain), "PRIVATE") {
				t.Fatal("a chain holds a key")
			}
			if chain := WithBundle(c.Chain, data); strings.Contains(string(chain), "PRIVATE") || strings.Count(string(chain), "BEGIN CERTIFICATE") > maxChain {
				t.Fatal("a chain with its bundle holds a key or too many certificates")
			}
		}
		_, _, _ = ParseKey(data)
	})
}

func FuzzArchiveFiles(f *testing.F) {
	f.Add(fixture(f, "version"))
	f.Add(fixture(f, "quota"))
	f.Add(fixture(f, "mysql/acme_wp.create"))
	f.Add(fixture(f, "mysql/acme_wp.sql"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_ = ParseArchiveVersion(data)
		if q := ParseQuotaFile(data); q < 0 {
			t.Fatalf("quota %d", q)
		}
		_ = CreateCharset(data)
		_, _ = DumpEngine(data)
		if h := ParseHomedirPaths(data); h != "" && (!strings.HasPrefix(h, "/") || path.Clean(h) != h) {
			t.Fatalf("home %q", h)
		}
		for _, d := range ParseDomainForwards(data) {
			if !capabilities.ValidDNSName(d) {
				t.Fatalf("domain forward %q", d)
			}
		}
		_ = HasFilters(data)
		if st := ParsePkgacctLog(string(data)); utf8.RuneCountInString(st.Last) > 300 {
			t.Fatalf("last line %q", st.Last)
		}
	})
}
