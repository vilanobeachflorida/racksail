package directadmin

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseConf(t *testing.T) {
	got := ParseConf([]byte("username=acme\r\nquota = 2000\n# comment=1\nbroken\npackage=bronze=gold\nquota=3000\n=x\n"))
	want := map[string]string{"username": "acme", "quota": "3000", "package": "bronze=gold"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseConf = %v", got)
	}
}

func TestParseValues(t *testing.T) {
	got := ParseValues("passwd=%241%24ab%24cd&path=/home/acme/domains/example.com/public_html&type=custom&bad=%zz&=lost")
	want := map[string]string{"passwd": "$1$ab$cd", "path": "/home/acme/domains/example.com/public_html", "type": "custom", "bad": "%zz"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseValues = %v", got)
	}
}

func TestLimit(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int64
		capd bool
	}{
		{"2000", 2000, true}, {"0", 0, true}, {"unlimited", 0, false}, {"UNLIMITED", 0, false}, {"", 0, false},
		{"310.2", 311, true}, {"-1", 0, false}, {"lots", 0, false}, {"NaN", 0, false}, {"1e300", 0, false},
	} {
		n, ok := Limit(c.in)
		if n != c.n || ok != c.capd {
			t.Errorf("Limit(%q) = %d, %v", c.in, n, ok)
		}
	}
}

func TestParsePointers(t *testing.T) {
	got := ParsePointers([]byte("example.net=type=alias\nexample.org=type=pointer\nold.example=alias\nEXAMPLE.ORG=type=alias\nlegacy.example\nnot a domain=type=alias\n"))
	want := []Pointer{{"example.net", true}, {"example.org", false}, {"old.example", true}, {"legacy.example", false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParsePointers = %+v", got)
	}
}

func TestParsePackages(t *testing.T) {
	data := []byte("bronze\r\n silver \n\n../x\n.\n..\nbronze\na/b\nnul\x00x\ngold\n")
	if got := ParsePackages(data, 10); !slices.Equal(got, []string{"bronze", "silver", "gold"}) {
		t.Errorf("ParsePackages = %q", got)
	}
	if got := ParsePackages(data, 2); !slices.Equal(got, []string{"bronze", "silver"}) {
		t.Errorf("ParsePackages up to 2 = %q", got)
	}
}

func TestParseSubdomains(t *testing.T) {
	got := ParseSubdomains([]byte("blog\nShop\n\nblog\n*\n../x\nbad label\ndev.api\n"), "example.com")
	if want := []string{"blog", "shop", "dev.api"}; !slices.Equal(got, want) {
		t.Fatalf("ParseSubdomains = %v", got)
	}
}

func TestParseFTP(t *testing.T) {
	got := ParseFTP([]byte("designer=passwd=%241%24s%24h&path=/home/acme/domains/example.com/public_html/&type=custom\n"+
		"jo@example.net=passwd=x&path=/home/acme&type=user\nnovalue\n"), "example.com")
	want := []FTPUser{
		{Login: "designer@example.com", Hash: "$1$s$h", Path: "/home/acme/domains/example.com/public_html", Type: "custom"},
		{Login: "jo@example.net", Hash: "x", Path: "/home/acme", Type: "user"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseFTP = %+v", got)
	}
}

func TestParseMailPasswd(t *testing.T) {
	got := ParseMailPasswd([]byte("info:$1$ab$cd:589:12::/home/acme/imap/example.com/info:/bin/false\nSales:{SHA512-CRYPT}$6$x$y\ninfo:again\nbad@x:h\n:nouser\n"))
	want := []MailUser{{"info", "$1$ab$cd"}, {"sales", "{SHA512-CRYPT}$6$x$y"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseMailPasswd = %+v", got)
	}
	quota := ParseQuota([]byte("info:524288000\nsales:0\nbad:-5\njunk\n"))
	if !reflect.DeepEqual(quota, map[string]int64{"info": 524288000}) {
		t.Fatalf("ParseQuota = %v", quota)
	}
}

func TestParseAliases(t *testing.T) {
	got := ParseAliases([]byte("support: info, jo@example.net\n# note\nteam: info,\n\tbo@example.net\n*: :fail:\norders: \"|/usr/bin/x\"\nnot valid: x\n"))
	want := []Alias{
		{"support", []string{"info", "jo@example.net"}},
		{"team", []string{"info", "bo@example.net"}},
		{"*", []string{":fail:"}},
		{"orders", []string{"|/usr/bin/x"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseAliases = %+v", got)
	}
}

func TestParseReply(t *testing.T) {
	for _, c := range []struct{ in, subject, body string }{
		{"Subject: Away\r\nContent-Type: text/plain\r\n\r\nBack Monday.\r\n", "Away", "Back Monday."},
		{"Back Monday.\n\nRegards.\n", "", "Back Monday.\n\nRegards."},
		{"Note: this isn't a header block\nreally\n\nText\n", "", "Note: this isn't a header block\nreally\n\nText"},
		{"", "", ""},
	} {
		s, b := ParseReply([]byte(c.in))
		if s != c.subject || b != c.body {
			t.Errorf("ParseReply(%q) = %q, %q", c.in, s, b)
		}
	}
}

func TestVacationTimes(t *testing.T) {
	start, end := VacationTimes(ParseValues("startyear=2026&startmonth=12&startday=20&starttime=morning&endyear=2027&endmonth=1&endday=4&endtime=evening"))
	if !start.Equal(time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)) || !end.Equal(time.Date(2027, 1, 4, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("by date: %v to %v", start, end)
	}
	start, end = VacationTimes(map[string]string{"starttime": "1798761600", "endtime": "1799366400"})
	if !start.Equal(time.Unix(1798761600, 0)) || !end.Equal(time.Unix(1799366400, 0)) {
		t.Errorf("by Unix time: %v to %v", start, end)
	}
	if start, end = VacationTimes(map[string]string{"startyear": "2026", "startmonth": "13", "startday": "1"}); !start.IsZero() || !end.IsZero() {
		t.Errorf("a month that isn't one: %v to %v", start, end)
	}
}

func TestParseDatabaseConf(t *testing.T) {
	got := ParseDatabaseConf([]byte("accesshosts=0=localhost&2=10.0.0.%25&1=192.0.2.%25\n" +
		"db_collation=DEFAULT_CHARACTER_SET_NAME=utf8mb4&DEFAULT_COLLATION_NAME=utf8mb4_0900_ai_ci\n" +
		"acme_ro=Select_priv=Y&show_view_priv=Y&grant_priv=Y&passwd=%2AABC\n" +
		"acme_rw=" + allPrivileges() + "&authentication_string=*DEF\n" +
		"stray=nothing=here\n"))
	want := DatabaseConf{
		Hosts: []string{"localhost", "192.0.2.%", "10.0.0.%"}, Charset: "utf8mb4", Collation: "utf8mb4_0900_ai_ci",
		Users: []DatabaseUser{{Name: "acme_ro", Hash: "*ABC", Privileges: []string{"SELECT", "SHOW VIEW"}}, {Name: "acme_rw", Hash: "*DEF", Privileges: []string{"ALL"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseDatabaseConf = %+v", got)
	}
	if e := EngineOf([]string{"utf8mb4_general_ci", got.Collation}); e != "mysql" {
		t.Errorf("a 0900 collation runs on %s", e)
	}
	if e := EngineOf([]string{"utf8mb4_unicode_ci", ""}); e != "mariadb" {
		t.Errorf("other collations run on %s", e)
	}
}

func allPrivileges() string {
	var parts []string
	for _, p := range privilegeKeys {
		parts = append(parts, p.key+"=Y")
	}
	return strings.Join(parts, "&")
}

func TestCrontab(t *testing.T) {
	got := string(Crontab([]byte("MAILTO=owner@example.com\r\n1=*/5 * * * * /usr/bin/true\n12=@daily /usr/bin/false\n")))
	if want := "MAILTO=owner@example.com\n*/5 * * * * /usr/bin/true\n@daily /usr/bin/false\n\n"; got != want {
		t.Fatalf("Crontab = %q", got)
	}
}

func TestParsePHPVersions(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
		ok   bool
	}{
		{"", nil, true}, {"8.3, 8.1", []string{"8.3", "8.1"}, true}, {"8.3 7.4", []string{"8.3", "7.4"}, true},
		{"8.3,,7.4", []string{"8.3", "", "7.4"}, true}, {"8.3,eight", nil, false}, {"8,1", nil, false},
		{"8.1,8.1,8.1,8.1,8.1,8.1,8.1,8.1,8.1,8.1,8.1", nil, false},
	} {
		got, ok := ParsePHPVersions(c.in)
		if ok != c.ok || !slices.Equal(got, c.want) {
			t.Errorf("ParsePHPVersions(%q) = %q, %v", c.in, got, ok)
		}
	}
}

func TestCertificateCovers(t *testing.T) {
	c := Certificate{Hosts: []string{"example.com", "*.example.com"}}
	for name, want := range map[string]bool{"example.com": true, "blog.example.com": true, "a.blog.example.com": false, "example.net": false} {
		if c.covers(name) != want {
			t.Errorf("covers(%s) = %v", name, !want)
		}
	}
}

func TestWordPressDatabase(t *testing.T) {
	if db := WordPressDatabase([]byte("<?php\ndefine( 'DB_NAME', 'acme_wp' );\n")); db != "acme_wp" {
		t.Errorf("WordPressDatabase = %q", db)
	}
	if db := WordPressDatabase([]byte("<?php echo 1;")); db != "" {
		t.Errorf("WordPressDatabase without one = %q", db)
	}
}
