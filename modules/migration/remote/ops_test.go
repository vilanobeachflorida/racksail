package remote_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// mbsync connects to the address the panel checked and takes only the
// certificate the server showed for its name, which the system's
// authorities vouched for.
func TestPullMail(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.150", fixtures.Generic(), nil)
	files := env.Machine.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if _, err := files.Stat(ctx, dir); err != nil {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	box := src.Info.Mail["jo@example.org"]
	in := remote.PullMailInput{Addr: src.Addr, Name: "mail.example.org", Username: "jo@example.org", Password: box.Password,
		Dest: remote.StagingDir(store.ID("mig_01h455vb4pex5vsknk084sn02q")) + "/jo/mail"}
	out, err := remote.PullMail.Call(ctx, env.Agent, in, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Messages != 3 {
		t.Errorf("%d messages came over", out.Messages)
	}
	if _, err := files.Stat(ctx, in.Dest+"/.Archive/cur"); err != nil {
		t.Errorf("the folder didn't come over beside the inbox: %v", err)
	}
	if entries, _ := files.ReadDir(ctx, "/run/racksail/migration"); len(entries) != 0 {
		t.Errorf("the calls left %+v", entries)
	}

	in.Name = "other.example.org"
	if _, err := remote.PullMail.Call(ctx, env.Agent, in, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "hostname mismatch") {
		t.Errorf("a certificate for another name was taken: %v", err)
	}
	// Without the name, the system's authorities check the certificate
	// against the address, which it doesn't name.
	in.Name = ""
	if _, err := remote.PullMail.Call(ctx, env.Agent, in, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("a certificate that doesn't name the address was taken: %v", err)
	}
}

// A zone is written beside the old file and renamed over it, so the name
// server never reads half of one, and what failed leaves nothing behind.
func TestUpdateZone(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.151", fixtures.CWP(), cwp.Queries)
	s := env.Dial(t, src, store.ID("mig_01h455vb4pex5vsknk084sn02q"))
	const file = "/var/named/example.com.db"
	zone := "$TTL 300\nexample.com. 300 IN A 203.0.113.9\n"
	if err := s.UpdateZone(ctx, "example.com", file, []byte(zone)); err != nil {
		t.Fatal(err)
	}
	if got, _ := src.Sim.Written(file); string(got) != zone {
		t.Errorf("the zone is\n%s", got)
	}
	if _, ok := src.Sim.Written(file + ".racksail-new"); ok {
		t.Error("the new file was left beside the zone")
	}
	var progs []string
	for _, argv := range src.Sim.Ran() {
		progs = append(progs, argv[0])
	}
	want := []string{"/usr/bin/cp", "/usr/bin/tee", "/usr/bin/mv", "/usr/sbin/rndc"}
	if !slices.Equal(progs[len(progs)-4:], want) {
		t.Errorf("the source ran %q", progs)
	}
	if err := s.UpdateZone(ctx, "example.org", "/var/named/example.org.db", []byte(zone)); err == nil {
		t.Error("a zone without a file was written")
	}
	if _, ok := src.Sim.Written("/var/named/example.org.db.racksail-new"); ok {
		t.Error("a failed write left its file")
	}
	// Only a zone's own file is written: named as the zone, directly where
	// the name server keeps zones, and none of the name server's own.
	conn := remote.Conn{Addr: src.Addr, User: "root", HostKey: src.HostKey, Fingerprint: src.Fingerprint, Password: "pw"}
	for _, ok := range []struct{ zone, file string }{
		{"example.com", "/var/named/example.com.db"},
		{"example.com", "/var/named/example.com"},
		{"example.com", "/var/lib/bind/db.example.com"},
		{"example.com", "/var/cache/bind/example.com.db"},
	} {
		if err := (remote.UpdateZoneInput{Conn: conn, Zone: ok.zone, Path: ok.file, Content: []byte(zone)}).Validate(); err != nil {
			t.Errorf("%s of %s: %v", ok.file, ok.zone, err)
		}
	}
	for _, bad := range []struct{ zone, file string }{
		{"example.com", "/var/named/evil-example.com.db"},
		{"example.com", "/var/named/example.com.db.bak"},
		{"example.com", "/etc/bind/db.example.com"},
		{"example.com", "/var/named/chroot/var/named/example.com.db"},
		{"named.ca", "/var/named/named.ca"},
		{"rndc.key", "/var/named/rndc.key"},
		{"named.conf.local", "/var/named/named.conf.local"},
		{"example.com", "/var/named/../../etc/example.com.db"},
		{"example.com", "/etc/shadow"},
	} {
		if err := (remote.UpdateZoneInput{Conn: conn, Zone: bad.zone, Path: bad.file, Content: []byte(zone)}).Validate(); err == nil {
			t.Errorf("%s was written as the file of %s", bad.file, bad.zone)
		}
	}
}

// A file read as an account's user comes over only when that user reads
// it, and a path's links are followed as the source follows them.
func TestPullFileAs(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.152", fixtures.CWP(), cwp.Queries)
	src.Sim.Links = map[string]string{"/home/acme/linked": "/root", "/home/acme/up": "../bluebird"}
	files := env.Machine.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if _, err := files.Stat(ctx, dir); err != nil {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	id := store.ID("mig_01h455vb4pex5vsknk084sn02q")
	s := env.Dial(t, src, id)
	got, err := s.Resolve(ctx, "/home/acme", "/home/acme/private/shop.htpasswd", "/home/acme/linked/.my.cnf", "/home/acme/up/x", "/home/acme/missing/y")
	want := []string{"/home/acme", "/home/acme/private/shop.htpasswd", "/root/.my.cnf", "/home/bluebird/x", "/home/acme/missing/y"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("resolved %q, %v", got, err)
	}
	dest := remote.StagingDir(id) + "/acme/site/htpasswd-1"
	if _, err := s.PullFile(ctx, "acme", "/home/acme/private/shop.htpasswd", dest, 0, 1<<20); err != nil {
		t.Fatalf("acme's own file: %v", err)
	}
	if data, err := files.ReadFile(ctx, dest, 1<<20); err != nil || !strings.HasPrefix(string(data), "staff:") {
		t.Errorf("the copy holds %q, %v", data, err)
	}
	for _, p := range []string{"/home/acme/linked/.my.cnf", "/home/bluebird/public_html/index.html"} {
		if _, err := s.PullFile(ctx, "acme", p, dest, 0, 1<<20); err == nil || !strings.Contains(err.Error(), "Permission denied") {
			t.Errorf("acme read %s: %v", p, err)
		}
	}
	root := remote.Conn{Addr: src.Addr, User: "root", HostKey: src.HostKey, Fingerprint: src.Fingerprint, Password: "pw"}
	for _, in := range []remote.PullInput{
		{Conn: root, Source: "/home/acme/x", Dest: dest, As: "-u", MaxBytes: 1 << 20},
		{Conn: root, Source: "/home/acme/x", Dest: dest, As: "acme root", MaxBytes: 1 << 20},
		{Conn: root, Source: "/home/acme/x/", Dest: dest, As: "acme", Directory: true, MaxBytes: 1 << 20},
		// Only root reads as another user.
		{Conn: remote.Conn{Addr: src.Addr, User: "admin", HostKey: src.HostKey, Fingerprint: src.Fingerprint, Password: "pw"},
			Source: "/home/acme/public_html", Dest: dest, As: "acme", Directory: true, MaxBytes: 1 << 20},
		// Every copy is held to the room it has.
		{Conn: root, Source: "/home/acme/public_html", Dest: dest, As: "acme", Directory: true},
		{Conn: root, Source: "/home/acme/public_html", Dest: dest, As: "acme", Directory: true, MaxBytes: -1},
		{Conn: root, Source: "/home/acme/public_html", Dest: dest, As: "acme", Directory: true, MaxBytes: remote.MaxCopyBytes + 1},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%+v was valid", in)
		}
	}
	if err := (remote.PullInput{Conn: root, Source: "/home/acme/public_html", Dest: dest, As: "acme", Directory: true, MaxBytes: 1 << 20}).Validate(); err != nil {
		t.Errorf("a directory read as its account's user: %v", err)
	}
	// The room of a disk of many TiB holds a copy to it alone, as one of a
	// share of media or a VM's disk image larger than an extraction takes.
	if err := (remote.PullInput{Conn: root, Source: "/mnt/user/media", Dest: dest, Directory: true, MaxBytes: 12 << 40}).Validate(); err != nil {
		t.Errorf("a copy with 12 TiB of room: %v", err)
	}
}

// rsync names each file before it writes it, and a copy that would write
// more than the room it has, as one of a site that grew since it was
// measured, is stopped then, before that file: what it wrote by then
// stays for the next copy, which brings only what changed, so a copy
// again of what the room holds goes through.
func TestPullStopsAtTheRoomItHas(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.157", fixtures.CWP(), cwp.Queries)
	files := env.Machine.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if _, err := files.Stat(ctx, dir); err != nil {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	id := store.ID("mig_01h455vb4pex5vsknk084sn02s")
	s := env.Dial(t, src, id)
	dest := remote.StagingDir(id) + "/acme/site/files"
	full, err := s.Pull(ctx, "", "/home/acme/public_html", dest, true, nil, 0, 12<<40)
	if err != nil || full.Bytes == 0 || full.Transferred < 2 {
		t.Fatalf("the whole site: %+v %v", full, err)
	}
	if err := files.RemoveAll(ctx, remote.StagingDir(id)); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Pull(ctx, "", "/home/acme/public_html", dest, true, nil, 0, full.Bytes-1); err == nil || !strings.Contains(err.Error(), "more than the room") {
		t.Fatalf("a copy past the room it has: %v", err)
	}
	copied := 0
	var walk func(dir string)
	walk = func(dir string) {
		list, err := files.ReadDir(ctx, dir)
		if err != nil {
			return
		}
		for _, f := range list {
			if f.IsDir() {
				walk(f.Path)
			} else {
				copied++
			}
		}
	}
	walk(dest)
	if copied >= int(full.Transferred) {
		t.Errorf("the copy past the room wrote all %d files", copied)
	}
	// What is copied already counts no more, so the rest fits.
	again, err := s.Pull(ctx, "", "/home/acme/public_html", dest, true, nil, 0, full.Bytes-1)
	if err != nil || again.Transferred != full.Transferred-int64(copied) || again.Bytes != full.Bytes {
		t.Errorf("a copy again: %+v %v, want %d files more", again, err, full.Transferred-int64(copied))
	}
	// Copying again with nothing changed writes nothing, so it needs no room.
	if same, err := s.Pull(ctx, "", "/home/acme/public_html", dest, true, nil, 0, 1); err != nil || same.Sent != 0 {
		t.Errorf("copying again with nothing changed: %+v, %v", same, err)
	}
	if _, err := s.PullFile(ctx, "", "/home/acme/public_html/wp-config.php", remote.StagingDir(id)+"/acme/wp-config.php", 0, 10); err == nil || !strings.Contains(err.Error(), "more than the room") {
		t.Errorf("a file past the room it has: %v", err)
	}
}

// A copy again writes each file that changed whole, but each takes the
// place of its copy before, so a share whose files all changed copies
// again in a room that holds only one of them; a file that really adds to
// the disk still stops the copy once the room is used.
func TestPullAgainCountsWhatItGivesBack(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.158", fixtures.CWP(), cwp.Queries)
	files := env.Machine.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if _, err := files.Stat(ctx, dir); err != nil {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	share := fstest.MapFS{}
	fill := func(name string, c byte, size int) {
		share["mnt/user/media/"+name] = &fstest.MapFile{Data: bytes.Repeat([]byte{c}, size), Mode: 0o644}
	}
	for _, name := range []string{"a.mkv", "b.mkv", "c.mkv", "d.mkv"} {
		fill(name, 'a', 4000)
	}
	src.Sim.Files = share
	id := store.ID("mig_01h455vb4pex5vsknk084sn02t")
	s := env.Dial(t, src, id)
	dest := remote.StagingDir(id) + "/media/files"
	if st, err := s.Pull(ctx, "", "/mnt/user/media", dest, true, nil, 0, 12<<40); err != nil || st.Transferred != 4 {
		t.Fatalf("the first copy: %+v %v", st, err)
	}
	for _, name := range []string{"a.mkv", "b.mkv", "c.mkv", "d.mkv"} {
		fill(name, 'b', 4000)
	}
	st, err := s.Pull(ctx, "", "/mnt/user/media", dest, true, nil, 0, 5000)
	if err != nil || st.Transferred != 4 {
		t.Fatalf("a copy again of four changed files in the room of one: %+v %v", st, err)
	}
	if data, err := files.ReadFile(ctx, dest+"/d.mkv", 1<<20); err != nil || !bytes.Equal(data, bytes.Repeat([]byte{'b'}, 4000)) {
		t.Errorf("the last file changed holds %d bytes, %v", len(data), err)
	}
	fill("e.mkv", 'e', 3000)
	fill("f.mkv", 'f', 3000)
	if _, err := s.Pull(ctx, "", "/mnt/user/media", dest, true, nil, 0, 5000); err == nil || !strings.Contains(err.Error(), "more than the room") {
		t.Errorf("two new files past the room: %v", err)
	}
}

// A directory read as an account's user brings what that user reads, and
// leaves the rest behind, saying so; when the account had the directory
// lead elsewhere, to what only root reads, nothing of it comes over, and
// what an earlier copy brought stays as it was.
func TestPullDirectoryAs(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.153", fixtures.CWP(), cwp.Queries)
	files := env.Machine.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if _, err := files.Stat(ctx, dir); err != nil {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	id := store.ID("mig_01h455vb4pex5vsknk084sn02r")
	s := env.Dial(t, src, id)
	dest := remote.StagingDir(id) + "/acme/site/files"
	// A file of root's in the account's site, as a backup root made there.
	src.Sim.Owners["/home/acme/public_html/wp-cron.php"] = "root"
	src.Sim.Modes["/home/acme/public_html/wp-cron.php"] = "600"
	stats, err := s.Pull(ctx, "acme", "/home/acme/public_html", dest, true, nil, 0, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Unreadable != 1 || !slices.Equal(stats.Skipped, []string{"/home/acme/public_html/wp-cron.php"}) || stats.Transferred == 0 {
		t.Errorf("stats = %+v", stats)
	}
	if _, err := files.Stat(ctx, dest+"/wp-config.php"); err != nil {
		t.Errorf("acme's own file didn't come over: %v", err)
	}
	if _, err := files.Stat(ctx, dest+"/wp-cron.php"); err == nil {
		t.Error("root's file came over")
	}
	// Read as root, everything comes over.
	if stats, err := s.Pull(ctx, "", "/home/acme/public_html", dest, true, nil, 0, 1<<20); err != nil || stats.Unreadable != 0 {
		t.Errorf("as root: %+v, %v", stats, err)
	}
	src.Sim.Links = map[string]string{"/home/acme/public_html": "/root"}
	if _, err := s.Pull(ctx, "acme", "/home/acme/public_html", dest, true, nil, 0, 1<<20); err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("acme's site leading to root's directory: %v", err)
	}
	if _, err := files.Stat(ctx, dest+"/.my.cnf"); err == nil {
		t.Error("root's file came over")
	}
	if _, err := files.Stat(ctx, dest+"/wp-config.php"); err != nil {
		t.Errorf("the earlier copy went: %v", err)
	}
}

// Readers follows links to where they lead and finds who owns the way
// there, on the source itself.
func TestReaders(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.154", fixtures.CWP(), cwp.Queries)
	s := env.Dial(t, src, store.ID("mig_01h455vb4pex5vsknk084sn02r"))
	src.Sim.Links = map[string]string{"/var/www/acme": "/home/acme/public_html"}
	src.Sim.Modes["/var/spool"] = "777"
	// Root's, with a directory of vmail's below it.
	src.Sim.Owners["/var/vmail/example.com/jo"] = "vmail"
	got, err := s.Readers(ctx, "/var/www/acme", "/home/acme/public_html/.htpasswd", "/etc/hostname", "/var/spool/cron", "/nowhere/x", "/var/vmail")
	if err != nil {
		t.Fatal(err)
	}
	want := []remote.Reader{
		{Path: "/home/acme/public_html", As: "acme"},
		{Path: "/home/acme/public_html/.htpasswd", As: "acme"},
		{Path: "/etc/hostname"},
		{Path: "/var/spool/cron", Shared: "/var/spool"},
		{Path: "/nowhere/x"},
		{Path: "/var/vmail", As: "vmail"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("readers = %+v", got)
	}
}

// Files whose lines fill more than a command's output keeps are read again
// in smaller batches, and one that fills it alone fails rather than come
// back cut short.
func TestReadFilesCutShort(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	big := strings.Repeat(strings.Repeat("a", 1023)+"\n", 3<<10)
	long := "/srv/" + strings.Repeat("d", 200)
	src := remotetest.Serve(t, "192.0.2.155", fstest.MapFS{
		"source.json": {Data: []byte(`{"hostname": "big.example.org", "hostKeySeed": "big.example.org", "passwords": {"root": "big-demo-password"}}`)},
		"files/srv/a": {Data: []byte(big)}, "files/srv/b": {Data: []byte(big)}, "files/srv/c": {Data: []byte(big)},
		"files" + long + "/lines": {Data: []byte(strings.Repeat("x\n", 170<<10))},
	}, nil)
	s := env.Dial(t, src, store.ID("mig_01h455vb4pex5vsknk084sn02r"))
	got, err := s.ReadFiles(ctx, []string{"/srv/a", "/srv/b", "/srv/c"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/srv/a", "/srv/b", "/srv/c"} {
		if string(got[p]) != big {
			t.Errorf("%s came back with %d bytes of %d", p, len(got[p]), len(big))
		}
	}
	if _, err := s.ReadFiles(ctx, []string{long + "/lines"}); !errors.Is(err, remote.ErrFileTooLarge) {
		t.Errorf("a file larger than is kept = %v", err)
	}
}

// A dump streams into its file through the staging directory's view, which
// replaces a link rather than following it, and the file takes its place
// only once the dump is whole.
func TestDump(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.153", fixtures.CWP(), cwp.Queries)
	files := env.Machine.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if _, err := files.Stat(ctx, dir); err != nil {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	id := store.ID("mig_01h455vb4pex5vsknk084sn02q")
	s := env.Dial(t, src, id)
	want, err := fs.ReadFile(fixtures.CWP(), "dumps/acme_wp.sql")
	if err != nil {
		t.Fatal(err)
	}
	dest := remote.StagingDir(id) + "/_server/database/acme_wp/dump.sql"
	size, err := s.Dump(ctx, []string{"/usr/bin/mysqldump", "--single-transaction", "acme_wp"}, dest, 0)
	if err != nil || size != int64(len(want)) {
		t.Fatalf("the dump kept %d bytes, %v", size, err)
	}
	if got, err := files.ReadFile(ctx, dest, 0); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the dump's file has %d bytes, %v", len(got), err)
	}

	// A dump that fails leaves the file it would have replaced.
	if _, err := s.Dump(ctx, []string{"/usr/bin/mysqldump", "--single-transaction", "missing"}, dest, 0); err == nil || !strings.Contains(err.Error(), "Unknown database") {
		t.Errorf("a failed dump: %v", err)
	}
	if got, _ := files.ReadFile(ctx, dest, 0); !bytes.Equal(got, want) {
		t.Errorf("a failed dump left %d bytes", len(got))
	}

	// A link where the dump goes is replaced, and what it named is left.
	if err := files.WriteFile(ctx, "/srv/racksail/elsewhere", []byte("kept"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.Remove(ctx, dest); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "/srv/racksail/elsewhere", dest); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dump(ctx, []string{"/usr/bin/mysqldump", "--single-transaction", "acme_wp"}, dest, 0); err == nil {
		t.Error("a dump went where a link is")
	}
	if got, _ := files.ReadFile(ctx, "/srv/racksail/elsewhere", 0); string(got) != "kept" {
		t.Errorf("the link's target became %q", got)
	}
}
