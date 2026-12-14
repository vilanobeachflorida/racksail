package generic

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

func TestGuessDomain(t *testing.T) {
	for dir, want := range map[string]string{
		"/var/www/example.org": "example.org", "/var/www/html": "", "/home/jo/Example.COM": "example.com", "/var/www/a..b": "",
	} {
		if got := GuessDomain(dir); got != want {
			t.Errorf("%s = %q, want %q", dir, got, want)
		}
	}
	for out, want := range map[string]string{
		"PHP 8.2.20 (cli) (built: Jun  4 2024)": "8.2", "PHP 7.4.33": "7.4", "PHP 8.3 (cli)": "8.3", "nothing": "", "PHP ": "",
		"PHP  \n": "", "PHP x.y.z": "", "PHP 8.": "", "PHP 1234.5": "",
	} {
		if got := phpMajorMinor([]byte(out)); got != want {
			t.Errorf("%q read as %q, want %q", out, got, want)
		}
	}
}

func FuzzGuessDomain(f *testing.F) {
	f.Add("/var/www/example.org")
	f.Fuzz(func(t *testing.T, dir string) {
		if d := GuessDomain(dir); d != "" && (!capabilities.ValidDNSName(d) || strings.ContainsAny(d, "/ ")) {
			t.Fatalf("%q guessed %q", dir, d)
		}
	})
}

func FuzzPHPMajorMinor(f *testing.F) {
	f.Add([]byte("PHP 8.2.20 (cli) (built: Jun  4 2024 12:00:00) (NTS)\nCopyright (c) The PHP Group\n"))
	f.Add([]byte("PHP  \n"))
	f.Fuzz(func(t *testing.T, out []byte) {
		v := phpMajorMinor(out)
		if v == "" {
			return
		}
		major, minor, ok := strings.Cut(v, ".")
		if !ok || major == "" || minor == "" || strings.Trim(major+minor, "0123456789") != "" {
			t.Fatalf("%q read as %q", out, v)
		}
	})
}

// MariaDB before 10.4 and MySQL before 5.7 keep a database user's hash in
// Password, where its secrets read it.
func TestHashesInPassword(t *testing.T) {
	const addr, hash = "192.0.2.121", "*0F2E8E1B0C6C4A1E3A2C5D6B7A8F9E0D1C2B3A4F"
	files := remote.MemFS{}
	err := fs.WalkDir(fixtures.Generic(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files[p], err = fs.ReadFile(fixtures.Generic(), p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	files["mysql/version.tsv"] = []byte("5.5.68-MariaDB\n")
	files["mysql/databaseUsers.tsv"] = []byte("shop\tlocalhost\t\n")
	files["mysql/databaseUsersPassword.tsv"] = []byte("shop\tlocalhost\t" + hash + "\n")
	env := remotetest.New(t)
	src := remotetest.Serve(t, addr, files, Queries)
	id := store.NewID("mig")
	s, _ := source.Lookup(Name)
	imp, err := s.Open(context.Background(), source.Env{Migration: id, Session: env.Dial(t, src, id),
		Settings: source.Settings{SSH: &source.SSHSettings{Host: addr, User: "root", HostKey: src.Fingerprint}}})
	if err != nil {
		t.Fatal(err)
	}
	user := capabilities.ArchiveItem{Type: capabilities.ItemDatabaseUser, Key: source.Key(capabilities.ItemDatabaseUser, "shop"),
		DatabaseUser: &capabilities.DatabaseUserItem{Engine: "mariadb", Username: "shop"}}
	secrets, err := imp.(*Importer).Secrets(context.Background(), []capabilities.ArchiveItem{user})
	if err != nil || len(secrets) != 1 || secrets[0].Name != "passwordHash" || secrets[0].Value != hash {
		t.Errorf("shop's secrets = %+v, %v", secrets, err)
	}
}
