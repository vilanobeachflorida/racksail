// Package hestia builds backups of a HestiaCP user, and of a VestaCP one,
// as v-backup-user writes them, for the importer's tests: an uncompressed
// tar of the user's settings, lines of KEY='value' pairs, with an archive
// of each web domain's files, one of each mail domain's mailboxes and a
// dump of each database inside, compressed with zstd by HestiaCP and gzip
// by VestaCP. They are built in code, since what matters is how they
// nest, and the certificates in them are made anew for each, so they are
// valid whenever the tests run.
//
// The user is acme. Its HestiaCP backup has two web domains on nginx in
// front of Apache, one with a certificate, an alias, an FTP user and PHP
// 8.2, the other with a document root in a public folder; a mail domain
// with a catch-all, DKIM, a mailbox with aliases and an automatic reply and
// one that forwards; a MariaDB database and a PostgreSQL one; a zone with
// a suspended record, one in a type archives don't carry and one quoted
// as the panel quotes them; and cron jobs, one suspended and one of the
// panel's own. Its VestaCP backup is laid out as VestaCP's older releases
// write one: nginx alone, first and last names, no document roots of its
// own and no records' TTLs.
package hestia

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
	"io"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// User is the user the backups are of.
const User = "acme"

// Name is the name the panels give the backup's file.
const Name = User + ".2026-11-01_03-15-42.tar"

// Backup is the backup of acme: HestiaCP's, or VestaCP's with vesta.
func Backup(vesta bool) []byte { return Pack(Files(vesta)) }

// Files are what the backup holds, by their paths in it.
func Files(vesta bool) map[string][]byte {
	if vesta {
		return vestaFiles()
	}
	return hestiaFiles()
}

// Dumps of the databases, as their engines' tools write them.
const (
	MariaDBDump = "-- MariaDB dump 10.19  Distrib 10.11.6-MariaDB, for debian-linux-gnu (x86_64)\n--\n" +
		"-- Host: localhost    Database: acme_shop\n-- ------------------------------------------------------\n" +
		"-- Server version\t10.11.6-MariaDB-0+deb12u1\n\n" +
		"CREATE TABLE `orders` (`id` int NOT NULL, PRIMARY KEY (`id`));\nINSERT INTO `orders` VALUES (1),(2);\n"
	PostgresDump = "--\n-- PostgreSQL database dump\n--\n\n-- Dumped from database version 15.5 (Debian 15.5-0+deb12u1)\n" +
		"-- Dumped by pg_dump version 15.5 (Debian 15.5-0+deb12u1)\n\nCREATE TABLE public.posts (id integer);\n"
	MySQLDump = "-- MySQL dump 10.13  Distrib 5.7.42, for Linux (x86_64)\n--\n-- Host: localhost    Database: acme_wp\n" +
		"-- ------------------------------------------------------\n-- Server version\t5.7.42-0ubuntu0.18.04.1\n\n" +
		"CREATE TABLE `wp_options` (`option_id` int);\n"
)

// Index is the main site's front page.
const Index = "<?php echo 'Acme'; ?>\n"

func hestiaFiles() map[string][]byte {
	certPEM, keyPEM := Certificate([]string{"example.com", "www.example.com"}, time.Now().AddDate(1, 0, 0))
	oldCert, oldKey := Certificate([]string{"blog.example.net"}, time.Now().AddDate(0, -1, 0))
	site := Pack(map[string][]byte{
		"public_html/index.php":       []byte(Index),
		"public_html/.htaccess":       []byte("RewriteEngine On\nRewriteRule ^old$ /new [R=301,L]\n"),
		"public_html/assets/logo.svg": []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>\n"),
		"public_html/shop/index.html": []byte("<h1>Shop</h1>\n"),
		"public_html/cron.php":        []byte("<?php // runs every quarter hour\n"),
		"private/notes.txt":           []byte("kept out of the web root\n"),
		"document_errors/404.html":    []byte("<h1>Not here</h1>\n"),
		"cgi-bin/":                    nil,
	})
	blog := Pack(map[string][]byte{
		"public_html/public/index.php": []byte("<?php require __DIR__.'/../bootstrap.php';\n"),
		"public_html/bootstrap.php":    []byte("<?php // the app outside its web root\n"),
		"public_html/storage/app.log":  []byte("started\n"),
	})
	mail := Pack(map[string][]byte{
		"info/cur/1700000000.M1P1.mail:2,S":       []byte("From: jo@example.net\r\nSubject: Hello\r\n\r\nHi.\r\n"),
		"info/new/1700000100.M2P1.mail":           []byte("From: al@example.net\r\nSubject: Order\r\n\r\nOne more.\r\n"),
		"info/tmp/":                               nil,
		"info/.Sent/cur/1700000300.M4P1.mail:2,S": []byte("To: jo@example.net\r\nSubject: Re: Hello\r\n\r\nHello.\r\n"),
		"sales/cur/1700000200.M3P1.mail:2,":       []byte("From: bo@example.net\r\nSubject: Quote\r\n\r\nHow much?\r\n"),
		"sales/new/":                              nil,
		"sales/tmp/":                              nil,
	})
	vhost := "<VirtualHost 192.0.2.10:8080>\n    ServerName example.com\n    ServerAlias www.example.com\n" +
		"    DocumentRoot /home/acme/web/example.com/public_html\n    ScriptAlias /cgi-bin/ /home/acme/web/example.com/cgi-bin/\n" +
		"    <FilesMatch \\.php$>\n        SetHandler \"proxy:unix:/run/php/php8.2-fpm-example.com.sock|fcgi://localhost\"\n    </FilesMatch>\n" +
		"    IncludeOptional /home/acme/conf/web/example.com/apache2.conf_*\n</VirtualHost>\n"
	nginx := "server {\n    listen 192.0.2.10:80;\n    server_name example.com www.example.com;\n" +
		"    location / {\n        proxy_pass http://192.0.2.10:8080;\n        location ~* ^.+\\.(jpeg|jpg|png|gif|css|js)$ {\n" +
		"            root /home/acme/web/example.com/public_html;\n        }\n    }\n" +
		"    include /home/acme/conf/web/example.com/nginx.conf_*;\n}\n"
	blogVhost := "<VirtualHost 192.0.2.10:8080>\n    ServerName blog.example.net\n" +
		"    DocumentRoot /home/acme/web/blog.example.net/public_html/public/\n" +
		"    <FilesMatch \\.php$>\n        SetHandler \"proxy:unix:/run/php/php7.4-fpm-blog.example.net.sock|fcgi://localhost\"\n    </FilesMatch>\n</VirtualHost>\n"
	records := strings.Join([]string{
		"ID='1' RECORD='@' TYPE='NS' PRIORITY='' VALUE='ns1.example.com.' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10' TTL='86400'",
		"ID='2' RECORD='@' TYPE='NS' PRIORITY='' VALUE='ns2.example.com.' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10' TTL='86400'",
		"ID='3' RECORD='@' TYPE='A' PRIORITY='' VALUE='192.0.2.10' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10' TTL='3600'",
		"ID='4' RECORD='www' TYPE='A' PRIORITY='' VALUE='192.0.2.10' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10' TTL=''",
		"ID='5' RECORD='mail' TYPE='A' PRIORITY='' VALUE='192.0.2.10' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
		"ID='6' RECORD='@' TYPE='MX' PRIORITY='10' VALUE='mail.example.com.' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
		"ID='7' RECORD='@' TYPE='TXT' PRIORITY='' VALUE='\"v=spf1 a mx ip4:192.0.2.10 -all\"' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
		"ID='8' RECORD='_dmarc' TYPE='TXT' PRIORITY='' VALUE='v=DMARC1; p=quarantine; rua=mailto:dmarc@example.com' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
		"ID='9' RECORD='old' TYPE='A' PRIORITY='' VALUE='192.0.2.99' SUSPENDED='yes' TIME='03:15:00' DATE='2026-01-10'",
		"ID='10' RECORD='@' TYPE='CAA' PRIORITY='' VALUE='0 issue \"letsencrypt.org\"' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
		"ID='11' RECORD='_sip._tcp' TYPE='SRV' PRIORITY='10' VALUE='5 5060 sip.example.com.' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
		"ID='12' RECORD='shop' TYPE='CNAME' PRIORITY='' VALUE='example.com.' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
		"ID='13' RECORD='box' TYPE='HINFO' PRIORITY='' VALUE='\"PC\" \"Linux\"' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
	}, "\n") + "\n"
	zoneFile := "$TTL 14400\n@    IN    SOA    ns1.example.com. root.example.com. (\n" +
		"                                            2026111701\n                                            7200\n" +
		"                                            3600\n                                            1209600\n                                            180 )\n\n" +
		"@\t86400\tIN\tNS\tns1.example.com.\n@\t86400\tIN\tNS\tns2.example.com.\n@\t3600\tIN\tA\t192.0.2.10\nwww\t14400\tIN\tA\t192.0.2.10\n"
	files := map[string][]byte{
		"hestia/user.conf": conf("NAME='Acme Inc' PACKAGE='business' CONTACT='owner@acme.example' CRON_REPORTS='yes' MD5='$6$rounds=5000$x$y' RKEY='k'",
			"TWOFA='' QRCODE='' PHPCLI='' ROLE='user' SUSPENDED='no' SUSPENDED_USERS='0' SUSPENDED_WEB='0' SUSPENDED_DNS='0' SUSPENDED_MAIL='0' SUSPENDED_DB='0' SUSPENDED_CRON='0'",
			"IP_AVAIL='1' IP_OWNED='0' LANGUAGE='en' THEME='' NOTIFICATIONS='no' PREF_UI_SORT='name' LOGIN_DISABLE='' LOGIN_USE_IPLIST='' LOGIN_ALLOW_IPS=''",
			"WEB_TEMPLATE='default' BACKEND_TEMPLATE='PHP-8_2' PROXY_TEMPLATE='default' DNS_TEMPLATE='default' WEB_DOMAINS='10' WEB_ALIASES='unlimited' DNS_DOMAINS='10'",
			"DNS_RECORDS='unlimited' MAIL_DOMAINS='5' MAIL_ACCOUNTS='20' RATE_LIMIT='200' DATABASES='10' CRON_JOBS='unlimited' DISK_QUOTA='10240' BANDWIDTH='102400' BACKUPS='3'",
			"NS='ns1.example.com,ns2.example.com' SHELL='bash' SHELL_JAIL_ENABLED='no' U_USERS='0' U_DISK='12' U_DISK_DIRS='0' U_DISK_WEB='4' U_DISK_MAIL='1' U_DISK_DB='3'",
			"U_BANDWIDTH='0' U_WEB_DOMAINS='2' U_WEB_SSL='1' U_WEB_ALIASES='1' U_DNS_DOMAINS='1' U_DNS_RECORDS='13' U_MAIL_DOMAINS='1' U_MAIL_DKIM='1' U_MAIL_ACCOUNTS='2'",
			"U_MAIL_SSL='0' U_DATABASES='2' U_CRON_JOBS='4' U_BACKUPS='1' TIME='03:15:42' DATE='2026-11-01'"),
		"hestia/stats.log":            []byte("DATE='2026-11-01' TIME='00:00:00' PACKAGE='business' IP_OWNED='0' DISK_QUOTA='10240' U_DISK='12'\n"),
		"hestia/history.log":          []byte("ID='1' DATE='2026-01-10' TIME='03:15:00' LEVEL='Web' CATEGORY='Web' MESSAGE='Added web domain example.com.'\n"),
		"hestia/backup-excludes.conf": []byte("WEB=''\nMAIL=''\nDB=''\nUSER=''\n"),
		"pam/passwd":                  []byte("acme:x:1001:1001:Acme Inc:/home/acme:/bin/bash\n"),
		"pam/shadow":                  []byte("acme:$6$rounds=5000$x$y:19700:0:99999:7:::\n"),
		"pam/group":                   []byte("acme:x:1001:\n"),
		"user_dir/.ssh.tar.zst":       compress(Pack(map[string][]byte{".ssh/authorized_keys": []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIC2d acme@laptop\n")}), false),
		"user_dir/.composer.tar.zst":  compress(Pack(map[string][]byte{".composer/auth.json": []byte("{}\n")}), false),
		"web/example.com/hestia/web.conf": conf("DOMAIN='example.com' IP='192.0.2.10' IP6='' CUSTOM_DOCROOT='' CUSTOM_PHPROOT='' FASTCGI_CACHE='' FASTCGI_DURATION=''",
			"ALIAS='www.example.com,*.example.com' TPL='default' SSL='yes' SSL_FORCE='yes' SSL_HOME='same' LETSENCRYPT='no' FTP_USER='acme_deploy' FTP_MD5='$6$saltsalt$Jb0K7Sz9Bt0jsYhUgVFwUY1E0'",
			"FTP_PATH='public_html/assets' BACKEND='PHP-8_2' PROXY='default' PROXY_EXT='css,htm,html,js,jpg,png' STATS='' STATS_USER='' STATS_CRYPT='' U_DISK='4' U_BANDWIDTH='0'",
			"SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'"),
		"web/example.com/conf/apache2.conf":         []byte(vhost),
		"web/example.com/conf/apache2.ssl.conf":     []byte(strings.Replace(vhost, ":8080", ":8443", 1)),
		"web/example.com/conf/nginx.conf":           []byte(nginx),
		"web/example.com/conf/nginx.ssl.conf":       []byte(nginx),
		"web/example.com/conf/nginx.conf_redirects": []byte("location = /old { return 301 /new; }\n"),
		"web/example.com/hestia/example.com.crt":    certPEM,
		"web/example.com/hestia/example.com.key":    keyPEM,
		"web/example.com/hestia/example.com.pem":    certPEM,
		"web/example.com/domain_data.tar.zst":       compress(site, false),
		"web/blog.example.net/hestia/web.conf": conf("DOMAIN='blog.example.net' IP='192.0.2.10' IP6='' CUSTOM_DOCROOT='/home/acme/web/blog.example.net/public_html/public/'",
			"CUSTOM_PHPROOT='' ALIAS='' TPL='default' SSL='yes' SSL_FORCE='no' SSL_HOME='same' LETSENCRYPT='yes' FTP_USER='' FTP_MD5='' FTP_PATH='' BACKEND='PHP-7_4'",
			"PROXY='default' PROXY_EXT='' STATS='awstats' U_DISK='1' U_BANDWIDTH='0' SUSPENDED='no' REDIRECT='' REDIRECT_CODE='' TIME='03:15:00' DATE='2026-02-01'"),
		"web/blog.example.net/conf/apache2.conf":           []byte(blogVhost),
		"web/blog.example.net/hestia/blog.example.net.crt": oldCert,
		"web/blog.example.net/hestia/blog.example.net.key": oldKey,
		"web/blog.example.net/domain_data.tar.zst":         compress(blog, false),

		"mail/example.com/hestia/mail.conf": conf("DOMAIN='example.com' ANTIVIRUS='yes' ANTISPAM='yes' DKIM='yes' CATCHALL='info@example.com' ACCOUNTS='2' RATE_LIMIT=''",
			"REJECT='no' SSL='no' LETSENCRYPT='no' WEBMAIL='roundcube' U_DISK='1' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'"),
		"mail/example.com/hestia/example.com.conf": lines(
			"ACCOUNT='info' ALIAS='hello,contact' AUTOREPLY='yes' FWD='' FWD_ONLY='' MD5='{SHA512-CRYPT}$6$abcdefghijklmnop$0123456789abcdefABCDEF' QUOTA='unlimited' RATE_LIMIT='' U_DISK='1' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
			"ACCOUNT='sales' ALIAS='' AUTOREPLY='no' FWD='boss@example.net' FWD_ONLY='no' MD5='{MD5}$1$saltsalt$qwertyuiopasdfghjklzx' QUOTA='1024' RATE_LIMIT='' U_DISK='0' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'"),
		"mail/example.com/hestia/info@example.com.msg": []byte("Thanks for writing to Acme.\r\nWe answer within a day.\r\n"),
		"mail/example.com/hestia/example.com.pem":      []byte("-----BEGIN RSA PRIVATE KEY-----\nMIIBOgIBAAJBAKj34GkxFhD90vcNLYLInFEX6Ppy1tPf9Cnzj4p4WGeKLs1Pt8Qu\n-----END RSA PRIVATE KEY-----\n"),
		"mail/example.com/hestia/example.com.pub":      []byte("-----BEGIN PUBLIC KEY-----\nMFwwDQYJKoZIhvcNAQEBBQADSwAwSAJBAKj34GkxFhD90vcNLYLInFEX6Ppy1tPf\n-----END PUBLIC KEY-----\n"),
		"mail/example.com/conf/aliases":                []byte("hello@example.com:info@example.com\n"),
		"mail/example.com/accounts.tar.zst":            compress(mail, false),

		"db/acme_shop/hestia/db.conf":                 conf("DB='acme_shop' DBUSER='acme_shop' MD5='*6BB4837EB74329105EE4568DDA7DC67ED2CA2AD9' HOST='localhost' TYPE='mysql' CHARSET='UTF8MB4' U_DISK='3' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'"),
		"db/acme_shop/conf/acme_shop.mysql.acme_shop": []byte("GRANT ALL PRIVILEGES ON `acme_shop`.* TO `acme_shop`@`localhost`;\n"),
		"db/acme_shop/acme_shop.mysql.sql.zst":        compress([]byte(MariaDBDump), false),
		"db/acme_blog/hestia/db.conf":                 conf("DB='acme_blog' DBUSER='acme_blog' MD5='md5c4ca4238a0b923820dcc509a6f75849b' HOST='localhost' TYPE='pgsql' CHARSET='UTF8' U_DISK='1' SUSPENDED='no' TIME='03:15:00' DATE='2026-02-01'"),
		"db/acme_blog/acme_blog.pgsql.sql.zst":        compress([]byte(PostgresDump), false),

		"dns/example.com/hestia/dns.conf": conf("DOMAIN='example.com' IP='192.0.2.10' TPL='default' TTL='14400' EXP='2027-11-01' SOA='ns1.example.com' SERIAL='2026111701'",
			"SRC='' RECORDS='13' DNSSEC='no' KEY='' SLAVE='no' MASTER='' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'"),
		"dns/example.com/hestia/example.com.conf": []byte(records),
		"dns/example.com/conf/example.com.db":     []byte(zoneFile),

		"cron/cron.conf": lines(
			"JOB='1' MIN='*/15' HOUR='*' DAY='*' MONTH='*' WDAY='*' CMD='/usr/bin/php /home/acme/web/example.com/public_html/cron.php' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
			"JOB='2' MIN='0' HOUR='4' DAY='*' MONTH='*' WDAY='1-5' CMD='wget -q -O /dev/null %quote%https%dots%//blog.example.net/wp-cron.php%quote%' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'",
			"JOB='3' MIN='30' HOUR='2' DAY='*' MONTH='*' WDAY='*' CMD='echo %quote%paused%quote% >> /home/acme/tmp/paused.log' SUSPENDED='yes' TIME='03:15:00' DATE='2026-01-10'",
			"JOB='4' MIN='10' HOUR='0' DAY='*' MONTH='*' WDAY='*' CMD='sudo /usr/local/hestia/bin/v-update-user-stats acme' SUSPENDED='no' TIME='03:15:00' DATE='2026-01-10'"),
		"cron/acme": []byte("MAILTO=owner@acme.example\n*/15 * * * * /usr/bin/php /home/acme/web/example.com/public_html/cron.php\n"),
	}
	return files
}

func vestaFiles() map[string][]byte {
	site := Pack(map[string][]byte{
		"public_html/index.html": []byte("<h1>Acme</h1>\n"),
		"public_html/robots.txt": []byte("User-agent: *\n"),
		"private/":               nil,
	})
	mail := Pack(map[string][]byte{
		"info/cur/1600000000.M1P1.mail:2,S": []byte("From: jo@example.net\r\nSubject: Hello\r\n\r\nHi.\r\n"),
		"info/new/":                         nil,
		"info/tmp/":                         nil,
	})
	nginx := "server {\n    listen      192.0.2.20:80;\n    server_name example.com www.example.com;\n" +
		"    root        /home/acme/web/example.com/public_html;\n    index       index.php index.html index.htm;\n" +
		"    location ~ [^/]\\.php(/|$) {\n        fastcgi_pass    unix:/var/run/php/php7.4-fpm-example.com.sock;\n    }\n}\n"
	return map[string][]byte{
		"vesta/user.conf": conf("FNAME='Acme' LNAME='Inc' PACKAGE='default' WEB_TEMPLATE='default' BACKEND_TEMPLATE='default' PROXY_TEMPLATE='default' DNS_TEMPLATE='default'",
			"WEB_DOMAINS='100' WEB_ALIASES='100' DNS_DOMAINS='100' DNS_RECORDS='100' MAIL_DOMAINS='100' MAIL_ACCOUNTS='100' DATABASES='100' CRON_JOBS='100'",
			"DISK_QUOTA='unlimited' BANDWIDTH='unlimited' NS='ns1.example.com,ns2.example.com' SHELL='nologin' BACKUPS='3' CONTACT='owner@acme.example' CRON_REPORTS='yes'",
			"MD5='$1$x$y' RKEY='k' SUSPENDED='no' IP_AVAIL='1' LANGUAGE='' TIME='12:00:00' DATE='2019-05-01'"),
		"pam/passwd": []byte("acme:x:1001:1001::/home/acme:/usr/sbin/nologin\n"),
		"web/example.com/vesta/web.conf": conf("DOMAIN='example.com' IP='192.0.2.20' IP6='' ALIAS='www.example.com' TPL='default' SSL='no' SSL_HOME='same'",
			"LETSENCRYPT='no' FTP_USER='' FTP_MD5='' BACKEND='default' PROXY='' PROXY_EXT='' STATS='' STATS_USER='' STATS_CRYPT='' U_DISK='1' U_BANDWIDTH='0'",
			"SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'"),
		"web/example.com/conf/nginx.conf":    []byte(nginx),
		"web/example.com/domain_data.tar.gz": compress(site, true),
		"mail/example.com/vesta/mail.conf":   conf("DOMAIN='example.com' ANTIVIRUS='no' ANTISPAM='no' DKIM='no' CATCHALL='' ACCOUNTS='1' U_DISK='1' SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'"),
		"mail/example.com/vesta/example.com.conf": lines(
			"ACCOUNT='info' ALIAS='' AUTOREPLY='no' FWD='' FWD_ONLY='' MD5='{MD5}$1$abcdefgh$01234567890123456789ab' QUOTA='unlimited' U_DISK='1' SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'"),
		"mail/example.com/accounts.tar.gz": compress(mail, true),
		"db/acme_wp/vesta/db.conf":         conf("DB='acme_wp' DBUSER='acme_wp' MD5='*94BDCEBE19083CE2A1F959FD02F964C7AF4CFC29' HOST='localhost' TYPE='mysql' CHARSET='utf8' U_DISK='1' SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'"),
		"db/acme_wp/acme_wp.mysql.sql.gz":  compress([]byte(MySQLDump), true),
		"dns/example.com/vesta/dns.conf":   conf("DOMAIN='example.com' IP='192.0.2.20' TPL='default' TTL='14400' EXP='2020-05-01' SOA='ns1.example.com' SERIAL='2019050101' SRC='' RECORDS='4' SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'"),
		"dns/example.com/vesta/example.com.conf": lines(
			"ID='1' RECORD='@' TYPE='NS' PRIORITY='' VALUE='ns1.example.com.' SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'",
			"ID='2' RECORD='@' TYPE='A' PRIORITY='' VALUE='192.0.2.20' SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'",
			"ID='3' RECORD='www' TYPE='CNAME' PRIORITY='' VALUE='example.com.' SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'",
			"ID='4' RECORD='@' TYPE='MX' PRIORITY='10' VALUE='mail.example.com.' SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'"),
		"cron/cron.conf": conf("JOB='1' MIN='0' HOUR='3' DAY='*' MONTH='*' WDAY='*' CMD='php /home/acme/web/example.com/public_html/backup.php' SUSPENDED='no' TIME='12:00:00' DATE='2019-05-01'"),
	}
}

// conf is a settings file of one record, given in parts, which are
// joined with spaces into its line.
func conf(parts ...string) []byte { return []byte(strings.Join(parts, " ") + "\n") }

// lines is a settings file of records, a line each.
func lines(records ...string) []byte { return []byte(strings.Join(records, "\n") + "\n") }

// Certificate makes a certificate for hosts, valid until notAfter, and its
// key, as PEM.
func Certificate(hosts []string, notAfter time.Time) (cert, key []byte) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: hosts[0]}, DNSNames: hosts,
		NotBefore: notAfter.AddDate(-1, 0, 0), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		panic(err)
	}
	kder, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
}

// Pack is a tar of files by their paths, in order, as the panels' tar
// writes them with ./ before each, with the directories on the way; a path
// ending in a slash is a directory.
func Pack(files map[string][]byte) []byte {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	made := map[string]bool{}
	when := time.Date(2026, 11, 1, 3, 15, 42, 0, time.UTC)
	dir := func(d string) {
		if made[d] {
			return
		}
		made[d] = true
		if err := tw.WriteHeader(&tar.Header{Name: "./" + d + "/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: when}); err != nil {
			panic(err)
		}
	}
	for _, n := range names {
		parts := strings.Split(strings.TrimSuffix(n, "/"), "/")
		for i := 1; i < len(parts); i++ {
			dir(strings.Join(parts[:i], "/"))
		}
		if strings.HasSuffix(n, "/") {
			dir(strings.TrimSuffix(n, "/"))
			continue
		}
		data := files[n]
		if err := tw.WriteHeader(&tar.Header{Name: "./" + n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(data)), ModTime: when}); err != nil {
			panic(err)
		}
		if _, err := tw.Write(data); err != nil {
			panic(err)
		}
	}
	if err := tw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// compress compresses data as HestiaCP does, with zstd, or as VestaCP
// does, with gzip.
func compress(data []byte, vesta bool) []byte {
	var buf bytes.Buffer
	var w io.WriteCloser
	if vesta {
		w = gzip.NewWriter(&buf)
	} else {
		z, err := zstd.NewWriter(&buf)
		if err != nil {
			panic(err)
		}
		w = z
	}
	if _, err := w.Write(data); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// Compress compresses data as the panel the backup is of does.
func Compress(data []byte, vesta bool) []byte { return compress(data, vesta) }
