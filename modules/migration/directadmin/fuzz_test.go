package directadmin

import (
	"archive/tar"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration/directadmin"
)

// fromFiles is a backup of files by their paths below its top, read as
// the importer reads one from an archive's listing.
func fromFiles(files map[string]string) *backup {
	b := &backup{entries: map[string]remote.ArchiveEntry{}, files: map[string][]byte{}, full: true}
	for name, body := range files {
		b.entries[name] = remote.ArchiveEntry{Name: name, Type: remote.EntryFile, Size: int64(len(body))}
		b.files[name] = []byte(body)
		for d := path.Dir(name); d != "." && d != "/"; d = path.Dir(d) {
			b.entries[d] = remote.ArchiveEntry{Name: d, Type: remote.EntryDir}
		}
	}
	b.names = slices.Sorted(maps.Keys(b.entries))
	b.discover()
	b.parse()
	return b
}

// fixtureFiles are the files of the user's backup the fixtures build.
func fixtureFiles(t testing.TB) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(gunzip(t, fixtures.UserBackup(false)))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			body, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			out[h.Name] = string(body)
		}
	}
}

// The files a backup's settings come from, which the fuzzer changes.
var fuzzed = []string{
	"backup/user.conf", "backup/example.com/domain.conf", "backup/example.com/domain.pointers", "backup/example.com/subdomain.list",
	"backup/example.com/email/aliases", "backup/example.com/email/passwd", "backup/acme_wp.conf", "backup/crontab.conf",
	"backup/example.com/ftp.passwd", "backup/example.com/email/vacation.conf",
}

// Whatever a backup's settings say, the inventory made of them is valid:
// what can't come over is left out with a warning, and nothing panics.
func FuzzInventory(f *testing.F) {
	base := fixtureFiles(f)
	at := func(i int) string { return base[fuzzed[i]] }
	f.Add(at(0), at(1), at(2), at(3), at(4), at(5), at(6), at(7), at(8), at(9))
	f.Add("username=a b\ndomain=..\npackage=\x00\nquota=-1\nvdomains=1e400\n", "php=OFF\nphp1_select=99", "*.example.com=type=alias\n=\n",
		"*\n..\nwww\n", "*: *\n: x\n\tlonely", "x:", "accesshosts=0=%zz&x=\x01\nu=passwd=&select_priv=Y", "1=@reboot x\n2=* * *\n",
		"=passwd=x&path=/home/acme/../../etc", "x:startyear=99999")
	f.Fuzz(func(t *testing.T, user, domainConf, pointers, subs, aliases, passwd, dbConf, crontab, ftp, vacation string) {
		files := maps.Clone(base)
		for i, body := range []string{user, domainConf, pointers, subs, aliases, passwd, dbConf, crontab, ftp, vacation} {
			files[fuzzed[i]] = body
		}
		b := fromFiles(files)
		if !strings.Contains(user, "username=") {
			return
		}
		inv, _ := b.inventory()
		if err := inv.Validate(); err != nil {
			t.Fatalf("the inventory isn't valid: %v", err)
		}
		for _, w := range inv.Warnings {
			if w.Message == "" || len([]rune(w.Message)) > 1000 || strings.ContainsAny(w.Message, "\r\n") {
				t.Fatalf("a warning that isn't one line of up to 1000 characters: %q", w.Message)
			}
		}
		for _, a := range inv.Accounts {
			for _, it := range a.Items {
				if it.Type == capabilities.ItemSite && slices.Contains(it.Site.Aliases, it.Site.Domain) {
					t.Fatalf("%s answers on its own name as an alias", it.Site.Domain)
				}
			}
		}
	})
}

// The parsers take anything without panicking, and what they return is
// what each promises.
func FuzzParsers(f *testing.F) {
	base := fixtureFiles(f)
	for _, name := range fuzzed {
		f.Add([]byte(base[name]))
	}
	f.Add([]byte("Subject: x\n\nbody"))
	f.Add([]byte("a=%\nb=%%\n\xff\xfe=1&2"))
	f.Fuzz(func(t *testing.T, data []byte) {
		ParseConf(data)
		ParseValues(string(data))
		for _, p := range ParsePointers(data) {
			if !validDomain(p.Domain) {
				t.Fatalf("pointer %q isn't a domain", p.Domain)
			}
		}
		for _, s := range ParseSubdomains(data, "example.com") {
			if !validDomain(s + ".example.com") {
				t.Fatalf("subdomain %q isn't one", s)
			}
		}
		for _, u := range ParseFTP(data, "example.com") {
			if !strings.Contains(u.Login, "@") {
				t.Fatalf("login %q has no domain", u.Login)
			}
		}
		for _, u := range ParseMailPasswd(data) {
			if !localPart(u.User) {
				t.Fatalf("mailbox %q isn't a local part", u.User)
			}
		}
		for user, q := range ParseQuota(data) {
			if q <= 0 || !localPart(user) {
				t.Fatalf("quota %s=%d", user, q)
			}
		}
		for _, a := range ParseAliases(data) {
			if a.Name != "*" && !localPart(a.Name) {
				t.Fatalf("alias %q isn't a local part", a.Name)
			}
		}
		for _, u := range ParseUserValues(data) {
			if !localPart(u.User) {
				t.Fatalf("user %q isn't a local part", u.User)
			}
		}
		ParseReply(data)
		c := ParseDatabaseConf(data)
		for _, u := range c.Users {
			if u.Name == "" {
				t.Fatal("a database user without a name")
			}
		}
		source := string(Crontab(data))
		if strings.Count(source, "\n") < strings.Count(string(data), "\n") {
			t.Fatalf("Crontab lost lines of %q", data)
		}
		ParsePHPVersions(string(data))
		ParseCertificate(data)
		WordPressDatabase(data)
		Limit(string(data))
	})
}
