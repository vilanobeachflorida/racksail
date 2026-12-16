package hestia

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixture "github.com/vilanobeachflorida/racksail/test/fixtures/migration/hestia"
)

func TestParseConf(t *testing.T) {
	recs := ParseConf([]byte("ACCOUNT='info' ALIAS='a,b' MD5='{MD5}$1$x$y' QUOTA='unlimited'\n\n# note\nACCOUNT='it''s' CMD='echo %quote%hi%quote% %dots% x' ACCOUNT='second'\n"))
	if len(recs) != 2 || recs[0]["ALIAS"] != "a,b" || recs[0]["MD5"] != "{MD5}$1$x$y" || recs[1]["ACCOUNT"] != "it" {
		t.Fatalf("records = %+v", recs)
	}
	if got := CronCommand(recs[1]["CMD"]); got != "echo 'hi' : x" {
		t.Errorf("the command = %q", got)
	}
	if got := List(" www.example.com,, shop.example.com ", ","); len(got) != 2 || got[1] != "shop.example.com" {
		t.Errorf("the list = %q", got)
	}
	for v, want := range map[string]int64{"10": 10, "unlimited": 0, "": 0, "-1": 0, "ten": 0} {
		if n, _ := Limit(v); n != want {
			t.Errorf("Limit(%q) = %d", v, n)
		}
	}
}

func TestDomain(t *testing.T) {
	for in, want := range map[string]string{
		"Example.COM.": "example.com", "bücher.example": "xn--bcher-kva.example", "*.example.com": "", "a b.com": "", "": "", "-x.com": "",
	} {
		if got := Domain(in); got != want {
			t.Errorf("Domain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseVhost(t *testing.T) {
	v := ParseVhost([]byte("server {\n    root   /home/acme/web/example.com/public_html/;\n    fastcgi_pass unix:/run/php/php8.3-fpm-example.com.sock;\n}\n"))
	if v.Root != "/home/acme/web/example.com/public_html" || v.PHP != "8.3" {
		t.Errorf("nginx = %+v", v)
	}
	v = ParseVhost([]byte("<VirtualHost *:8080>\n    DocumentRoot \"/home/acme/web/example.com/public_html\"\n</VirtualHost>\n"))
	if v.Root != "/home/acme/web/example.com/public_html" || v.PHP != "" {
		t.Errorf("apache = %+v", v)
	}
	if v := ParseVhost([]byte("root relative/path;\n")); v.Root != "" {
		t.Errorf("a relative root = %+v", v)
	}
	for in, want := range map[string]string{"PHP-8_2": "8.2", "php-7_4": "7.4", "default": "", "PHP-8_2_x": ""} {
		if got := BackendPHP(in); got != want {
			t.Errorf("BackendPHP(%q) = %q", in, got)
		}
	}
}

func TestZoneLine(t *testing.T) {
	for _, c := range []struct {
		rec  map[string]string
		want string
	}{
		{map[string]string{"RECORD": "@", "TYPE": "MX", "PRIORITY": "10", "VALUE": "mail.example.com."}, "@ IN MX 10 mail.example.com."},
		{map[string]string{"RECORD": "_dmarc", "TYPE": "txt", "VALUE": `v=DMARC1; p="none"`, "TTL": "300"}, `_dmarc 300 IN TXT "v=DMARC1; p=\"none\""`},
		{map[string]string{"RECORD": "www", "TYPE": "A", "VALUE": "192.0.2.1", "SUSPENDED": "yes"}, ""},
		{map[string]string{"RECORD": "a b", "TYPE": "A", "VALUE": "192.0.2.1"}, ""},
		{map[string]string{"RECORD": "x", "TYPE": "A", "VALUE": "(192.0.2.1"}, ""},
	} {
		got, ok := ZoneLine(c.rec)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("ZoneLine(%v) = %q %v, want %q", c.rec, got, ok, c.want)
		}
	}
}

func TestDumpEngine(t *testing.T) {
	for _, c := range []struct {
		data            []byte
		engine, version string
		ok              bool
	}{
		{fixture.Compress([]byte(fixture.MariaDBDump), false), "mariadb", "10.11", true},
		{fixture.Compress([]byte(fixture.MySQLDump), true), "mysql", "5.7", true},
		{[]byte(fixture.PostgresDump), "postgresql", "15", true},
		{[]byte("-- MySQL dump 10.16  Distrib 10.1.48-MariaDB, for debian-linux-gnu\n"), "mariadb", "10.1", true},
		{[]byte("-- Dumped from database version 123456789\n"), "", "", false},
		{[]byte("CREATE TABLE t (id int);\n"), "", "", false},
		{[]byte{0x28, 0xb5, 0x2f, 0xfd, 1, 2, 3}, "", "", false},
	} {
		engine, version, ok := DumpEngine(c.data)
		if engine != c.engine || version != c.version || ok != c.ok {
			t.Errorf("DumpEngine(%.40q) = %s %s %v", c.data, engine, version, ok)
		}
	}
}

func TestArchiveID(t *testing.T) {
	if got := archiveID("web", "Example.COM"); got != "web-example-com" {
		t.Errorf("archiveID = %q", got)
	}
	long := archiveID("mail", strings.Repeat("sub.", 60)+"example.com")
	if len(long) > 63 || !strings.HasPrefix(long, "mail-sub-") {
		t.Errorf("a long domain's archive = %q", long)
	}
	if archiveID("web", strings.Repeat("a", 70)+".com") == archiveID("web", strings.Repeat("a", 70)+".net") {
		t.Error("two long domains share an archive's name")
	}
}

func FuzzParseConf(f *testing.F) {
	f.Add([]byte("DOMAIN='example.com' ALIAS='www.example.com' SUSPENDED='no'\n"))
	f.Add([]byte("JOB='1' CMD='echo %quote%x%quote%'\nJOB='2'\n"))
	f.Add([]byte("A='' B=''' C='x"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, rec := range ParseConf(data) {
			if len(rec) == 0 {
				t.Fatal("a record without pairs")
			}
			for k, v := range rec {
				if k == "" || strings.ContainsAny(v, "'\n") {
					t.Fatalf("%q=%q", k, v)
				}
			}
		}
	})
}

func FuzzZoneLine(f *testing.F) {
	f.Add("@", "MX", "10", "mail.example.com.", "3600")
	f.Add("_dmarc", "TXT", "", `v=DMARC1; p="none"`, "")
	f.Add("x", "CAA", "", `0 issue "letsencrypt.org"`, "")
	f.Fuzz(func(t *testing.T, name, typ, prio, value, ttl string) {
		line, ok := ZoneLine(map[string]string{"RECORD": name, "TYPE": typ, "PRIORITY": prio, "VALUE": value, "TTL": ttl})
		if !ok {
			return
		}
		if strings.ContainsAny(line, "\r\n\x00") {
			t.Fatalf("%q is more than one line", line)
		}
		// A line the zone parser refuses is left out by the importer, so
		// either answer is fine as long as reading it doesn't fail
		// otherwise.
		if z, err := source.ParseZone("example.com", []byte("$TTL 3600\n"+line+"\n")); err == nil {
			if err := z.Item.Validate(); err != nil {
				t.Fatalf("%q read as an invalid zone: %v", line, err)
			}
		}
	})
}

func FuzzParseVhost(f *testing.F) {
	f.Add([]byte("DocumentRoot /home/acme/web/example.com/public_html\nSetHandler proxy:unix:/run/php/php8.2-fpm-x.sock\n"))
	f.Add([]byte("root /srv/x;\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		v := ParseVhost(data)
		if v.Root != "" && (!strings.HasPrefix(v.Root, "/") || strings.Contains(v.Root, "/../") || strings.HasSuffix(v.Root, "/..")) {
			t.Fatalf("root %q", v.Root)
		}
	})
}

func FuzzDumpEngine(f *testing.F) {
	f.Add([]byte(fixture.MariaDBDump))
	f.Add(fixture.Compress([]byte(fixture.MySQLDump), true))
	f.Add(fixture.Compress([]byte(fixture.PostgresDump), false))
	f.Fuzz(func(t *testing.T, data []byte) {
		engine, version, ok := DumpEngine(data)
		if ok && (engine == "" || strings.Trim(version, "0123456789.") != "" || len(version) > 7) {
			t.Fatalf("%q %q", engine, version)
		}
	})
}

// Whatever a backup's settings say, the inventory is one the migration
// takes, and the transfers are ones it can copy.
func FuzzScan(f *testing.F) {
	base := fixture.Files(false)
	f.Add("hestia/user.conf", string(base["hestia/user.conf"]))
	f.Add("web/example.com/hestia/web.conf", "DOMAIN='example.com' ALIAS='a..b,*.x,www.example.com' CUSTOM_DOCROOT='/home/acme/web/example.com/../../etc' FTP_USER='x:y' FTP_PATH='../..:/'")
	f.Add("mail/example.com/hestia/example.com.conf", "ACCOUNT='' ALIAS='@,x@y@z' AUTOREPLY='yes' QUOTA='99999999999999'\nACCOUNT='info' ALIAS='info'")
	f.Add("db/acme_shop/hestia/db.conf", "DB='acme_shop' DBUSER='bad user' TYPE='oracle' CHARSET='utf-8'")
	f.Add("dns/example.com/hestia/example.com.conf", "RECORD='@' TYPE='SOA' VALUE='x'\nRECORD='*' TYPE='A' VALUE='::1'\nRECORD='z' TYPE='TXT' VALUE='\\'")
	f.Add("cron/cron.conf", "JOB='x' MIN='99' HOUR='*' DAY='*' MONTH='*' WDAY='*' CMD='%dots%%quote%'\nJOB='2' MIN='@reboot' CMD='x'")
	f.Add("pam/passwd", "-x:x:1:1::relative:/bin/sh\n")
	f.Add("hestia/backup-excludes.conf", "WEB='example.com:public_html/*:*,x'\nMAIL='example.com:*:info,*'\nDB='acme_shop'\nDNS='*'")
	f.Add("web/example.com/domain_data.tar.zst", "\x28\xb5\x2f\xfd")
	smallUnpacked(f)
	f.Fuzz(func(t *testing.T, name, data string) {
		// The backup is built once: making its keys and certificates and
		// compressing its archives again would be most of each run.
		files := maps.Clone(base)
		if !strings.Contains(name, "..") && name != "" && !strings.HasPrefix(name, "/") {
			files[name] = []byte(data)
		}
		ctx := context.Background()
		im := importer(files, fixture.Name)
		inv, err := im.Scan(ctx)
		if err != nil {
			return
		}
		if err := inv.Validate(); err != nil {
			t.Fatalf("%s = %q: the inventory isn't valid: %v", name, data, err)
		}
		transfers, err := im.Transfers(ctx, inv.Accounts[0].Items)
		if err != nil {
			t.Fatal(err)
		}
		if err := hooks.ValidateTransfers(transfers); err != nil {
			t.Fatalf("%s = %q: %v", name, data, err)
		}
		if _, err := im.Secrets(ctx, inv.Accounts[0].Items); err != nil {
			t.Fatal(err)
		}
	})
}

// Whatever an archive of a web domain's files holds, reading its .htaccess
// files ends, within what a scan reads of one.
func FuzzHtaccessFiles(f *testing.F) {
	site := fixture.Pack(map[string][]byte{"public_html/.htaccess": []byte("RewriteEngine On\n"), "public_html/index.php": []byte("<?php\n")})
	f.Add(fixture.Compress(site, false))
	f.Add(fixture.Compress(site, true))
	f.Add(site)
	smallUnpacked(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		files, err := HtaccessFiles(context.Background(), data)
		if err != nil {
			return
		}
		total := 0
		for name, content := range files {
			if !strings.HasSuffix(name, ".htaccess") || strings.HasPrefix(name, "/") || strings.Contains(name, "../") || len(content) > maxHtaccess {
				t.Fatalf("%q, %d bytes", name, len(content))
			}
			total += len(content)
		}
		if len(files) > maxHtaccessFiles || total > maxHtaccessTotal {
			t.Fatalf("%d files, %d bytes", len(files), total)
		}
	})
}

// smallUnpacked has a fuzz target decompress little of an archive: one
// that unpacks to more makes each run slow without reaching more code.
func smallUnpacked(f *testing.F) {
	n := maxUnpacked
	maxUnpacked = 4 << 20
	f.Cleanup(func() { maxUnpacked = n })
}
