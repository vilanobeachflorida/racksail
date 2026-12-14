package htaccess

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func outcomes(r Result) []string {
	var out []string
	for _, l := range r.Lines {
		out = append(out, string(l.Outcome)+" "+l.Reason)
	}
	return out
}

func TestTranslate(t *testing.T) {
	cases := []struct {
		name   string
		data   string
		apache bool
	}{
		{"wordpress", `# BEGIN WordPress
<IfModule mod_rewrite.c>
RewriteEngine On
RewriteBase /
RewriteRule ^index\.php$ - [L]
RewriteCond %{REQUEST_FILENAME} !-f
RewriteCond %{REQUEST_FILENAME} !-d
RewriteRule . /index.php [L]
</IfModule>
# END WordPress
Options -Indexes
`, false},
		{"laravel", `<IfModule mod_rewrite.c>
    <IfModule mod_negotiation.c>
        Options -MultiViews -Indexes
    </IfModule>
    RewriteEngine On
    RewriteCond %{HTTP:Authorization} .
    RewriteRule .* - [E=HTTP_AUTHORIZATION:%{HTTP:Authorization}]
    RewriteCond %{REQUEST_FILENAME} !-d
    RewriteCond %{REQUEST_URI} (.+)/$
    RewriteRule ^ %1 [L,R=301]
    RewriteCond %{REQUEST_FILENAME} !-d
    RewriteCond %{REQUEST_FILENAME} !-f
    RewriteRule ^ index.php [L]
</IfModule>
`, false},
		{"https and caching", `RewriteEngine On
RewriteCond %{HTTPS} off
RewriteRule ^(.*)$ https://%{HTTP_HOST}/$1 [R=301,L]
<IfModule mod_expires.c>
ExpiresActive On
ExpiresByType image/png "access plus 1 month"
</IfModule>
<FilesMatch "^\.ht">
Require all denied
</FilesMatch>
Header always set X-Frame-Options SAMEORIGIN
AddHandler application/x-httpd-php81 .php
`, false},
		{"rewrites of its own", `RewriteEngine On
RewriteRule ^product/([0-9]+)$ product.php?id=$1 [QSA,L]
`, true},
		{"password", "AuthType Basic\nAuthName \"Staff\"\nAuthUserFile /home/a/.htpasswd\nRequire valid-user\n", true},
		{"redirect", "Redirect 301 /old /new\n", true},
		{"files", "<Files \"config.ini\">\nRequire all denied\n</Files>\n", true},
		{"listing", "Options +Indexes\n", true},
		{"error page", "ErrorDocument 404 /404.html\n", true},
	}
	for _, c := range cases {
		r := Translate([]File{{Path: ".htaccess", Data: []byte(c.data)}})
		if r.Apache != c.apache {
			t.Errorf("%s: apache = %v: %v", c.name, r.Apache, outcomes(r))
		}
	}
	r := Translate([]File{{Path: "sub/.htaccess", Data: []byte("php_value upload_max_filesize 64M\nphp_flag display_errors off\n")}})
	if r.Apache || len(r.Lines) != 2 || r.Lines[0].Outcome != Setting || r.Lines[0].Value != "upload_max_filesize 64M" || r.Lines[0].File != "sub/.htaccess" {
		t.Errorf("PHP settings = %+v", r)
	}
	// Continued lines are one directive, reported at the line it starts.
	r = Translate([]File{{Path: ".htaccess", Data: []byte("\nRedirect 301 \\\n /old /new\n")}})
	if len(r.Lines) != 1 || r.Lines[0].Line != 2 || !slices.Contains(outcomes(r), "apache redirect") {
		t.Errorf("continued line = %+v", r.Lines)
	}
}

func FuzzTranslate(f *testing.F) {
	f.Add([]byte("RewriteEngine On\nRewriteRule . /index.php [L]\n<Files x>\nRequire all denied\n</Files>\n"))
	f.Add([]byte("Header set X \"a\\\"b\"\\\n continued\n</IfModule>\n</IfModule>\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		r := Translate([]File{{Path: ".htaccess", Data: data}})
		apache := false
		for _, l := range r.Lines {
			if l.Line < 1 || len(l.Text) > maxText+3 {
				t.Fatalf("line %+v", l)
			}
			apache = apache || l.Outcome == Apache
		}
		if apache != r.Apache {
			t.Fatalf("apache = %v, but the lines say %v", r.Apache, apache)
		}
	})
}

// The files password-protected directories read are listed once each, and
// rewriting names them where they are now, leaving every other line as
// it was.
func TestPasswordFiles(t *testing.T) {
	data := "AuthType Basic\nAuthName \"Staff only\"\n  authuserfile \"/home/acme/.htpasswds/shop\"\r\nAuthGroupFile /home/acme/.htgroups\nRequire valid-user\n" +
		"<Directory x>\nAuthUserFile /home/acme/.htpasswds/shop\n</Directory>\nAuthUserFile relative/users\n"
	res := Translate([]File{{Path: ".htaccess", Data: []byte(data)}})
	if want := []string{"/home/acme/.htpasswds/shop", "/home/acme/.htgroups", "relative/users"}; !slices.Equal(res.PasswordFiles, want) {
		t.Errorf("password files = %q", res.PasswordFiles)
	}
	out, changed := RewritePasswordFiles([]byte(data), map[string]string{
		"/home/acme/.htpasswds/shop": "/srv/racksail/accounts/acme/.htpasswds/shop.example.com/htpasswd-2",
		"/home/acme/.htgroups":       "/srv/racksail/accounts/acme/.htpasswds/shop.example.com/htpasswd-1",
	})
	want := "AuthType Basic\nAuthName \"Staff only\"\n  authuserfile \"/srv/racksail/accounts/acme/.htpasswds/shop.example.com/htpasswd-2\"\r\n" +
		"AuthGroupFile \"/srv/racksail/accounts/acme/.htpasswds/shop.example.com/htpasswd-1\"\nRequire valid-user\n" +
		"<Directory x>\nAuthUserFile \"/srv/racksail/accounts/acme/.htpasswds/shop.example.com/htpasswd-2\"\n</Directory>\nAuthUserFile relative/users\n"
	if !changed || string(out) != want {
		t.Errorf("rewritten (%v):\n%s", changed, out)
	}
	if _, changed := RewritePasswordFiles([]byte("Require all granted\n"), map[string]string{"/x": "/y"}); changed {
		t.Error("a file naming no password file changed")
	}
}

// Only what AuthUserFile and AuthGroupFile read passes for a password
// file: users with hashes and groups with members, one a line.
func TestCheckPasswordFile(t *testing.T) {
	for _, ok := range []string{
		"staff:$apr1$Ia9QzBHo$1NmCJLLsNrrN2uVfQHGzK/\n",
		"# made by htpasswd\r\nalice:{SHA}W6ph5Mm5Pz8GgiULbPgzG37mj9g=\r\n\n  bob:$2y$05$c4WoMPo3SXsafkva.HHa6uXQZWr7oboPiC2bT/r7q1BB8I2s0BRqC\n",
		"admins: alice bob\neditors:alice\n",
		"alice:Members only:939e7578ed9e3c518a452acee763bce9\n",
	} {
		if err := CheckPasswordFile([]byte(ok)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"",
		"# nothing\n\n",
		"root:$6$salt$hash:19000:0:99999:7:::\n",
		"root:x:0:0:root:/root:/bin/bash\n",
		"[client]\nuser=root\npassword=secret\n",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n",
		"smtp.example.com user:password\n",
		"staff:\n",
		"staff:hash\x00\n",
		"staff:hash\x1b[0m\n",
		"alice:Members only:not-a-digest\n",
		"alice:Members only:939e7578ed9e3c518a452acee763bce9:extra\n",
	} {
		if err := CheckPasswordFile([]byte(bad)); err == nil {
			t.Errorf("%q passed for a password file", bad)
		}
	}
	if err := CheckPasswordFile(bytes.Repeat([]byte("a:b\n"), MaxPasswordFile/4+1)); err == nil {
		t.Error("a file over the limit passed")
	}
}

func FuzzCheckPasswordFile(f *testing.F) {
	f.Add([]byte("staff:$apr1$Ia9QzBHo$1NmCJLLsNrrN2uVfQHGzK/\n"))
	f.Add([]byte("admins: alice bob\n# comment\n"))
	f.Add([]byte("root:x:0:0::/root:/bin/sh\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if CheckPasswordFile(data) != nil {
			return
		}
		// Whatever passes is text of lines with one colon each, or two for
		// a user of digest authentication, their realm and their hash.
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			colons := strings.Count(line, ":")
			digest := colons == 2 && digestHash.MatchString(line[strings.LastIndex(line, ":")+1:])
			if colons != 1 && !digest || strings.ContainsRune(line, 0) {
				t.Fatalf("%q passed", line)
			}
		}
	})
}

func FuzzRewritePasswordFiles(f *testing.F) {
	f.Add([]byte("AuthType Basic\nAuthUserFile \"/home/acme/.htpasswd\" extra\r\nRequire valid-user\n"), "/home/acme/.htpasswd")
	f.Add([]byte("  authgroupfile /home/acme/groups\nAuthUserFile\n"), "/home/acme/groups")
	f.Fuzz(func(t *testing.T, data []byte, from string) {
		const to = "/srv/racksail/accounts/acme/.htpasswds/example.com/htpasswd-1"
		out, changed := RewritePasswordFiles(data, map[string]string{from: to})
		if !changed {
			if !bytes.Equal(out, data) {
				t.Fatal("a file that didn't change came back different")
			}
			return
		}
		// Only the lines naming a password file change, so the file keeps
		// its lines, and rewriting it again changes nothing more.
		if strings.Count(string(out), "\n") != strings.Count(string(data), "\n") {
			t.Fatalf("the lines changed:\n%q\n%q", data, out)
		}
		if _, again := RewritePasswordFiles(out, map[string]string{from: to}); again && from != to {
			t.Fatalf("%q is still named after the rewrite:\n%s", from, out)
		}
	})
}
