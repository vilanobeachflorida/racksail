package directadmin

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration/directadmin"
)

// fromFiles is a backup of files by their paths below its top, read as
// the importer reads one out of an archive, within what it reads of one.
func fromFiles(files map[string]string) *backup { return readFiles(files, nil) }

// readFiles is fromFiles, adding the path of each file read to asked.
func readFiles(files map[string]string, asked *[]string) *backup {
	var entries []remote.ArchiveEntry
	dirs := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		for d := path.Dir(name); d != "." && d != "/" && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
			entries = append(entries, remote.ArchiveEntry{Name: d, Type: remote.EntryDir})
		}
		entries = append(entries, remote.ArchiveEntry{Name: name, Type: remote.EntryFile, Size: int64(len(files[name]))})
	}
	b, ok := newBackup(entries, false, func(_ context.Context, max int64, names ...string) (map[string][]byte, error) {
		out := map[string][]byte{}
		for _, n := range names {
			if asked != nil {
				*asked = append(*asked, n)
			}
			if body, ok := files[n]; ok && int64(len(body)) <= max {
				out[n] = []byte(body)
			}
		}
		return out, nil
	})
	if !ok {
		return &backup{entries: map[string]remote.ArchiveEntry{}, files: map[string][]byte{}, user: map[string]string{}}
	}
	ctx := context.Background()
	for _, read := range []func(context.Context) error{b.readAccount, b.readSettings, b.readScan} {
		if err := read(ctx); err != nil {
			panic(err)
		}
	}
	return b
}

// fixtureFiles are the files of the user's backup the fixtures build.
func fixtureFiles(t testing.TB) map[string]string { return filesOf(t, fixtures.UserBackup(false)) }

// filesOf are the files of a backup compressed with gzip, by their paths.
func filesOf(t testing.TB, backup []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(gunzip(t, backup))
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
	"backup/example.com/ftp.passwd", "backup/example.com/email/vacation.conf", "domains/example.com/public_html/.htaccess",
	"backup/example.com/email/reply/info.msg", "backup/packages.list", "backup/packages/bronze.pkg",
}

// Whatever a backup's settings say, the inventory made of them is valid
// and has the account: what can't come over is left out with a warning,
// and nothing panics.
func FuzzInventory(f *testing.F) {
	base := fixtureFiles(f)
	seed := func(change func(v []string)) {
		v := make([]string, len(fuzzed))
		for i, name := range fuzzed {
			v[i] = base[name]
		}
		change(v)
		f.Add(v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7], v[8], v[9], v[10], v[11], v[12], v[13])
	}
	seed(func([]string) {})
	seed(func(v []string) {
		copy(v, []string{"username=a b\ndomain=..\npackage=\x00\nquota=-1\nvdomains=1e400\n", "php=OFF\nphp1_select=99", "*.example.com=type=alias\n=\n",
			"*\n..\nwww\n", "*: *\n: x\n\tlonely", "x:", "accesshosts=0=%zz&x=\x01\nu=passwd=&select_priv=Y", "1=@reboot x\n2=* * *\n",
			"=passwd=x&path=/home/acme/../../etc", "x:startyear=99999", "php_value\nphp_flag x\n<IfModule", "Subject:\n\n", "\n/\n..\n", "quota=x\n"})
	})
	// Text that isn't one line of UTF-8, wherever a backup has text.
	seed(func(v []string) { v[0] = strings.Replace(v[0], "name=Acme Inc", "name=Acme\u009cInc", 1) })
	seed(func(v []string) { v[0] = strings.Replace(v[0], "package=bronze", "package=bro\u0085nze\xe9", 1) })
	seed(func(v []string) { v[0] = "username=\x00\n" })
	seed(func(v []string) { v[10] += "php_value error_prepend_string \"<!--\tdebug -->\"\n" })
	seed(func(v []string) {
		v[8] += "odd=passwd=x&path=/var/%01www&type=custom\nodder=passwd=x&path=/var/%FFwww&type=custom\nde\x01signer=passwd=x&path=/home/acme&type=custom\n"
	})
	seed(func(v []string) { v[6] += "ac\x01me=select_priv=Y&passwd=x\n" })
	seed(func(v []string) { v[11] = "Subject: Away\x07 \xff\n\nBack\x00 soon.\tThanks.\n" })
	// A reseller and the packages it sold.
	seed(func(v []string) {
		v[0] = strings.Replace(v[0], "usertype=user", "usertype=reseller", 1)
		v[12], v[13] = "bronze\nsilver\n\xff\n../x\n", "quota=5\nssh=ON\naftp=ON\ninode=9\n"
	})
	// More subdomains than a domain's copy leaves out the directories of,
	// and more pointers than a site answers on, with a job in the files of
	// the main site.
	var subs, pointers strings.Builder
	for i := range maxSubdomainSites + 20 {
		fmt.Fprintf(&subs, "s%d\n", i)
	}
	for i := range maxSiteNames {
		fmt.Fprintf(&pointers, "p%d.example=type=%s\n", i, map[bool]string{false: "alias", true: "pointer"}[i%3 == 0])
	}
	seed(func(v []string) { v[3] += subs.String() })
	seed(func(v []string) { v[2] += pointers.String() })
	seed(func(v []string) {
		v[2], v[3] = pointers.String(), subs.String()
		v[7] += "9=* * * * * cd /home/acme/domains/example.com/public_html/s7 && php run.php\n"
	})
	f.Fuzz(func(t *testing.T, user, domainConf, pointers, subs, aliases, passwd, dbConf, crontab, ftp, vacation, htaccess, reply, packages, pkg string) {
		files := maps.Clone(base)
		for i, body := range []string{user, domainConf, pointers, subs, aliases, passwd, dbConf, crontab, ftp, vacation, htaccess, reply, packages, pkg} {
			files[fuzzed[i]] = body
		}
		b := fromFiles(files)
		// The importer goes no further with a user.conf that names no user.
		if !source.ValidUser(b.username()) {
			return
		}
		inv, _ := b.inventory()
		if err := inv.Validate(); err != nil {
			t.Fatalf("the inventory isn't valid: %v", err)
		}
		if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != b.username() {
			t.Fatalf("the account didn't come over: %+v", inv.Warnings)
		}
		for _, w := range inv.Warnings {
			if strings.TrimSpace(w.Message) == "" || len([]rune(w.Message)) > 1000 || !utf8.ValidString(w.Message) || strings.ContainsFunc(w.Message, unicode.IsControl) {
				t.Fatalf("a warning that isn't one line of up to 1000 characters: %q", w.Message)
			}
		}
		items := inv.Accounts[0].Items
		for _, it := range items {
			switch {
			case it.Type == capabilities.ItemSite && slices.Contains(it.Site.Aliases, it.Site.Domain):
				t.Fatalf("%s answers on its own name as an alias", it.Site.Domain)
			case it.Type == capabilities.ItemCronJob && it.CronJob.Site != "" && find(items, it.CronJob.Site) == nil:
				t.Fatalf("%s runs in the files of %s, which didn't come over", it.Key, it.CronJob.Site)
			}
		}
		// The copies of what came over are ones a migration takes.
		if err := hooks.ValidateTransfers(b.transfers(items)); err != nil {
			t.Fatalf("the transfers aren't valid: %v", err)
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
	f.Add([]byte("bronze\n\n../x\nsilver\x85\xe9\n\t\x01\n"))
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
		tab := string(Crontab(data))
		if strings.Count(tab, "\n") < strings.Count(string(data), "\n") {
			t.Fatalf("Crontab lost lines of %q", data)
		}
		for _, name := range ParsePackages(data, 1000) {
			if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
				t.Fatalf("package %q couldn't be a file's name", name)
			}
		}
		s := string(data)
		if txt := text(s); !utf8.ValidString(txt) || utf8.ValidString(s) && txt != s {
			t.Fatalf("text(%q) = %q", s, txt)
		}
		if line := oneLine(s, 50); !utf8.ValidString(line) || utf8.RuneCountInString(line) > 50 || strings.ContainsFunc(line, unicode.IsControl) ||
			line != strings.TrimSpace(line) {
			t.Fatalf("oneLine(%q) = %q", s, line)
		}
		if p := prose(s); !utf8.ValidString(p) || strings.ContainsFunc(p, func(r rune) bool { return unicode.IsControl(r) && !strings.ContainsRune("\n\r\t", r) }) {
			t.Fatalf("prose(%q) = %q", s, p)
		}
		ParsePHPVersions(string(data))
		ParseCertificate(data)
		WordPressDatabase(data)
		Limit(string(data))
	})
}
