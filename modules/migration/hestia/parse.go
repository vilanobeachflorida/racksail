package hestia

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/net/idna"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// confPair is one KEY='value' pair of a settings line. A value never holds
// a quote: the panels write one as %quote%.
var confPair = lazyregexp.New(`([A-Z][A-Z0-9_]*)='([^']*)'`)

// maxRecords bounds the records read of one settings file.
const maxRecords = 100_000

// ParseConf reads a settings file of HestiaCP or VestaCP, a record a line,
// each a run of KEY='value' pairs; lines without one are skipped, and a
// key's first value on a line is the one kept.
func ParseConf(data []byte) []map[string]string {
	var out []map[string]string
	for line := range strings.SplitSeq(string(data), "\n") {
		if len(out) == maxRecords {
			break
		}
		pairs := confPair.FindAllStringSubmatch(line, -1)
		if len(pairs) == 0 {
			continue
		}
		rec := make(map[string]string, len(pairs))
		for _, p := range pairs {
			if _, dup := rec[p[1]]; !dup {
				rec[p[1]] = p[2]
			}
		}
		out = append(out, rec)
	}
	return out
}

var (
	quotes   = strings.NewReplacer("%quote%", "'")
	cronText = strings.NewReplacer("%quote%", "'", "%dots%", ":")
)

// Text is a value as it was typed, its quotes put back.
func Text(v string) string { return quotes.Replace(v) }

// CronCommand is a cron job's command as it was typed: the panels write
// its quotes as %quote% and its colons as %dots%.
func CronCommand(v string) string { return cronText.Replace(v) }

// List splits a value the panels keep as a list, such as a web domain's
// aliases (by commas) or its FTP users (by colons), without empty parts.
func List(v, sep string) []string {
	var out []string
	for p := range strings.SplitSeq(v, sep) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Limit reads one of a package's limits: a number, or unlimited.
func Limit(v string) (int64, bool) {
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, "unlimited") {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// mebibytes turns a size the panels keep in megabytes into bytes, or 0
// when it can't be one.
func mebibytes(v string) int64 {
	n, ok := Limit(v)
	if !ok || n > 1<<40 {
		return 0
	}
	return n << 20
}

// Domain is a domain as the panels keep it, in the ASCII form archives
// carry, or "" when it isn't a domain.
func Domain(d string) string {
	d = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
	if d == "" || strings.ContainsFunc(d, unicode.IsSpace) {
		return ""
	}
	if !isASCII(d) {
		a, err := idna.Lookup.ToASCII(d)
		if err != nil {
			return ""
		}
		d = a
	}
	if !capabilities.ValidDNSName(d) || strings.HasPrefix(d, "*.") {
		return ""
	}
	return d
}

// Alias is a web domain's alias as archives carry it: a domain, or a
// wildcard of one such as *.example.com, or "" when it is neither.
func Alias(a string) string {
	a = strings.TrimSpace(a)
	rest, wild := strings.CutPrefix(a, "*.")
	d := Domain(rest)
	if d == "" || !wild {
		return d
	}
	if !capabilities.ValidDNSName("*." + d) {
		return ""
	}
	return "*." + d
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// Vhost is what a web domain's server settings say: its document root and
// the PHP-FPM version its requests go to.
type Vhost struct {
	Root string
	PHP  string
}

var (
	apacheRoot = lazyregexp.New(`(?mi)^[ \t]*DocumentRoot[ \t]+"?([^"\s]+)"?`)
	nginxRoot  = lazyregexp.New(`(?m)^[ \t]*root[ \t]+"?([^";\s]+)"?[ \t]*;`)
	// fpmSocket is the pool a request goes to, such as
	// /run/php/php8.2-fpm-example.com.sock.
	fpmSocket  = lazyregexp.New(`php-?([5-9]\.[0-9]{1,2})-fpm`)
	backendPHP = lazyregexp.New(`(?i)^php-([5-9])_([0-9]{1,2})$`)
)

// ParseVhost reads a web domain's Apache or nginx settings, as the panels
// write them from their templates.
func ParseVhost(data []byte) Vhost {
	var v Vhost
	if m := apacheRoot.FindSubmatch(data); m != nil {
		v.Root = absolute(string(m[1]))
	}
	if m := nginxRoot.FindSubmatch(data); v.Root == "" && m != nil {
		v.Root = absolute(string(m[1]))
	}
	if m := fpmSocket.FindSubmatch(data); m != nil {
		v.PHP = string(m[1])
	}
	return v
}

func absolute(p string) string {
	if !path.IsAbs(p) || strings.ContainsFunc(p, unicode.IsControl) || len(p) > 4096 {
		return ""
	}
	return path.Clean(p)
}

// BackendPHP is the PHP version of HestiaCP's PHP-FPM backend template,
// such as 8.2 of PHP-8_2.
func BackendPHP(backend string) string {
	if m := backendPHP.FindStringSubmatch(strings.TrimSpace(backend)); m != nil {
		return m[1] + "." + m[2]
	}
	return ""
}

// recordName is a record's name as the panels keep it: @, a name below the
// zone or one ending in a dot.
var (
	recordName = lazyregexp.New(`^(@|\*|(\*\.)?[A-Za-z0-9_]([A-Za-z0-9_.-]{0,252})?)$`)
	recordType = lazyregexp.New(`^[A-Z0-9]{1,10}$`)
)

// ZoneLine writes one of a zone's records, as the panels keep them, as the
// line of a zone file they write it as for BIND. It reports false for a
// record that is suspended, or that can't be one line of a zone file.
func ZoneLine(r map[string]string) (string, bool) {
	if strings.EqualFold(r["SUSPENDED"], "yes") {
		return "", false
	}
	name, typ, value := strings.TrimSpace(r["RECORD"]), strings.ToUpper(strings.TrimSpace(r["TYPE"])), strings.TrimSpace(Text(r["VALUE"]))
	if !recordName.MatchString(name) || !recordType.MatchString(typ) || value == "" ||
		strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) || strings.ContainsAny(value, "()") && typ != "TXT" && typ != "SPF" {
		return "", false
	}
	switch typ {
	case "TXT", "SPF":
		if !strings.HasPrefix(value, `"`) {
			value = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
		}
	case "MX", "SRV":
		prio := strings.TrimSpace(r["PRIORITY"])
		if _, err := strconv.ParseUint(prio, 10, 16); err == nil {
			value = prio + " " + value
		}
	}
	line := name
	if ttl := strings.TrimSpace(r["TTL"]); ttl != "" {
		if n, err := strconv.ParseUint(ttl, 10, 31); err == nil {
			line += " " + strconv.FormatUint(n, 10)
		}
	}
	return line + " IN " + typ + " " + value, true
}

// Certificate is what a certificate the backup keeps is for, and until
// when.
type Certificate struct {
	Hosts    []string
	NotAfter time.Time
}

// ParseCertificate reads the first certificate of PEM data.
func ParseCertificate(data []byte) (Certificate, bool) {
	for len(data) > 0 {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return Certificate{}, false
		}
		var hosts []string
		add := func(h string) {
			h = strings.ToLower(strings.TrimSuffix(h, "."))
			if _, err := netip.ParseAddr(h); (err == nil || capabilities.ValidDNSName(h)) && !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
		for _, h := range c.DNSNames {
			add(h)
		}
		if len(hosts) == 0 {
			add(c.Subject.CommonName)
		}
		if len(hosts) == 0 || len(hosts) > 100 {
			return Certificate{}, false
		}
		return Certificate{Hosts: hosts, NotAfter: c.NotAfter.UTC()}, true
	}
	return Certificate{}, false
}

// HasPrivateKey reports whether PEM data holds a private key, which a
// certificate's data never carries: keys travel as secrets.
func HasPrivateKey(data []byte) bool {
	for len(data) > 0 {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return false
		}
		if strings.Contains(b.Type, "PRIVATE KEY") {
			return true
		}
	}
	return false
}

// maxDumpHead is how much of a dump is read for the server it came from.
const maxDumpHead = 64 << 10

var (
	serverVersion = lazyregexp.New(`(?m)^-- Server version\s+([0-9]+\.[0-9]+[^\s]*)`)
	distrib       = lazyregexp.New(`(?m)^-- (?:MySQL|MariaDB) dump [0-9.]+\s+Distrib ([0-9]+\.[0-9]+[^\s,]*)`)
	pgVersion     = lazyregexp.New(`(?m)^-- Dumped from database version ([0-9]+)(?:\.[0-9]+)?`)
)

// DumpEngine reads the engine and version a dump came from in its first
// lines, as mysqldump, mariadb-dump and pg_dump write them, decompressing
// it first when it is gzip or zstd; it reports false when they don't say.
func DumpEngine(data []byte) (engine, version string, ok bool) {
	head, err := dumpHead(data)
	if err != nil || len(head) == 0 {
		return "", "", false
	}
	if m := pgVersion.FindSubmatch(head); m != nil {
		return "postgresql", string(m[1]), true
	}
	v := ""
	if m := serverVersion.FindSubmatch(head); m != nil {
		v = string(m[1])
	} else if m := distrib.FindSubmatch(head); m != nil {
		v = string(m[1])
	}
	switch {
	case bytes.Contains(head, []byte("MariaDB")):
		return "mariadb", majorMinor(v), true
	case bytes.HasPrefix(bytes.TrimSpace(head), []byte("-- MySQL dump")):
		// MariaDB's own dumps say so in their version; one that doesn't
		// came from MySQL.
		return "mysql", majorMinor(v), true
	}
	return "", "", false
}

func dumpHead(data []byte) ([]byte, error) {
	r, done, err := decompressed(data)
	if err != nil {
		return nil, err
	}
	defer done()
	head, err := io.ReadAll(io.LimitReader(r, maxDumpHead))
	if err != nil && len(head) == 0 {
		return nil, err
	}
	return head, nil
}

// decompressed reads data decompressed when it is gzip or zstd, as the
// panels compress their archives and dumps, and as it is otherwise; done
// lets go of the decoder.
func decompressed(data []byte) (r io.Reader, done func(), err error) {
	r = bytes.NewReader(data)
	switch {
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		z, err := gzip.NewReader(r)
		if err != nil {
			return nil, nil, err
		}
		return z, func() { _ = z.Close() }, nil
	case bytes.HasPrefix(data, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		// The window is held as the agent holds it, so a crafted frame
		// can't have it allocate past that.
		z, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(128<<20))
		if err != nil {
			return nil, nil, err
		}
		return z, z.Close, nil
	}
	return r, func() {}, nil
}

// Limits of what is read of an archive of a web domain's files for its
// .htaccess files.
const (
	maxHtaccess      = 256 << 10
	maxHtaccessFiles = 500
	maxHtaccessTotal = 8 << 20
)

// maxUnpacked bounds what is decompressed of one archive, so one that
// unpacks to far more than an archive a scan reads holds of a site's files
// ends the read; fuzzing makes it small.
var maxUnpacked int64 = 1 << 30

// errTooLarge says an archive unpacks to more than a scan reads of it.
var errTooLarge = errors.New("it unpacks to more than a scan reads")

// HtaccessFiles reads the .htaccess files out of the archive the panels
// keep of a web domain's files, a tar compressed with zstd or gzip, by
// their paths below the domain's directory. It fails when the archive
// can't be read to its end within what a scan reads of one.
func HtaccessFiles(ctx context.Context, data []byte) (map[string][]byte, error) {
	r, done, err := decompressed(data)
	if err != nil {
		return nil, err
	}
	defer done()
	tr := tar.NewReader(&capped{r: r, left: maxUnpacked})
	out := map[string][]byte{}
	total := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		name := path.Clean("/" + h.Name)[1:]
		if h.Typeflag != tar.TypeReg || path.Base(name) != ".htaccess" || h.Size > maxHtaccess ||
			len(out) == maxHtaccessFiles || total+int(h.Size) > maxHtaccessTotal {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxHtaccess))
		if err != nil {
			return nil, err
		}
		out[name] = data
		total += len(data)
	}
}

// capped reads up to left bytes of r, and fails past them.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errTooLarge
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

// globEscape writes a path as a pattern of a copy's exclusions that
// matches it alone, its wildcards escaped.
func globEscape(p string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

// majorMinor keeps a version's first two numbers, such as 10.11 of
// 10.11.6-MariaDB.
func majorMinor(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return ""
	}
	minor := strings.TrimRightFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' })
	if _, err := strconv.Atoi(parts[0]); err != nil || minor == "" || len(parts[0]) > 3 || len(minor) > 3 {
		return ""
	}
	return parts[0] + "." + minor
}

func engineVersion(engine, version string) string {
	if version != "" {
		return engine + " " + version
	}
	return engine
}

// oneLine keeps a value to one line of up to n characters.
func oneLine(s string, n int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == 0x7f }), " ")
	s = strings.ToValidUTF8(s, "")
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return strings.TrimSpace(s)
}

// passwdEntry is a line of the backup's pam/passwd: the user's name and
// home.
func passwdEntry(data []byte) (user, home string) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Split(strings.TrimSpace(sc.Text()), ":")
		if len(f) >= 6 && f[0] != "" && !strings.HasPrefix(f[0], "#") {
			return f[0], absolute(f[5])
		}
	}
	return "", ""
}

// archiveID names an archive the backup holds, for the transfers that take
// data out of it.
func archiveID(prefix, name string) string {
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteByte('-')
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	id := b.String()
	if len(id) > 63 {
		id = fmt.Sprintf("%s-%x", id[:50], fnv32(name))
	}
	return id
}

func fnv32(s string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}
