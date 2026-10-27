package remote

import (
	"bytes"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

const dir = "/run/racksail/migration/0123456789abcdef01234567"

// What reaches ssh, rsync and mbsync is rendered from typed input alone,
// and kept in golden files.
func TestRendering(t *testing.T) {
	addr := netip.MustParseAddr("203.0.113.7")
	var b strings.Builder
	prog, args := sshArgs(dir, 2222, false, "root", addr, []string{"/usr/bin/mysql", "--batch", "-e", "SELECT 'it''s' FROM t"})
	b.WriteString(prog + "\n" + strings.Join(args, "\n") + "\n")
	golden(t, "ssh-key.golden", []byte(b.String()))

	b.Reset()
	prog, args = sshArgs(dir, 0, true, "admin", netip.MustParseAddr("2001:db8::7"), []string{"/usr/bin/cat", "/etc/hostname"})
	b.WriteString(prog + "\n" + strings.Join(args, "\n") + "\n")
	golden(t, "ssh-password.golden", []byte(b.String()))

	args = rsyncArgs(PullSpec{Dir: dir, Port: 22, Password: true, User: "root", Addr: netip.MustParseAddr("2001:db8::7"),
		Source: "/home/acme/public_html", Dest: StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q/acme/site/files", Directory: true,
		Exclude: []string{"/shop/", "*.log"}, BandwidthKiB: 2048})
	golden(t, "rsync.golden", []byte(strings.Join(args, "\n")+"\n"))

	golden(t, "mbsyncrc.golden", mbsyncConfig(IMAPSpec{Addr: addr, Username: `jo"@example.com`, Password: `p\a"ss`, Dest: StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q/acme/mailbox/mail", Name: "mail.example.com"}))
}

// A remote command reads back as the argument vector it was written from,
// whatever the arguments hold.
func TestRemoteCommandRoundTrip(t *testing.T) {
	for _, argv := range [][]string{
		{"/usr/bin/cat", "/etc/hostname"},
		{"/usr/bin/mysql", "--batch", "-e", "SELECT a, b FROM t WHERE x = 'it''s' AND y = \"q\""},
		{"/usr/bin/grep", "-aH", "", "--", "/var/named/example.com.db", "/home/a b/$HOME/*"},
		{"/usr/bin/find", "/var/www", "-name", "*.php", "-print0"},
	} {
		got, err := ParseRemoteCommand(RemoteCommand(argv))
		if err != nil || !slices.Equal(got, argv) {
			t.Errorf("%q came back as %q (%v)", argv, got, err)
		}
	}
	for _, line := range []string{"exec /usr/bin/env LC_ALL=C LANG=C cat $(id)", "cat /etc/passwd", "exec /usr/bin/env LC_ALL=C LANG=C a; b"} {
		if _, err := ParseRemoteCommand(line); err == nil {
			t.Errorf("%q was read", line)
		}
	}
}

func TestParsers(t *testing.T) {
	stats := ParseRsyncStats([]byte("\nNumber of files: 1,234 (reg: 1,000, dir: 234)\nNumber of regular files transferred: 12\nTotal file size: 5,678,901 bytes\nTotal transferred file size: 1,024 bytes\nLiteral data: 1,024 bytes\n"))
	if stats != (PullStats{Files: 1234, Transferred: 12, Bytes: 5678901, Sent: 1024}) {
		t.Errorf("stats = %+v", stats)
	}
	key, fp := HostKeyFor("a seed")
	keys := ParseKeyscan([]byte("# old.example.com:22 SSH-2.0-OpenSSH_9.2\n203.0.113.7 " + key + "\nnot a key line\n203.0.113.7 ssh-rsa AAAA!!\n"))
	if len(keys) != 1 || keys[0].Fingerprint != fp || keys[0].Type != "ssh-ed25519" {
		t.Fatalf("keys = %+v", keys)
	}
	if _, ok := MatchKey(keys, fp); !ok {
		t.Error("the key wasn't matched by its fingerprint")
	}
	if err := checkKnown(key, "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"); err == nil {
		t.Error("a key with another fingerprint was taken")
	}
	files := ParseGrepFiles([]byte("/a/b.conf:one\n/a/b.conf:two:three\n/a/b:x\n/c:\n"), []string{"/a/b", "/a/b.conf", "/c"})
	if string(files["/a/b.conf"]) != "one\ntwo:three\n" || string(files["/a/b"]) != "x\n" || string(files["/c"]) != "\n" {
		t.Errorf("files = %q", files)
	}
}

// What a source runs while it is read is held to programs and arguments
// that only read.
func TestCheckRead(t *testing.T) {
	for _, argv := range [][]string{
		{"/usr/bin/cat", "/etc/passwd"},
		{"/usr/bin/mysql", "--batch", "--skip-column-names", "-e", "SELECT User FROM mysql.user"},
		{"/usr/bin/find", "/home", "-maxdepth", "1", "-print0"},
		{"/usr/bin/crontab", "-l", "-u", "acme"},
		{"/usr/sbin/runuser", "-u", "postgres", "--", "/usr/bin/psql", "-XAt", "-F", "\t", "-c", "SELECT datname FROM pg_database"},
	} {
		if err := checkRead(argv); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
	for _, argv := range [][]string{
		{"/bin/sh", "-c", "id"},
		{"/usr/bin/rm", "-rf", "/"},
		{"/usr/bin/mysql", "-e", "DROP DATABASE x"},
		{"/usr/bin/mysql", "-e", "SELECT 1; DROP DATABASE x"},
		{"/usr/bin/mysql", "-e", "SELECT * FROM t INTO OUTFILE '/tmp/x'"},
		{"/usr/bin/mysql", "--init-command=DROP DATABASE x", "-e", "SELECT 1"},
		{"/usr/bin/find", "/", "-delete"},
		{"/usr/bin/find", "/", "-exec", "rm", "{}", ";"},
		{"/usr/bin/crontab", "-r"},
		{"/usr/sbin/runuser", "-u", "root", "--", "/bin/sh"},
	} {
		if err := checkRead(argv); err == nil {
			t.Errorf("%q was let through", argv)
		}
	}
	if err := checkDump([]string{"/usr/bin/mysqldump", "--single-transaction", "acme_wp"}); err != nil {
		t.Error(err)
	}
	for _, argv := range [][]string{
		{"/usr/bin/mysqldump", "--result-file=/etc/passwd", "acme_wp"},
		{"/usr/bin/mysqldump", "--tab", "/tmp", "acme_wp"},
		{"/usr/bin/mysqldump", "a", "b"},
		{"/usr/bin/cat", "/etc/shadow"},
	} {
		if err := checkDump(argv); err == nil {
			t.Errorf("the dump %q was let through", argv)
		}
	}
	if err := checkStaging(StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q/a/b"); err != nil {
		t.Error(err)
	}
	for _, p := range []string{"/etc/passwd", StagingRoot + "/../x", StagingRoot + "/notanid/x", StagingRoot} {
		if checkStaging(p) == nil {
			t.Errorf("%s was taken as a staging path", p)
		}
	}
}

func FuzzParseRemoteCommand(f *testing.F) {
	f.Add("exec /usr/bin/env LC_ALL=C LANG=C /usr/bin/cat '/a b'")
	f.Add(`exec /usr/bin/env LC_ALL=C LANG=C x "a\"b" 'c'\''d'`)
	f.Fuzz(func(t *testing.T, line string) {
		argv, err := ParseRemoteCommand(line)
		if err != nil {
			return
		}
		again, err := ParseRemoteCommand(RemoteCommand(argv))
		if err != nil || !slices.Equal(again, argv) {
			t.Fatalf("%q read as %q, which writes back as %q", line, argv, again)
		}
	})
}

func FuzzParseKeyscan(f *testing.F) {
	key, _ := HostKeyFor("fuzz")
	f.Add([]byte("host " + key + "\n# comment\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, k := range ParseKeyscan(data) {
			if _, err := Fingerprint(k.Key); err != nil {
				t.Fatalf("a key that doesn't read came out: %q", k.Key)
			}
		}
	})
}

func FuzzParseRsyncStats(f *testing.F) {
	f.Add([]byte("Number of files: 3\nTotal file size: 12 bytes\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		s := ParseRsyncStats(data)
		if s.Files < 0 || s.Bytes < 0 || s.Sent < 0 || s.Transferred < 0 {
			t.Fatalf("negative stats %+v", s)
		}
	})
}

func FuzzParseGrepFiles(f *testing.F) {
	f.Add([]byte("/a:1\n/a:2\n/b:x"), "/a", "/b")
	f.Fuzz(func(t *testing.T, data []byte, a, b string) {
		for p := range ParseGrepFiles(data, []string{a, b}) {
			if p != a && p != b {
				t.Fatalf("lines of %q, which wasn't asked for", p)
			}
		}
	})
}
