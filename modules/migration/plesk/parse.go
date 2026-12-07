package plesk

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/miekg/dns"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// maxLine bounds a line the parsers read; longer lines are skipped.
const maxLine = 1 << 20

func lines(data []byte) *bufio.Scanner {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), maxLine)
	return sc
}

// Version is what plesk version says of the server.
type Version struct {
	// Product is the product's name and version, such as Plesk Obsidian
	// 18.0.61.5.
	Product string
	// Number is the version alone, such as 18.0.61.5.
	Number string
}

var versionNumber = lazyregexp.New(`\b([0-9]{1,3}(\.[0-9]{1,5}){1,3})\b`)

// ParseVersion reads what plesk version prints, a label and a value a
// line, as in "Product version: Plesk Obsidian 18.0.61.5"; ok is false
// when it names no Plesk product.
func ParseVersion(data []byte) (Version, bool) {
	var v Version
	sc := lines(data)
	for sc.Scan() {
		label, value, ok := strings.Cut(strings.TrimSpace(sc.Text()), ":")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(label), "product version") {
			v.Product = oneLine(value, 200)
			if m := versionNumber.FindStringSubmatch(v.Product); m != nil {
				v.Number = m[1]
			}
		}
	}
	return v, strings.Contains(strings.ToLower(v.Product), "plesk") && v.Number != ""
}

var (
	twoPart   = lazyregexp.New(`^[0-9]{1,2}\.[0-9]{1,2}$`)
	threePart = lazyregexp.New(`^([0-9]{1,2}\.[0-9]{1,2})\.[0-9]{1,3}`)
	handlerID = lazyregexp.New(`^[a-z0-9][a-z0-9._-]{0,99}$`)
	// pleskHandler is the ID of a PHP handler Plesk installed itself, which
	// names its version, such as plesk-php81-fpm.
	pleskHandler = lazyregexp.New(`^plesk-php([0-9])([0-9]{1,2})-`)
)

// ParsePHPHandlers reads what plesk bin php_handler --list prints: a
// header naming the columns, each with a colon, and a handler a line,
// its ID first. A handler's version is its first value of two numbers,
// such as 8.1, or the first two numbers of its first longer one. Columns
// can be empty, as a module handler's CGI binary is, so values are told
// apart by their shape rather than their place.
func ParsePHPHandlers(data []byte) map[string]string {
	out := map[string]string{}
	sc := lines(data)
	header := false
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		if !header {
			header = slices.Contains(f, "id:")
			continue
		}
		if !handlerID.MatchString(f[0]) {
			continue
		}
		version := ""
		for _, v := range f[1:] {
			if twoPart.MatchString(v) {
				version = v
				break
			}
		}
		if version == "" {
			for _, v := range f[1:] {
				if m := threePart.FindStringSubmatch(v); m != nil {
					version = m[1]
					break
				}
			}
		}
		if version != "" {
			out[f[0]] = version
		}
	}
	return out
}

// HandlerVersion is the PHP version a site's handler runs: as the list of
// handlers says, or as the ID of one Plesk installed names it.
func HandlerVersion(id string, handlers map[string]string) string {
	if v := handlers[id]; v != "" {
		return v
	}
	if m := pleskHandler.FindStringSubmatch(id); m != nil {
		return m[1] + "." + m[2]
	}
	return ""
}

// Record is a record of a zone as Plesk's database keeps it: names with
// their final dot, an MX record's preference and an SRV record's
// priority, weight and port in opt, and TXT values without quotes.
type Record struct {
	Type, Host, Value, Opt string
}

// ZoneFile writes a zone Plesk keeps in its database as a zone file, for
// the shared zone parser to read like BIND's: a line a record, names made
// absolute, each line checked on its own so that one record that can't be
// read leaves the rest. Records left out come back as warnings.
func ZoneFile(name string, ttl uint32, recs []Record) ([]byte, []string) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	var b strings.Builder
	var warnings []string
	if ttl > 0 {
		fmt.Fprintf(&b, "$TTL %d\n", ttl)
	}
	for _, r := range recs {
		line, err := recordLine(name, r)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		if _, err := dns.NewRR(line); err != nil {
			warnings = append(warnings, fmt.Sprintf("the %s record of %s can't be read", strings.ToUpper(r.Type), hostOf(name, r.Host)))
			continue
		}
		b.WriteString(line + "\n")
	}
	return []byte(b.String()), warnings
}

// hostOf is a record's name made absolute: Plesk writes names with their
// final dot, and a relative one is within the zone.
func hostOf(zone, host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	switch {
	case host == "" || host == "@":
		return zone + "."
	case strings.HasSuffix(host, "."):
		return host
	case host == zone || strings.HasSuffix(host, "."+zone):
		return host + "."
	}
	return host + "." + zone + "."
}

// target is a name a record points at, made absolute.
func target(zone, v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if strings.HasSuffix(v, ".") {
		return v
	}
	if v == zone || strings.HasSuffix(v, "."+zone) || strings.Contains(v, ".") {
		return v + "."
	}
	return v + "." + zone + "."
}

var recordType = lazyregexp.New(`^[A-Z][A-Z0-9]{0,9}$`)

func recordLine(zone string, r Record) (string, error) {
	typ := strings.ToUpper(strings.TrimSpace(r.Type))
	host := hostOf(zone, r.Host)
	for _, s := range []string{r.Host, r.Value, r.Opt} {
		if !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) {
			return "", fmt.Errorf("the %s record of %s has a value of more than one line", typ, host)
		}
	}
	if !recordType.MatchString(typ) || strings.ContainsAny(host, " ;()\"\\") {
		return "", fmt.Errorf("the record of %s has a type or name that can't be read", host)
	}
	opt := strings.Join(strings.Fields(r.Opt), " ")
	val := strings.TrimSpace(r.Value)
	switch typ {
	case "A", "AAAA":
		return fmt.Sprintf("%s IN %s %s", host, typ, val), nil
	case "CNAME", "NS", "PTR", "DNAME":
		return fmt.Sprintf("%s IN %s %s", host, typ, target(zone, val)), nil
	case "MX":
		if opt == "" {
			opt = "10"
		}
		return fmt.Sprintf("%s IN MX %s %s", host, opt, target(zone, val)), nil
	case "SRV":
		if len(strings.Fields(opt)) != 3 {
			return "", fmt.Errorf("the SRV record of %s has no priority, weight and port", host)
		}
		return fmt.Sprintf("%s IN SRV %s %s", host, opt, target(zone, val)), nil
	case "TXT", "SPF":
		return fmt.Sprintf("%s IN TXT %s", host, txtStrings(val)), nil
	case "CAA":
		if len(strings.Fields(opt)) == 2 {
			return fmt.Sprintf("%s IN CAA %s %s", host, opt, quote(strings.Trim(val, `"`))), nil
		}
		return fmt.Sprintf("%s IN CAA %s", host, val), nil
	}
	if strings.ContainsAny(val, ";()\"") {
		return "", fmt.Errorf("the %s record of %s has a value that can't be read", typ, host)
	}
	return fmt.Sprintf("%s IN %s %s", host, typ, val), nil
}

// txtStrings writes a TXT value as quoted strings of up to 255 bytes.
func txtStrings(v string) string {
	if v == "" {
		return `""`
	}
	var parts []string
	for len(v) > 0 {
		n := min(len(v), 255)
		for n > 0 && !utf8.ValidString(v[:n]) {
			n--
		}
		if n == 0 {
			n = min(len(v), 255)
		}
		parts = append(parts, quote(v[:n]))
		v = v[n:]
	}
	return strings.Join(parts, " ")
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// ZoneTTL is a zone's default TTL in seconds from Plesk's value and the
// unit it is written in, such as 1 and 86400 for a day.
func ZoneTTL(value, unit int64) uint32 {
	if value <= 0 {
		return 86400
	}
	if unit <= 0 {
		unit = 1
	}
	if value > 2147483647/unit {
		return 86400
	}
	return uint32(value * unit)
}

// Certificate is what a certificate's PEM says.
type Certificate struct {
	Hosts    []string
	NotAfter time.Time
}

var hostWord = lazyregexp.New(`^(\*\.)?[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

// ParseCertificate reads the first certificate of a PEM text, as Plesk
// keeps a certificate in its database.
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
			h = strings.ToLower(strings.TrimSpace(h))
			if hostWord.MatchString(h) && len(h) <= 253 && !slices.Contains(hosts, h) {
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

// Password types Plesk keeps in its accounts table.
const (
	passwordPlain = "plain"
	passwordCrypt = "crypt"
	passwordSym   = "sym"
)

// ErrNoKey says a password Plesk keeps encrypted can't be read without
// the server's secret key.
var ErrNoKey = errors.New("the password is encrypted with Plesk's secret key, which wasn't read")

// SecretKey reads Plesk's secret key, /etc/psa/private/secret_key: the key
// itself, or the key written in hex or base64. A file read line by line
// gains a line break at its end when it had none, which the key itself
// doesn't have.
func SecretKey(data []byte) ([]byte, error) {
	// A key written in hex is told apart first: a key of random bytes is
	// hardly ever only hex digits.
	text := strings.TrimSpace(string(data))
	if k, err := hex.DecodeString(text); err == nil && (len(k) == 16 || len(k) == 32) {
		return k, nil
	}
	if (len(data) == 17 || len(data) == 33) && data[len(data)-1] == '\n' {
		data = data[:len(data)-1]
	}
	if len(data) == 16 || len(data) == 32 {
		return data, nil
	}
	if k, err := base64.StdEncoding.DecodeString(text); err == nil && (len(k) == 16 || len(k) == 32) {
		return k, nil
	}
	return nil, errors.New("the secret key Plesk keeps isn't 128 or 256 bits")
}

// Decrypt reads a password Plesk keeps encrypted with its secret key, as
// $AES-128-CBC$iv$ciphertext with both in base64 and the plain text padded
// as PKCS #7 has it.
func Decrypt(value string, key []byte) (string, error) {
	parts := strings.Split(value, "$")
	if len(parts) != 4 || parts[0] != "" || !strings.HasPrefix(parts[1], "AES-") || !strings.HasSuffix(parts[1], "-CBC") {
		return "", errors.New("the password isn't one Plesk encrypted")
	}
	if len(key) == 0 {
		return "", ErrNoKey
	}
	bits := strings.TrimSuffix(strings.TrimPrefix(parts[1], "AES-"), "-CBC")
	if bits != strconv.Itoa(len(key)*8) {
		return "", fmt.Errorf("the password is encrypted with AES-%s, and Plesk's secret key has %d bits", bits, len(key)*8)
	}
	iv, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil || len(iv) != aes.BlockSize {
		return "", errors.New("the encrypted password's IV can't be read")
	}
	data, err := base64.StdEncoding.DecodeString(parts[3])
	if err != nil || len(data) == 0 || len(data)%aes.BlockSize != 0 || len(data) > 4096 {
		return "", errors.New("the encrypted password can't be read")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, data)
	pad := int(plain[len(plain)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(plain) {
		return "", errors.New("the password doesn't decrypt with Plesk's secret key")
	}
	for _, c := range plain[len(plain)-pad:] {
		if int(c) != pad {
			return "", errors.New("the password doesn't decrypt with Plesk's secret key")
		}
	}
	plain = plain[:len(plain)-pad]
	if !utf8.Valid(plain) || bytes.ContainsFunc(plain, unicode.IsControl) {
		return "", errors.New("the password doesn't decrypt with Plesk's secret key")
	}
	return string(plain), nil
}

// Encrypt encrypts a password as Plesk keeps one, for the simulated
// servers of tests and development.
func Encrypt(plain string, key, iv []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	if len(iv) != aes.BlockSize {
		return "", errors.New("the IV needs 16 bytes")
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	data := append([]byte(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, data)
	return fmt.Sprintf("$AES-%d-CBC$%s$%s", len(key)*8, base64.StdEncoding.EncodeToString(iv), base64.StdEncoding.EncodeToString(out)), nil
}

// NativeHash is the hash MySQL's mysql_native_password keeps of a
// password, as mysql.user writes it.
func NativeHash(password string) string {
	first := sha1.Sum([]byte(password))
	second := sha1.Sum(first[:])
	return "*" + strings.ToUpper(hex.EncodeToString(second[:]))
}

// PostgresMD5 is the MD5 form PostgreSQL keeps of a role's password,
// salted with the role's name.
func PostgresMD5(user, password string) string {
	sum := md5.Sum([]byte(password + user))
	return "md5" + hex.EncodeToString(sum[:])
}

// ScramHash is the SCRAM-SHA-256 verifier PostgreSQL keeps of a password,
// as pg_authid writes it, for a salt and an iteration count.
func ScramHash(password string, salt []byte, iterations int) (string, error) {
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	mac := func(msg string) []byte {
		h := hmac.New(sha256.New, salted)
		h.Write([]byte(msg))
		return h.Sum(nil)
	}
	stored := sha256.Sum256(mac("Client Key"))
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, b64(salt), b64(stored[:]), b64(mac("Server Key"))), nil
}

// scramIterations is PostgreSQL's own default.
const scramIterations = 4096

// PostgresPassword is what PostgreSQL keeps of a role's password, made from
// the password Plesk keeps for it: SCRAM-SHA-256 with a salt of its own,
// which keeps working whatever the role is called here, for a password of
// ASCII alone, which PostgreSQL's SASLprep leaves as it is; and MD5, which
// hashes the bytes as they are but is salted with the role's name, for any
// other, which SASLprep would change first.
func PostgresPassword(role, password string) (string, error) {
	if !ascii(password) {
		return PostgresMD5(role, password), nil
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return ScramHash(password, salt, scramIterations)
}

// ascii reports whether s is of ASCII alone, which PostgreSQL hashes as it
// is, where it normalizes other characters with SASLprep first.
func ascii(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf })
}

// pgMajor is a PostgreSQL version's major release, as the version
// PostgreSQL says it runs names it: its first number from 10 on, such as
// 16 of 16.4 (Debian 16.4-1), and its first two before, such as 9.6 of
// 9.6.24; nothing for what isn't a version.
func pgMajor(v string) string {
	word, _, _ := strings.Cut(strings.TrimSpace(v), " ")
	parts := strings.Split(word, ".")
	major, err := strconv.Atoi(parts[0])
	switch {
	case err != nil || major <= 0 || major > 999:
		return ""
	case major >= 10:
		return strconv.Itoa(major)
	case len(parts) < 2:
		return ""
	}
	minor, err := strconv.Atoi(strings.TrimRightFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' }))
	if err != nil || minor < 0 || minor > 99 {
		return ""
	}
	return strconv.Itoa(major) + "." + strconv.Itoa(minor)
}

// maxWarning is how long a warning is kept, in characters, short of what
// an inventory takes.
const maxWarning = 900

// warningText makes a warning one line an inventory takes, whatever went
// into it from the source, such as a file's name or a line of it: valid
// UTF-8, each control character and line or paragraph separator a space,
// and cut short on a character's boundary.
func warningText(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxWarning {
		s = strings.TrimSpace(string([]rune(s)[:maxWarning])) + "…"
	}
	return s
}

// commandWords are the absolute paths a scheduled task's command names,
// cleaned, as its words, or parts of them, such as the file a redirection
// writes to or the value of an option.
func commandWords(command string) []string {
	var out []string
	words := strings.FieldsFunc(command, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(`'"<>|&;()=`+"`", r)
	})
	for _, w := range words {
		if path.IsAbs(w) {
			out = append(out, path.Clean(w))
		}
	}
	return out
}

// commandPaths are the paths below dir a scheduled task's command names.
func commandPaths(command, dir string) []string {
	var out []string
	for _, p := range commandWords(command) {
		if within(p, dir) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// planLimits are the limits of Plesk's service plans that plans here
// have, by the meter each caps: Plesk writes sizes in bytes and -1 for
// what has no limit.
var planLimits = map[string]string{
	"disk_space": "web.disk",
	"max_box":    "mail.mailboxes",
	"max_db":     "databases.databases",
}

// PlanLimits turns the limits of a service plan into a plan's, by meter:
// its sites are its domains and its subdomains together.
func PlanLimits(elements map[string]string) map[string]int64 {
	out := map[string]int64{}
	num := func(k string) (int64, bool) {
		n, err := strconv.ParseInt(strings.TrimSpace(elements[k]), 10, 64)
		return n, err == nil && n > 0
	}
	for element, meter := range planLimits {
		if n, ok := num(element); ok {
			out[meter] = n
		}
	}
	sites, ok := num("max_site")
	subs, subOK := num("max_subdom")
	unlimitedSubs := strings.TrimSpace(elements["max_subdom"]) == "-1"
	if ok && !unlimitedSubs {
		if subOK {
			sites += subs
		}
		out["web.sites"] = sites
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// CatchAll reads where a domain's mail to addresses nobody has goes, as
// Plesk keeps it: catch:address forwards it there, and bounce: and reject
// refuse it.
func CatchAll(param string) string {
	addr, ok := strings.CutPrefix(strings.TrimSpace(param), "catch:")
	addr = strings.ToLower(strings.TrimSpace(addr))
	if !ok || !capabilities.ValidEmail(addr) {
		return ""
	}
	return addr
}

// CatchAlls reads each domain's catch-all from rows of its ID, a parameter
// and its value: nonexist_mail, which is catch:address, or catch with the
// address in catch_addr, when the mail goes on there, and catch_addr. A
// parameter in a later row says what one of its domain did before. lost
// are the domains whose mail is caught for no address that can be read.
func CatchAlls(rows [][]string) (addrs map[int64]string, lost map[int64]bool) {
	type params struct{ mode, addr string }
	by := map[int64]*params{}
	for _, r := range rows {
		id := num(r[0])
		p := by[id]
		if p == nil {
			p = &params{}
			by[id] = p
		}
		switch strings.TrimSpace(r[1]) {
		case "nonexist_mail":
			p.mode = strings.TrimSpace(r[2])
		case "catch_addr":
			p.addr = strings.ToLower(strings.TrimSpace(r[2]))
		}
	}
	addrs, lost = map[int64]string{}, map[int64]bool{}
	for id, p := range by {
		switch {
		case CatchAll(p.mode) != "":
			addrs[id] = CatchAll(p.mode)
		case strings.EqualFold(p.mode, "catch") && capabilities.ValidEmail(p.addr):
			addrs[id] = p.addr
		case strings.EqualFold(p.mode, "catch") || strings.HasPrefix(strings.ToLower(p.mode), "catch:"):
			lost[id] = true
		}
	}
	return addrs, lost
}

var wpDBName = lazyregexp.New(`define\(\s*['"]DB_NAME['"]\s*,\s*['"]([A-Za-z0-9_$-]{1,64})['"]\s*\)`)

// WordPressDatabase finds the database a wp-config.php names.
func WordPressDatabase(data []byte) string {
	if m := wpDBName.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	return ""
}

// privilegeColumns are the privilege columns of mysql.db, in the order
// the grants query selects them, by the names GRANT gives them.
var privilegeColumns = []string{
	"SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "GRANT OPTION", "REFERENCES", "INDEX", "ALTER",
	"CREATE TEMPORARY TABLES", "LOCK TABLES", "CREATE VIEW", "SHOW VIEW", "CREATE ROUTINE", "ALTER ROUTINE",
	"EXECUTE", "EVENT", "TRIGGER",
}

// Privileges reads the privilege columns of a row of mysql.db: ALL when
// every one but GRANT OPTION is granted, and the ones granted otherwise.
func Privileges(cols []string) []string {
	var out []string
	all := len(cols) == len(privilegeColumns)
	for i, c := range cols {
		if i >= len(privilegeColumns) {
			break
		}
		granted := strings.EqualFold(c, "Y")
		switch {
		case privilegeColumns[i] == "GRANT OPTION":
		case granted:
			out = append(out, privilegeColumns[i])
		default:
			all = false
		}
	}
	if all {
		return []string{"ALL"}
	}
	return out
}

// unescapeDB reads a database name as mysql.db writes it, with _ and %
// escaped by a backslash; ok is false for a name with a wildcard.
func unescapeDB(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i++
			b.WriteByte(s[i])
			continue
		}
		if c == '%' {
			return "", false
		}
		b.WriteByte(c)
	}
	return b.String(), true
}

// ParseShadow reads what getent shadow printed: each user's password hash,
// by user, leaving out locked and empty ones.
func ParseShadow(data []byte) map[string]string {
	out := map[string]string{}
	sc := lines(data)
	for sc.Scan() {
		f := strings.Split(sc.Text(), ":")
		if len(f) < 2 || f[0] == "" || f[1] == "" || strings.HasPrefix(f[1], "!") || strings.HasPrefix(f[1], "*") {
			continue
		}
		out[f[0]] = f[1]
	}
	return out
}

// oneLine is s as one line of up to n characters an item's title or a
// name takes: valid UTF-8, with a space for each run of control characters
// and line or paragraph separators.
func oneLine(s string, n int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }), " ")
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return strings.TrimSpace(s)
}

// flag reads Plesk's true and false columns.
func flag(s string) bool { return strings.EqualFold(strings.TrimSpace(s), "true") }

// num reads a number Plesk's database printed, zero when it isn't one.
func num(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return n
}
