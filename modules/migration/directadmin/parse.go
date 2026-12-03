package directadmin

import (
	"crypto/x509"
	"encoding/pem"
	"math"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// lines splits a file DirectAdmin keeps into its lines, without their
// line ends.
func lines(data []byte) []string {
	out := strings.Split(string(data), "\n")
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

// text is s as valid UTF-8: as it is when it is, and otherwise with each
// byte that isn't part of a character read as Latin-1, which older
// servers wrote names and messages in.
func text(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			r = rune(s[0])
		}
		b.WriteRune(r)
		s = s[n:]
	}
	return b.String()
}

// plain is s as text with each control character, tabs and line breaks
// among them, a space.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text(s))
}

// oneLine is s as one line of up to n characters, its runs of spaces one
// space.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(plain(s)), " ")
	if r := []rune(s); len(r) > n {
		s = strings.TrimSpace(string(r[:n]))
	}
	return s
}

// prose is s as text whose only control characters are line breaks and
// tabs, as an automatic reply's message is kept.
func prose(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return -1
		}
		return r
	}, text(s))
}

// ParseConf reads one of the key=value files DirectAdmin keeps its
// settings in, such as user.conf, domain.conf and reseller.conf. A key
// given twice keeps its last value, as DirectAdmin reads them.
func ParseConf(data []byte) map[string]string {
	out := map[string]string{}
	for _, line := range lines(data) {
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" || strings.HasPrefix(k, "#") {
			continue
		}
		out[k] = strings.TrimSpace(v)
	}
	return out
}

// ParseValues reads the a=1&b=2 values DirectAdmin keeps on one line,
// URL-encoded, such as an FTP user's or a database user's. A part that
// isn't encoded as it should be is kept as written.
func ParseValues(s string) map[string]string {
	out := map[string]string{}
	for pair := range strings.SplitSeq(strings.TrimSpace(s), "&") {
		k, v, _ := strings.Cut(pair, "=")
		if k = unescape(k); k != "" {
			out[k] = unescape(v)
		}
	}
	return out
}

func unescape(s string) string {
	if u, err := url.QueryUnescape(s); err == nil {
		return u
	}
	return s
}

// Limit reads one of user.conf's limits, in its own unit: a number, a
// fraction rounding up, or unlimited, which is none.
func Limit(v string) (int64, bool) {
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, "unlimited") {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || f < 0 || f > 1<<40 {
		return 0, false
	}
	return int64(math.Ceil(f)), true
}

// on reads one of DirectAdmin's switches, ON or yes.
func on(v string) bool {
	v = strings.TrimSpace(v)
	return strings.EqualFold(v, "on") || strings.EqualFold(v, "yes") || v == "1"
}

// validDomain reports whether d is a domain a site, a zone or a mail
// domain can be called.
func validDomain(d string) bool {
	return strings.Contains(d, ".") && !strings.HasPrefix(d, "*") && capabilities.ValidDNSName(d)
}

// Pointer is one of a domain's pointers: another domain that answers for
// it, serving its site as an alias or redirecting to it.
type Pointer struct {
	Domain string
	Alias  bool
}

// ParsePointers reads a domain's domain.pointers: a pointer on each line,
// with type=alias or type=pointer after an =, or alias or pointer alone,
// as older versions write it. One that says neither redirects.
func ParsePointers(data []byte) []Pointer {
	var out []Pointer
	seen := map[string]bool{}
	for _, line := range lines(data) {
		name, rest, _ := strings.Cut(line, "=")
		name = strings.ToLower(strings.TrimSpace(name))
		if !validDomain(name) || seen[name] {
			continue
		}
		seen[name] = true
		kind := rest
		if t, ok := ParseValues(rest)["type"]; ok {
			kind = t
		}
		out = append(out, Pointer{Domain: name, Alias: strings.EqualFold(strings.TrimSpace(kind), "alias")})
	}
	return out
}

// ParsePackages reads a reseller's packages.list: the name of a package
// it sells on each line, whose settings are in packages/<name>.pkg beside
// it, up to max of them. A name that couldn't be a file's is left out.
func ParsePackages(data []byte, max int) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range lines(data) {
		if len(out) >= max {
			break
		}
		name := strings.TrimSpace(line)
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// ParseSubdomains reads a domain's subdomain.list: a subdomain's name
// below the domain on each line, such as blog for blog.example.com.
func ParseSubdomains(data []byte, domain string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range lines(data) {
		label := strings.ToLower(strings.TrimSpace(line))
		if label == "" || seen[label] || strings.ContainsAny(label, "/*") || strings.HasPrefix(label, ".") || !validDomain(label+"."+domain) {
			continue
		}
		seen[label] = true
		out = append(out, label)
	}
	return out
}

// FTPUser is an FTP user of a domain's ftp.passwd.
type FTPUser struct {
	// Login is what the user signs in as, user@domain.
	Login string
	Hash  string
	// Path is the directory it is kept to on the old server.
	Path string
	// Type is DirectAdmin's: system for the account's own login, domain,
	// user or custom.
	Type string
}

// ParseFTP reads a domain's ftp.passwd: a user on each line, then an =
// and its password hash, directory and type as encoded values. Users
// sign in as user@domain.
func ParseFTP(data []byte, domain string) []FTPUser {
	var out []FTPUser
	for _, line := range lines(data) {
		name, rest, ok := strings.Cut(line, "=")
		name = strings.ToLower(strings.TrimSpace(name))
		if !ok || name == "" || strings.HasPrefix(name, "#") {
			continue
		}
		v := ParseValues(rest)
		login := name
		if !strings.Contains(login, "@") {
			login += "@" + domain
		}
		u := FTPUser{Login: login, Hash: strings.TrimSpace(v["passwd"]), Type: strings.ToLower(v["type"])}
		if p := strings.TrimSpace(v["path"]); p != "" {
			u.Path = path.Clean(p)
		}
		out = append(out, u)
	}
	return out
}

// MailUser is a mailbox of a domain's email/passwd, by its local part.
type MailUser struct {
	User string
	Hash string
}

// ParseMailPasswd reads a domain's email/passwd: a mailbox on each line
// as user:hash, which newer versions follow with Dovecot's other fields.
func ParseMailPasswd(data []byte) []MailUser {
	var out []MailUser
	seen := map[string]bool{}
	for _, line := range lines(data) {
		user, rest, ok := strings.Cut(line, ":")
		user = strings.ToLower(strings.TrimSpace(user))
		if !ok || seen[user] || !localPart(user) {
			continue
		}
		hash, _, _ := strings.Cut(rest, ":")
		seen[user] = true
		out = append(out, MailUser{User: user, Hash: strings.TrimSpace(hash)})
	}
	return out
}

// localPart reports whether s can be the part of an address before its @.
func localPart(s string) bool {
	return s != "" && !strings.Contains(s, "@") && capabilities.ValidEmail(s+"@example.com")
}

// ParseQuota reads a domain's email/quota: a mailbox's quota in bytes on
// each line as user:bytes, 0 for none.
func ParseQuota(data []byte) map[string]int64 {
	out := map[string]int64{}
	for _, line := range lines(data) {
		user, v, ok := strings.Cut(line, ":")
		user = strings.ToLower(strings.TrimSpace(user))
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); ok && err == nil && n > 0 && localPart(user) {
			out[user] = n
		}
	}
	return out
}

// Alias is a line of a domain's email/aliases: mail to Name, or to any
// address of the domain no mailbox or alias has when Name is *, goes on to
// each of To as written: addresses, local names, pipes, files, or :fail:
// and :blackhole:, which refuse and drop it.
type Alias struct {
	Name string
	To   []string
}

// ParseAliases reads a domain's email/aliases, as Exim reads it: name:
// and its destinations separated by commas, a line that starts with a
// space carrying on the one before.
func ParseAliases(data []byte) []Alias {
	var out []Alias
	for _, line := range lines(data) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(out) > 0 {
				out[len(out)-1].To = append(out[len(out)-1].To, destinations(trimmed)...)
			}
			continue
		}
		name, rest, ok := strings.Cut(line, ":")
		name = strings.ToLower(strings.TrimSpace(name))
		if !ok || (name != "*" && !localPart(name)) {
			continue
		}
		out = append(out, Alias{Name: name, To: destinations(rest)})
	}
	return out
}

func destinations(s string) []string {
	var out []string
	for part := range strings.SplitSeq(s, ",") {
		if p := strings.Trim(strings.TrimSpace(part), `"`); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// UserValues is a line of a domain's email/autoresponder.conf or
// email/vacation.conf: the mailbox it is for, by its local part, and its
// settings.
type UserValues struct {
	User   string
	Values map[string]string
}

// ParseUserValues reads a domain's email/autoresponder.conf or
// email/vacation.conf: a mailbox's local part on each line, then a colon
// and its settings as encoded values.
func ParseUserValues(data []byte) []UserValues {
	var out []UserValues
	seen := map[string]bool{}
	for _, line := range lines(data) {
		user, rest, _ := strings.Cut(line, ":")
		user = strings.ToLower(strings.TrimSpace(user))
		if !localPart(user) || seen[user] {
			continue
		}
		seen[user] = true
		out = append(out, UserValues{User: user, Values: ParseValues(rest)})
	}
	return out
}

var headerLine = lazyregexp.New(`^[A-Za-z][A-Za-z0-9-]{0,63}:`)

// ParseReply reads an automatic reply's message, email/reply/<user>.msg:
// its text, after the headers it starts with when it has them, of which
// Subject is the reply's subject.
func ParseReply(data []byte) (subject, body string) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	head, rest, ok := strings.Cut(text, "\n\n")
	if !ok || head == "" {
		return "", strings.TrimSpace(text)
	}
	var subj string
	for _, l := range strings.Split(head, "\n") {
		if !headerLine.MatchString(l) && !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t") {
			return "", strings.TrimSpace(text)
		}
		if k, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(k, "subject") {
			subj = strings.TrimSpace(v)
		}
	}
	return subj, strings.TrimSpace(rest)
}

// dayParts are when vacation.conf's morning, afternoon and evening start.
var dayParts = map[string]int{"morning": 6, "afternoon": 12, "evening": 18}

// VacationTimes reads when a vacation message of email/vacation.conf
// replies: from its start to its end, each by year, month, day and part
// of the day, or as a Unix time, which newer versions write.
func VacationTimes(v map[string]string) (start, end time.Time) {
	return vacationTime(v, "start"), vacationTime(v, "end")
}

func vacationTime(v map[string]string, which string) time.Time {
	if n, err := strconv.ParseInt(v[which+"time"], 10, 64); err == nil && n > 1e8 && n < 1e11 {
		return time.Unix(n, 0).UTC()
	}
	y, errY := strconv.Atoi(v[which+"year"])
	m, errM := strconv.Atoi(v[which+"month"])
	d, errD := strconv.Atoi(v[which+"day"])
	if errY != nil || errM != nil || errD != nil || y < 1971 || y > 2999 || m < 1 || m > 12 || d < 1 || d > 31 {
		return time.Time{}
	}
	return time.Date(y, time.Month(m), d, dayParts[strings.ToLower(v[which+"time"])], 0, 0, 0, time.UTC)
}

// DatabaseConf is what a database's .conf in a backup says: the hosts its
// users connect from, its character set and collation, and its users with
// their password hashes and privileges.
type DatabaseConf struct {
	Hosts     []string
	Charset   string
	Collation string
	Users     []DatabaseUser
}

// DatabaseUser is a user of a database's .conf.
type DatabaseUser struct {
	Name       string
	Hash       string
	Privileges []string
}

// privilegeKeys are the privileges a database user's line sets, as
// mysql.db's columns, and their names.
var privilegeKeys = []struct{ key, name string }{
	{"select_priv", "SELECT"}, {"insert_priv", "INSERT"}, {"update_priv", "UPDATE"}, {"delete_priv", "DELETE"},
	{"create_priv", "CREATE"}, {"drop_priv", "DROP"}, {"references_priv", "REFERENCES"}, {"index_priv", "INDEX"},
	{"alter_priv", "ALTER"}, {"create_tmp_table_priv", "CREATE TEMPORARY TABLES"}, {"lock_tables_priv", "LOCK TABLES"},
	{"create_view_priv", "CREATE VIEW"}, {"show_view_priv", "SHOW VIEW"}, {"create_routine_priv", "CREATE ROUTINE"},
	{"alter_routine_priv", "ALTER ROUTINE"}, {"execute_priv", "EXECUTE"}, {"event_priv", "EVENT"}, {"trigger_priv", "TRIGGER"},
}

// ParseDatabaseConf reads a database's .conf of a backup: accesshosts and
// db_collation, each as encoded values, and a line for each user, its
// name, then an = and its privileges and password hash as encoded values.
func ParseDatabaseConf(data []byte) DatabaseConf {
	var c DatabaseConf
	for _, line := range lines(data) {
		key, rest, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			continue
		}
		switch key {
		case "accesshosts":
			v := ParseValues(rest)
			nums := make([]string, 0, len(v))
			for k := range v {
				nums = append(nums, k)
			}
			sort.Slice(nums, func(i, j int) bool {
				a, _ := strconv.Atoi(nums[i])
				b, _ := strconv.Atoi(nums[j])
				return a < b
			})
			seen := map[string]bool{}
			for _, h := range c.Hosts {
				seen[h] = true
			}
			for _, k := range nums {
				if h := strings.TrimSpace(v[k]); h != "" && !seen[h] {
					seen[h] = true
					c.Hosts = append(c.Hosts, h)
				}
			}
		case "db_collation":
			v := lowerKeys(ParseValues(rest))
			c.Charset = first(v["default_character_set_name"], v["character_set_name"])
			c.Collation = first(v["default_collation_name"], v["collation_name"])
		default:
			v := lowerKeys(ParseValues(rest))
			u := DatabaseUser{Name: key, Hash: first(v["passwd"], v["authentication_string"], v["password"])}
			all := true
			for _, p := range privilegeKeys {
				if on(v[p.key]) || strings.EqualFold(v[p.key], "y") {
					u.Privileges = append(u.Privileges, p.name)
				} else {
					all = false
				}
			}
			if u.Hash == "" && len(u.Privileges) == 0 {
				continue
			}
			if all {
				u.Privileges = []string{"ALL"}
			}
			c.Users = append(c.Users, u)
		}
	}
	return c
}

func lowerKeys(v map[string]string) map[string]string {
	out := make(map[string]string, len(v))
	for k, x := range v {
		out[strings.ToLower(k)] = x
	}
	return out
}

func first(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// Crontab turns a backup's crontab.conf, whose lines DirectAdmin numbers
// as 1=<job> beside its MAILTO=, PATH= and SHELL= settings, into the
// lines of a crontab.
func Crontab(data []byte) []byte {
	var b strings.Builder
	for _, line := range lines(data) {
		if k, v, ok := strings.Cut(line, "="); ok && digits(strings.TrimSpace(k)) {
			line = v
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// EngineOf tells the engine databases ran on from their collations:
// MySQL for MySQL 8's 0900 collations, which MariaDB doesn't have, and
// MariaDB otherwise, which DirectAdmin installs unless told to install
// MySQL.
func EngineOf(collations []string) string {
	for _, c := range collations {
		if strings.Contains(strings.ToLower(c), "_0900_") {
			return "mysql"
		}
	}
	return "mariadb"
}

var phpVersion = lazyregexp.New(`^[0-9]{1,2}\.[0-9]{1,2}$`)

// ParsePHPVersions reads the PHP versions of the old server's slots, in
// order, separated by commas, or by spaces alone, such as 8.3, 8.1; a slot
// left empty, as in 8.3,,7.4, has none.
func ParsePHPVersions(s string) ([]string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, true
	}
	parts := strings.Fields(s)
	if strings.Contains(s, ",") {
		parts = strings.Split(s, ",")
	}
	if len(parts) > 10 {
		return nil, false
	}
	out := make([]string, len(parts))
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && !phpVersion.MatchString(p) {
			return nil, false
		}
		out[i] = p
	}
	return out, true
}

// Certificate is what a certificate's PEM says.
type Certificate struct {
	Hosts    []string
	NotAfter time.Time
}

// ParseCertificate reads the first certificate of a PEM file.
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
		seen := map[string]bool{}
		for _, h := range c.DNSNames {
			if h = strings.ToLower(h); !seen[h] && capabilities.ValidDNSName(h) {
				seen[h] = true
				hosts = append(hosts, h)
			}
		}
		if h := strings.ToLower(c.Subject.CommonName); len(hosts) == 0 && capabilities.ValidDNSName(h) {
			hosts = append(hosts, h)
		}
		if len(hosts) == 0 || len(hosts) > 100 {
			return Certificate{}, false
		}
		return Certificate{Hosts: hosts, NotAfter: c.NotAfter.UTC()}, true
	}
	return Certificate{}, false
}

// covers reports whether a certificate is for a name, by itself or by a
// wildcard one level up.
func (c Certificate) covers(name string) bool {
	for _, h := range c.Hosts {
		if h == name {
			return true
		}
		if rest, ok := strings.CutPrefix(h, "*."); ok {
			if _, parent, found := strings.Cut(name, "."); found && parent == rest {
				return true
			}
		}
	}
	return false
}

var wpDBName = lazyregexp.New(`define\(\s*['"]DB_NAME['"]\s*,\s*['"]([A-Za-z0-9_$-]{1,64})['"]\s*\)`)

// WordPressDatabase finds the database a wp-config.php names.
func WordPressDatabase(data []byte) string {
	if m := wpDBName.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	return ""
}
