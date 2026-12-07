package migration

import (
	"encoding/json"
	"net/netip"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/migration/generic"
	"github.com/vilanobeachflorida/racksail/modules/migration/plesk"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// A simulated server has no network, so racksail dev reaches four small
// simulated servers to migrate from, made here: a CWP server at
// 192.0.2.10, whose root signs in with demo-cwp-password; a plain Debian
// web server at 192.0.2.20, whose root signs in with demo-ssh-password and
// whose IMAP server has sam@example.org; a Plesk server at 192.0.2.30,
// whose root signs in with demo-plesk-password; and an Unraid server at
// 192.0.2.40, read over SSH while it runs, whose root signs in with
// demo-unraid-password. Their mailboxes take demo-mail-password, their
// database users demo-db-password, demo-app-password and, PostgreSQL's on
// Plesk, demo-pg-password, and Plesk's system and FTP users
// demo-sftp-password. The addresses are for documentation, which no real
// server has, and only simulated machines reach them.
var (
	// DemoCWP is the simulated CWP server's address.
	DemoCWP = netip.MustParseAddr("192.0.2.10")
	// DemoSSH is the simulated plain server's address.
	DemoSSH = netip.MustParseAddr("192.0.2.20")
	// DemoPlesk is the simulated Plesk server's address.
	DemoPlesk = netip.MustParseAddr("192.0.2.30")
	// DemoUnraid is the simulated Unraid server's address.
	DemoUnraid = netip.MustParseAddr("192.0.2.40")
)

func init() {
	remote.SimulateSourceFunc(DemoCWP, func() *remote.SimSource { return loaded(remote.LoadSimSource(demoCWP(), cwp.Queries)) })
	remote.SimulateSourceFunc(DemoSSH, func() *remote.SimSource { return loaded(remote.LoadSimSource(demoSSH(), generic.Queries)) })
	remote.SimulateSourceFunc(DemoPlesk, func() *remote.SimSource { return loaded(plesk.LoadSim(demoPlesk())) })
	remote.SimulateSourceFunc(DemoUnraid, func() *remote.SimSource { return loaded(remote.LoadSimSource(demoUnraid(), nil)) })
}

// loaded is a simulated server that loaded, or nil, which simulated
// machines can't reach.
func loaded(src *remote.SimSource, _ remote.SimFixture, err error) *remote.SimSource {
	if err != nil {
		return nil
	}
	return src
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

// demoPlesk is a Plesk server with one subscription, studio.example.com,
// Robin Roe's on the Business plan: a WordPress site with a subdomain, a
// MySQL and a PostgreSQL database with their users, a mailbox with a
// forwarder and an automatic reply, a zone, a certificate, a scheduled
// task and an FTP user. The passwords Plesk keeps encrypted are encrypted
// with its secret key as it loads.
func demoPlesk() remote.MemFS {
	const (
		ip   = "192.0.2.30"
		home = "/var/www/vhosts/studio.example.com"
		// The system and FTP users' hash of demo-sftp-password.
		sftpHash = "$6$demosftpsalt$sbgS44Cn2nBpFON/FaQ1a1GmPrtqxCZuFqJyVrAJ2B7wckQbjdePlf8XY5.yREiybqz6dACGwv2qTuS9Ix.Eq/"
	)
	key := []byte("plesk-demo-key16")
	encrypt := func(password string) string {
		v, err := plesk.Encrypt(password, key, []byte("racksail-demo-iv"))
		if err != nil {
			panic(err)
		}
		return v
	}
	yes := func(n int) []string { return strings.Split(strings.Repeat("Y", n), "") }
	tree := demoTree(remote.SimFixture{
		Hostname:    "obsidian.example.net",
		HostKeySeed: "demo Plesk server",
		Passwords:   map[string]string{"root": "demo-plesk-password"},
		Owners:      map[string]string{home: "studio", "/var/qmail/mailnames": "popuser"},
		Modes:       map[string]string{home: "710", home + "/httpdocs": "750", "/var/qmail/mailnames": "750", "/etc/psa/private/secret_key": "600"},
	}, map[string]string{
		"etc/hostname":               "obsidian.example.net\n",
		"etc/os-release":             "PRETTY_NAME=\"Ubuntu 22.04.4 LTS\"\nNAME=\"Ubuntu\"\nVERSION_ID=\"22.04\"\nID=ubuntu\n",
		"etc/psa/private/secret_key": string(key),
		"etc/shadow":                 "root:!:19700:0:99999:7:::\nstudio:" + sftpHash + ":19700:0:99999:7:::\ndesigner:" + sftpHash + ":19700:0:99999:7:::\n",
		"var/www/vhosts/studio.example.com/httpdocs/index.php": "<?php\ndefine('WP_USE_THEMES', true);\necho 'The demo studio, moved from Plesk.';\n",
		"var/www/vhosts/studio.example.com/httpdocs/wp-config.php": "<?php\ndefine( 'DB_NAME', 'studio_wp' );\ndefine( 'DB_USER', 'studio_wp' );\n" +
			"define( 'DB_HOST', 'localhost:3306' );\n$table_prefix = 'wp_';\n",
		"var/www/vhosts/studio.example.com/httpdocs/wp-cron.php": "<?php\nignore_user_abort(true);\n",
		"var/www/vhosts/studio.example.com/httpdocs/.htaccess": "# BEGIN WordPress\n<IfModule mod_rewrite.c>\nRewriteEngine On\nRewriteBase /\n" +
			"RewriteRule ^index\\.php$ - [L]\nRewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\nRewriteRule . /index.php [L]\n</IfModule>\n# END WordPress\n",
		"var/www/vhosts/studio.example.com/shop.studio.example.com/index.html": "<!doctype html>\n<title>Studio shop</title>\n<p>The demo shop.</p>\n",
		"var/qmail/mailnames/studio.example.com/hello/Maildir/cur/1767261600.M1P20.obsidian,S=160": "From: friend@outside.example\n" +
			"To: hello@studio.example.com\nSubject: Hello\nDate: Thu, 01 Jan 2026 10:00:00 +0000\nMessage-ID: <studio1@outside.example>\n\nHello there.\n",
		"var/qmail/mailnames/studio.example.com/hello/Maildir/new/1767348000.M2P21.obsidian,S=160": "From: client@outside.example\n" +
			"To: hello@studio.example.com\nSubject: A quote\nDate: Fri, 02 Jan 2026 10:00:00 +0000\nMessage-ID: <studio2@outside.example>\n\nHow much for a logo?\n",
		"var/spool/cron/crontabs/studio": "*/15 * * * * /opt/plesk/php/8.2/bin/php -q " + home + "/httpdocs/wp-cron.php >/dev/null 2>&1\n",
	}, map[string]string{
		"version":       tsv([]string{"10.6.18-MariaDB-0ubuntu0.22.04.1"}),
		"subscriptions": tsv([]string{"1", "studio.example.com", "vrt_hst", "studio", home, "robin", "Robin Roe", "robin@example.net"}),
		"plans":         tsv([]string{"1", "Business"}),
		"planLimits": tsv([]string{"Business", "disk_space", "10737418240"}, []string{"Business", "max_box", "50"}, []string{"Business", "max_db", "10"},
			[]string{"Business", "max_site", "5"}, []string{"Business", "max_subdom", "20"}),
		"domains": tsv([]string{"2", "shop.studio.example.com", "1", "1", "vrt_hst", home + "/shop.studio.example.com", "false", "NULL", "NULL"},
			[]string{"1", "studio.example.com", "0", "0", "vrt_hst", home + "/httpdocs", "true", "plesk-php82-fpm", "1"}),
		"mail": tsv([]string{"1", "hello", "1", "true", "1073741824", "sym", encrypt("demo-mail-password"), "false", "NULL", "false"},
			[]string{"2", "sales", "1", "false", "0", "NULL", "NULL", "true", "hello@studio.example.com", "false"}),
		"autoresponders": tsv([]string{"1", "Thanks for writing", "We answer within a day.\\nRobin", "2027-01-31"}),
		"databases":      tsv([]string{"2", "studio_stats", "postgresql", "1", "2", "localhost"}, []string{"1", "studio_wp", "mysql", "1", "1", "localhost"}),
		"databaseSizes":  tsv([]string{"studio_wp", "1048576"}),
		"databaseUsers": tsv([]string{"studio_stats", "2", "sym", encrypt("demo-pg-password"), "1", "2", "postgresql"},
			[]string{"studio_wp", "1", "sym", encrypt("demo-db-password"), "1", "1", "mysql"}),
		"mysqlUsers": tsv([]string{"studio_wp", "localhost", plesk.NativeHash("demo-db-password")}),
		"grants":     tsv(append([]string{"studio_wp", "localhost", "studio\\\\_wp"}, append(yes(6), append([]string{"N"}, yes(12)...)...)...)),
		"zones":      tsv([]string{"1", "studio.example.com", "1", "86400", "master", "0"}),
		"records": tsv([]string{"1", "1", "A", "studio.example.com.", ip, "NULL"}, []string{"2", "1", "CNAME", "www.studio.example.com.", "studio.example.com.", "NULL"},
			[]string{"3", "1", "A", "shop.studio.example.com.", ip, "NULL"}, []string{"4", "1", "A", "mail.studio.example.com.", ip, "NULL"},
			[]string{"5", "1", "MX", "studio.example.com.", "mail.studio.example.com.", "10"},
			[]string{"6", "1", "TXT", "studio.example.com.", "v=spf1 +a +mx +ip4:" + ip + " -all", "NULL"}),
		"certificates": tsv([]string{"1", "Let's Encrypt studio.example.com", "studio.example.com,www.studio.example.com"}),
		"ftpUsers":     tsv([]string{"designer", home + "/httpdocs", "1"}),
		"pgVersion":    tsv([]string{"15.8 (Ubuntu 15.8-1.pgdg22.04+1)"}),
		"pgDatabases":  tsv([]string{"postgres", "7537167"}, []string{"studio_stats", "7954963"}),
		"pgPasswords":  tsv([]string{"studio_stats", "md5"}),
		"pgRoleHashes": tsv([]string{"studio_stats", plesk.PostgresMD5("studio_stats", "demo-pg-password")}),
	}, map[string]string{
		"studio_wp": "-- MariaDB dump of the demo studio\nCREATE TABLE `wp_options` (`option_id` bigint NOT NULL, `option_name` varchar(191), `option_value` longtext);\n" +
			"INSERT INTO `wp_options` VALUES (1,'siteurl','https://studio.example.com'),(2,'blogname','Studio');\n",
		"studio_stats": "-- PostgreSQL dump of the demo studio's statistics\nCREATE TABLE public.visits (id integer NOT NULL, path text NOT NULL);\n" +
			"INSERT INTO public.visits VALUES (1, '/');\n",
	})
	tree["commands/version.txt"] = []byte("Product version: Plesk Obsidian 18.0.63.4\n    OS version: Ubuntu 22.04 x86_64\n" +
		"    Build date: 2024/09/10 10:00\n      Revision: 4f5e6d7c\n")
	tree["commands/php_handler.txt"] = []byte("                 id:          display name:  full version:  version:    type:\n" +
		"    plesk-php82-fpm        8.2.24 by Plesk         8.2.24       8.2      fpm\n" +
		"    plesk-php83-fpm        8.3.12 by Plesk         8.3.12       8.3      fpm\n")
	return tree
}

// demoUnraid is a running Unraid server: an array of two data disks and a
// parity disk, and a cache pool, with shares for the apps' data, for VMs
// and for photos, which a share user may change; an Uptime Kuma container
// added from its template, whose data is on the cache; and a Debian VM.
func demoUnraid() remote.MemFS {
	const kuma = "b7e0c3d2a1f4958677a8b9c0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0"
	return demoTree(remote.SimFixture{
		Hostname:    "tower.example.net",
		HostKeySeed: "demo Unraid server",
		Passwords:   map[string]string{"root": "demo-unraid-password"},
		Modes:       map[string]string{"/boot/config/passwd": "600"},
	}, map[string]string{
		"etc/unraid-version":    "version=\"6.12.13\"\n",
		"boot/config/ident.cfg": "NAME=\"Tower\"\ntimeZone=\"UTC\"\nCOMMENT=\"Demo server\"\n",
		"boot/config/network.cfg": "IFNAME[0]=\"br0\"\nBRIDGING=\"yes\"\nBRNAME=\"br0\"\nUSE_DHCP[0]=\"no\"\n" +
			"IPADDR[0]=\"192.0.2.40\"\nNETMASK[0]=\"255.255.255.0\"\nGATEWAY[0]=\"192.0.2.1\"\nDNS_SERVER1=\"192.0.2.1\"\n",
		"boot/config/docker.cfg": "DOCKER_ENABLED=\"yes\"\nDOCKER_IMAGE_FILE=\"/mnt/user/system/docker/docker.img\"\n" +
			"DOCKER_APP_CONFIG_PATH=\"/mnt/user/appdata/\"\n",
		"boot/config/domain.cfg": "SERVICE=\"enable\"\nDOMAINDIR=\"/mnt/user/domains/\"\nBRNAME=\"br0\"\n",
		"boot/config/passwd": "root:x:0:0:Console and webGui login account:/root:/bin/bash\n" +
			"nobody:x:99:100:nobody:/:/bin/false\nsam:x:1000:100:Sam Example:/:/bin/false\njo:x:1001:100:Jo Example:/:/bin/false\n",
		"boot/config/disk.cfg":        "startArray=\"yes\"\ndiskFsType.1=\"xfs\"\ndiskFsType.2=\"xfs\"\n",
		"boot/config/share.cfg":       "shareUser=\"e\"\nshareSMBEnabled=\"yes\"\nshareNFSEnabled=\"no\"\nshareCacheEnabled=\"yes\"\n",
		"boot/config/pools/cache.cfg": "diskFsType=\"btrfs\"\ndiskSlots=\"1\"\n",
		"boot/config/shares/appdata.cfg": "shareComment=\"Containers' own data\"\nshareUseCache=\"only\"\nshareCachePool=\"cache\"\n" +
			"shareExport=\"-\"\nshareSecurity=\"public\"\n",
		"boot/config/shares/domains.cfg": "shareComment=\"VMs' disks\"\nshareUseCache=\"only\"\nshareCachePool=\"cache\"\n" +
			"shareExport=\"-\"\nshareSecurity=\"public\"\n",
		"boot/config/shares/photos.cfg": "shareComment=\"Family photos\"\nshareUseCache=\"no\"\nshareExport=\"e\"\n" +
			"shareSecurity=\"secure\"\nshareReadList=\"jo\"\nshareWriteList=\"sam\"\n",
		// A plugin, which changes Unraid itself and so stays behind.
		"boot/config/plugins/unassigned.devices.plg": "<?xml version='1.0' standalone='yes'?>\n" +
			"<PLUGIN name=\"unassigned.devices\" author=\"dlandon\" version=\"2026.01.01\">\n</PLUGIN>\n",
		"boot/config/plugins/dockerMan/templates-user/my-uptime-kuma.xml": "<?xml version=\"1.0\"?>\n<Container version=\"2\">\n" +
			"  <Name>uptime-kuma</Name>\n  <Repository>louislam/uptime-kuma:1</Repository>\n  <Network>bridge</Network>\n" +
			"  <Privileged>false</Privileged>\n  <WebUI>http://[IP]:[PORT:3001]</WebUI>\n" +
			"  <Config Name=\"Web\" Target=\"3001\" Default=\"3001\" Mode=\"tcp\" Type=\"Port\">3001</Config>\n" +
			"  <Config Name=\"Data\" Target=\"/app/data\" Default=\"/mnt/user/appdata/uptime-kuma\" Mode=\"rw\" Type=\"Path\">/mnt/user/appdata/uptime-kuma</Config>\n" +
			"</Container>\n",
		"var/lib/docker/containers/" + kuma + "/config.v2.json": `{"ID":"` + kuma + `","Name":"/uptime-kuma","State":{"Running":true}}`,
		// isos was made with mkdir and its settings never saved, so only
		// emhttp's list of the shares and its folder say it is there.
		"var/local/emhttp/shares.ini": "[\"appdata\"]\nname=\"appdata\"\ncomment=\"Containers' own data\"\nuseCache=\"only\"\ncachePool=\"cache\"\n" +
			"[\"domains\"]\nname=\"domains\"\ncomment=\"VMs' disks\"\nuseCache=\"only\"\ncachePool=\"cache\"\n" +
			"[\"isos\"]\nname=\"isos\"\ncomment=\"\"\nuseCache=\"no\"\ncachePool=\"\"\n" +
			"[\"photos\"]\nname=\"photos\"\ncomment=\"Family photos\"\nuseCache=\"no\"\ncachePool=\"\"\n",
		"var/local/emhttp/disks.ini": "[\"parity\"]\nidx=\"0\"\nname=\"parity\"\ndevice=\"sdb\"\nid=\"DEMO_HDD_4TB_DEMOPAR1\"\nstatus=\"DISK_OK\"\n" +
			"size=\"3907018532\"\ntype=\"Parity\"\nfsType=\"\"\n" +
			"[\"disk1\"]\nidx=\"1\"\nname=\"disk1\"\ndevice=\"sdc\"\nid=\"DEMO_HDD_4TB_DEMODAT1\"\nstatus=\"DISK_OK\"\n" +
			"size=\"3907018532\"\ntype=\"Data\"\nfsType=\"xfs\"\n" +
			"[\"disk2\"]\nidx=\"2\"\nname=\"disk2\"\ndevice=\"sdd\"\nid=\"DEMO_HDD_4TB_DEMODAT2\"\nstatus=\"DISK_OK\"\n" +
			"size=\"3907018532\"\ntype=\"Data\"\nfsType=\"xfs\"\n" +
			"[\"cache\"]\nidx=\"30\"\nname=\"cache\"\ndevice=\"nvme0n1\"\nid=\"DEMO_SSD_1TB_DEMOCACHE\"\nstatus=\"DISK_OK\"\n" +
			"size=\"976762552\"\ntype=\"Cache\"\nfsType=\"btrfs\"\n" +
			"[\"flash\"]\nidx=\"54\"\nname=\"flash\"\ndevice=\"sda\"\nid=\"DEMO_USB_FLASH\"\nstatus=\"DISK_OK\"\n" +
			"size=\"15000000\"\ntype=\"Flash\"\nfsType=\"vfat\"\n",
		"boot/syslinux/syslinux.cfg": "default menu.c32\nlabel Unraid OS\n  menu default\n  kernel /bzimage\n  append initrd=/bzroot\n",
		"etc/libvirt/qemu/Debian.xml": "<domain type='kvm'>\n  <name>Debian</name>\n  <uuid>5f0f1d2e-0000-4000-8000-000000000030</uuid>\n" +
			"  <memory unit='GiB'>1</memory>\n  <vcpu placement='static'>1</vcpu>\n" +
			"  <os>\n    <type arch='x86_64' machine='pc-q35-7.2'>hvm</type>\n  </os>\n  <devices>\n" +
			"    <disk type='file' device='disk'>\n      <driver name='qemu' type='raw' cache='writeback'/>\n" +
			"      <source file='/mnt/user/domains/Debian/vdisk1.img'/>\n      <target dev='hdc' bus='virtio'/>\n    </disk>\n" +
			"    <interface type='bridge'>\n      <source bridge='br0'/>\n      <model type='virtio-net'/>\n    </interface>\n" +
			"  </devices>\n</domain>\n",
		// Windows 11 has a TPM, UEFI, a graphics card passed through and an
		// installer mounted, behind libvirt's own network; Home Assistant a
		// USB stick passed through and a qcow2 disk on the cache pool,
		// bridged to the old server's network, as the Debian VM is.
		"etc/libvirt/qemu/Windows 11.xml": "<domain type='kvm'>\n  <name>Windows 11</name>\n  <uuid>5f0f1d2e-0000-4000-8000-000000000031</uuid>\n" +
			"  <metadata>\n    <vmtemplate xmlns=\"unraid\" name=\"Windows 11\" icon=\"windows11.png\" os=\"windowstpm\"/>\n  </metadata>\n" +
			"  <memory unit='KiB'>4194304</memory>\n  <vcpu placement='static'>2</vcpu>\n" +
			"  <os>\n    <type arch='x86_64' machine='pc-q35-7.2'>hvm</type>\n" +
			"    <loader readonly='yes' type='pflash'>/usr/share/qemu/ovmf-x64/OVMF_CODE-pure-efi-tpm.fd</loader>\n" +
			"    <nvram>/etc/libvirt/qemu/nvram/5f0f1d2e-0000-4000-8000-000000000031_VARS-pure-efi-tpm.fd</nvram>\n  </os>\n  <devices>\n" +
			"    <disk type='file' device='disk'>\n      <driver name='qemu' type='raw' cache='writeback'/>\n" +
			"      <source file='/mnt/user/domains/Windows 11/vdisk1.img'/>\n      <target dev='hdc' bus='virtio'/>\n    </disk>\n" +
			"    <disk type='file' device='cdrom'>\n      <driver name='qemu' type='raw'/>\n" +
			"      <source file='/mnt/user/isos/Win11_24H2_English_x64.iso'/>\n      <target dev='hda' bus='sata'/>\n      <readonly/>\n    </disk>\n" +
			"    <interface type='bridge'>\n      <source bridge='virbr0'/>\n      <model type='virtio-net'/>\n    </interface>\n" +
			"    <graphics type='vnc' port='-1' autoport='yes' websocket='-1' listen='0.0.0.0' keymap='en-us' passwd='demo-vnc-password'/>\n" +
			"    <tpm model='tpm-tis'>\n      <backend type='emulator' version='2.0' persistent_state='yes'/>\n    </tpm>\n" +
			"    <hostdev mode='subsystem' type='pci' managed='yes'>\n      <source>\n" +
			"        <address domain='0x0000' bus='0x01' slot='0x00' function='0x0'/>\n      </source>\n    </hostdev>\n" +
			"  </devices>\n</domain>\n",
		"etc/libvirt/qemu/HomeAssistant.xml": "<domain type='kvm'>\n  <name>HomeAssistant</name>\n  <uuid>5f0f1d2e-0000-4000-8000-000000000032</uuid>\n" +
			"  <memory unit='GiB'>2</memory>\n  <vcpu placement='static'>2</vcpu>\n" +
			"  <os>\n    <type arch='x86_64' machine='pc-q35-7.2'>hvm</type>\n" +
			"    <loader readonly='yes' type='pflash'>/usr/share/qemu/ovmf-x64/OVMF_CODE-pure-efi.fd</loader>\n  </os>\n  <devices>\n" +
			"    <disk type='file' device='disk'>\n      <driver name='qemu' type='qcow2' cache='writeback'/>\n" +
			"      <source file='/mnt/cache/domains/haos/haos_ova.qcow2'/>\n      <target dev='hdc' bus='sata'/>\n    </disk>\n" +
			"    <interface type='bridge'>\n      <source bridge='br0'/>\n      <model type='virtio-net'/>\n    </interface>\n" +
			"    <hostdev mode='subsystem' type='usb' managed='no'>\n      <source>\n        <vendor id='0x10c4'/>\n        <product id='0xea60'/>\n" +
			"      </source>\n    </hostdev>\n  </devices>\n</domain>\n",
		"mnt/user/appdata/uptime-kuma/kuma.db":     "the demo monitors\n",
		"mnt/user/domains/Debian/vdisk1.img":       "the demo VM's disk\n",
		"mnt/user/domains/Windows 11/vdisk1.img":   "the demo Windows disk\n",
		"mnt/cache/domains/haos/haos_ova.qcow2":    string(sim.SimDiskImage("qcow2", 32<<30, []byte("the demo Home Assistant disk\n"))),
		"mnt/user/isos/debian-13.iso":              "a demo installer image\n",
		"mnt/user/isos/Win11_24H2_English_x64.iso": "a demo Windows installer image\n",
		"mnt/user/photos/2026/beach.jpg":           "a demo photo\n",
	}, nil, nil)
}
