package cpanel

import (
	"bufio"
	"bytes"
	"crypto"
	"crypto/x509"
	"encoding/json"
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

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// The files a cpmove archive keeps are the account's own files on the
// cPanel server, copied as they were, so the same parsers read both.

// maxParsed bounds a file a parser reads; what cPanel writes for one
// account is far smaller.
const maxParsed = 4 << 20

// lines splits data into lines, a long one cut rather than stopping the
// scan.
func lines(data []byte) []string {
	if len(data) > maxParsed {
		data = data[:maxParsed]
	}
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		out = append(out, strings.TrimRight(sc.Text(), "\r"))
	}
	return out
}

// UserFile is what cPanel's file of an account says, as cp/<user> keeps
// it in a cpmove archive and /var/cpanel/users/<user> on the server: lines
// of KEY=value.
type UserFile struct {
	User   string
	Domain string
	// Domains are the account's other domains, from its DNS1, DNS2 and on.
	Domains []string
	Plan    string
	Email   string
	Owner   string
	IP      string
	// Limits are the plan's, by cPanel's names such as MAXPOP; unlimited
	// ones are left out.
	Limits    map[string]int64
	Suspended bool
}

var limitKeys = []string{"MAXPOP", "MAXSQL", "MAXSUB", "MAXADDON", "MAXPARK", "MAXFTP", "BWLIMIT", "MAXLST"}

// ParseUserFile reads cPanel's file of an account.
func ParseUserFile(data []byte) UserFile {
	u := UserFile{Limits: map[string]int64{}}
	type numbered struct {
		n int
		d string
	}
	var others []numbered
	for _, line := range lines(data) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case k == "USER":
			u.User = v
		case k == "DNS":
			u.Domain = strings.ToLower(v)
		case strings.HasPrefix(k, "DNS"):
			if n, err := strconv.Atoi(k[3:]); err == nil && v != "" {
				others = append(others, numbered{n, strings.ToLower(v)})
			}
		case k == "PLAN":
			u.Plan = v
		case k == "CONTACTEMAIL":
			u.Email = v
		case k == "OWNER":
			u.Owner = v
		case k == "IP":
			u.IP = v
		case k == "SUSPENDED":
			u.Suspended = v == "1"
		case slices.Contains(limitKeys, k):
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				u.Limits[k] = n
			}
		}
	}
	slices.SortFunc(others, func(a, b numbered) int { return a.n - b.n })
	for _, o := range others {
		if !slices.Contains(u.Domains, o.d) && o.d != u.Domain {
			u.Domains = append(u.Domains, o.d)
		}
	}
	return u
}

// Main is what cPanel's userdata says of an account's domains, as
// userdata/main keeps it: the main domain, the addon domains with the
// subdomain each is served as, the parked domains and the subdomains.
type Main struct {
	MainDomain string
	Addons     map[string]string
	Parked     []string
	Subdomains []string
}

// ParseMain reads userdata/main, which is YAML.
func ParseMain(data []byte) (Main, error) {
	var raw struct {
		MainDomain string            `yaml:"main_domain"`
		Addons     map[string]string `yaml:"addon_domains"`
		Parked     []string          `yaml:"parked_domains"`
		Subdomains []string          `yaml:"sub_domains"`
	}
	if len(data) > maxParsed {
		return Main{}, errors.New("userdata/main is larger than cPanel writes one")
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return Main{}, fmt.Errorf("userdata/main isn't the YAML cPanel writes: %w", err)
	}
	m := Main{MainDomain: strings.ToLower(raw.MainDomain), Addons: map[string]string{}}
	for a, sub := range raw.Addons {
		m.Addons[strings.ToLower(a)] = strings.ToLower(sub)
	}
	for _, p := range raw.Parked {
		m.Parked = append(m.Parked, strings.ToLower(p))
	}
	for _, s := range raw.Subdomains {
		m.Subdomains = append(m.Subdomains, strings.ToLower(s))
	}
	slices.Sort(m.Parked)
	slices.Sort(m.Subdomains)
	return m, nil
}

// Vhost is what cPanel's userdata says of one domain's virtual host, as
// userdata/<domain> keeps it.
type Vhost struct {
	ServerName   string
	Aliases      []string
	DocumentRoot string
	Home         string
	User         string
	// PHP is the version its MultiPHP setting names, such as 8.1 for
	// ea-php81; empty when it inherits the server's.
	PHP string
}

// ParseVhost reads userdata/<domain>, which is YAML.
func ParseVhost(data []byte) (Vhost, error) {
	var raw struct {
		ServerName   string `yaml:"servername"`
		ServerAlias  string `yaml:"serveralias"`
		DocumentRoot string `yaml:"documentroot"`
		Home         string `yaml:"homedir"`
		User         string `yaml:"user"`
		PHP          string `yaml:"phpversion"`
	}
	if len(data) > maxParsed {
		return Vhost{}, errors.New("the domain's userdata is larger than cPanel writes one")
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return Vhost{}, fmt.Errorf("the domain's userdata isn't the YAML cPanel writes: %w", err)
	}
	v := Vhost{ServerName: strings.ToLower(strings.TrimSpace(raw.ServerName)), User: strings.TrimSpace(raw.User), PHP: PHPVersion(raw.PHP)}
	for _, a := range strings.Fields(raw.ServerAlias) {
		a = strings.ToLower(a)
		if a != v.ServerName && !slices.Contains(v.Aliases, a) {
			v.Aliases = append(v.Aliases, a)
		}
	}
	if root := strings.TrimSpace(raw.DocumentRoot); path.IsAbs(root) {
		v.DocumentRoot = path.Clean(root)
	}
	if home := strings.TrimSpace(raw.Home); path.IsAbs(home) {
		v.Home = path.Clean(home)
	}
	return v, nil
}

var phpPackage = lazyregexp.New(`^(?:ea|alt)-php([0-9])([0-9]{1,2})$`)

// PHPVersion is the version a MultiPHP setting names: 8.1 for ea-php81,
// as EasyApache 4 names its packages, or alt-php81, as CloudLinux does;
// empty for inherit and anything else.
func PHPVersion(setting string) string {
	m := phpPackage.FindStringSubmatch(strings.TrimSpace(setting))
	if m == nil {
		return ""
	}
	minor := strings.TrimLeft(m[2], "0")
	if minor == "" {
		minor = "0"
	}
	return m[1] + "." + minor
}

// Forwarder is an address of a domain that mail goes on from, as
// /etc/valiases/<domain> keeps them and va/<domain> in a cpmove archive.
type Forwarder struct {
	Address      string
	Destinations []string
}

// Valiases are a domain's forwarders and where mail to addresses nobody
// has goes.
type Valiases struct {
	Forwarders []Forwarder
	// CatchAll is the address the * line sends mail to, when it names
	// one; empty when it fails or discards such mail, cPanel's default.
	CatchAll string
	// Skipped are the destinations that aren't addresses, such as pipes
	// to programs and files, which don't come over.
	Skipped []Skipped
}

// Skipped is a destination of a valiases line that isn't an address.
type Skipped struct {
	// Address is the forwarder's address, or * for the catch-all.
	Address, Destination string
	Kind                 DestinationKind
}

// DestinationKind is what a destination that isn't an address is.
type DestinationKind string

// Kinds of destinations that aren't addresses.
const (
	// DestAutoreply is the pipe cPanel adds for an automatic reply, which
	// comes over as the reply itself.
	DestAutoreply DestinationKind = "autoreply"
	DestProgram   DestinationKind = "program"
	DestFile      DestinationKind = "file"
	// DestUser is a user of the server, such as the account's own, whose
	// mail is its default mailbox.
	DestUser  DestinationKind = "user"
	DestOther DestinationKind = "other"
)

// autorespond is the program cPanel pipes mail to for automatic replies.
const autorespond = "|/usr/local/cpanel/bin/autorespond"

// localUser is a user of the server, as a destination names one.
var localUser = lazyregexp.New(`^[a-z_][a-z0-9_.-]{0,31}$`)

func destinationKind(d string) DestinationKind {
	switch {
	case strings.HasPrefix(d, autorespond+" ") || d == autorespond:
		return DestAutoreply
	case strings.HasPrefix(d, "|"):
		return DestProgram
	case strings.HasPrefix(d, "/"):
		return DestFile
	case localUser.MatchString(d):
		return DestUser
	}
	return DestOther
}

// ParseValiases reads a domain's valiases: lines of address: destinations,
// separated by commas, with * for addresses nobody has.
func ParseValiases(domain string, data []byte) Valiases {
	var v Valiases
	domain = strings.ToLower(domain)
	for _, line := range lines(data) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		addr, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		addr = strings.ToLower(strings.TrimSpace(addr))
		var dests []string
		for _, d := range splitDestinations(rest) {
			low := strings.ToLower(d)
			switch {
			case strings.HasPrefix(d, ":fail:") || strings.HasPrefix(d, ":blackhole:") || strings.HasPrefix(d, ":defer:"):
				// What cPanel does with mail nobody takes: refusing or
				// discarding it, which Racksail does when no catch-all is
				// set.
			case capabilities.ValidEmail(low) && !strings.HasPrefix(d, "|") && !strings.HasPrefix(d, "/"):
				// An address, unless it starts as Exim's programs and files
				// do, such as /@example.com. One that names itself keeps a
				// copy, which its mailbox does anyway.
				if low != addr {
					dests = append(dests, low)
				}
			default:
				v.Skipped = append(v.Skipped, Skipped{Address: addr, Destination: d, Kind: destinationKind(d)})
			}
		}
		switch {
		case addr == "*":
			if len(dests) > 0 {
				v.CatchAll = dests[0]
			}
		case strings.HasSuffix(addr, "@"+domain) && len(dests) > 0:
			if i := slices.IndexFunc(v.Forwarders, func(f Forwarder) bool { return f.Address == addr }); i >= 0 {
				for _, d := range dests {
					if !slices.Contains(v.Forwarders[i].Destinations, d) {
						v.Forwarders[i].Destinations = append(v.Forwarders[i].Destinations, d)
					}
				}
				continue
			}
			v.Forwarders = append(v.Forwarders, Forwarder{Address: addr, Destinations: dests})
		}
	}
	return v
}

// splitDestinations splits a valiases line's destinations at commas, a
// quoted one, such as a pipe, kept whole.
func splitDestinations(s string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	flush := func() {
		if d := strings.Trim(strings.TrimSpace(cur.String()), `"`); d != "" {
			out = append(out, d)
		}
		cur.Reset()
	}
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case r == ',' && !quoted:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

// mailboxName is a mailbox's part before the @, as cPanel allows it:
// never with a slash, as the name is a directory below mail/<domain>/ of
// the home too.
var mailboxName = lazyregexp.New(`^[A-Za-z0-9!#$%&'*+=?^_{|}~-][A-Za-z0-9.!#$%&'*+=?^_{|}~-]{0,63}$`)

// ParseMailPasswd reads the mailboxes a domain has, as
// homedir/etc/<domain>/passwd keeps them: one line each, the mailbox's
// name first.
func ParseMailPasswd(data []byte) []string {
	var out []string
	for _, line := range lines(data) {
		name, _, _ := strings.Cut(strings.TrimSpace(line), ":")
		name = strings.ToLower(name)
		if mailboxName.MatchString(name) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// ParseShadow reads the password hashes of a domain's mailboxes, as
// homedir/etc/<domain>/shadow keeps them: name:hash and the rest of a
// shadow line.
func ParseShadow(data []byte) map[string]string {
	out := map[string]string{}
	for _, line := range lines(data) {
		f := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(f) < 2 || f[1] == "" {
			continue
		}
		name := strings.ToLower(f[0])
		if mailboxName.MatchString(name) {
			out[name] = f[1]
		}
	}
	return out
}

// ParseQuota reads the quotas of a domain's mailboxes, in bytes, as
// homedir/etc/<domain>/quota keeps them; a mailbox without one, or with
// 0, has none.
func ParseQuota(data []byte) map[string]int64 {
	out := map[string]int64{}
	for _, line := range lines(data) {
		name, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		name = strings.ToLower(name)
		if err == nil && n > 0 && mailboxName.MatchString(name) {
			out[name] = n
		}
	}
	return out
}

// MySQLUser is a database user as pkgacct's mysql.sql creates it, with
// the hash its password has there.
type MySQLUser struct {
	User, Host, Hash string
}

// Grant is what a database user may do in one database, as mysql.sql
// grants it; Database is empty for what it may do on every database,
// which is only ever USAGE for an account's users.
type Grant struct {
	User, Host, Database string
	Privileges           []string
}

var (
	grantLine   = lazyregexp.New(`(?is)^GRANT\s+(.+?)\s+ON\s+(\S+)\s+TO\s+'((?:[^'\\]|\\.)*)'@'((?:[^'\\]|\\.)*)'(.*)$`)
	createUser  = lazyregexp.New(`(?is)^CREATE\s+USER\s+(?:IF\s+NOT\s+EXISTS\s+)?'((?:[^'\\]|\\.)*)'@'((?:[^'\\]|\\.)*)'(.*)$`)
	byPassword  = lazyregexp.New(`(?is)IDENTIFIED\s+BY\s+PASSWORD\s+'([^']*)'`)
	withAs      = lazyregexp.New(`(?is)IDENTIFIED\s+WITH\s+'?([A-Za-z0-9_]+)'?\s+AS\s+'([^']*)'`)
	privilegeOK = lazyregexp.New(`^[A-Z][A-Z ]{0,63}$`)
)

// ParseGrants reads mysql.sql, the statements pkgacct writes to create
// an account's database users and grant them their databases: GRANT ...
// IDENTIFIED BY PASSWORD lines, as MySQL 5 and MariaDB take them, and
// CREATE USER ... IDENTIFIED WITH ... AS lines, as MySQL 8 does. Only
// what a line grants on a database by its name comes over; a grant on a
// pattern or a table is said in the warnings.
func ParseGrants(data []byte) (users []MySQLUser, grants []Grant, warnings []string) {
	user := func(name, host, hash string) {
		i := slices.IndexFunc(users, func(u MySQLUser) bool { return u.User == name && u.Host == host })
		if i < 0 {
			users = append(users, MySQLUser{User: name, Host: host, Hash: hash})
			return
		}
		if users[i].Hash == "" {
			users[i].Hash = hash
		}
	}
	for _, stmt := range statements(data) {
		if m := createUser.FindStringSubmatch(stmt); m != nil {
			user(unquote(m[1]), unquote(m[2]), hashOf(m[3]))
			continue
		}
		m := grantLine.FindStringSubmatch(stmt)
		if m == nil {
			continue
		}
		name, host := unquote(m[3]), unquote(m[4])
		user(name, host, hashOf(m[5]))
		on := strings.TrimSpace(m[2])
		if on == "*.*" {
			continue
		}
		db, table, ok := strings.Cut(on, ".")
		if !ok || table != "*" {
			warnings = append(warnings, fmt.Sprintf("%s@%s's grant on %s is on a table, which doesn't come over", name, host, on))
			continue
		}
		db, ok = databaseOf(db)
		if !ok {
			warnings = append(warnings, fmt.Sprintf("%s@%s's grant on %s is on a pattern of databases, which doesn't come over", name, host, on))
			continue
		}
		var privs []string
		for _, p := range strings.Split(m[1], ",") {
			p = strings.ToUpper(strings.Join(strings.Fields(p), " "))
			if p == "ALL PRIVILEGES" {
				p = "ALL"
			}
			if p == "USAGE" || !privilegeOK.MatchString(p) {
				continue
			}
			privs = append(privs, p)
		}
		if len(privs) == 0 {
			continue
		}
		i := slices.IndexFunc(grants, func(g Grant) bool { return g.User == name && g.Host == host && g.Database == db })
		if i < 0 {
			grants = append(grants, Grant{User: name, Host: host, Database: db, Privileges: privs})
			continue
		}
		for _, p := range privs {
			if !slices.Contains(grants[i].Privileges, p) {
				grants[i].Privileges = append(grants[i].Privileges, p)
			}
		}
	}
	return users, grants, warnings
}

func hashOf(rest string) string {
	if m := byPassword.FindStringSubmatch(rest); m != nil {
		return m[1]
	}
	if m := withAs.FindStringSubmatch(rest); m != nil && strings.EqualFold(m[1], "mysql_native_password") {
		return m[2]
	}
	return ""
}

// statements splits SQL at the semicolons that end statements outside
// quotes, dropping comments on lines of their own.
func statements(data []byte) []string {
	if len(data) > maxParsed {
		data = data[:maxParsed]
	}
	var out []string
	var cur strings.Builder
	var quote rune
	escaped := false
	for _, line := range lines(data) {
		if quote == 0 && (strings.HasPrefix(strings.TrimSpace(line), "--") || strings.HasPrefix(strings.TrimSpace(line), "#")) {
			continue
		}
		for _, r := range line {
			switch {
			case escaped:
				escaped = false
			case r == '\\' && quote != 0:
				escaped = true
			case quote != 0 && r == quote:
				quote = 0
			case quote == 0 && (r == '\'' || r == '`' || r == '"'):
				quote = r
			case quote == 0 && r == ';':
				if s := strings.TrimSpace(cur.String()); s != "" {
					out = append(out, s)
				}
				cur.Reset()
				continue
			}
			cur.WriteRune(r)
		}
		cur.WriteByte(' ')
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

// unquote undoes the escapes of a quoted name in SQL.
func unquote(s string) string {
	var b strings.Builder
	escaped := false
	for _, r := range s {
		if escaped || r != '\\' {
			b.WriteRune(r)
			escaped = false
			continue
		}
		escaped = true
	}
	return b.String()
}

// databaseOf reads the database of a grant, `acme\_wp` as MySQL quotes
// and escapes it: a name, never a pattern with % or an unescaped _.
func databaseOf(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '`' || s[len(s)-1] != '`' {
		if strings.ContainsAny(s, "%_`") {
			return "", false
		}
		return s, s != ""
	}
	return databaseName(s[1 : len(s)-1])
}

// databaseName reads a database's name as MySQL's grants keep it, with _
// and % escaped: a name, never a pattern with % or an unescaped _.
func databaseName(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case c == '%' || c == '_':
			return "", false
		default:
			b.WriteByte(c)
		}
	}
	// Escaped, % and the like are a name's own characters, but no
	// database cPanel makes has them.
	name := b.String()
	return name, name != "" && !strings.ContainsAny(name, "%`\\/\x00")
}

// FTPAccount is an FTP account of the account, as proftpdpasswd keeps
// them: login:hash:uid:gid:owner:home:shell.
type FTPAccount struct {
	Login, Hash, Home string
}

// ParseFTPPasswd reads an account's FTP accounts, leaving out the
// account's own login and the anonymous ones, which cPanel keeps there
// too.
func ParseFTPPasswd(user string, data []byte) []FTPAccount {
	var out []FTPAccount
	for _, line := range lines(data) {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) != 7 {
			continue
		}
		login := strings.ToLower(f[0])
		if login == "" || login == strings.ToLower(user) || login == "ftp" || login == "anonymous" || strings.HasPrefix(login, user+"_logs") {
			continue
		}
		home := f[5]
		if !path.IsAbs(home) {
			continue
		}
		out = append(out, FTPAccount{Login: login, Hash: f[1], Home: path.Clean(home)})
	}
	return out
}

// Autoresponder is an automatic reply, as cPanel keeps one in
// .autorespond/<address>: the message's headers and text, with its
// settings beside it in <address>.json.
type Autoresponder struct {
	From, Subject, Body string
	Start, Stop         time.Time
}

// ParseAutoresponder reads an automatic reply and its settings.
func ParseAutoresponder(message, settings []byte) (Autoresponder, error) {
	var a Autoresponder
	if len(message) > maxParsed || !utf8.Valid(message) {
		return a, errors.New("the automatic reply isn't text of a size cPanel writes")
	}
	text := strings.ReplaceAll(string(message), "\r\n", "\n")
	head, body, ok := strings.Cut(text, "\n\n")
	if !ok {
		return a, errors.New("the automatic reply has no headers")
	}
	for _, line := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "subject":
			a.Subject = strings.TrimSpace(v)
		case "from":
			a.From = strings.TrimSpace(v)
		}
	}
	a.Body = strings.TrimRight(body, "\n")
	if len(settings) > 0 && len(settings) < 64<<10 {
		var conf struct {
			Start json.Number `json:"start"`
			Stop  json.Number `json:"stop"`
		}
		if err := json.Unmarshal(settings, &conf); err == nil {
			a.Start, a.Stop = unixOf(conf.Start), unixOf(conf.Stop)
		}
	}
	return a, nil
}

func unixOf(n json.Number) time.Time {
	v, err := n.Int64()
	if err != nil || v <= 0 || v > 32503680000 {
		return time.Time{}
	}
	return time.Unix(v, 0).UTC()
}

// Certificate is a certificate an account keeps, with the key it was
// matched with.
type Certificate struct {
	Hosts    []string
	NotAfter time.Time
	// Chain is the certificate and the ones after it, in PEM, without any
	// key.
	Chain []byte
	// Key is its private key in PEM, when one was found for it.
	Key []byte
	// public is its public key, which matches it with its key.
	public []byte
}

// ParseCertificates reads the certificates of a PEM file, such as
// sslcerts/<name>.crt, each with what follows it as its chain.
func ParseCertificates(data []byte) []Certificate {
	var blocks []*pem.Block
	rest := data
	if len(rest) > maxParsed {
		rest = rest[:maxParsed]
	}
	for len(blocks) < maxChain {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type == "CERTIFICATE" {
			blocks = append(blocks, b)
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	leaf, err := x509.ParseCertificate(blocks[0].Bytes)
	if err != nil {
		return nil
	}
	var chain []byte
	for _, b := range blocks {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.Bytes})...)
	}
	c := Certificate{NotAfter: leaf.NotAfter.UTC(), Chain: chain, public: leaf.RawSubjectPublicKeyInfo}
	for _, h := range leaf.DNSNames {
		h = strings.ToLower(h)
		if !slices.Contains(c.Hosts, h) && len(c.Hosts) < 100 {
			c.Hosts = append(c.Hosts, h)
		}
	}
	if len(c.Hosts) == 0 && leaf.Subject.CommonName != "" {
		c.Hosts = []string{strings.ToLower(leaf.Subject.CommonName)}
	}
	return []Certificate{c}
}

// maxChain is the most certificates a chain keeps.
const maxChain = 20

// WithBundle is a certificate's chain with the certificates of a CA
// bundle after it, such as the sslcerts/<name>.cabundle cPanel keeps
// beside sslcerts/<name>.crt: those the chain doesn't have already, up to
// maxChain in all.
func WithBundle(chain, bundle []byte) []byte {
	if len(bundle) > maxParsed {
		bundle = bundle[:maxParsed]
	}
	have := map[string]bool{}
	n := 0
	for rest := chain; ; n++ {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		have[string(b.Bytes)] = true
	}
	out := slices.Clone(chain)
	for rest := bundle; n < maxChain; {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		if b.Type != "CERTIFICATE" || have[string(b.Bytes)] {
			continue
		}
		if _, err := x509.ParseCertificate(b.Bytes); err != nil {
			continue
		}
		have[string(b.Bytes)] = true
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.Bytes})...)
		n++
	}
	return out
}

// ParseKey reads a private key in PEM, such as sslkeys/<name>.key, and
// returns it with its public key, which matches it with its certificate.
func ParseKey(data []byte) (key, public []byte, ok bool) {
	if len(data) > maxParsed {
		return nil, nil, false
	}
	rest := data
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			return nil, nil, false
		}
		var pub any
		switch b.Type {
		case "PRIVATE KEY":
			k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
			if err != nil {
				continue
			}
			pub = publicOf(k)
		case "RSA PRIVATE KEY":
			k, err := x509.ParsePKCS1PrivateKey(b.Bytes)
			if err != nil {
				continue
			}
			pub = k.Public()
		case "EC PRIVATE KEY":
			k, err := x509.ParseECPrivateKey(b.Bytes)
			if err != nil {
				continue
			}
			pub = k.Public()
		default:
			continue
		}
		if pub == nil {
			continue
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			continue
		}
		return pem.EncodeToMemory(b), der, true
	}
}

func publicOf(k any) any {
	if s, ok := k.(crypto.Signer); ok {
		return s.Public()
	}
	return nil
}

// ParseArchiveVersion reads pkgacct's version file, such as "archive
// version: 4" and "pkgacct version: 10" on lines of their own, and
// returns pkgacct's.
func ParseArchiveVersion(data []byte) string {
	for _, line := range lines(data) {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), "pkgacct version") {
			v = strings.TrimSpace(v)
			if versionText.MatchString(v) {
				return v
			}
		}
	}
	return ""
}

var versionText = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9.+_~-]{0,63}$`)

// ParseQuotaFile reads the account's disk quota from pkgacct's quota
// file, in bytes; 0 for none. cPanel keeps it in bytes, and older servers
// wrote MiB, which a number too small to be a quota in bytes, below 16
// MiB, tells.
func ParseQuotaFile(data []byte) int64 {
	for _, line := range lines(data) {
		n, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64)
		switch {
		case err != nil || n <= 0:
		case n < 1<<24:
			return n << 20
		default:
			return n
		}
	}
	return 0
}

// ParseHomedirPaths reads the account's home directory from the
// archive's homedir_paths: its first line that is a clean absolute path.
func ParseHomedirPaths(data []byte) string {
	for _, line := range lines(data) {
		p := strings.TrimSpace(line)
		if path.IsAbs(p) && path.Clean(p) == p && p != "/" && !strings.ContainsFunc(p, unicode.IsControl) {
			return p
		}
	}
	return ""
}

// ParseDomainForwards reads a domain's domain forwarders, as
// /etc/vdomainaliases/<domain> keeps them and vad/<domain> in a cpmove
// archive: the domains its mail goes on to, the local part kept.
func ParseDomainForwards(data []byte) []string {
	var out []string
	for _, line := range lines(data) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if _, rest, ok := strings.Cut(line, ":"); ok {
			line = strings.TrimSpace(rest)
		}
		if d := strings.ToLower(line); capabilities.ValidDNSName(d) && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// HasFilters reports whether an Exim filter file, as cPanel keeps a
// domain's in /etc/vfilters/<domain> and a mailbox's in its home's
// etc/<domain>/<mailbox>/filter, has a rule rather than only the comments
// cPanel writes in an empty one.
func HasFilters(data []byte) bool {
	for _, line := range lines(data) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			return true
		}
	}
	return false
}

// PkgacctLog is what the log of a pkgacct session says so far.
type PkgacctLog struct {
	// Done says pkgacct finished.
	Done bool
	// Last is the last line it printed, for when it stops short.
	Last string
}

// ParsePkgacctLog reads the master log of a pkgacct session, as WHM's
// fetch_pkgacct_master_log gives it: a line of JSON for each line pkgacct
// printed, with what it printed in contents, or the lines themselves for
// a session that didn't have them serialized.
func ParsePkgacctLog(log string) PkgacctLog {
	var out PkgacctLog
	var partial strings.Builder
	for _, line := range lines([]byte(log)) {
		text := line
		var entry struct {
			Contents string `json:"contents"`
			Partial  int    `json:"partial"`
		}
		if strings.HasPrefix(strings.TrimSpace(line), "{") && json.Unmarshal([]byte(line), &entry) == nil {
			// A line printed in parts comes as one entry for each part.
			partial.WriteString(entry.Contents)
			if entry.Partial != 0 && !strings.HasSuffix(entry.Contents, "\n") {
				continue
			}
			text = partial.String()
			partial.Reset()
		}
		for _, l := range strings.Split(text, "\n") {
			l = strings.TrimSpace(l)
			if l == "" {
				continue
			}
			out.Last = oneLine(l, 300)
			if strings.EqualFold(l, "pkgacct completed") {
				out.Done = true
			}
		}
	}
	// A line pkgacct is still printing, such as "Copying homedir..." while
	// it packs the home, is the last it printed so far, though never one
	// that says it is done, as it may go on.
	for _, l := range strings.Split(partial.String(), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out.Last = oneLine(l, 300)
		}
	}
	return out
}

// CreateCharset reads the default character set of a database from
// pkgacct's mysql/<db>.create.
func CreateCharset(data []byte) string {
	m := charsetClause.FindSubmatch(data)
	if m == nil {
		return ""
	}
	return string(m[1])
}

var charsetClause = lazyregexp.New(`(?i)DEFAULT\s+CHARACTER\s+SET\s+([A-Za-z0-9_]{1,64})`)

// DumpEngine reads the engine and its version from the first line of a
// mysqldump file: mariadb for MariaDB's, mysql otherwise.
func DumpEngine(head []byte) (engine, version string) {
	m := dumpDistrib.FindSubmatch(head)
	engine = "mysql"
	if bytes.Contains(bytes.ToLower(head), []byte("mariadb")) {
		engine = "mariadb"
	}
	if m != nil {
		version = majorMinor(string(m[1]))
	}
	return engine, version
}

var dumpDistrib = lazyregexp.New(`Distrib ([0-9]+\.[0-9]+[0-9.]*)`)

// majorMinor keeps a version's first two numbers.
func majorMinor(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return ""
	}
	minor := strings.TrimRightFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' })
	if _, err := strconv.Atoi(parts[0]); err != nil || minor == "" {
		return ""
	}
	return parts[0] + "." + minor
}
