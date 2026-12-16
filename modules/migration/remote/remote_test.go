package remote

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"flag"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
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
	args = rsyncArgs(PullSpec{Dir: dir, Port: 22, User: "root", Addr: netip.MustParseAddr("203.0.113.7"),
		Source: "/home/acme/private/shop.htpasswd", Dest: StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q/acme/site/htpasswd-1", As: "acme"})
	golden(t, "rsync-as.golden", []byte(strings.Join(args, "\n")+"\n"))

	mail := IMAPSpec{Addr: addr, Username: `jo"@example.com`, Password: `p\a"ss`, Dest: StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q/acme/mailbox/mail"}
	golden(t, "mbsyncrc-system.golden", mbsyncConfig(mail))
	mail.CertFile, mail.STARTTLS = dir+"/"+certFile, true
	golden(t, "mbsyncrc.golden", mbsyncConfig(mail))
	golden(t, "openssl.golden", []byte(strings.Join(certArgs(netip.MustParseAddr("2001:db8::7"), 0, true, "mail.example.com"), "\n")+"\n"))

	fetch := CurlSpec{URL: "https://backups.example.net:8443/acme.tar.gz?token=no", Addr: netip.MustParseAddr("2001:db8::7"), Header: true, Dir: dir,
		Out: StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q/.download/.source.partial", MaxBytes: 1 << 30, BandwidthKiB: 2048, Resume: true}
	golden(t, "curl.golden", []byte(strings.Join(curlArgs(fetch), "\n")+"\n"))
	fetch = CurlSpec{URL: "https://203.0.113.7/backup.zip", Addr: netip.MustParseAddr("203.0.113.7"), Pin: "n4bQgYhMfWWaL+qgxVrQFaO/TxsrC4Is0V1sFbDwCgg=", Dir: dir,
		Out: StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q/.download/backup.partial", MaxBytes: 1 << 20, Conditional: true}
	golden(t, "curl-pinned.golden", []byte(strings.Join(curlArgs(fetch), "\n")+"\n"))
}

// isync refuses a Maildir++ store with a Path, and so does the
// simulation, which takes what the panel writes.
func TestSimulatedMbsync(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Packages: []string{"isync"}})
	t.Cleanup(func() { _ = m.Close() })
	if _, err := agent.EnsureUser.Call(ctx, agent.NewLocal(m.Backend(), nil), agent.EnsureUserInput{
		Name: User, System: true, Home: "/nonexistent", Locked: true,
	}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	addr := netip.MustParseAddr("192.0.2.77")
	src := &SimSource{Mail: map[string]SimMailbox{"jo": {Password: "pw", Maildir: "/mail/jo"}},
		Files: fstest.MapFS{"mail/jo/cur/1:2,S": {Data: []byte("Subject: hi\n\nhi\n")}}, TLSNames: []string{"mail.example.com"},
		Certificate: SimCertificate("test", []string{"mail.example.com"})}
	t.Cleanup(SimulateSource(addr, src))
	files := m.Backend().Files
	dest := StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q/jo/mail"
	run := func(conf []byte) system.Output {
		t.Helper()
		if err := files.WriteFile(ctx, "/run/mbsyncrc", conf, 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		out, err := simMbsync(ctx, m, system.Command{Path: programMbsync, Args: []string{"--config", "/run/mbsyncrc", "--quiet", "mail"}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	spec := IMAPSpec{Addr: addr, Username: "jo", Password: "pw", Dest: dest}
	withPath := bytes.Replace(mbsyncConfig(spec), []byte("MaildirStore near\n"), []byte("MaildirStore near\nPath \""+dest+"/\"\n"), 1)
	if out := run(withPath); out.ExitCode == 0 || !strings.Contains(string(out.Stderr), "incompatible") {
		t.Errorf("a Path beside Maildir++ was taken: %+v", out)
	}
	byName := bytes.Replace(mbsyncConfig(spec), []byte("Host 192.0.2.77"), []byte("Host mail.example.com"), 1)
	if out := run(byName); out.ExitCode == 0 {
		t.Error("mbsync looked a name up, which the panel never has it do")
	}
	// The certificate isn't good for the address, so only pinning it
	// gets through.
	if out := run(mbsyncConfig(spec)); out.ExitCode == 0 || !strings.Contains(string(out.Stderr), "certificate") {
		t.Errorf("a certificate that doesn't name the address was taken: %+v", out)
	}
	if err := files.WriteFile(ctx, "/run/server.pem", src.Certificate, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	spec.CertFile = "/run/server.pem"
	if out := run(mbsyncConfig(spec)); out.ExitCode != 0 {
		t.Fatalf("the copy failed: %s", out.Stderr)
	}
	if _, err := files.Stat(ctx, dest+"/cur/1:2,S"); err != nil {
		t.Errorf("the message didn't reach the inbox: %v", err)
	}
}

// A simulated source's links are what find and du see of them on a real
// server, as of an Unraid share kept on a pool alone, which /mnt/user has
// as a link to the pool's folder: find lists a link without going into
// it, and goes on through one on the way to where it starts, and du
// measures a link given it, unless told to follow it.
func TestSimulatedLinks(t *testing.T) {
	src := &SimSource{Files: fstest.MapFS{
		"mnt/user/media/film.mkv":          {Data: []byte("a film\n")},
		"mnt/cache/appdata/plex/prefs.xml": {Data: []byte("<Preferences/>\n")},
	}, Links: map[string]string{"/mnt/user/appdata": "/mnt/cache/appdata", "/mnt/user/gone": "/mnt/cache/gone"}}
	// What find prints comes in no order of its own.
	run := func(argv ...string) string {
		t.Helper()
		out := src.run(argv, nil)
		if out.Code != 0 {
			t.Errorf("%q failed (%d): %s", argv, out.Code, out.Stderr)
		}
		if path.Base(argv[0]) != "find" {
			return string(out.Stdout)
		}
		entries := strings.Split(strings.TrimSuffix(string(out.Stdout), "\x00"), "\x00")
		slices.Sort(entries)
		return strings.Join(entries, "|")
	}
	if got := run("find", "/mnt/user", "-mindepth", "1", "-maxdepth", "1", "-printf", `%y %p\0`); got != "d /mnt/user/media|l /mnt/user/appdata|l /mnt/user/gone" {
		t.Errorf("find lists %q", got)
	}
	if got := run("find", "/mnt/user", "-mindepth", "1", "-maxdepth", "1", "-printf", `%Y %p\0`); got != "N /mnt/user/gone|d /mnt/user/appdata|d /mnt/user/media" {
		t.Errorf("find lists %q of what the entries lead to", got)
	}
	if got := run("find", "/mnt/user", "-mindepth", "1", "-type", "d", "-print0"); got != "/mnt/user/media" {
		t.Errorf("find lists %q as directories", got)
	}
	if got := run("find", "/mnt/user/appdata/plex/", "-printf", `%P %y\0`); got != " d|prefs.xml f" {
		t.Errorf("find lists %q through the link", got)
	}
	if got := run("find", "/mnt/user/appdata/", "-mindepth", "1", "-type", "f", "-print0"); got != "/mnt/user/appdata/plex/prefs.xml" {
		t.Errorf("find prints %q through the link", got)
	}
	if got := run("du", "-sb", "--", "/mnt/user/appdata", "/mnt/user/appdata/plex"); got != "18\t/mnt/user/appdata\n15\t/mnt/user/appdata/plex\n" {
		t.Errorf("du measures %q", got)
	}
	if got := run("du", "-sbD", "--", "/mnt/user/appdata", "/mnt/user/media"); got != "15\t/mnt/user/appdata\n7\t/mnt/user/media\n" {
		t.Errorf("du -D measures %q", got)
	}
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
	if !reflect.DeepEqual(stats, PullStats{Files: 1234, Transferred: 12, Bytes: 5678901, Sent: 1024}) {
		t.Errorf("stats = %+v", stats)
	}
	// What a copy read as an account's user couldn't read is counted, and
	// the directory itself unreadable counts nothing, as the copy failed.
	denied := []byte(`rsync: [sender] send_files failed to open "/home/acme/public_html/.user.ini": Permission denied (13)
rsync: [sender] opendir "/home/acme/public_html/backups" failed: Permission denied (13)
rsync: [sender] send_files failed to open "/home/acme/public_html/gone.txt": No such file or directory (2)
rsync error: some files/attrs were not transferred (see previous errors) (code 23) at main.c(1338) [sender=3.2.7]
`)
	if n, skipped := ParseUnreadable(denied, "/home/acme/public_html"); n != 2 ||
		!slices.Equal(skipped, []string{"/home/acme/public_html/.user.ini", "/home/acme/public_html/backups"}) {
		t.Errorf("unreadable = %d %q", n, skipped)
	}
	for _, top := range []string{
		`rsync: [sender] opendir "/home/acme/public_html/." failed: Permission denied (13)`,
		`rsync: [sender] change_dir "/home/acme/public_html" failed: Permission denied (13)`,
		`rsync: [sender] link_stat "/home/acme/public_html/" failed: Permission denied (13)`,
	} {
		if n, _ := ParseUnreadable([]byte(string(denied)+top+"\n"), "/home/acme/public_html/"); n != 0 {
			t.Errorf("with %q, %d files were unreadable rather than the copy failing", top, n)
		}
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
		{"/usr/bin/hostname"},
		{"/bin/hostname", "--fqdn"},
		{"/usr/sbin/runuser", "-u", "postgres", "--", "/usr/bin/psql", "-XAt", "-F", "\t", "-c", "SELECT datname FROM pg_database"},
		{"/usr/sbin/runuser", "-u", "postgres", "--", "/usr/bin/psql", "-XAt", "-F", "\t", "-c",
			"SELECT datname, pg_database_size(datname) FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres' ORDER BY datname"},
		{"/usr/bin/mysql", "-e", "SELECT s.SCHEMA_NAME, COALESCE(SUM(t.data_length + t.index_length), 0) FROM information_schema.SCHEMATA s " +
			"LEFT JOIN information_schema.TABLES t ON t.table_schema = s.SCHEMA_NAME GROUP BY s.SCHEMA_NAME"},
		{"/usr/bin/mysql", "-e", "SELECT settings, sleeper, pg_settings_count FROM t"},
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
		{"/usr/bin/hostname", "attacker.example"},
		{"/usr/bin/hostname", "-F", "/tmp/name"},
		{"/usr/bin/hostname", "-f", "-s"},
		{"/usr/bin/mysql", "-e", `SELECT 1 \! touch /tmp/x`},
		{"/usr/bin/mysql", "-e", `SELECT 1 \. /root/script.sql`},
		{"/usr/sbin/runuser", "-u", "postgres", "--", "/usr/bin/psql", "-c", `SELECT 1 \! id`},
		{"/usr/bin/mysql", "-e", "SELECT SLEEP/**/(60)"},
		{"/usr/bin/mysql", "-e", "SELECT * FROM t FOR UPDATE"},
		{"/usr/bin/mysql", "-e", "SELECT * FROM t LOCK IN SHARE MODE"},
		{"/usr/bin/mysql", "-e", "SELECT NEXT VALUE FOR s"},
		{"/usr/bin/mysql", "-e", "SELECT release_lock('x')"},
	} {
		if err := checkRead(argv); err == nil {
			t.Errorf("%q was let through", argv)
		}
	}
	// A statement that selects can still call what does more than read.
	for _, q := range []string{
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity",
		"SELECT pg_cancel_backend(1234)",
		"SELECT lo_export(16384, '/tmp/x')",
		"SELECT lo_import('/etc/shadow')",
		"SELECT set_config('log_statement', 'none', false)",
		"SELECT nextval('orders_id_seq')",
		"SELECT setval('orders_id_seq', 1)",
		"SELECT pg_reload_conf()",
		"SELECT * FROM dblink('host=elsewhere', 'DELETE FROM t') AS t(n int)",
		"SELECT dblink_exec('DROP TABLE t')",
		"SELECT PG_TERMINATE_BACKEND (1234)",
		`SELECT pg_catalog."pg_terminate_backend"(1234)`,
		"SELECT pg_sleep_for('1 hour')",
		"SELECT pg_advisory_lock(1)",
		"SELECT pg_read_file('/etc/passwd')",
		"SELECT pg_ls_dir('/')",
		"SELECT query_to_xml('SELECT 1', true, true, '')",
		"SELECT pg_create_restore_point('x')",
		"SELECT pg_drop_replication_slot('x')",
		"SELECT pg_stat_reset()",
		"SELECT * INTO copied FROM t",
		"SELECT * FROM t FOR NO KEY UPDATE",
		"SELECT pg_terminate_backend -- \n(1)",
		`SELECT U&"pg!0074erminate_backend" UESCAPE '!'`,
	} {
		argv := []string{"/usr/sbin/runuser", "-u", "postgres", "--", "/usr/bin/psql", "-XAt", "-c", q}
		if err := checkRead(argv); err == nil {
			t.Errorf("%q was let through", q)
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

// A path is read as the first user other than root who owns a directory on
// the way, who could have it lead anywhere they read; a directory of root's
// that others may change, or an owner without a name, leaves no one to
// read it as.
func TestReaderOf(t *testing.T) {
	info := ParseStat([]byte(strings.Join([]string{
		"0 755 root /", "0 755 root /home", "1000 711 acme /home/acme", "0 755 root /home/acme/public_html",
		"0 1777 root /tmp", "1001 700 bob /tmp/bob", "0 755 root /var", "0 777 root /var/www", "0 755 root /var/www/site",
		"0 755 root /srv", "1002 755 UNKNOWN /srv/gone", "0 775 root /srv/team", "0 644 root /srv/file",
		"0 666 root /srv/open", "0 755 root /srv/my site",
		"x 755 root /bad", "0 9z root /bad2", "0 755  /bad3", "0 755 root",
	}, "\n")))
	for _, bad := range []string{"/bad", "/bad2", "/bad3"} {
		if _, ok := info[bad]; ok {
			t.Errorf("%s read", bad)
		}
	}
	for p, want := range map[string]Reader{
		"/home/acme/public_html": {Path: "/home/acme/public_html", As: "acme"},
		"/tmp/bob/x":             {Path: "/tmp/bob/x", As: "bob"},
		"/var/www/site":          {Path: "/var/www/site", Shared: "/var/www"},
		"/srv/gone/x":            {Path: "/srv/gone/x", Shared: "/srv/gone"},
		"/srv/team":              {Path: "/srv/team", Shared: "/srv/team"},
		"/srv/file":              {Path: "/srv/file"},
		"/srv/open":              {Path: "/srv/open", Shared: "/srv/open"},
		"/srv/my site":           {Path: "/srv/my site"},
		"/srv/none/x":            {Path: "/srv/none/x"},
		"/srv/a\nb":              {Path: "/srv/a\nb", Shared: "/srv/a\nb"},
	} {
		if got := readerOf(p, info); got != want {
			t.Errorf("%q = %+v, want %+v", p, got, want)
		}
	}
	if got := ancestry("/home/acme/x/"); !slices.Equal(got, []string{"/", "/home", "/home/acme", "/home/acme/x"}) {
		t.Errorf("ancestry = %q", got)
	}
}

func FuzzParseStat(f *testing.F) {
	f.Add([]byte("0 755 root /\n1000 711 acme /home/acme\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for p, l := range ParseStat(data) {
			if p == "" || l.uid < 0 || l.user == "" || strings.Contains(p, "\n") {
				t.Fatalf("%q read as %+v", p, l)
			}
		}
	})
}

// What is root's all the way is read as root only while nobody else owns
// or may change a directory below it; one user who does reads it all, and
// more than one, or everyone, leaves no one to read it as. A directory of
// root's that its group may change is shared, whatever the group, as it is
// on the way.
func TestTreeOf(t *testing.T) {
	for out, want := range map[string]Reader{
		"": {Path: "/p"},
		"www-data www-data 33 755 /p/storage\nwww-data www-data 33 755 /p/storage/logs\n": {Path: "/p", As: "www-data"},
		"root www-data 33 775 /p/uploads\n":                                               {Path: "/p", Shared: "/p/uploads"},
		"www-data www-data 33 775 /p/cache\n":                                             {Path: "/p", As: "www-data"},
		"deploy www-data 33 775 /p/x\n":                                                   {Path: "/p", Shared: "/p/x"},
		"root root 0 1777 /p/tmp\nbob bob 1001 700 /p/tmp/bob\n":                          {Path: "/p", As: "bob"},
		"root root 0 777 /p/open\n":                                                       {Path: "/p", Shared: "/p/open"},
		"root root 0 775 /p/group\n":                                                      {Path: "/p", Shared: "/p/group"},
		"root wheel 0 770 /p/wheel\n":                                                     {Path: "/p", Shared: "/p/wheel"},
		"root root 0 3775 /p/sticky\n":                                                    {Path: "/p"},
		"bob root 0 775 /p/bob\n":                                                         {Path: "/p", As: "bob"},
		"1005 1005 1005 755 /p/gone\n":                                                    {Path: "/p", Shared: "/p/gone"},
		"www-data www-data 33 755 /p/a\nbob bob 1001 755 /p/b\n":                          {Path: "/p", Shared: "/p/b"},
		"root root 0 9x9 /p/odd\n":                                                        {Path: "/p", Shared: "/p/odd"},
		"short line\n":                                                                    {Path: "/p"},
		"bob bob 1001 755 /q/b\nbob bob 1001 755 /pp/b\nroot root 0 777 /p\n":             {Path: "/p"},
	} {
		if got := treeOf(Reader{Path: "/p"}, []byte(out)); got != want {
			t.Errorf("%q = %+v, want %+v", out, got, want)
		}
	}
}

func FuzzTreeOf(f *testing.F) {
	f.Add("/p", []byte("root www-data 33 775 /p/uploads\nroot root 0 775 /p/group\n"))
	f.Add("/srv/site/", []byte("bob bob 1001 700 /srv/site/a\n1005 1005 1005 755 /srv/site/b\n"))
	f.Fuzz(func(t *testing.T, p string, out []byte) {
		got := treeOf(Reader{Path: p}, out)
		if got.Path != p {
			t.Fatalf("the path changed to %q", got.Path)
		}
		if got.As != "" && (got.Shared != "" || !userPattern.MatchString(got.As)) {
			t.Fatalf("%q read as %+v", out, got)
		}
		if got.Shared != "" && !strings.HasPrefix(got.Shared, strings.TrimSuffix(p, "/")+"/") {
			t.Fatalf("%q is shared outside %q", got.Shared, p)
		}
	})
}

func FuzzParseUnreadable(f *testing.F) {
	f.Add([]byte(`rsync: [sender] opendir "/home/acme/private" failed: Permission denied (13)`+"\n"), "/home/acme/")
	f.Add([]byte(`rsync: [sender] send_files failed to open "/home/acme/.": Permission denied (13)`), "/home/acme")
	f.Fuzz(func(t *testing.T, stderr []byte, src string) {
		n, skipped := ParseUnreadable(stderr, src)
		if n < int64(len(skipped)) || len(skipped) > maxSkipped || n > int64(strings.Count(string(stderr), "Permission denied (13)")) {
			t.Fatalf("%q counted %d with %q", stderr, n, skipped)
		}
		for _, p := range skipped {
			if !utf8.ValidString(p) || p == "" {
				t.Fatalf("%q kept %q", stderr, p)
			}
		}
	})
}

// One read answers with files up to maxReadTotal in all, leaving the rest
// for the next, but always with one file, which fits within its own limit;
// reading many files reads again what an answer left.
func TestReadBudget(t *testing.T) {
	b := readBudget{out: &ReadOutput{Files: map[string][]byte{}}}
	if !b.fits("big", maxReadTotal+1) {
		t.Fatal("the first file read didn't fit")
	}
	b.add("big", []byte("x"))
	b.used = maxReadTotal - 2
	if !b.fits("small", 2) {
		t.Error("a file that fits what is left didn't fit")
	}
	b.add("small", []byte("yy"))
	if b.fits("more", 1) || !slices.Equal(b.out.Left, []string{"more"}) {
		t.Errorf("a file past the total fitted: %v", b.out.Left)
	}

	asked := [][]string{}
	got, err := readAll([]string{"a", "b", "c"}, func(names []string) (ReadOutput, error) {
		asked = append(asked, slices.Clone(names))
		out := ReadOutput{Files: map[string][]byte{names[0]: []byte(names[0])}, Left: slices.Clone(names[1:])}
		if names[0] == "b" {
			// What isn't there is left out of the answer.
			out.Files = map[string][]byte{}
			out.Left = nil
			if len(names) > 1 {
				out.Files[names[1]] = []byte(names[1])
			}
		}
		return out, nil
	})
	if err != nil || len(got) != 2 || string(got["a"]) != "a" || string(got["c"]) != "c" || len(asked) != 2 {
		t.Errorf("reading three files: %q %v, asked %q", got, err, asked)
	}
	if _, err := readAll([]string{"a"}, func([]string) (ReadOutput, error) {
		return ReadOutput{Files: map[string][]byte{}, Left: []string{"a"}}, nil
	}); err == nil {
		t.Error("an answer with nothing but files left went round again")
	}
}

// Reading more than one answer holds, out of an archive or a mounted
// directory, answers with what fits and names the rest, which ReadFiles
// reads next; a link is never read through.
func TestReadsInTurns(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Packages: []string{"sshpass"}})
	t.Cleanup(func() { _ = m.Close() })
	client := agent.NewLocal(m.Backend(), nil)
	if _, err := agent.EnsureUser.Call(ctx, client, agent.EnsureUserInput{Name: User, System: true, Home: "/nonexistent", Locked: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	was := maxReadTotal
	maxReadTotal = 10
	t.Cleanup(func() { maxReadTotal = was })
	files := m.Backend().Files
	owner := store.ID("mig_01h455vb4pex5vsknk084sn02q")
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: 6})
		_, _ = tw.Write([]byte(name[:1] + "-file"))
	}
	_ = tw.Close()
	stage := StagingDir(owner)
	for _, dir := range []string{StagingRoot, stage, "/mnt", "/mnt/old"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, stage+"/backup.tar", buf.Bytes(), 0o600, system.Owner{User: User}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := files.WriteFile(ctx, "/mnt/old/"+name, []byte(name[:1]+"-file"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.Symlink(ctx, "/etc/shadow", "/mnt/old/link.txt"); err != nil {
		t.Fatal(err)
	}
	opts := agent.CallOptions{Owner: owner}
	one, err := ReadArchive.Call(ctx, client, ReadArchiveInput{Archive: ArchiveRef{Path: stage + "/backup.tar"}, Names: []string{"a.txt", "b.txt", "c.txt", "gone.txt"}}, opts)
	if err != nil || len(one.Files) != 1 || string(one.Files["a.txt"]) != "a-file" || !slices.Equal(one.Left, []string{"b.txt", "c.txt"}) {
		t.Fatalf("one read of the archive: %q left %v, %v", one.Files, one.Left, err)
	}
	a, err := OpenArchive(ctx, client, owner, stage+"/backup.tar")
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.ReadFiles(ctx, 0, "a.txt", "b.txt", "c.txt", "gone.txt")
	if err != nil || len(got) != 3 || string(got["c.txt"]) != "c-file" {
		t.Errorf("the archive's files: %q %v", got, err)
	}
	mnt := &Mounted{client: client, owner: owner, root: "/mnt/old"}
	got, err = mnt.ReadFiles(ctx, 0, "a.txt", "b.txt", "c.txt", "link.txt")
	if err != nil || len(got) != 3 || string(got["b.txt"]) != "b-file" {
		t.Errorf("the mounted directory's files: %q %v", got, err)
	}
	if _, ok := got["link.txt"]; ok {
		t.Error("a link was read through")
	}
}

// lateFiles says the directories of late aren't there the first time each
// is looked for, as another call makes it just after this one looked.
type lateFiles struct {
	system.Files
	late map[string]bool
}

func (f lateFiles) Stat(ctx context.Context, p string) (system.FileInfo, error) {
	if f.late[p] {
		delete(f.late, p)
		return system.FileInfo{}, system.ErrNotFound
	}
	return f.Files.Stat(ctx, p)
}

// A staging directory another call made between a call's look for it and
// its making it, as calls at once for one migration do, such as a scan's
// copies of several accounts' settings, is the call's to write in all the
// same through the view of the staging root the operations write in.
func TestStagingParentsMadeMeanwhileBeneathTheRoot(t *testing.T) {
	ctx := context.Background()
	files := sim.New(sim.Options{}).Backend().Files
	dir := StagingDir(store.NewID("mig")) + "/.cpanel"
	for _, d := range []string{"/srv", "/srv/racksail", StagingRoot, path.Dir(dir), dir} {
		if err := files.Mkdir(ctx, d, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	late := lateFiles{Files: files.Beneath(StagingRoot), late: map[string]bool{path.Dir(dir): true, dir: true}}
	if err := stagingParents(ctx, late, dir+"/acme.tar.gz"); err != nil {
		t.Fatalf("a directory made meanwhile: %v", err)
	}
	if len(late.late) != 0 {
		t.Errorf("%v weren't looked for", late.late)
	}
}
