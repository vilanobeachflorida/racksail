package plesk

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

func recorded(t testing.TB, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(fixtures.Plesk(), name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseVersion(t *testing.T) {
	v, ok := ParseVersion(recorded(t, "commands/version.txt"))
	if !ok || v.Number != "18.0.61.5" || v.Product != "Plesk Obsidian 18.0.61.5" || v.OS != "Ubuntu 22.04 x86_64" {
		t.Errorf("version = %+v, %v", v, ok)
	}
	if _, ok := ParseVersion([]byte("Product version: cPanel 110.0.18\n")); ok {
		t.Error("another product read as Plesk")
	}
	if v, ok := ParseVersion([]byte("Product version: Plesk Onyx 17.8.11\n")); !ok || v.Number != "17.8.11" {
		t.Errorf("Onyx = %+v, %v", v, ok)
	}
}

func TestParsePHPHandlers(t *testing.T) {
	got := ParsePHPHandlers(recorded(t, "commands/php_handler.txt"))
	want := map[string]string{"plesk-php81-fpm": "8.1", "plesk-php82-fpm": "8.2", "module": "7.4"}
	if len(got) != len(want) {
		t.Fatalf("handlers = %v", got)
	}
	for id, v := range want {
		if got[id] != v {
			t.Errorf("%s = %q, want %q", id, got[id], v)
		}
	}
	if v := HandlerVersion("plesk-php74-fastcgi", nil); v != "7.4" {
		t.Errorf("a handler Plesk named = %q", v)
	}
	if v := HandlerVersion("cgi", nil); v != "" {
		t.Errorf("a handler without its version = %q", v)
	}
}

func TestZoneFile(t *testing.T) {
	recs := []Record{
		{Type: "A", Host: "example.com.", Value: "192.0.2.10"},
		{Type: "MX", Host: "example.com.", Value: "mail.example.com.", Opt: "10"},
		{Type: "TXT", Host: "example.com.", Value: strings.Repeat("v", 300)},
		{Type: "SRV", Host: "_sip._tcp.example.com.", Value: "sip.example.com.", Opt: "0 5 5060"},
		{Type: "SRV", Host: "_bad._tcp.example.com.", Value: "sip.example.com."},
		{Type: "CNAME", Host: "www", Value: "example.com."},
		{Type: "A", Host: "bad.example.com.", Value: "not an address"},
		{Type: "TXT", Host: "two.example.com.", Value: "line\nbreak"},
		{Type: "CAA", Host: "example.com.", Value: "letsencrypt.org", Opt: "0 issue"},
	}
	data, warnings := ZoneFile("example.com", 3600, recs)
	if len(warnings) != 3 {
		t.Errorf("warnings = %v", warnings)
	}
	z, err := source.ParseZone("example.com", data)
	if err != nil {
		t.Fatalf("the zone file doesn't read: %v\n%s", err, data)
	}
	got := map[string]string{}
	for _, r := range z.Item.Records {
		got[string(r.Type)+" "+r.Name] = r.Value
	}
	for k, v := range map[string]string{
		"A example.com":             "192.0.2.10",
		"MX example.com":            "10 mail.example.com",
		"TXT example.com":           strings.Repeat("v", 300),
		"SRV _sip._tcp.example.com": "0 5 5060 sip.example.com",
		"CNAME www.example.com":     "example.com",
		"CAA example.com":           `0 issue "letsencrypt.org"`,
	} {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if z.Item.TTL != 3600 {
		t.Errorf("TTL = %d", z.Item.TTL)
	}
	if ZoneTTL(1, 86400) != 86400 || ZoneTTL(30, 60) != 1800 || ZoneTTL(0, 1) != 86400 || ZoneTTL(1<<40, 86400) != 86400 {
		t.Error("zone TTLs aren't read in their units")
	}
}

func TestDecrypt(t *testing.T) {
	key, err := SecretKey(append(recorded(t, "files/etc/psa/private/secret_key"), '\n'))
	if err != nil {
		t.Fatal(err)
	}
	// What the fixture keeps was encrypted with openssl enc -aes-128-cbc,
	// as Plesk encrypts with OpenSSL.
	p, err := Decrypt("$AES-128-CBC$Dw4NDAsKCQgHBgUEAwIBAA==$2Of/QTGG59g0R3nMsFesBQ==", key)
	if err != nil || p != "info-mail-pass" {
		t.Fatalf("decrypted %q, %v", p, err)
	}
	enc, err := Encrypt("another pass", key, []byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := Decrypt(enc, key); err != nil || p != "another pass" {
		t.Errorf("round trip = %q, %v", p, err)
	}
	if _, err := Decrypt(enc, nil); err != ErrNoKey {
		t.Errorf("without the key = %v", err)
	}
	if _, err := Decrypt(enc, []byte("another-16b-key!")); err == nil {
		t.Error("another key decrypted the password")
	}
	for _, bad := range []string{"plain", "$AES-128-CBC$x$y", "$AES-256-CBC$Dw4NDAsKCQgHBgUEAwIBAA==$2Of/QTGG59g0R3nMsFesBQ==", "$DES$a$b"} {
		if _, err := Decrypt(bad, key); err == nil {
			t.Errorf("%q decrypted", bad)
		}
	}
	if k, err := SecretKey([]byte("000102030405060708090a0b0c0d0e0f\n")); err != nil || len(k) != 16 {
		t.Errorf("a key in hex = %x, %v", k, err)
	}
	if _, err := SecretKey([]byte("short")); err == nil {
		t.Error("a short key was taken")
	}
}

func TestHashes(t *testing.T) {
	// MySQL's PASSWORD('password'), and PostgreSQL's md5 of the same for
	// the role postgres.
	if h := NativeHash("password"); h != "*2470C0C06DEE42FD1618BB99005ADCA2EC9D1E19" {
		t.Errorf("native hash = %s", h)
	}
	if h := PostgresMD5("postgres", "password"); h != "md532e12f215ba27cb750c9e093ce4b5127" {
		t.Errorf("md5 = %s", h)
	}
}

func TestParseCertificate(t *testing.T) {
	cert, key := simCertificate("seed", []string{"example.com", "www.example.com"})
	c, ok := ParseCertificate(append(key, cert...))
	if !ok || !slices.Equal(c.Hosts, []string{"example.com", "www.example.com"}) || c.NotAfter.Year() != 2036 {
		t.Errorf("certificate = %+v, %v", c, ok)
	}
	if _, ok := ParseCertificate(key); ok {
		t.Error("a key read as a certificate")
	}
}

func TestPlanLimits(t *testing.T) {
	got := PlanLimits(map[string]string{"disk_space": "1073741824", "max_box": "-1", "max_db": "3", "max_site": "2", "max_subdom": "5"})
	if got["web.disk"] != 1<<30 || got["databases.databases"] != 3 || got["web.sites"] != 7 || got["mail.mailboxes"] != 0 {
		t.Errorf("limits = %v", got)
	}
	if got := PlanLimits(map[string]string{"max_site": "2", "max_subdom": "-1"}); got != nil {
		t.Errorf("unlimited subdomains = %v", got)
	}
}

func TestSmallParsers(t *testing.T) {
	if CatchAll("catch:Info@Example.com") != "info@example.com" || CatchAll("bounce:gone") != "" || CatchAll("reject") != "" {
		t.Error("catch-all addresses aren't read")
	}
	if WordPressDatabase(recorded(t, "files/var/www/vhosts/example.com/httpdocs/wp-config.php")) != "wp_example" {
		t.Error("WordPress's database isn't found")
	}
	shadow := ParseShadow([]byte("a:$6$x$y:1::\nb:!:1::\nc:*:1::\nd::1::\n"))
	if len(shadow) != 1 || shadow["a"] != "$6$x$y" {
		t.Errorf("shadow = %v", shadow)
	}
	if p := Privileges([]string{"Y", "Y", "Y", "Y", "Y", "Y", "N", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y"}); !slices.Equal(p, []string{"ALL"}) {
		t.Errorf("privileges = %v", p)
	}
	if p := Privileges([]string{"Y", "N", "Y"}); !slices.Equal(p, []string{"SELECT", "UPDATE"}) {
		t.Errorf("privileges = %v", p)
	}
	if db, ok := unescapeDB(`wp\_example`); !ok || db != "wp_example" {
		t.Errorf("database = %q", db)
	}
	if _, ok := unescapeDB("wp%"); ok {
		t.Error("a pattern read as a database")
	}
}

func FuzzParseVersion(f *testing.F) {
	f.Add(recorded(f, "commands/version.txt"))
	f.Add([]byte("Product version: Plesk\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		v, ok := ParseVersion(data)
		if ok && (v.Number == "" || strings.ContainsAny(v.Product, "\n\r")) {
			t.Errorf("version = %+v", v)
		}
	})
}

func FuzzParsePHPHandlers(f *testing.F) {
	f.Add(recorded(f, "commands/php_handler.txt"))
	f.Add([]byte("id:\nx 8.1\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for id, v := range ParsePHPHandlers(data) {
			if !handlerID.MatchString(id) || !twoPart.MatchString(v) {
				t.Errorf("%q = %q", id, v)
			}
		}
	})
}

func FuzzZoneFile(f *testing.F) {
	f.Add("A", "example.com.", "192.0.2.1", "")
	f.Add("MX", "@", "mail", "10")
	f.Add("SRV", "_x._tcp", "t.example.com.", "1 2 3")
	f.Add("TXT", "example.com.", "a\"b\\c", "")
	f.Add("CAA", "example.com.", "x", "0 issue")
	f.Fuzz(func(t *testing.T, typ, host, value, opt string) {
		data, _ := ZoneFile("example.com", 300, []Record{{Type: typ, Host: host, Value: value, Opt: opt}})
		// Whatever is written reads back as a zone file.
		if _, err := source.ParseZone("example.com", data); err != nil {
			t.Fatalf("%q doesn't read: %v", data, err)
		}
	})
}

func FuzzDecrypt(f *testing.F) {
	f.Add("$AES-128-CBC$Dw4NDAsKCQgHBgUEAwIBAA==$2Of/QTGG59g0R3nMsFesBQ==")
	f.Add("$AES-256-CBC$$")
	f.Fuzz(func(t *testing.T, value string) {
		p, err := Decrypt(value, []byte("racksail-sim-key"))
		if err == nil && strings.ContainsAny(p, "\x00\n") {
			t.Errorf("decrypted %q", p)
		}
	})
}

func FuzzParseCertificate(f *testing.F) {
	cert, _ := simCertificate("fuzz", []string{"example.com"})
	f.Add(cert)
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if c, ok := ParseCertificate(data); ok && len(c.Hosts) == 0 {
			t.Error("a certificate without hosts")
		}
	})
}

func FuzzSmallParsers(f *testing.F) {
	f.Add("catch:a@example.com", []byte("a:$6$x$y:1::\n"))
	f.Fuzz(func(t *testing.T, param string, shadow []byte) {
		if a := CatchAll(param); a != "" && strings.ContainsAny(a, " \n") {
			t.Errorf("catch-all = %q", a)
		}
		for user, h := range ParseShadow(shadow) {
			if user == "" || h == "" || strings.Contains(user, ":") {
				t.Errorf("%q = %q", user, h)
			}
		}
		_ = PlanLimits(map[string]string{"max_site": param})
		_, _ = SecretKey(shadow)
	})
}
