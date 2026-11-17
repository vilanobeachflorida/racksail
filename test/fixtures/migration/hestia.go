package migration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"sort"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Panel backups are built in code rather than kept as files, since what
// matters is how they nest: a backup's archive holds compressed archives
// and dumps of its own, which an importer has the migration take out of
// it and out of each other.

// HestiaBackup is a HestiaCP backup of the account acme, laid out as
// v-backup-user writes one: an uncompressed tar of the account's settings
// under hestia/, each web domain's files in web/<domain>/domain_data.tar.zst,
// each mail domain's mailboxes in mail/<domain>/accounts.tar.zst and each
// database's dump in db/<database>/<database>.mysql.sql.zst. Settings are
// lines of KEY='value' pairs, as HestiaCP keeps them. With vesta it is laid
// out as VestaCP writes one, with vesta/ in place of hestia/ and gzip in
// place of zstd.
func HestiaBackup(vesta bool) []byte {
	panel, ext := "hestia", ".zst"
	if vesta {
		panel, ext = "vesta", ".gz"
	}
	site := packTar(map[string]string{
		"public_html/index.html":     "<h1>Acme</h1>\n",
		"public_html/css/site.css":   "h1 { color: #b00 }\n",
		"public_html/cache/page.tmp": "left behind\n",
		"private/notes.txt":          "kept out of the web root\n",
		"document_errors/404.html":   "<h1>Not here</h1>\n",
	})
	mail := packTar(map[string]string{
		"info/cur/1700000000.M1P1.mail:2,S": "From: jo@example.net\r\nSubject: Hello\r\n\r\nHi.\r\n",
		"info/new/1700000100.M2P1.mail":     "From: al@example.net\r\nSubject: Order\r\n\r\nOne more.\r\n",
		"info/tmp/":                         "",
		"sales/cur/1700000200.M3P1.mail:2,": "From: bo@example.net\r\nSubject: Quote\r\n\r\nHow much?\r\n",
		"sales/new/":                        "",
		"sales/tmp/":                        "",
	})
	files := map[string]string{
		panel + "/user.conf": "NAME='Acme Inc' PACKAGE='default' CONTACT='owner@example.com' U_WEB_DOMAINS='1' U_DATABASES='1'\n",
		panel + "/web.conf":  "DOMAIN='example.com' IP='192.0.2.10' ALIAS='www.example.com' TPL='default' SSL='no' SUSPENDED='no'\n",
		panel + "/mail.conf": "DOMAIN='example.com' ANTIVIRUS='no' DKIM='yes' CATCHALL='' ACCOUNTS='2' SUSPENDED='no'\n",
		panel + "/db.conf":   "DB='acme_shop' DBUSER='acme_shop' MD5='*0A1B' HOST='localhost' TYPE='mysql' CHARSET='UTF8' U_DISK='1' SUSPENDED='no'\n",

		"web/example.com/" + panel + "/web.conf": "DOMAIN='example.com' IP='192.0.2.10' ALIAS='www.example.com' TPL='default' SSL='no' SUSPENDED='no'\n",
		"web/example.com/domain_data.tar" + ext:  string(compress(site, vesta)),

		"mail/example.com/" + panel + "/example.com.conf": "ACCOUNT='info' ALIAS='' FWD='' QUOTA='unlimited' MD5='{MD5}x' SUSPENDED='no'\n" +
			"ACCOUNT='sales' ALIAS='' FWD='' QUOTA='1024' MD5='{MD5}y' SUSPENDED='no'\n",
		"mail/example.com/accounts.tar" + ext: string(compress(mail, vesta)),

		"db/acme_shop/" + panel + "/db.conf":           "DB='acme_shop' DBUSER='acme_shop' MD5='*0A1B' HOST='localhost' TYPE='mysql' CHARSET='UTF8'\n",
		"db/acme_shop/acme_shop.mysql.sql" + ext:       string(compress([]byte("CREATE TABLE orders (id int);\nINSERT INTO orders VALUES (1);\n"), vesta)),
		"pam/passwd":                                   "acme:x:1001:1001:Acme Inc:/home/acme:/bin/bash\n",
		"cron/cron.conf":                               "JOB='1' MIN='0' HOUR='3' DAY='*' MONTH='*' WDAY='*' CMD='php /home/acme/web/example.com/public_html/cron.php'\n",
		"user_dir/conf" + ext:                          string(compress(packTar(map[string]string{"settings.ini": "x=1\n"}), vesta)),
		"web/example.com/" + panel + "/ssl/README.txt": "no certificate\n",
	}
	return packTar(files)
}

// packTar is a tar of files by their paths, in order, with the
// directories on the way; a path ending in a slash is a directory.
func packTar(files map[string]string) []byte {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	made := map[string]bool{}
	when := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	dir := func(d string) {
		if made[d] {
			return
		}
		made[d] = true
		if err := tw.WriteHeader(&tar.Header{Name: "./" + d, Typeflag: tar.TypeDir, Mode: 0o755, ModTime: when}); err != nil {
			panic(err)
		}
	}
	for _, n := range names {
		for i := range len(n) {
			if n[i] == '/' {
				dir(n[:i+1])
			}
		}
		if n[len(n)-1] == '/' {
			continue
		}
		body := files[n]
		if err := tw.WriteHeader(&tar.Header{Name: "./" + n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body)), ModTime: when}); err != nil {
			panic(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			panic(err)
		}
	}
	if err := tw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// compress is data compressed as the panel compresses it: with gzip for
// VestaCP, and zstd for HestiaCP.
func compress(data []byte, gz bool) []byte {
	var buf bytes.Buffer
	var w io.WriteCloser
	if gz {
		w = gzip.NewWriter(&buf)
	} else {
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
