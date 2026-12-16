package source

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

func TestParseTSV(t *testing.T) {
	rows := ParseTSV([]byte("a\tb\\tc\tNULL\nshort\n\nx\\\\y\tline\\nbreak\tz\n"), 3)
	want := [][]string{{"a", "b\tc", ""}, {"x\\y", "line\nbreak", "z"}}
	if len(rows) != 2 || !slices.Equal(rows[0], want[0]) || !slices.Equal(rows[1], want[1]) {
		t.Errorf("rows = %q", rows)
	}
}

func TestParseCrontab(t *testing.T) {
	jobs, warnings := ParseCrontab([]byte("MAILTO=a@b\n# c\n*/5 * * * * /usr/bin/php /home/a/cron.php > /dev/null 2>&1\n@daily /bin/backup\n@reboot /bin/start\nnot a job\n0 0 * * * * x\n"))
	if len(jobs) != 3 || jobs[0].Schedule != "*/5 * * * *" || jobs[0].Command != "/usr/bin/php /home/a/cron.php > /dev/null 2>&1" ||
		jobs[1].Schedule != "0 0 * * *" || jobs[2].Command != "* x" {
		t.Errorf("jobs = %+v", jobs)
	}
	if len(warnings) != 3 {
		t.Errorf("warnings = %q", warnings)
	}
}

func TestPasswordHash(t *testing.T) {
	for in, want := range map[string]string{
		"$6$salt$abcdefgh":          "{SHA512-CRYPT}$6$salt$abcdefgh",
		"$1$salt$abcdefgh":          "{MD5-CRYPT}$1$salt$abcdefgh",
		"$2y$10$abcdefghijklmnop":   "{BLF-CRYPT}$2y$10$abcdefghijklmnop",
		"{SSHA512}abcdefghijklmnop": "{SSHA512}abcdefghijklmnop",
	} {
		if got, err := PasswordHash(in); err != nil || got != want {
			t.Errorf("%s = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "plaintext", "x y z abcdefgh"} {
		if _, err := PasswordHash(in); err == nil {
			t.Errorf("%q was taken as a hash", in)
		}
	}
	if h, ok := DatabaseHash("*6c8989366eaf75bb670ad8ea7a7fc1176a95cef4"); !ok || h != "*6C8989366EAF75BB670AD8EA7A7FC1176A95CEF4" {
		t.Errorf("database hash = %q %v", h, ok)
	}
	for h, ok := range map[string]bool{
		"SCRAM-SHA-256$4096:c2FsdHNhbHQ=$c3RvcmVkLWtleQ==:c2VydmVyLWtleQ==": true,
		"md50123456789abcdef0123456789abcdef":                               true,
		"SCRAM-SHA-256$4096:c2FsdA==$c3RvcmVk":                              false,
		"md5' OR 1=1":                                                       false,
		"plain password":                                                    false,
		"MD50123456789ABCDEF0123456789ABCDEF":                               false,
	} {
		if _, got := PostgresHash(h); got != ok {
			t.Errorf("%q taken = %v", h, got)
		}
	}
	h, err := MailHash(context.Background(), "secret")
	if err != nil || !strings.HasPrefix(h, "{ARGON2ID}$argon2id$") {
		t.Fatalf("MailHash = %q %v", h, err)
	}
	if ok, _, err := auth.VerifyPassword(context.Background(), strings.TrimPrefix(h, "{ARGON2ID}"), "secret"); !ok || err != nil {
		t.Errorf("the hash doesn't check out: %v", err)
	}
}

const zone = `$TTL 3600
@	IN	SOA	ns1.old.example. admin.example.com. ( 2024010101 3600 7200 1209600 300 )
@	IN	NS	ns1.old.example.
@	IN	A	198.51.100.24
@	IN	AAAA	2001:db8::24
www	IN	CNAME	example.com.
@	IN	MX	10 mail.example.com.
@	IN	TXT	"v=spf1 a mx ~all"
other.example.net.	IN	A	198.51.100.1
loc	IN	LOC	52 22 23.000 N 4 53 32.000 E -2.00m 0.00m 10000m 10m
`

func TestParseZone(t *testing.T) {
	z, err := ParseZone("Example.com.", []byte(zone))
	if err != nil {
		t.Fatal(err)
	}
	if z.Serial != 2024010101 || z.Item.Name != "example.com" || len(z.Item.Records) != 5 || len(z.Warnings) != 2 {
		t.Fatalf("zone = %+v, warnings %q", z.Item, z.Warnings)
	}
	if r := z.Item.Records[3]; r.Type != "MX" || r.Value != "10 mail.example.com" {
		t.Errorf("MX = %+v", r)
	}
	if _, err := ParseZone("example.com", []byte("$INCLUDE /etc/shadow\n")); err == nil {
		t.Error("an $INCLUDE was followed")
	}
}

func TestRewriteZone(t *testing.T) {
	old := netip.MustParseAddr("198.51.100.24")
	out, err := RewriteZone("example.com", []byte(zone), 300, []netip.Addr{old, netip.MustParseAddr("2001:db8::24")},
		[]netip.Addr{netip.MustParseAddr("203.0.113.5")}, 0, "20261027")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"2026102701", "example.com.\t300\tIN\tA\t203.0.113.5", "LOC", "other.example.net.\t300\tIN\tA\t198.51.100.1"} {
		if !strings.Contains(s, want) {
			t.Errorf("the zone lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "198.51.100.24") || strings.Contains(s, "AAAA") {
		t.Errorf("the old addresses stayed:\n%s", s)
	}
	if serial, _ := SerialOf("example.com", out); serial != 2026102701 {
		t.Errorf("serial = %d", serial)
	}
	if NextSerial(2026102705, "20261027") != 2026102706 || NextSerial(5, "20261027") != 2026102701 {
		t.Error("serials don't move on")
	}
}

func TestSmallParsers(t *testing.T) {
	if got := ParseFind0([]byte("/a\x00relative\x00/b c\x00\x00")); !slices.Equal(got, []string{"/a", "/b c"}) {
		t.Errorf("find = %q", got)
	}
	if got := ParseDu([]byte("12\t/a\nx\t/b\n7\tnot-abs\n")); len(got) != 1 || got["/a"] != 12 {
		t.Errorf("du = %v", got)
	}
}

func FuzzParseTSV(f *testing.F) {
	f.Add([]byte("a\tb\\n\tNULL\n"), 3)
	f.Fuzz(func(t *testing.T, data []byte, cols int) {
		if cols < 1 || cols > 30 {
			return
		}
		for _, r := range ParseTSV(data, cols) {
			if len(r) != cols {
				t.Fatalf("a row of %d columns came out of %d asked for", len(r), cols)
			}
		}
	})
}

func FuzzParseCrontab(f *testing.F) {
	f.Add([]byte("*/5 * * * * cmd\n@daily x\nA=b\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		jobs, _ := ParseCrontab(data)
		for _, j := range jobs {
			if len(strings.Fields(j.Schedule)) != 5 || j.Command == "" {
				t.Fatalf("job %+v", j)
			}
		}
	})
}

func FuzzParseZone(f *testing.F) {
	f.Add([]byte(zone))
	f.Fuzz(func(t *testing.T, data []byte) {
		z, err := ParseZone("example.com", data)
		if err != nil {
			return
		}
		if err := z.Item.Validate(); err != nil {
			t.Fatalf("a zone that doesn't validate came out: %v", err)
		}
		if out, err := RewriteZone("example.com", data, 300, nil, nil, 0, "20261027"); err == nil {
			if _, err := ParseZone("example.com", out); err != nil {
				t.Fatalf("a rewritten zone doesn't read: %v\n%s", err, out)
			}
		}
	})
}

func FuzzPasswordHash(f *testing.F) {
	f.Add("$6$a$b")
	f.Fuzz(func(t *testing.T, h string) {
		out, err := PasswordHash(h)
		if err == nil && (!strings.HasPrefix(out, "{") || strings.ContainsAny(out, "\r\n\x00 ")) {
			t.Fatalf("%q came out as %q", h, out)
		}
	})
}

func FuzzSmallParsers(f *testing.F) {
	f.Add([]byte("12\t/a\n/b\x00/c\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for p, n := range ParseDu(data) {
			if n < 0 || !strings.HasPrefix(p, "/") {
				t.Fatalf("du %q %d", p, n)
			}
		}
		for _, p := range ParseFind0(data) {
			if !strings.HasPrefix(p, "/") {
				t.Fatalf("find %q", p)
			}
		}
	})
}

// A site whose .htaccess files need Apache runs where they are read: a
// static site becomes a PHP one, on the Apache-compatible stack, and a
// Node, Python or Ruby site keeps its runtime and doesn't read them.
func TestReadsHtaccess(t *testing.T) {
	for _, c := range []struct {
		runtime, version   string
		reads              bool
		wantRuntime, wantV string
	}{
		{"static", "", true, "php", "8.3"},
		{"", "", true, "php", "8.3"},
		{"php", "7.4", true, "php", "7.4"},
		{"node", "22", false, "node", "22"},
		{"python", "3.13", false, "python", "3.13"},
	} {
		s := &capabilities.SiteItem{Domain: "example.com", Runtime: c.runtime, RuntimeVersion: c.version}
		if got := ReadsHtaccess(s, "8.3"); got != c.reads || s.Runtime != c.wantRuntime || s.RuntimeVersion != c.wantV || s.Htaccess != c.reads {
			t.Errorf("%s %s: reads %v, site %+v", c.runtime, c.version, got, s)
		}
	}
}

// Whatever follows a version's first two numbers stays out, and so does a
// version that doesn't start with them.
func TestMajorMinor(t *testing.T) {
	for version, want := range map[string]string{
		"10.11.6-MariaDB-0+deb12u1": "10.11", "5.7.44-log": "5.7", "8.0.36": "8.0", "8.4": "8.4", "8.0-rc1-2": "8.0",
		"10.5a7": "10.5", "10.5\xf67": "10.5",
		"": "", "unknown": "", "10": "", "10.": "", ".5": "", "+8.0": "", "1000.5": "", "10.1234": "",
	} {
		if got := MajorMinor(version); got != want {
			t.Errorf("MajorMinor(%q) = %q, want %q", version, got, want)
		}
	}
}

// MariaDB before 10.4 and MySQL before 5.7 keep a password's hash in
// mysql.user's Password, and later ones in authentication_string.
func TestHashInPassword(t *testing.T) {
	for version, want := range map[string]bool{
		"5.5.68-MariaDB": true, "10.3.39-MariaDB-0+deb10u2": true, "10.4.32-MariaDB-log": false, "10.11.6-MariaDB-0+deb12u1": false,
		"11.4.2-MariaDB": false, "5.6.51": true, "5.6.51-91.0": true, "5.7.44-log": false, "8.0.36": false, "8.4.3": false,
		"": false, "unknown": false, "10": false,
	} {
		if got := HashInPassword(version); got != want {
			t.Errorf("HashInPassword(%q) = %v, want %v", version, got, want)
		}
	}
}
