package remote

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/netip"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// SimFixture describes a simulated source kept as test fixtures keep
// one: source.json beside files/, mysql/ and dumps/.
type SimFixture struct {
	Hostname string `json:"hostname"`
	// HostKeySeed makes the source's ed25519 host key, so its
	// fingerprint is the same on every run.
	HostKeySeed string                `json:"hostKeySeed"`
	Passwords   map[string]string     `json:"passwords"`
	PHP         string                `json:"php,omitempty"`
	Mail        map[string]SimMailbox `json:"mail,omitempty"`
	// TLSNames are the names and addresses its IMAP server's certificate
	// is good for.
	TLSNames []string `json:"tlsNames,omitempty"`
	// Certificates are certificates among its files, with their keys,
	// made when the source is loaded, so no key is kept anywhere.
	Certificates []SimCertificateFile `json:"certificates,omitempty"`
	// Owners and Modes say who owns its files and what they allow
	// others, as SimSource's do.
	Owners map[string]string `json:"owners,omitempty"`
	Modes  map[string]string `json:"modes,omitempty"`
}

// SimCertificateFile is a certificate a simulated source keeps, and its
// key.
type SimCertificateFile struct {
	Cert  string   `json:"cert"`
	Key   string   `json:"key"`
	Hosts []string `json:"hosts"`
}

// HostKeyFor is the ed25519 host key a seed makes, as known_hosts writes
// it, with its fingerprint.
func HostKeyFor(seed string) (key, fingerprint string) {
	sum := sha256.Sum256([]byte(seed))
	pub := ed25519.NewKeyFromSeed(sum[:]).Public().(ed25519.PublicKey)
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))), ssh.FingerprintSHA256(sp)
}

// SimCertificate is a certificate a seed makes, good for names, which may
// be addresses, in PEM: the same on every run.
func SimCertificate(seed string, names []string) []byte {
	cert, _ := simCertificate(seed, names)
	return cert
}

// simCertificate makes a certificate and its key from a seed, both in PEM.
func simCertificate(seed string, names []string) (cert, key []byte) {
	sum := sha256.Sum256([]byte("tls " + seed))
	priv := ed25519.NewKeyFromSeed(sum[:])
	tmpl := &x509.Certificate{
		SerialNumber: new(big.Int).SetBytes(sum[:8]),
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, n := range names {
		if a, err := netip.ParseAddr(n); err == nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, net.IP(a.AsSlice()))
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	if len(names) > 0 {
		tmpl.Subject = pkix.Name{CommonName: names[0]}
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

// LoadSimSource builds a simulated source from a fixture: its files, its
// database server's answers to the queries named in queries, by the SQL
// they send, and its dumps by database.
func LoadSimSource(fixture fs.FS, queries map[string]string) (*SimSource, SimFixture, error) {
	var info SimFixture
	raw, err := fs.ReadFile(fixture, "source.json")
	if err != nil {
		return nil, info, err
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, info, fmt.Errorf("source.json: %w", err)
	}
	files, err := fs.Sub(fixture, "files")
	if err != nil {
		return nil, info, err
	}
	key, _ := HostKeyFor(info.HostKeySeed)
	src := &SimSource{
		HostKeys: []string{key}, Passwords: info.Passwords, Hostname: info.Hostname, Files: files, Mail: info.Mail,
		TLSNames: info.TLSNames, Owners: info.Owners, Modes: info.Modes,
	}
	if len(info.Mail) > 0 {
		src.Certificate = SimCertificate(info.HostKeySeed, info.TLSNames)
	}
	for _, c := range info.Certificates {
		if !path.IsAbs(c.Cert) || !path.IsAbs(c.Key) || len(c.Hosts) == 0 {
			return nil, info, fmt.Errorf("source.json: a certificate needs its file, its key's file and its hosts")
		}
		cert, key := simCertificate(info.HostKeySeed+" "+c.Cert, c.Hosts)
		src.made = append(src.made, simFile{c.Cert, cert}, simFile{c.Key, key})
	}
	byQuery := map[string]string{}
	for name, q := range queries {
		byQuery[q] = name
	}
	src.Exec = func(argv []string, stdin []byte) (SimOutput, bool) {
		args := argv[1:]
		prog := path.Base(argv[0])
		if prog == "runuser" && len(args) > 3 {
			prog, args = path.Base(args[3]), args[4:]
		}
		switch prog {
		case "mysql", "mariadb", "psql":
			i := slices.IndexFunc(args, func(a string) bool { return a == "-e" || a == "-c" })
			if i < 0 || i+1 >= len(args) {
				return SimOutput{Code: 1, Stderr: []byte("ERROR: no statement\n")}, true
			}
			name, ok := byQuery[args[i+1]]
			if !ok {
				return SimOutput{Code: 1, Stderr: []byte("ERROR 1146 (42S02): the simulated server doesn't answer this query\n")}, true
			}
			// What a query answers in one database, as psql -d asks, is in
			// a file of its own for that database when it differs.
			file := "mysql/" + name + ".tsv"
			if d := slices.Index(args, "-d"); d >= 0 && d+1 < len(args) {
				if _, err := fs.Stat(fixture, "mysql/"+name+"."+args[d+1]+".tsv"); err == nil {
					file = "mysql/" + name + "." + args[d+1] + ".tsv"
				}
			}
			data, err := fs.ReadFile(fixture, file)
			if err != nil {
				return SimOutput{}, true
			}
			return SimOutput{Stdout: data}, true
		case "mysqldump", "mariadb-dump", "pg_dump":
			db := args[len(args)-1]
			data, err := fs.ReadFile(fixture, "dumps/"+db+".sql")
			if err != nil {
				return SimOutput{Code: 2, Stderr: []byte("mysqldump: Got error: 1049: \"Unknown database '" + db + "'\"\n")}, true
			}
			return SimOutput{Stdout: data}, true
		case "php":
			return SimOutput{Stdout: []byte(info.PHP)}, true
		case "rndc":
			if len(args) == 2 && args[0] == "reload" {
				return SimOutput{Stdout: []byte("zone reload queued\n")}, true
			}
			return SimOutput{Code: 1, Stderr: []byte("rndc: unknown command\n")}, true
		case "crontab":
			return SimOutput{Stdout: bytes.TrimSpace(nil)}, true
		}
		return SimOutput{}, false
	}
	return src, info, nil
}
