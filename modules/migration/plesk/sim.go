package plesk

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io/fs"
	"math/big"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// LoadSim builds a simulated Plesk server from a fixture laid out as
// remote.LoadSimSource reads one, which answers the plesk command too:
// plesk version and plesk bin php_handler --list from commands/, plesk db
// from mysql/, by the query's name, a page at a time for those asked so,
// plesk db dump from dumps/, and getent shadow from files/etc/shadow.
// PostgreSQL, through runuser as postgres, answers PostgresQueries from
// mysql/ too and pg_dump from dumps/. Its certificates are made with their
// keys as it loads, from the IDs and hosts mysql/certificates.tsv lists in
// place of their PEM, so no key is kept anywhere.
func LoadSim(fixture fs.FS) (*remote.SimSource, remote.SimFixture, error) {
	src, info, err := remote.LoadSimSource(fixture, PostgresQueries)
	if err != nil {
		return nil, info, err
	}
	byQuery := map[string]string{}
	paged := map[string]*regexp.Regexp{}
	for name, q := range Queries {
		if pageRows[name] > 0 {
			paged[name] = regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(q), "%d", `(\d+)`) + "$")
			continue
		}
		byQuery[q] = name
	}
	answers := map[string][]string{}
	if listed, err := fs.ReadFile(fixture, "mysql/certificates.tsv"); err == nil {
		for _, r := range source.ParseTSV(listed, 3) {
			cert, key := simCertificate(info.HostKeySeed+" certificate "+r[0], strings.Split(r[2], ","))
			answers["certificates"] = append(answers["certificates"], r[0]+"\t"+tsv(r[1])+"\t"+tsv(string(cert))+"\tNULL")
			answers["certificateKeys"] = append(answers["certificateKeys"], r[0]+"\t"+tsv(string(key)))
		}
	}
	if records, err := fs.ReadFile(fixture, "mysql/records.tsv"); err == nil {
		answers["records"] = strings.Split(strings.TrimSuffix(string(records), "\n"), "\n")
	}
	id := func(line string) int {
		n, _ := strconv.Atoi(line[:max(strings.IndexByte(line, '\t'), 0)])
		return n
	}
	for _, rows := range answers {
		slices.SortStableFunc(rows, func(a, b string) int { return cmp.Compare(id(a), id(b)) })
	}
	// page answers a query asked a page at a time: the rows after an ID,
	// as many as it asks for.
	page := func(name string, m []string) []byte {
		after, _ := strconv.Atoi(m[1])
		limit, _ := strconv.Atoi(m[2])
		var out bytes.Buffer
		for _, line := range answers[name] {
			if line != "" && id(line) > after && limit > 0 {
				out.WriteString(line + "\n")
				limit--
			}
		}
		return out.Bytes()
	}
	inner := src.Exec
	pass := func(argv []string, stdin []byte) (remote.SimOutput, bool) {
		if inner != nil {
			return inner(argv, stdin)
		}
		return remote.SimOutput{}, false
	}
	fail := func(msg string) (remote.SimOutput, bool) {
		return remote.SimOutput{Code: 1, Stderr: []byte(msg + "\n")}, true
	}
	src.Exec = func(argv []string, stdin []byte) (remote.SimOutput, bool) {
		args := argv[1:]
		switch path.Base(argv[0]) {
		case "plesk":
		case "grep":
			// grep -o -E of the shadow file prints what the pattern matches
			// of each line, as the importer reads which passwords are locked.
			if len(args) != 5 || args[0] != "-o" || args[1] != "-E" || args[3] != "--" || args[4] != "/etc/shadow" {
				return pass(argv, stdin)
			}
			re, err := regexp.Compile(args[2])
			if err != nil {
				return remote.SimOutput{Code: 2, Stderr: []byte("grep: invalid pattern\n")}, true
			}
			shadow, _ := fs.ReadFile(fixture, "files/etc/shadow")
			var out bytes.Buffer
			for _, line := range strings.Split(string(shadow), "\n") {
				if m := re.FindString(line); m != "" {
					out.WriteString(m + "\n")
				}
			}
			if out.Len() == 0 {
				return remote.SimOutput{Code: 1}, true
			}
			return remote.SimOutput{Stdout: out.Bytes()}, true
		case "getent":
			if len(args) < 2 || args[0] != "shadow" {
				return fail("getent: the simulated server only answers shadow")
			}
			shadow, _ := fs.ReadFile(fixture, "files/etc/shadow")
			var out bytes.Buffer
			for _, line := range strings.Split(string(shadow), "\n") {
				user, _, _ := strings.Cut(line, ":")
				for _, a := range args[1:] {
					if user != "" && a == user {
						out.WriteString(line + "\n")
					}
				}
			}
			code := 0
			if out.Len() == 0 {
				code = 2
			}
			return remote.SimOutput{Stdout: out.Bytes(), Code: code}, true
		default:
			return pass(argv, stdin)
		}
		switch {
		case len(args) == 1 && args[0] == "version":
			return file(fixture, "commands/version.txt")
		case len(args) == 3 && args[0] == "bin" && args[1] == "php_handler" && args[2] == "--list":
			return file(fixture, "commands/php_handler.txt")
		case len(args) >= 3 && args[0] == "db" && args[1] == "dump":
			// plesk db dump dumps the database it is given first and passes
			// the options after it on to mysqldump, which knows only its own.
			db := args[2]
			for _, o := range args[3:] {
				if !slices.Contains(dumpOptions, o) {
					return fail("mysqldump: unknown option '" + o + "'")
				}
			}
			data, err := fs.ReadFile(fixture, "dumps/"+db+".sql")
			if err != nil {
				return fail("mysqldump: Got error: 1049: \"Unknown database '" + db + "'\" when selecting the database")
			}
			return remote.SimOutput{Stdout: data}, true
		case len(args) == 5 && args[0] == "db" && args[3] == "-e":
			for name, re := range paged {
				if m := re.FindStringSubmatch(args[4]); m != nil {
					return remote.SimOutput{Stdout: page(name, m)}, true
				}
			}
			name, ok := byQuery[args[4]]
			if !ok {
				return fail("ERROR 1146 (42S02): the simulated server doesn't answer this query")
			}
			data, err := fs.ReadFile(fixture, "mysql/"+name+".tsv")
			if err != nil {
				return remote.SimOutput{}, true
			}
			return remote.SimOutput{Stdout: data}, true
		}
		return fail("plesk: the simulated server doesn't know this command")
	}
	return src, info, nil
}

func file(fixture fs.FS, name string) (remote.SimOutput, bool) {
	data, err := fs.ReadFile(fixture, name)
	if err != nil {
		return remote.SimOutput{Code: 127, Stderr: []byte("sh: /usr/sbin/plesk: No such file or directory\n")}, true
	}
	return remote.SimOutput{Stdout: data}, true
}

// tsv escapes a value as mysql --batch prints it.
func tsv(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\t", `\t`, "\x00", `\0`).Replace(s)
}

// simCertificate makes a certificate good for hosts and its key from a
// seed, both in PEM: the same on every run.
func simCertificate(seed string, hosts []string) (cert, key []byte) {
	sum := sha256.Sum256([]byte(seed))
	priv := ed25519.NewKeyFromSeed(sum[:])
	tmpl := &x509.Certificate{
		SerialNumber: new(big.Int).SetBytes(sum[:8]),
		Subject:      pkix.Name{CommonName: hosts[0]},
		DNSNames:     hosts,
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(nil, tmpl, tmpl, priv.Public(), priv)
	if err != nil {
		panic(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
}
