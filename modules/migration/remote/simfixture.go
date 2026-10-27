package remote

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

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
			data, err := fs.ReadFile(fixture, "mysql/"+name+".tsv")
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
