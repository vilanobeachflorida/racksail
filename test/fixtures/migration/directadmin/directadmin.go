// Package directadmin builds DirectAdmin backups for the migration's
// tests, laid out as DirectAdmin's backup tool writes them: the account's
// settings under backup/, each domain's in a directory of its own there,
// each domain's files under domains/, each mailbox's Maildir under
// imap/<domain>/<user>/, each database's dump and settings beside the
// account's, and the account's home, with its own mailbox, as an archive
// within. They are built in code, certificates and their keys made fresh
// each time. Everything here is made up: the domains are reserved for
// examples and the addresses for documentation.
package directadmin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// The account's files, as the tests find them once they are copied.
const (
	IndexPHP     = "<?php echo 'Acme';\n"
	BlogIndex    = "<h1>Acme's blog</h1>\n"
	PrivateFile  = "secret=kept out of the web root\n"
	WordPressSQL = "CREATE TABLE wp_posts (id int);\nINSERT INTO wp_posts VALUES (1);\n"
	ShopSQL      = "CREATE TABLE orders (id int);\n"
	InfoMessage  = "From: jo@example.net\r\nSubject: Hello\r\n\r\nHi.\r\n"
	OwnMessage   = "From: al@example.net\r\nSubject: Invoice\r\n\r\nAttached.\r\n"
)

// UserBackup is the backup of the user acme, created by the reseller
// resell on the bronze package, compressed with gzip, or with zstd when
// zst is set, its dumps and home archive alike. Its main domain,
// example.com, has the alias pointer example.net and the redirecting
// pointer example.org, the subdomains blog and shop, PHP slot 2, a
// WordPress site whose .htaccess sets a PHP setting, a shop whose
// .htaccess needs Apache, a certificate for it and its subdomains, three
// mailboxes, one of them with a hash Racksail can't take, forwarders, a
// catch-all, an autoresponder, a vacation message, and four FTP users:
// one kept to the site's files, one to the blog's through the home's
// public_html, one to a folder of the home with a hash Racksail can't
// take, and one kept outside the account's files. Its other domain,
// acme.example, is a static site whose certificate expired. It has two
// databases, one dumped compressed and one plain, five cron jobs, two of
// them naming a site's files by its domain's directory and by the home's
// public_html, and its own mailbox in its home.
func UserBackup(zst bool) []byte { return userBackup(zst, true, 0, 0) }

// UserBackupWithoutOwnMail is UserBackup, compressed with gzip, with no
// Maildir in the archive of the account's home.
func UserBackupWithoutOwnMail() []byte { return userBackup(false, false, 0, 0) }

// Crowded is how many more subdomains and alias pointers CrowdedBackup's
// main domain has.
const (
	CrowdedSubdomains = 300
	CrowdedPointers   = 60
)

// CrowdedBackup is UserBackup, compressed with gzip, whose main domain has
// CrowdedSubdomains more subdomains, s001.example.com and on, each with an
// index of its own, and CrowdedPointers more alias pointers, p01.example
// and on: more than a site here answers on, and more subdomains than a
// domain's copy leaves out the directories of.
func CrowdedBackup() []byte { return userBackup(false, true, CrowdedSubdomains, CrowdedPointers) }

func userBackup(zst, ownMail bool, subdomains, pointers int) []byte {
	ext := ".gz"
	if zst {
		ext = ".zst"
	}
	cert, key := Certificate(time.Now().AddDate(1, 0, 0), "example.com", "www.example.com", "*.example.com")
	oldCert, oldKey := Certificate(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), "acme.example", "www.acme.example")
	homeFiles := []file{{name: ".bashrc", body: "alias ll='ls -l'\n"}}
	if ownMail {
		homeFiles = append(homeFiles,
			file{name: "Maildir/cur/1700000300.M4P1.da:2,S", body: OwnMessage},
			file{name: "Maildir/new/", body: ""},
			file{name: "Maildir/tmp/", body: ""})
	}
	home := pack(homeFiles)
	files := []file{
		{name: "backup/user.conf", body: strings.Join([]string{
			"account=ON", "aftp=OFF", "bandwidth=20000", "catchall=ON", "cgi=ON", "creator=resell", "cron=ON",
			"date_created=Wed Oct  1 12:00:00 2026", "dnscontrol=ON", "domain=example.com", "domainptr=5",
			"email=owner@example.com", "ftp=3", "inode=150000", "ip=192.0.2.10", "language=en", "mysql=5", "name=Acme Inc",
			"nemailf=20", "nemailml=0", "nemailr=unlimited", "nemails=50", "ns1=ns1.example.net", "ns2=ns2.example.net",
			"nsubdomains=10", "package=bronze", "php=ON", "quota=2000", "skin=evolution", "spam=ON", "ssh=ON", "ssl=ON",
			"suspend_at_limit=ON", "suspended=no", "sysinfo=ON", "username=acme", "usertype=user", "vdomains=5", "",
		}, "\n")},
		{name: "backup/user.usage", body: "bandwidth=1024.5\nquota=310.2\n"},
		{name: "backup/crontab.conf", body: "MAILTO=owner@example.com\n" +
			"1=*/15 * * * * /usr/local/bin/php /home/acme/domains/example.com/public_html/wp-cron.php\n" +
			"2=30 2 * * * /usr/local/bin/php /home/acme/domains/example.com/public_html/shop/cron.php\n" +
			"3=0 4 * * 0 /home/acme/bin/cleanup.sh\n" +
			"4=* * * * * cd /home/acme/domains/example.com && /usr/local/bin/php artisan schedule:run\n" +
			"5=0 * * * * /usr/local/bin/php /home/acme/public_html/blog/feed.php\n" +
			"6=*/5 * * * * wget -q -O /dev/null 'https://Shop.example.com/index.php?route=cron'\n" +
			"7=0 1 * * * cd ~/domains/example.com/public_html/blog && /usr/local/bin/php feed.php\n" +
			"8=30 1 * * * /usr/local/bin/php $HOME/domains/example.com/public_html/wp-cron.php\n" +
			"9=45 1 * * * curl -s https://www.example.net/wp-cron.php >/dev/null 2>&1\n"},
		{name: "backup/home.tar" + ext, body: string(compress(home, zst))},

		{name: "backup/example.com/domain.conf", body: "UseCanonicalName=OFF\nactive=yes\nbandwidth=unlimited\ncgi=ON\ndefaultdomain=yes\n" +
			"domain=example.com\nip=192.0.2.10\nlocal_domain=1\nopen_basedir=ON\nphp=ON\nphp1_select=2\nprivate_html_is_link=1\n" +
			"quota=unlimited\nsafemode=OFF\nssl=ON\nsuspended=no\nusername=acme\n"},
		{name: "backup/example.com/domain.pointers", body: "example.net=type=alias\nexample.org=type=pointer\n" + crowd(pointers, "p%02d.example=type=alias\n")},
		{name: "backup/example.com/subdomain.list", body: "blog\nshop\n" + crowd(subdomains, "s%03d\n")},
		{name: "backup/example.com/ftp.passwd", body: "acme=passwd=$1$abcdefgh$ABCDEFGHIJKLMNOPQRSTUV&path=/home/acme&type=system\n" +
			"designer=passwd=%241%24saltsalt%240123456789abcdefghijkl&path=/home/acme/domains/example.com/public_html&type=custom\n" +
			"blogger=passwd=%241%24saltsalt%240123456789abcdefghijkl&path=/home/acme/public_html/blog&type=custom\n" +
			"archive=passwd=plain&path=/home/acme/backups&type=custom\n" +
			"stray=passwd=$1$saltsalt$0123456789abcdefghijkl&path=/var/www/elsewhere&type=custom\n"},
		{name: "backup/example.com/example.com.db", body: "$TTL 3600\n" +
			"example.com.\t3600\tIN\tSOA\tns1.example.net. hostmaster.example.com. 2026100101 3600 3600 1209600 86400\n" +
			"example.com.\t3600\tIN\tNS\tns1.example.net.\n" +
			"example.com.\t3600\tIN\tNS\tns2.example.net.\n" +
			"example.com.\t3600\tIN\tA\t192.0.2.10\n" +
			"www\t3600\tIN\tA\t192.0.2.10\n" +
			"blog\t3600\tIN\tA\t192.0.2.10\n" +
			"shop\t3600\tIN\tA\t192.0.2.10\n" +
			"mail\t3600\tIN\tA\t192.0.2.10\n" +
			"example.com.\t3600\tIN\tMX\t10 mail.example.com.\n" +
			"example.com.\t3600\tIN\tTXT\t\"v=spf1 a mx ip4:192.0.2.10 ~all\"\n"},
		{name: "backup/example.com/example.net.db", body: "$TTL 3600\n" +
			"example.net.\t3600\tIN\tSOA\tns1.example.net. hostmaster.example.net. 2026100101 3600 3600 1209600 86400\n" +
			"example.net.\t3600\tIN\tNS\tns1.example.net.\n" +
			"example.net.\t3600\tIN\tA\t192.0.2.10\n"},
		{name: "backup/example.com/email/passwd", body: "info:$6$saltsalt$" + strings.Repeat("a", 86) + ":589:12::/home/acme/imap/example.com/info:/bin/false\n" +
			"sales:{SHA512-CRYPT}$6$saltsalt$" + strings.Repeat("b", 86) + "\n" +
			"legacy:notahash\n"},
		{name: "backup/example.com/email/quota", body: "info:524288000\nsales:0\n"},
		{name: "backup/example.com/email/aliases", body: "support: info,jo@example.net\n" +
			"orders: \"|/usr/local/bin/handler.php\"\n" +
			"team: info,\n\tBo@Example.Net\n" +
			"*: info\n"},
		{name: "backup/example.com/email/autoresponder.conf", body: "info:cc=\n"},
		{name: "backup/example.com/email/vacation.conf", body: "sales:startyear=2026&startmonth=12&startday=20&starttime=morning&endyear=2027&endmonth=1&endday=4&endtime=evening\n"},
		{name: "backup/example.com/email/reply/info.msg", body: "Subject: Out of the office\n\nThanks for writing. We reply within a day.\n"},
		{name: "backup/example.com/email/reply/sales.msg", body: "On holiday until January 4.\n"},
		{name: "backup/example.com/domain.cert.combined", body: cert},
		{name: "backup/example.com/domain.cert", body: cert},
		{name: "backup/example.com/domain.key", body: key},

		{name: "backup/acme.example/domain.conf", body: "domain=acme.example\nphp=OFF\nsuspended=no\nusername=acme\n"},
		{name: "backup/acme.example/acme.example.db", body: "$TTL 3600\n" +
			"acme.example.\t3600\tIN\tSOA\tns1.example.net. hostmaster.acme.example. 2026100101 3600 3600 1209600 86400\n" +
			"acme.example.\t3600\tIN\tNS\tns1.example.net.\n" +
			"acme.example.\t3600\tIN\tA\t192.0.2.10\n"},
		{name: "backup/acme.example/domain.cert", body: oldCert},
		{name: "backup/acme.example/domain.key", body: oldKey},

		{name: "backup/acme_wp.sql" + ext, body: string(compress([]byte(WordPressSQL), zst))},
		{name: "backup/acme_wp.conf", body: "accesshosts=0=localhost\n" +
			"db_collation=CATALOG_NAME=def&DEFAULT_CHARACTER_SET_NAME=utf8mb4&DEFAULT_COLLATION_NAME=utf8mb4_unicode_ci&SCHEMA_NAME=acme_wp&SQL_PATH=\n" +
			"acme_wp=alter_priv=Y&alter_routine_priv=Y&create_priv=Y&create_routine_priv=Y&create_tmp_table_priv=Y&create_view_priv=Y&delete_priv=Y" +
			"&drop_priv=Y&event_priv=Y&execute_priv=Y&grant_priv=N&index_priv=Y&insert_priv=Y&lock_tables_priv=Y" +
			"&passwd=%2A2470C0C06DEE42FD1618BB99005ADCA2EC9D1E19&references_priv=Y&select_priv=Y&show_view_priv=Y&trigger_priv=Y&update_priv=Y\n" +
			"acme_ro=select_priv=Y&show_view_priv=Y&passwd=%2A0D3CED9BEC10A777AEC23CCC353A8C08A633045E\n"},
		{name: "backup/acme_shop.sql", body: ShopSQL},
		{name: "backup/acme_shop.conf", body: "accesshosts=0=localhost&1=192.0.2.%25\n" +
			"db_collation=DEFAULT_CHARACTER_SET_NAME=utf8mb4&DEFAULT_COLLATION_NAME=utf8mb4_general_ci\n" +
			"acme_shop=select_priv=Y&insert_priv=Y&update_priv=Y&delete_priv=Y&passwd=%24A%24005%24abcdefghijklmnopqrst\n" +
			"acme_ro=select_priv=Y&passwd=%2A0D3CED9BEC10A777AEC23CCC353A8C08A633045E\n"},

		{name: "domains/example.com/public_html/index.php", body: IndexPHP},
		{name: "domains/example.com/public_html/wp-config.php", body: "<?php\ndefine( 'DB_NAME', 'acme_wp' );\ndefine( 'DB_USER', 'acme_wp' );\n"},
		{name: "domains/example.com/public_html/.htaccess", body: "# BEGIN WordPress\nRewriteEngine On\nRewriteBase /\nRewriteRule ^index\\.php$ - [L]\n" +
			"RewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\nRewriteRule . /index.php [L]\n# END WordPress\n" +
			"php_value upload_max_filesize 64M\n"},
		{name: "domains/example.com/public_html/blog/index.html", body: BlogIndex},
		{name: "domains/example.com/public_html/shop/index.php", body: "<?php echo 'Shop';\n"},
		{name: "domains/example.com/public_html/shop/cron.php", body: "<?php // nightly\n"},
		{name: "domains/example.com/public_html/shop/.htaccess", body: "Options +Indexes\n"},
		{name: "domains/example.com/private/settings.ini", body: PrivateFile},
		{name: "domains/example.com/logs/access.log", body: "192.0.2.50 - - [01/Oct/2026] \"GET / HTTP/1.1\" 200\n"},
		{name: "domains/example.com/stats/index.html", body: "<h1>Stats</h1>\n"},
		{name: "domains/example.com/public_ftp/incoming/", body: ""},
		{name: "domains/example.com/private_html", link: "./public_html"},
		{name: "domains/acme.example/public_html/index.html", body: "<h1>Acme</h1>\n"},

		{name: "imap/example.com/info/Maildir/cur/1700000000.M1P1.da:2,S", body: InfoMessage},
		{name: "imap/example.com/info/Maildir/new/", body: ""},
		{name: "imap/example.com/info/Maildir/tmp/", body: ""},
		{name: "imap/example.com/sales/Maildir/new/1700000100.M2P1.da", body: "From: bo@example.net\r\nSubject: Quote\r\n\r\nHow much?\r\n"},
		{name: "imap/example.com/sales/Maildir/cur/", body: ""},
		{name: "imap/example.com/sales/Maildir/tmp/", body: ""},
	}
	for i := 1; i <= subdomains; i++ {
		files = append(files, file{name: fmt.Sprintf("domains/example.com/public_html/s%03d/index.html", i), body: fmt.Sprintf("<h1>s%03d</h1>\n", i)})
	}
	return compress(pack(files), zst)
}

// crowd is n lines made of format, each with its number from 1.
func crowd(n int, format string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, format, i)
	}
	return b.String()
}

// ResellerBackup is the backup of the reseller resell, created by the
// administrator on the reseller package gold with what it may sell in
// reseller.conf and its address in ip.list, compressed with gzip. It
// sells the packages bronze, as UserBackup's account is on, and silver,
// listed in packages.list with their settings in packages/. Its one
// domain, resell.example, has a static site and nothing more.
func ResellerBackup() []byte {
	files := []file{
		{name: "backup/user.conf", body: "bandwidth=unlimited\ncreator=admin\ndomain=resell.example\nemail=sales@example.net\nmysql=unlimited\n" +
			"nemails=unlimited\npackage=gold\nquota=10000\nssh=OFF\nsuspended=no\nusername=resell\nusertype=reseller\nvdomains=unlimited\n"},
		{name: "backup/reseller.conf", body: "bandwidth=500000\nnusers=20\nquota=50000\nvdomains=unlimited\noversell=OFF\n"},
		{name: "backup/ip.list", body: "192.0.2.20\n"},
		{name: "backup/packages.list", body: "bronze\nsilver\n"},
		{name: "backup/packages/bronze.pkg", body: strings.Join([]string{
			"aftp=OFF", "bandwidth=20000", "catchall=ON", "cgi=ON", "cron=ON", "dnscontrol=ON", "domainptr=5", "ftp=3", "inode=150000",
			"language=en", "mysql=5", "nemailf=20", "nemailml=0", "nemailr=unlimited", "nemails=50", "nsubdomains=10", "php=ON",
			"quota=2000", "skin=evolution", "spam=ON", "ssh=ON", "ssl=ON", "suspend_at_limit=ON", "sysinfo=ON", "vdomains=5", "",
		}, "\n")},
		{name: "backup/packages/silver.pkg", body: strings.Join([]string{
			"aftp=ON", "bandwidth=50000", "cgi=ON", "cron=ON", "dnscontrol=ON", "domainptr=unlimited", "ftp=unlimited", "inode=unlimited",
			"mysql=20", "nemailf=unlimited", "nemailml=unlimited", "nemailr=unlimited", "nemails=200", "nsubdomains=unlimited", "php=ON",
			"quota=10000", "spam=ON", "ssh=OFF", "ssl=ON", "vdomains=20", "",
		}, "\n")},
		{name: "backup/resell.example/domain.conf", body: "domain=resell.example\nphp=ON\nphp1_select=1\nsuspended=no\nusername=resell\n"},
		{name: "domains/resell.example/public_html/index.html", body: "<h1>Hosting by Resell</h1>\n"},
	}
	return compress(pack(files), false)
}

// Certificate is a self-signed certificate for hosts, expiring at
// notAfter, and its private key, each in PEM.
func Certificate(notAfter time.Time, hosts ...string) (cert, key string) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: hosts[0]},
		DNSNames:     hosts,
		NotBefore:    notAfter.AddDate(-1, 0, 0),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		panic(err)
	}
	kder, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}))
}

// file is an entry of a tar: a file, a directory when its name ends in a
// slash, or a link to link.
type file struct {
	name, body, link string
}

// pack is a tar of files, in order of their names, with the directories
// on the way, named without a leading ./ as DirectAdmin's tar writes them.
func pack(files []file) []byte {
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	made := map[string]bool{}
	when := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	write := func(h *tar.Header, body string) {
		if err := tw.WriteHeader(h); err != nil {
			panic(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			panic(err)
		}
	}
	for _, f := range files {
		for i := range len(f.name) {
			if d := f.name[:i+1]; f.name[i] == '/' && !made[d] {
				made[d] = true
				write(&tar.Header{Name: d, Typeflag: tar.TypeDir, Mode: 0o755, ModTime: when}, "")
			}
		}
		switch {
		case f.link != "":
			write(&tar.Header{Name: f.name, Typeflag: tar.TypeSymlink, Linkname: f.link, Mode: 0o777, ModTime: when}, "")
		case strings.HasSuffix(f.name, "/"):
		default:
			write(&tar.Header{Name: f.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(f.body)), ModTime: when}, f.body)
		}
	}
	if err := tw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// compress is data compressed with gzip, or zstd when zst is set.
func compress(data []byte, zst bool) []byte {
	var buf bytes.Buffer
	var w io.WriteCloser = gzip.NewWriter(&buf)
	if zst {
		zw, err := zstd.NewWriter(&buf)
		if err != nil {
			panic(err)
		}
		w = zw
	}
	if _, err := w.Write(data); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
