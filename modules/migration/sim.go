package migration

import (
	"encoding/json"
	"net/netip"
	"strings"

	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/migration/generic"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// A simulated server has no network, so racksail dev reaches two small
// simulated servers to migrate from, made here: a CWP server at
// 192.0.2.10, whose root signs in with demo-cwp-password, and a plain
// Debian web server at 192.0.2.20, whose root signs in with
// demo-ssh-password and whose IMAP server has sam@example.org. Their
// mailboxes take demo-mail-password and their database users
// demo-db-password and demo-app-password. Both addresses are for
// documentation, which no real server has, and only simulated machines
// reach them.
var (
	// DemoCWP is the simulated CWP server's address.
	DemoCWP = netip.MustParseAddr("192.0.2.10")
	// DemoSSH is the simulated plain server's address.
	DemoSSH = netip.MustParseAddr("192.0.2.20")
)

func init() {
	if src, _, err := remote.LoadSimSource(demoCWP(), cwp.Queries); err == nil {
		remote.SimulateSource(DemoCWP, src)
	}
	if src, _, err := remote.LoadSimSource(demoSSH(), generic.Queries); err == nil {
		remote.SimulateSource(DemoSSH, src)
	}
}

// demoTree lays a simulated source out as remote.LoadSimSource reads one.
func demoTree(info remote.SimFixture, files, answers, dumps map[string]string) remote.MemFS {
	tree := remote.MemFS{}
	raw, err := json.Marshal(info)
	if err != nil {
		panic(err)
	}
	tree["source.json"] = raw
	for p, data := range files {
		tree["files/"+p] = []byte(data)
	}
	for name, rows := range answers {
		tree["mysql/"+name+".tsv"] = []byte(rows)
	}
	for db, data := range dumps {
		tree["dumps/"+db+".sql"] = []byte(data)
	}
	return tree
}

// tsv joins rows of columns as the database clients print them.
func tsv(rows ...[]string) string {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(strings.Join(r, "\t") + "\n")
	}
	return b.String()
}

// demoCWP is a CWP server with one account, demo, on the Default package:
// a PHP site with a subdomain, a database, a mailbox with a forwarder, a
// zone, a certificate and a cron job.
func demoCWP() remote.MemFS {
	const ip = "192.0.2.10"
	return demoTree(remote.SimFixture{
		Hostname:    "panel.example.net",
		HostKeySeed: "demo CWP server",
		Passwords:   map[string]string{"root": "demo-cwp-password"},
		PHP:         "PHP 8.1.27 (cli) (built: Dec 20 2023 10:12:44) ( NTS )\n",
		Certificates: []remote.SimCertificateFile{{
			Cert: "/etc/pki/tls/certs/demo.example.com.cert", Key: "/etc/pki/tls/private/demo.example.com.key",
			Hosts: []string{"demo.example.com", "www.demo.example.com"},
		}},
	}, map[string]string{
		"etc/hostname":   "panel.example.net\n",
		"etc/os-release": "NAME=\"AlmaLinux\"\nVERSION_ID=\"8.9\"\nID=\"almalinux\"\nPRETTY_NAME=\"AlmaLinux 8.9 (Midnight Oncilla)\"\n",
		"etc/passwd":     "root:x:0:0:root:/root:/bin/bash\ndemo:x:1001:1001::/home/demo:/bin/bash\n",
		"usr/local/cwpsrv/htdocs/resources/admin/include/version.php": "<?php\n$version = \"0.9.8.1188\";\n",
		"usr/local/apache/conf.d/vhosts/demo.example.com.conf": "<VirtualHost " + ip + ":80>\n" +
			"    ServerName demo.example.com\n    ServerAlias www.demo.example.com\n    DocumentRoot /home/demo/public_html\n" +
			"    <FilesMatch \\.php$>\n        SetHandler \"proxy:unix:/opt/alt/php-fpm81/usr/var/sockets/demo.sock|fcgi://localhost\"\n    </FilesMatch>\n" +
			"</VirtualHost>\n",
		"usr/local/apache/conf.d/vhosts/blog.demo.example.com.conf": "<VirtualHost " + ip + ":80>\n" +
			"    ServerName blog.demo.example.com\n    DocumentRoot /home/demo/public_html/blog\n</VirtualHost>\n",
		"home/demo/public_html/index.php": "<?php\necho 'The demo site, moved from CWP.';\n",
		"home/demo/public_html/.htaccess": "<IfModule mod_rewrite.c>\nRewriteEngine On\nRewriteCond %{REQUEST_FILENAME} !-f\n" +
			"RewriteCond %{REQUEST_FILENAME} !-d\nRewriteRule . /index.php [L]\n</IfModule>\nOptions -Indexes\n",
		"home/demo/public_html/blog/index.html": "<!doctype html>\n<title>Demo blog</title>\n<p>The demo blog.</p>\n",
		"var/named/demo.example.com.db": "$TTL 14400\n" +
			"demo.example.com.\t86400\tIN\tSOA\tns1.panel.example.net.\tadmin.demo.example.com.\t( 2026010101 3600 7200 1209600 86400 )\n" +
			"demo.example.com.\t86400\tIN\tNS\tns1.panel.example.net.\n" +
			"demo.example.com.\t14400\tIN\tA\t" + ip + "\n" +
			"www\t14400\tIN\tCNAME\tdemo.example.com.\n" +
			"blog\t14400\tIN\tA\t" + ip + "\n" +
			"mail\t14400\tIN\tA\t" + ip + "\n" +
			"demo.example.com.\t14400\tIN\tMX\t10 mail.demo.example.com.\n" +
			"demo.example.com.\t14400\tIN\tTXT\t\"v=spf1 +a +mx ~all\"\n",
		"var/vmail/demo.example.com/info/cur/1767261600.M1P10.panel,S=150": "From: friend@outside.example\nTo: info@demo.example.com\n" +
			"Subject: Hello\nDate: Thu, 01 Jan 2026 10:00:00 +0000\nMessage-ID: <demo1@outside.example>\n\nHello there.\n",
		"var/vmail/demo.example.com/info/new/1767348000.M2P11.panel,S=150": "From: friend@outside.example\nTo: info@demo.example.com\n" +
			"Subject: Again\nDate: Fri, 02 Jan 2026 10:00:00 +0000\nMessage-ID: <demo2@outside.example>\n\nHello again.\n",
		"var/vmail/demo.example.com/info/tmp/.keep": "",
		"var/spool/cron/demo":                       "*/15 * * * * /usr/local/bin/php /home/demo/public_html/index.php >/dev/null 2>&1\n",
	}, map[string]string{
		"version":        tsv([]string{"10.4.31-MariaDB"}),
		"accounts":       tsv([]string{"demo", "demo.example.com", "owner@demo.example.com", "Default", ip}),
		"packages":       tsv([]string{"Default", "2048", "20480", "2", "10", "2", "5", "2", "2"}),
		"domains":        "",
		"subdomains":     tsv([]string{"blog", "demo.example.com", "demo", "/home/demo/public_html/blog"}),
		"mailDomains":    tsv([]string{"demo.example.com"}),
		"mailboxes":      tsv([]string{"info@demo.example.com", "$6$demosalt$bZNX9GgH0f4X/muOi1U0zD/PMonkGEUgUI5z44812G9vqiCTS8/mx4Waq8Tl2Qzd7V1d65kc3fLZMKYBN8STY/", "Info", "demo.example.com/info/", "0", "demo.example.com"}),
		"aliases":        tsv([]string{"hello@demo.example.com", "info@demo.example.com", "demo.example.com"}),
		"autoresponders": "",
		"databases":      tsv([]string{"demo_wp", "utf8mb4"}, []string{"information_schema", "utf8"}, []string{"mysql", "utf8mb4"}, []string{"root_cwp", "latin1"}),
		"databaseSizes":  tsv([]string{"demo_wp", "2097152"}),
		"databaseUsers":  tsv([]string{"demo_wp", "localhost", "*02C9A294B198A7CA52D0A0069FC975EB6A1AB7B7"}, []string{"root", "localhost", "*81F5E21E35407D884A6CD4A731AEBFB6AF209E1B"}),
		"databaseGrants": tsv([]string{"demo_wp", "localhost", "demo\\_wp", "Y", "Y", "Y", "Y", "Y", "Y", "N", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y"}),
	}, map[string]string{
		"demo_wp": "-- MariaDB dump of the demo database\nCREATE TABLE `posts` (`id` int NOT NULL, `title` varchar(200));\nINSERT INTO `posts` VALUES (1,'Hello');\n",
	})
}

// demoSSH is a Debian web server with a PHP app and a static site under
// /var/www, a MariaDB database and a mailbox on its IMAP server, whose
// certificate is good for mail.example.org and for its address.
func demoSSH() remote.MemFS {
	return demoTree(remote.SimFixture{
		Hostname:    "web.example.org",
		HostKeySeed: "demo Debian server",
		Passwords:   map[string]string{"root": "demo-ssh-password"},
		PHP:         "PHP 8.2.28 (cli) (built: Mar 13 2025 18:21:38) (NTS)\n",
		Mail:        map[string]remote.SimMailbox{"sam@example.org": {Password: "demo-mail-password", Maildir: "/var/mail/imap/sam"}},
		TLSNames:    []string{"mail.example.org", DemoSSH.String()},
	}, map[string]string{
		"etc/hostname":   "web.example.org\n",
		"etc/os-release": "PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"12\"\nID=debian\n",
		"var/www/app.example.org/public/index.php": "<?php\necho 'The demo app, moved over SSH.';\n",
		"var/www/app.example.org/public/.htaccess": "<IfModule mod_rewrite.c>\nRewriteEngine On\nRewriteCond %{REQUEST_FILENAME} !-f\n" +
			"RewriteRule ^ index.php [L]\n</IfModule>\n",
		"var/www/app.example.org/storage/logs/app.log": "[2026-01-01 10:00:00] production.INFO: started\n",
		"var/www/notes.example.org/index.html":         "<!doctype html>\n<title>Notes</title>\n<p>Demo notes.</p>\n",
		"var/mail/imap/sam/cur/1767261600.M1P1.web": "From: friend@outside.example\nTo: sam@example.org\nSubject: Hi Sam\n" +
			"Message-ID: <sam1@outside.example>\n\nHi.\n",
		"var/mail/imap/sam/.Archive/cur/1767265200.M2P2.web": "From: friend@outside.example\nTo: sam@example.org\nSubject: Filed\n" +
			"Message-ID: <sam2@outside.example>\n\nFiled away.\n",
	}, map[string]string{
		"version":        tsv([]string{"10.11.11-MariaDB-0+deb12u1"}),
		"databases":      tsv([]string{"app", "1048576"}),
		"databaseUsers":  tsv([]string{"app", "localhost", "*85D2306085AEF16F9749D85E6EEF83447459765A"}),
		"databaseGrants": tsv([]string{"app", "localhost", "app", "Y", "Y", "Y", "Y", "Y", "Y", "N", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y", "Y"}),
	}, map[string]string{
		"app": "-- MariaDB dump of the demo app\nCREATE TABLE `notes` (`id` int NOT NULL, `body` text);\n",
	})
}
