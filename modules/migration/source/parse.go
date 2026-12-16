package source

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// maxLine bounds a line the parsers read; longer lines are skipped.
const maxLine = 1 << 20

func lines(data []byte) *bufio.Scanner {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	return sc
}

// ParseTSV reads what mysql --batch --skip-column-names prints: a row a
// line, columns apart by tabs, with tabs, line breaks, backslashes and NUL
// in values escaped as \t, \n, \\ and \0. Rows without the columns asked
// for are left out. A NULL value reads as the empty string, as NULL is
// printed and no value of the queries the importers make is the word NULL.
func ParseTSV(data []byte, columns int) [][]string {
	var rows [][]string
	sc := lines(data)
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" && columns > 1 {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != columns {
			continue
		}
		for i, f := range fields {
			if f == "NULL" {
				fields[i] = ""
				continue
			}
			fields[i] = unescapeTSV(f)
		}
		rows = append(rows, fields)
	}
	return rows
}

func unescapeTSV(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case '0':
			b.WriteByte(0)
		case 'b':
			b.WriteByte('\b')
		case 'Z':
			b.WriteByte(26)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// Int reads a number a query printed, zero when it isn't one.
func Int(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// ParseFind0 reads what find -print0 printed.
func ParseFind0(data []byte) []string {
	var out []string
	for p := range bytes.SplitSeq(data, []byte{0}) {
		if s := string(p); s != "" && utf8.ValidString(s) && strings.HasPrefix(s, "/") && !strings.ContainsFunc(s, unicode.IsControl) {
			out = append(out, s)
		}
	}
	return out
}

// ParseDu reads what du -sb printed: a size and a path a line.
func ParseDu(data []byte) map[string]int64 {
	out := map[string]int64{}
	sc := lines(data)
	for sc.Scan() {
		size, p, ok := strings.Cut(sc.Text(), "\t")
		if !ok || !strings.HasPrefix(p, "/") {
			continue
		}
		if n, err := strconv.ParseInt(size, 10, 64); err == nil && n >= 0 {
			out[p] = n
		}
	}
	return out
}

// CronEntry is a line of a crontab that runs something.
type CronEntry struct {
	// Schedule is the five fields of the line, the shortcuts written out.
	Schedule string
	Command  string
	// Line is the line's number, for warnings.
	Line int
}

// cronShortcuts are crontab's shortcuts, as five fields.
var cronShortcuts = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *", "@weekly": "0 0 * * 0",
	"@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var cronField = lazyregexp.New(`^[0-9A-Za-z*/,-]+$`)

// ParseCrontab reads a user's crontab: the jobs it runs, and the lines it
// can't bring over, such as @reboot and those relying on the variables it
// sets, as warnings.
func ParseCrontab(data []byte) (jobs []CronEntry, warnings []string) {
	sc := lines(data)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(strings.TrimSuffix(sc.Text(), "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.ContainsFunc(line, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) || !utf8.ValidString(line) {
			warnings = append(warnings, fmt.Sprintf("line %d has characters a job can't run with", n))
			continue
		}
		if k, _, ok := strings.Cut(line, "="); ok && !strings.ContainsAny(k, " \t*") {
			warnings = append(warnings, fmt.Sprintf("line %d sets %s, which the jobs don't get here", n, k))
			continue
		}
		if strings.HasPrefix(line, "@") {
			macro, rest, _ := strings.Cut(line, " ")
			sched, ok := cronShortcuts[macro]
			cmd := strings.TrimSpace(rest)
			if !ok || cmd == "" {
				warnings = append(warnings, fmt.Sprintf("line %d runs at %s, which has no schedule here", n, macro))
				continue
			}
			jobs = append(jobs, CronEntry{Schedule: sched, Command: cmd, Line: n})
			continue
		}
		f := strings.Fields(line)
		if len(f) < 6 {
			warnings = append(warnings, fmt.Sprintf("line %d isn't a job", n))
			continue
		}
		ok := true
		for _, x := range f[:5] {
			if !cronField.MatchString(x) {
				ok = false
			}
		}
		if !ok {
			warnings = append(warnings, fmt.Sprintf("line %d has a schedule that can't be read", n))
			continue
		}
		cmd := strings.TrimSpace(cutFields(line, 5))
		if cmd == "" {
			warnings = append(warnings, fmt.Sprintf("line %d runs nothing", n))
			continue
		}
		jobs = append(jobs, CronEntry{Schedule: strings.Join(f[:5], " "), Command: cmd, Line: n})
	}
	return jobs, warnings
}

// cutFields returns what follows the first n fields of a line.
func cutFields(line string, n int) string {
	rest := line
	for range n {
		rest = strings.TrimLeft(rest, " \t")
		i := strings.IndexAny(rest, " \t")
		if i < 0 {
			return ""
		}
		rest = rest[i:]
	}
	return rest
}

// Hash schemes Dovecot names, by the prefix crypt writes.
var cryptSchemes = []struct{ prefix, scheme string }{
	{"$6$", "SHA512-CRYPT"},
	{"$5$", "SHA256-CRYPT"},
	{"$2y$", "BLF-CRYPT"},
	{"$2b$", "BLF-CRYPT"},
	{"$2a$", "BLF-CRYPT"},
	{"$1$", "MD5-CRYPT"},
	{"$argon2id$", "ARGON2ID"},
	{"$argon2i$", "ARGON2I"},
}

var (
	// \S alone would take control characters, such as a NUL, which have
	// no place in a hash and would end up in the passwd file.
	schemePrefix = lazyregexp.New(`^\{[A-Z0-9.-]{2,32}\}[^\s\x00-\x1f\x7f]+$`)
	plainHash    = lazyregexp.New(`^[\x21-\x7e]{8,512}$`)
)

// ErrUnknownHash says a password hash's scheme can't be told, so its
// owner sets a new password.
var ErrUnknownHash = errors.New("the password hash's scheme isn't one Racksail knows")

// PasswordHash writes a password hash read on a source as {SCHEME}hash, the
// way Dovecot writes them and archives keep them: crypt hashes by their
// prefix, and hashes that name their scheme as they are.
func PasswordHash(h string) (string, error) {
	h = strings.TrimSpace(h)
	if !plainHash.MatchString(h) && !schemePrefix.MatchString(h) {
		return "", ErrUnknownHash
	}
	if schemePrefix.MatchString(h) {
		return h, nil
	}
	for _, c := range cryptSchemes {
		if strings.HasPrefix(h, c.prefix) {
			return "{" + c.scheme + "}" + h, nil
		}
	}
	return "", ErrUnknownHash
}

var mysqlNative = lazyregexp.New(`^\*[0-9A-F]{40}$`)

// DatabaseHash checks a MySQL or MariaDB user's hash as mysql.user keeps
// it, which the databases module takes in the engine's own form.
func DatabaseHash(h string) (string, bool) {
	h = strings.TrimSpace(h)
	if mysqlNative.MatchString(strings.ToUpper(h)) {
		return strings.ToUpper(h), true
	}
	return "", false
}

var firstTwoNumbers = lazyregexp.New(`^([0-9]{1,3}\.[0-9]{1,3})(?:[^0-9]|$)`)

// MajorMinor keeps the first two numbers of the version a database server
// or its dump names, such as 10.11 of 10.11.6-MariaDB, and is empty when it
// doesn't start with two.
func MajorMinor(version string) string {
	if m := firstTwoNumbers.FindStringSubmatch(version); m != nil {
		return m[1]
	}
	return ""
}

// HashInPassword reports whether a MySQL or MariaDB server of the version
// SELECT VERSION() answers with keeps a password's hash in mysql.user's
// Password column, as MariaDB before 10.4 and MySQL before 5.7 do, with
// authentication_string only for other plugins. One whose version doesn't
// read as one counts as a later server, which on MySQL has no Password
// column to ask for.
func HashInPassword(version string) bool {
	parts := strings.SplitN(strings.TrimSpace(version), ".", 3)
	if len(parts) < 2 {
		return false
	}
	x, err := strconv.Atoi(parts[0])
	y, err2 := strconv.Atoi(strings.TrimRightFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' }))
	if err != nil || err2 != nil {
		return false
	}
	before := 5*100 + 7
	if strings.Contains(strings.ToLower(version), "mariadb") {
		before = 10*100 + 4
	}
	return x*100+y < before
}

var (
	postgresSCRAM = lazyregexp.New(`^SCRAM-SHA-256\$[0-9]{1,7}:[A-Za-z0-9+/]{4,88}={0,2}\$[A-Za-z0-9+/]{4,88}={0,2}:[A-Za-z0-9+/]{4,88}={0,2}$`)
	postgresMD5   = lazyregexp.New(`^md5[0-9a-f]{32}$`)
)

// PostgresHash checks a PostgreSQL role's password as pg_authid keeps it,
// SCRAM-SHA-256 or MD5, which the databases module takes in that form.
func PostgresHash(h string) (string, bool) {
	h = strings.TrimSpace(h)
	if postgresSCRAM.MatchString(h) || postgresMD5.MatchString(h) {
		return h, true
	}
	return "", false
}

// MailHash hashes a password people typed for a mailbox, rather than one
// read as a hash, with Argon2id as the panel hashes its own, in the
// {ARGON2ID} form archives carry, so the mailbox keeps it.
func MailHash(ctx context.Context, password string) (string, error) {
	h, err := auth.HashPassword(ctx, password)
	if err != nil {
		return "", err
	}
	return "{ARGON2ID}" + h, nil
}
