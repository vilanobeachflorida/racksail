package migration

import (
	"encoding/json"
	"net/netip"
	"strings"

	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/migration/generic"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// A simulated server has no network, so racksail dev reaches three small
// simulated servers to migrate from, made here: a CWP server at
// 192.0.2.10, whose root signs in with demo-cwp-password; a plain Debian
// web server at 192.0.2.20, whose root signs in with demo-ssh-password
// and whose IMAP server has sam@example.org; and an Unraid server at
// 192.0.2.30, read over SSH while it runs, whose root signs in with
// demo-unraid-password. The mailboxes take demo-mail-password and the
// database users demo-db-password and demo-app-password. The addresses
// are for documentation, which no real server has, and only simulated
// machines reach them.
var (
	// DemoCWP is the simulated CWP server's address.
	DemoCWP = netip.MustParseAddr("192.0.2.10")
	// DemoSSH is the simulated plain server's address.
	DemoSSH = netip.MustParseAddr("192.0.2.20")
	// DemoUnraid is the simulated Unraid server's address.
	DemoUnraid = netip.MustParseAddr("192.0.2.30")
)

func init() {
	if src, _, err := remote.LoadSimSource(demoCWP(), cwp.Queries); err == nil {
		remote.SimulateSource(DemoCWP, src)
	}
	if src, _, err := remote.LoadSimSource(demoSSH(), generic.Queries); err == nil {
		remote.SimulateSource(DemoSSH, src)
	}
	if src, _, err := remote.LoadSimSource(demoUnraid(), nil); err == nil {
		remote.SimulateSource(DemoUnraid, src)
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
			"IPADDR[0]=\"192.0.2.30\"\nNETMASK[0]=\"255.255.255.0\"\nGATEWAY[0]=\"192.0.2.1\"\nDNS_SERVER1=\"192.0.2.1\"\n",
		"boot/config/docker.cfg": "DOCKER_ENABLED=\"yes\"\nDOCKER_IMAGE_FILE=\"/mnt/user/system/docker/docker.img\"\n" +
			"DOCKER_APP_CONFIG_PATH=\"/mnt/user/appdata/\"\n",
		"boot/config/domain.cfg": "SERVICE=\"enable\"\nDOMAINDIR=\"/mnt/user/domains/\"\nBRNAME=\"br0\"\n",
		"boot/config/passwd": "root:x:0:0:Console and webGui login account:/root:/bin/bash\n" +
			"nobody:x:99:100:nobody:/:/bin/false\nsam:x:1000:100:Sam Example:/:/bin/false\n",
		"boot/config/disk.cfg":        "startArray=\"yes\"\ndiskFsType.1=\"xfs\"\ndiskFsType.2=\"xfs\"\n",
		"boot/config/share.cfg":       "shareUser=\"e\"\nshareSMBEnabled=\"yes\"\nshareNFSEnabled=\"no\"\nshareCacheEnabled=\"yes\"\n",
		"boot/config/pools/cache.cfg": "diskFsType=\"btrfs\"\ndiskSlots=\"1\"\n",
		"boot/config/shares/appdata.cfg": "shareComment=\"Containers' own data\"\nshareUseCache=\"only\"\nshareCachePool=\"cache\"\n" +
			"shareExport=\"-\"\nshareSecurity=\"public\"\n",
		"boot/config/shares/domains.cfg": "shareComment=\"VMs' disks\"\nshareUseCache=\"only\"\nshareCachePool=\"cache\"\n" +
			"shareExport=\"-\"\nshareSecurity=\"public\"\n",
		"boot/config/shares/photos.cfg": "shareComment=\"Family photos\"\nshareUseCache=\"no\"\nshareExport=\"e\"\n" +
			"shareSecurity=\"secure\"\nshareWriteList=\"sam\"\n",
		"boot/config/plugins/dockerMan/templates-user/my-uptime-kuma.xml": "<?xml version=\"1.0\"?>\n<Container version=\"2\">\n" +
			"  <Name>uptime-kuma</Name>\n  <Repository>louislam/uptime-kuma:1</Repository>\n  <Network>bridge</Network>\n" +
			"  <Privileged>false</Privileged>\n  <WebUI>http://[IP]:[PORT:3001]</WebUI>\n" +
			"  <Config Name=\"Web\" Target=\"3001\" Default=\"3001\" Mode=\"tcp\" Type=\"Port\">3001</Config>\n" +
			"  <Config Name=\"Data\" Target=\"/app/data\" Default=\"/mnt/user/appdata/uptime-kuma\" Mode=\"rw\" Type=\"Path\">/mnt/user/appdata/uptime-kuma</Config>\n" +
			"</Container>\n",
		"var/lib/docker/containers/" + kuma + "/config.v2.json": `{"ID":"` + kuma + `","Name":"/uptime-kuma","State":{"Running":true}}`,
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
		"mnt/user/appdata/uptime-kuma/kuma.db": "the demo monitors\n",
		"mnt/user/domains/Debian/vdisk1.img":   "the demo VM's disk\n",
		"mnt/user/photos/2026/beach.jpg":       "a demo photo\n",
	}, nil, nil)
}
