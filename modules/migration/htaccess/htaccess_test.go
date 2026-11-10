package htaccess

import (
	"slices"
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
	data := "AuthType Basic\nAuthName \"Staff only\"\n  authuserfile \"/home/acme/.htpasswds/shop\"\r\nAuthGroupFile /etc/httpd/groups\nRequire valid-user\n" +
		"<Directory x>\nAuthUserFile /home/acme/.htpasswds/shop\n</Directory>\nAuthUserFile relative/users\n"
	res := Translate([]File{{Path: ".htaccess", Data: []byte(data)}})
	if want := []string{"/home/acme/.htpasswds/shop", "/etc/httpd/groups", "relative/users"}; !slices.Equal(res.PasswordFiles, want) {
		t.Errorf("password files = %q", res.PasswordFiles)
	}
	out, changed := RewritePasswordFiles([]byte(data), map[string]string{
		"/home/acme/.htpasswds/shop": "/srv/racksail/accounts/acme/.htpasswds/shop.example.com/htpasswd-2",
		"/etc/httpd/groups":          "/srv/racksail/accounts/acme/.htpasswds/shop.example.com/htpasswd-1",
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
