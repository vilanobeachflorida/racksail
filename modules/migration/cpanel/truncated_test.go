package cpanel

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// manyFiles are more files below dir than a listing has, past which the
// rest of the archive, in the order its files were packed, isn't listed.
func manyFiles(dir string) map[string]string {
	files := map[string]string{}
	for i := range 100050 {
		files[fmt.Sprintf("%s/f%06d", dir, i)] = ""
	}
	return files
}

// An archive whose listing stops short has what the account's settings
// name read by their names all the same: its cp/<user> by the archive's
// top directory, its domains' mailboxes, its databases and its sites, and
// the plan says what may be missing.
func TestScanTruncated(t *testing.T) {
	defer func(old func() time.Time) { now = old }(now)
	now = func() time.Time { return time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name, top string
		homeTar   bool
		dir       string
		warning   string
	}{
		// The backups cPanel makes keep the home inline, so its files
		// come before the settings packed after them.
		{"home inline", "backup-11.17.2026_01-00-00_acme", false, "homedir/aaa", "acme's archive holds more than 100000 files, so its listing stops short"},
		// pkgacct keeps it in homedir.tar, whose own listing stops short.
		{"homedir.tar", "cpmove-acme", true, "homedir/aaa", "acme's homedir.tar holds more than 100000 files, so its listing stops short"},
		// Files packed before cp/ leave the account's own file out.
		{"before cp/", "backup-11.17.2026_01-00-00_acme", false, "aaa", "acme's archive holds more than 100000 files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := uploaded(t, tc.top, tc.homeTar, manyFiles(tc.dir))
			inv := u.scan()
			if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" {
				t.Fatalf("accounts: %+v", inv.Accounts)
			}
			items := inv.Accounts[0].Items
			for _, key := range []string{"site:example.com", "mailbox:jo@example.com", "mailbox:sales@example.com",
				"autoresponder:sales@example.com", "database:acme_wp", "database:acme_shop", "dns_zone:example.com"} {
				if find(items, key) == nil {
					t.Errorf("no %s", key)
				}
			}
			if !warned(inv, tc.warning) {
				t.Errorf("no warning of %q among %+v", tc.warning, inv.Warnings)
			}
			if warned(inv, "everything is copied") {
				t.Error("the plan says everything is copied")
			}
			ts := transfersOf(t, u.open(), items)
			if tr := ts["mailbox:jo@example.com mail"]; !strings.HasSuffix(tr.Path, "mail/example.com/jo") {
				t.Errorf("jo's transfer: %+v", tr)
			}
			if tr := ts["database:acme_wp dump"]; tr.Path != tc.top+"/mysql/acme_wp.sql" {
				t.Errorf("acme_wp's transfer: %+v", tr)
			}
		})
	}
}

// A line of a mail domain's passwd naming a mailbox whose mail couldn't
// be where cPanel keeps it, with a slash in its name, is no mailbox, so
// the transfers of the rest stand.
func TestMailboxWithSlash(t *testing.T) {
	u := uploaded(t, "cpmove-acme", true, map[string]string{
		"homedir/etc/example.com/passwd": "jo:x:1001:1001::/home/acme/mail/example.com/jo:/home/acme\n" +
			"a//b:x:1001:1001::/home/acme/mail/example.com/a//b:/home/acme\n" +
			"c/:x:1001:1001::/home/acme/mail/example.com/c/:/home/acme\n",
	})
	inv := u.scan()
	items := inv.Accounts[0].Items
	if find(items, "mailbox:jo@example.com") == nil {
		t.Error("jo isn't listed")
	}
	for _, it := range items {
		if strings.Contains(it.Key, "/") && strings.HasPrefix(it.Key, "mailbox:") {
			t.Errorf("%s is listed", it.Key)
		}
	}
	// transfersOf validates them.
	transfersOf(t, u.open(), items)
}
