package cwp

import (
	"bufio"
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Vhost is what an Apache virtual host of CWP's says about a site.
type Vhost struct {
	Name    string
	Aliases []string
	Root    string
	// PHP is the PHP-FPM version the site's handler names, such as 8.1;
	// empty when it names none.
	PHP string
}

var (
	fpmSocket = lazyregexp.New(`php-fpm([0-9])([0-9]{1,2})\b`)
	hostWord  = lazyregexp.New(`^[a-z0-9*]([a-z0-9.-]*[a-z0-9])?$`)
)

// ParseVhosts reads the virtual hosts of one of CWP's Apache files, as
// /usr/local/apache/conf.d/vhosts/<domain>.conf has them: a site's names,
// document root and PHP-FPM handler, one per ServerName, its HTTP and
// HTTPS hosts together.
func ParseVhosts(data []byte) []Vhost {
	var out []Vhost
	var cur *Vhost
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		low := strings.ToLower(line)
		switch {
		case strings.HasPrefix(low, "<virtualhost"):
			cur = &Vhost{}
		case strings.HasPrefix(low, "</virtualhost"):
			if cur != nil && cur.Name != "" {
				out = merge(out, *cur)
			}
			cur = nil
		case cur == nil:
		default:
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			switch strings.ToLower(f[0]) {
			case "servername":
				if h := host(f[1]); h != "" {
					cur.Name = h
				}
			case "serveralias":
				for _, a := range f[1:] {
					if h := host(a); h != "" && !slices.Contains(cur.Aliases, h) {
						cur.Aliases = append(cur.Aliases, h)
					}
				}
			case "documentroot":
				root := strings.Trim(strings.Join(f[1:], " "), `"'`)
				if path.IsAbs(root) {
					cur.Root = path.Clean(root)
				}
			case "sethandler", "proxypassmatch":
				if m := fpmSocket.FindStringSubmatch(line); m != nil {
					cur.PHP = m[1] + "." + m[2]
				}
			}
		}
	}
	return out
}

// host reads a server name, port and case aside.
func host(s string) string {
	s = strings.ToLower(strings.Trim(s, `"'`))
	if h, _, ok := strings.Cut(s, ":"); ok {
		s = h
	}
	if !hostWord.MatchString(s) || len(s) > 253 {
		return ""
	}
	return s
}

func merge(list []Vhost, v Vhost) []Vhost {
	for i := range list {
		if list[i].Name == v.Name {
			for _, a := range v.Aliases {
				if !slices.Contains(list[i].Aliases, a) {
					list[i].Aliases = append(list[i].Aliases, a)
				}
			}
			if list[i].Root == "" {
				list[i].Root = v.Root
			}
			if list[i].PHP == "" {
				list[i].PHP = v.PHP
			}
			return list
		}
	}
	return append(list, v)
}

// FTPUser is a Pure-FTPd user of CWP's.
type FTPUser struct {
	Login string
	Hash  string
	UID   int
	Home  string
}

// ParseFTPUsers reads Pure-FTPd's pureftpd.passwd: login, hash, uid, gid,
// gecos and home, apart by colons, the home with /./ where the user is
// kept.
func ParseFTPUsers(data []byte) []FTPUser {
	var out []FTPUser
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		f := strings.Split(strings.TrimSpace(sc.Text()), ":")
		if len(f) < 6 || f[0] == "" {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		if err != nil || uid < 0 {
			continue
		}
		home := strings.TrimSuffix(strings.Replace(f[5], "/./", "/", 1), "/.")
		if !path.IsAbs(home) {
			continue
		}
		out = append(out, FTPUser{Login: f[0], Hash: f[1], UID: uid, Home: path.Clean(home)})
	}
	return out
}

// ParsePasswd reads /etc/passwd into users by their IDs.
func ParsePasswd(data []byte) map[int]string {
	out := map[int]string{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		f := strings.Split(sc.Text(), ":")
		if len(f) < 7 || f[0] == "" {
			continue
		}
		if uid, err := strconv.Atoi(f[2]); err == nil && uid >= 0 {
			if _, dup := out[uid]; !dup {
				out[uid] = f[0]
			}
		}
	}
	return out
}

var versionNumber = lazyregexp.New(`\b([0-9]+\.[0-9]+\.[0-9]+(\.[0-9]+)?)\b`)

// ParseVersion finds CWP's version in its version file.
func ParseVersion(data []byte) string {
	if m := versionNumber.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	return ""
}

var phpVersion = lazyregexp.New(`\bPHP ([0-9]+)\.([0-9]+)\.[0-9]+`)

// ParsePHPVersion reads the version line of php -v as major.minor.
func ParsePHPVersion(data []byte) string {
	if m := phpVersion.FindSubmatch(data); m != nil {
		return string(m[1]) + "." + string(m[2])
	}
	return ""
}

// Certificate is what a certificate's PEM says.
type Certificate struct {
	Hosts    []string
	NotAfter time.Time
}

// maxChain is how many certificates a chain holds at most, as many as an
// uploaded certificate's here.
const maxChain = 10

// Chain is the chain a site serves, in PEM: the first certificate of
// cert, then the authorities on the way from it to a root, from those
// cert and bundle hold, without the root itself, which clients have. CWP
// keeps a certificate's authorities in a bundle beside it, in the order
// the authority sent them, and a bundle may hold the certificate or the
// root too. It is empty when cert holds no certificate.
func Chain(cert, bundle []byte) string {
	own := certificates(cert)
	if len(own) == 0 {
		return ""
	}
	chain := own[:1:1]
	pool := slices.Concat(own[1:], certificates(bundle))
	for len(chain) < maxChain {
		last := chain[len(chain)-1]
		i := slices.IndexFunc(pool, func(c *x509.Certificate) bool {
			return bytes.Equal(c.RawSubject, last.RawIssuer) && !bytes.Equal(c.RawSubject, c.RawIssuer) && !slices.ContainsFunc(chain, c.Equal)
		})
		if i < 0 {
			break
		}
		chain = append(chain, pool[i])
	}
	var out bytes.Buffer
	for _, c := range chain {
		out.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
	}
	return out.String()
}

// certificates are the certificates of a PEM file that can be read, in
// the order it holds them.
func certificates(data []byte) []*x509.Certificate {
	var out []*x509.Certificate
	for len(data) > 0 {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			break
		}
		if c, err := x509.ParseCertificate(b.Bytes); err == nil && b.Type == "CERTIFICATE" {
			out = append(out, c)
		}
	}
	return out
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
		for _, h := range c.DNSNames {
			if h = strings.ToLower(h); host(h) != "" && !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
		if len(hosts) == 0 {
			if h := host(c.Subject.CommonName); h != "" {
				hosts = append(hosts, h)
			}
		}
		if len(hosts) == 0 || len(hosts) > 100 {
			return Certificate{}, false
		}
		return Certificate{Hosts: hosts, NotAfter: c.NotAfter.UTC()}, true
	}
	return Certificate{}, false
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
		if strings.EqualFold(c, "Y") {
			if privilegeColumns[i] != "GRANT OPTION" {
				out = append(out, privilegeColumns[i])
			}
		} else if privilegeColumns[i] != "GRANT OPTION" {
			all = false
		}
	}
	if all {
		return []string{"ALL"}
	}
	return out
}

// unescapeDB reads a database name as mysql.db writes it, with _ and %
// escaped by a backslash; ok is false for a name with wildcards.
func unescapeDB(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i++
			b.WriteByte(s[i])
			continue
		}
		// An unescaped _ matches any one character, which panels never
		// mean; % matches anything, which no item can stand for.
		if c == '%' {
			return "", false
		}
		b.WriteByte(c)
	}
	return b.String(), true
}
