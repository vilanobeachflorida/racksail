package cwp

import (
	"slices"
	"testing"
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
