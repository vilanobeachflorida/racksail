package usb

import (
	"strings"
	"testing"
)

func lines(s ...string) []byte { return []byte(strings.Join(s, "\n") + "\n") }

func TestMergeAccounts(t *testing.T) {
	image := Accounts{
		Passwd: lines(
			"root:x:0:0:root:/root:/bin/bash",
			"www-data:x:33:33:www-data:/var/www:/usr/sbin/nologin",
			"racksail:x:998:998:Racksail:/var/lib/racksail:/usr/sbin/nologin",
			// The last image gave nut 107, and this server gave 108 to redis.
			"nut:x:106:109::/var/lib/nut:/usr/sbin/nologin",
			"tss:x:108:111::/var/lib/tpm:/bin/false",
			"fresh:x:120:120::/nonexistent:/usr/sbin/nologin"),
		Shadow: lines("root:*:20000:0:99999:7:::", "www-data:*:20000:0:99999:7:::", "racksail:!:20000::::::", "nut:!:20000::::::", "tss:!:20000::::::", "fresh:!:20000::::::"),
		Group: lines("root:x:0:", "sudo:x:27:", "www-data:x:33:", "racksail:x:998:", "nut:x:109:", "tss:x:111:", "fresh:x:120:",
			"docker:x:112:"),
		Gshadow: lines("root:*::", "sudo:*::", "docker:!::"),
	}
	server := Accounts{
		Passwd: lines(
			"root:x:0:0:root:/root:/bin/bash",
			"www-data:x:33:33:www-data:/var/www:/usr/sbin/nologin",
			"racksail:x:998:998:Racksail:/var/lib/racksail:/usr/sbin/nologin",
			"nut:x:107:110::/var/lib/nut:/usr/sbin/nologin",
			"redis:x:108:111::/var/lib/redis:/usr/sbin/nologin",
			"admin:x:1000:1000:Admin:/home/admin:/bin/bash"),
		Shadow:  lines("root:$6$set$x:20000:0:99999:7:::", "admin:$6$salt$hash:20000:0:99999:7:::"),
		Group:   lines("root:x:0:", "sudo:x:27:admin", "www-data:x:33:", "racksail:x:998:", "nut:x:110:", "redis:x:111:", "admin:x:1000:", "docker:x:112:admin"),
		Gshadow: lines("root:*::", "sudo:*::admin"),
		Subuid:  lines("site:1000000:65536"),
	}
	got, moved, err := MergeAccounts(server, image)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		// Whoever the server knows keeps their number, which files on its
		// pools carry.
		"nut":   "nut:x:107:110::/var/lib/nut:/usr/sbin/nologin",
		"redis": "redis:x:108:111::/var/lib/redis:/usr/sbin/nologin",
		"admin": "admin:x:1000:1000:Admin:/home/admin:/bin/bash",
		// New ones keep theirs when it's free, and otherwise get one
		// nobody has, with their own group's.
		"fresh": "fresh:x:120:120::/nonexistent:/usr/sbin/nologin",
		"tss":   "tss:x:999:999::/var/lib/tpm:/bin/false",
	} {
		if have := strings.Join(find(records(got.Passwd, passwdFields), name), ":"); have != want {
			t.Errorf("%s is %q, want %q", name, have, want)
		}
	}
	for name, want := range map[string]string{
		"sudo": "sudo:x:27:admin", "docker": "docker:x:112:admin", "tss": "tss:x:999:", "nut": "nut:x:110:",
	} {
		if have := strings.Join(find(records(got.Group, groupFields), name), ":"); have != want {
			t.Errorf("the group %s is %q, want %q", name, have, want)
		}
	}
	if have := find(records(got.Shadow, shadowFields), "root"); have == nil || have[1] != "$6$set$x" {
		t.Errorf("root's password is %v, not the one set on the server", have)
	}
	if string(got.Subuid) != "site:1000000:65536\n" {
		t.Errorf("the account's range is %q", got.Subuid)
	}
	// The image's own files of both have to be given to the right users.
	if moved.Users[106] != "nut" || moved.Users[108] != "tss" || len(moved.Users) != 2 {
		t.Errorf("users' files to give away: %v", moved.Users)
	}
	if moved.Groups[109] != "nut" || moved.Groups[111] != "tss" || len(moved.Groups) != 2 {
		t.Errorf("groups' files to give away: %v", moved.Groups)
	}
	// Merging what was merged changes nothing, as on the next start.
	again, _, err := MergeAccounts(got, image)
	if err != nil || string(again.Passwd) != string(got.Passwd) || string(again.Group) != string(got.Group) || string(again.Shadow) != string(got.Shadow) {
		t.Errorf("the next start changed the accounts (%v)", err)
	}
}

// Without its pool a server has only what the stick keeps of the
// administrator, who must be able to sign in and use sudo.
func TestMergeAdministratorOnly(t *testing.T) {
	image := Accounts{
		Passwd: lines("root:x:0:0:root:/root:/bin/bash", "sshd:x:103:65534::/run/sshd:/usr/sbin/nologin"),
		Shadow: lines("root:!*:20000:0:99999:7:::", "sshd:!:20000::::::"),
		Group:  lines("root:x:0:", "adm:x:4:", "sudo:x:27:", "systemd-journal:x:999:"),
	}
	server := Accounts{
		Passwd:  lines("root:x:0:0:root:/root:/bin/bash", "admin:x:1000:1000:Admin:/home/admin:/bin/bash", "anna:x:1001:1001::/home/anna:/bin/bash"),
		Shadow:  lines("root:!*:20000:0:99999:7:::", "admin:$6$salt$hash:20000:0:99999:7:::", "anna:$6$salt$other:20000:0:99999:7:::"),
		Group:   lines("root:x:0:", "adm:x:4:admin", "sudo:x:27:admin,anna", "systemd-journal:x:998:admin", "admin:x:1000:", "anna:x:1001:"),
		Gshadow: lines("sudo:*::admin,anna", "admin:!::"),
	}
	kept := server.Only("admin")
	for _, data := range [][]byte{kept.Passwd, kept.Shadow, kept.Group, kept.Gshadow} {
		if strings.Contains(string(data), "anna") {
			t.Errorf("the stick would keep someone else's entry: %s", data)
		}
	}
	got, moved, err := MergeAccounts(kept, image)
	if err != nil {
		t.Fatal(err)
	}
	if have := find(records(got.Passwd, passwdFields), "admin"); have == nil || have[passwdUID] != "1000" {
		t.Errorf("the administrator is %v", have)
	}
	if have := find(records(got.Passwd, passwdFields), "sshd"); have == nil {
		t.Error("SSH's own user is gone")
	}
	for _, g := range []string{"sudo", "adm", "systemd-journal"} {
		if have := find(records(got.Group, groupFields), g); have == nil || have[groupMembers] != "admin" {
			t.Errorf("the group %s is %v", g, have)
		}
	}
	if have := find(records(got.Shadow, shadowFields), "root"); have == nil || have[1] != "!*" {
		t.Errorf("root's password is %v, not the image's", have)
	}
	if moved.Groups[999] != "systemd-journal" {
		t.Errorf("groups' files to give away: %v", moved.Groups)
	}
}

func TestMergeAccountsRefusesBrokenNumbers(t *testing.T) {
	if _, _, err := MergeAccounts(Accounts{Passwd: lines("admin:x:one:1000::/home/admin:/bin/bash")}, Accounts{}); err == nil {
		t.Error("a user without a number was taken")
	}
}
