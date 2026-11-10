package remote

import (
	"bytes"
	"context"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vilanobeachflorida/racksail/internal/agent"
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
}

// isync refuses a Maildir++ store with a Path, and so does the
// simulation, which takes what the panel writes.
func TestSimulatedMbsync(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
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
