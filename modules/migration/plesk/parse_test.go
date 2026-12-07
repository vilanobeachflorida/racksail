package plesk

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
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
	if !ok || v.Number != "18.0.61.5" || v.Product != "Plesk Obsidian 18.0.61.5" {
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

// The verifier signs the exchange RFC 7677 shows: user, with the password
// pencil, the salt W22ZaJ0SNY7soEsUEjb6gQ== and 4096 iterations.
func TestScramHash(t *testing.T) {
	salt, _ := base64.StdEncoding.DecodeString("W22ZaJ0SNY7soEsUEjb6gQ==")
	v, err := ScramHash("pencil", salt, 4096)
	if err != nil {
		t.Fatal(err)
	}
	parts := regexp.MustCompile(`^SCRAM-SHA-256\$4096:([^$]+)\$([^:]+):(.+)$`).FindStringSubmatch(v)
	if parts == nil || parts[1] != "W22ZaJ0SNY7soEsUEjb6gQ==" {
		t.Fatalf("verifier = %q", v)
	}
	if _, ok := source.PostgresHash(v); !ok {
		t.Errorf("%q isn't a hash PostgreSQL keeps", v)
	}
	stored, _ := base64.StdEncoding.DecodeString(parts[2])
	server, _ := base64.StdEncoding.DecodeString(parts[3])
	auth := "n=user,r=rOprNGfwEbeRWgbNEkqO," +
		"r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096," +
		"c=biws,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0"
	sign := func(key []byte) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(auth))
		return h.Sum(nil)
	}
	if got := base64.StdEncoding.EncodeToString(sign(server)); got != "6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4=" {
		t.Errorf("the server's signature = %s", got)
	}
	proof, _ := base64.StdEncoding.DecodeString("dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ=")
	sig := sign(stored)
	key := make([]byte, len(proof))
	for i := range proof {
		key[i] = proof[i] ^ sig[i]
	}
	if sum := sha256.Sum256(key); !bytes.Equal(sum[:], stored) {
		t.Error("the client's proof doesn't sign in with the stored key")
	}
}

// A password of ASCII becomes a SCRAM verifier with a salt of its own; any
// other, which PostgreSQL would normalize first, PostgreSQL's MD5.
func TestPostgresPassword(t *testing.T) {
	a, err := PostgresPassword("app", "s3cret!")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := PostgresPassword("app", "s3cret!")
	if !strings.HasPrefix(a, "SCRAM-SHA-256$4096:") || a == b {
		t.Errorf("verifiers = %q, %q", a, b)
	}
	salt64, _, _ := strings.Cut(strings.TrimPrefix(a, "SCRAM-SHA-256$4096:"), "$")
	salt, _ := base64.StdEncoding.DecodeString(salt64)
	if want, _ := ScramHash("s3cret!", salt, 4096); len(salt) != 16 || want != a {
		t.Errorf("%q isn't the verifier of the password", a)
	}
	if h, _ := PostgresPassword("app", "contraseña"); h != PostgresMD5("app", "contraseña") {
		t.Errorf("a password beyond ASCII = %q", h)
	}
}

func TestPgMajor(t *testing.T) {
	for v, want := range map[string]string{
		"16.4 (Debian 16.4-1.pgdg120+2)": "16", "14.13 (Ubuntu 14.13-0ubuntu0.22.04.1)": "14", "9.6.24": "9.6", "10.23": "10",
		"17beta1": "", "": "", "x": "", "9": "", "-1.2": "", "1000.1": "",
	} {
		if got := pgMajor(v); got != want {
			t.Errorf("pgMajor(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestWarningText(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                           "plain",
		"two\nlines\r\tand a tab":         "two lines  and a tab",
		"bad \xff byte":                   "bad \uFFFD byte",
		"c1 \u0085 and \u2028 seps\u2029": "c1   and   seps",
		"  spaced  ":                      "spaced",
	} {
		if got := warningText(in); got != want {
			t.Errorf("warningText(%q) = %q, want %q", in, got, want)
		}
	}
	long := warningText(strings.Repeat("é", 2000))
	if utf8.RuneCountInString(long) != maxWarning+1 || !strings.HasSuffix(long, "é…") || !utf8.ValidString(long) {
		t.Errorf("a long warning is %d characters: %q", utf8.RuneCountInString(long), long[len(long)-8:])
	}
}

func TestCommandPaths(t *testing.T) {
	home := "/var/www/vhosts/example.com"
	for cmd, want := range map[string][]string{
		"/opt/plesk/php/8.2/bin/php -q /var/www/vhosts/example.com/httpdocs/wp-cron.php >/dev/null 2>&1": {home + "/httpdocs/wp-cron.php"},
		"cd /var/www/vhosts/example.com/app && php artisan schedule:run >>/var/www/vhosts/example.com/logs/cron.log": {
			home + "/app", home + "/logs/cron.log"},
		"tar -czf '/var/www/vhosts/example.com/private/b.tgz' -C /var/www/vhosts/example.com httpdocs": {home + "/private/b.tgz"},
		"FILE=/var/www/vhosts/example.com/x/../y.sh; $FILE":                                            {home + "/y.sh"},
		"/var/www/vhosts/example.com/../example.net/run.sh":                                            nil,
		"/var/www/vhosts/example.com.old/run.sh":                                                       nil,
		"echo hello":                                                                                   nil,
	} {
		if got := commandPaths(cmd, home); !slices.Equal(got, want) {
			t.Errorf("commandPaths(%q) = %q, want %q", cmd, got, want)
		}
	}
}

func TestOneLine(t *testing.T) {
	if got := oneLine("Jane\u0085Doe\x00\xff\n", 200); got != "Jane Doe \uFFFD" {
		t.Errorf("oneLine = %q", got)
	}
	if got := oneLine("ééééé", 3); got != "ééé" {
		t.Errorf("a short line = %q", got)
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

// A catch-all is nonexist_mail's catch:address, or catch with the
// address in catch_addr, as either place a Plesk keeps them has it, and
// a later row says what an earlier one of its domain did.
func TestCatchAlls(t *testing.T) {
	addrs, lost := CatchAlls([][]string{
		{"1", "nonexist_mail", "catch:Info@Example.com"},
		{"2", "catch_addr", "Sales@Example.com"},
		{"2", "nonexist_mail", "catch"},
		{"3", "nonexist_mail", "bounce:No such address"},
		{"4", "nonexist_mail", "reject"},
		{"5", "nonexist_mail", "catch"},
		{"6", "nonexist_mail", "catch:not an address"},
		{"7", "catch_addr", "kept@example.com"},
		{"8", "nonexist_mail", "catch"},
		{"8", "catch_addr", "nobody"},
		// Where a newer Plesk keeps them, after an older one's.
		{"3", "nonexist_mail", "catch:new@example.com"},
		{"1", "nonexist_mail", "reject"},
	})
	want := map[int64]string{2: "sales@example.com", 3: "new@example.com"}
	if !maps.Equal(addrs, want) {
		t.Errorf("addresses = %v, want %v", addrs, want)
	}
	if !maps.Equal(lost, map[int64]bool{5: true, 6: true, 8: true}) {
		t.Errorf("lost = %v", lost)
	}
	if addrs, lost := CatchAlls(nil); addrs == nil || len(addrs) != 0 || len(lost) != 0 {
		t.Errorf("no rows = %v, %v", addrs, lost)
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
		addrs, lost := CatchAlls([][]string{{"1", "nonexist_mail", param}, {"2", "nonexist_mail", "catch"}, {"2", "catch_addr", param}})
		for id, a := range addrs {
			if !capabilities.ValidEmail(a) || lost[id] {
				t.Errorf("catch-all %d = %q, lost %v", id, a, lost[id])
			}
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

func FuzzWarningText(f *testing.F) {
	f.Add("a\nb\xff\u2028")
	f.Add(strings.Repeat("ü", 1200))
	f.Fuzz(func(t *testing.T, s string) {
		w := warningText(s)
		if !utf8.ValidString(w) || strings.ContainsFunc(w, unicode.IsControl) || utf8.RuneCountInString(w) > 1000 || w != strings.TrimSpace(w) {
			t.Errorf("warningText(%q) = %q", s, w)
		}
	})
}

func FuzzCommandPaths(f *testing.F) {
	f.Add("/srv/a/b.sh >/srv/a/log 2>&1")
	f.Add("/srv/a/../../etc/passwd")
	f.Fuzz(func(t *testing.T, cmd string) {
		for _, p := range commandPaths(cmd, "/srv/a") {
			if !strings.HasPrefix(p, "/srv/a/") || strings.Contains(p, "/../") || strings.HasSuffix(p, "/..") {
				t.Errorf("commandPaths(%q) has %q", cmd, p)
			}
		}
	})
}
