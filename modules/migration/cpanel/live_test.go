package cpanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// liveServer is a simulated cPanel server, with WHM's API, SSH and MySQL,
// and the machine whose migration reads it.
type liveServer struct {
	env *remotetest.Env
	src *remotetest.Source
	sim *fixtures.CPanelServer
	srv *httptest.Server
	id  store.ID
}

// newLiveServer serves a cPanel server whose account acme has the files
// of CPanelBackupWith with the changes given.
func newLiveServer(t *testing.T, changes map[string]string) *liveServer {
	t.Helper()
	ctx := context.Background()
	sim := fixtures.NewCPanelServer("whm-token", changes)
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.40", sim, Queries)
	// The staging root is there, as the module's installation makes it.
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if err := env.Machine.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	srv := httptest.NewUnstartedServer(sim)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return &liveServer{env: env, src: src, sim: sim, srv: srv, id: store.NewID("mig")}
}

// settings are a migration's settings for the server, the API's as the
// new-migration screen leaves them, with WHM's URL as cPanel's examples
// give it.
func (l *liveServer) settings() source.Settings {
	sum := sha256.Sum256(l.srv.Certificate().Raw)
	s := source.Settings{
		Reach:   source.ReachAPI,
		API:     &source.APISettings{URL: "https://192.0.2.40:2087/json-api/", CertSHA256: hex.EncodeToString(sum[:])},
		Options: map[string]string{fieldHostKey: l.src.Fingerprint, fieldPass: "set"},
	}
	s.Defaults()
	return s
}

func (l *liveServer) dial(ctx context.Context, network, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, l.srv.Listener.Addr().String())
}

// reacher opens the server as the migration's connect step does.
type reacher struct {
	t   *testing.T
	l   *liveServer
	api []source.APISettings
	ssh []hooks.SSHEndpoint
}

func (r *reacher) SSH(_ context.Context, ep *hooks.SSHEndpoint) (*remote.Session, error) {
	r.ssh = append(r.ssh, *ep)
	return r.l.env.Dial(r.t, r.l.src, r.l.id), nil
}

func (r *reacher) API(_ context.Context, s source.APISettings) (*source.APIClient, error) {
	r.api = append(r.api, s)
	return source.NewAPIClient(s, "whm-token", r.l.dial)
}

func (r *reacher) Uploaded(context.Context) (*remote.Archive, error) {
	return nil, errors.New("nothing is uploaded")
}

func (r *reacher) Fetch(context.Context, hooks.HTTPEndpoint, string) (*remote.Archive, error) {
	return nil, errors.New("nothing is fetched")
}

func (r *reacher) Mount(context.Context, string) (*remote.Mounted, error) {
	return nil, errors.New("nothing is mounted")
}

// open connects to the server and opens the importer, as each of the
// migration's jobs does, with room in the staging directory as given.
func (l *liveServer) open(t *testing.T, room int64) *Importer {
	t.Helper()
	ctx := context.Background()
	s, _ := source.Lookup(Name)
	env := source.Env{Migration: l.id, Settings: l.settings(), Reach: source.ReachAPI, BandwidthKiB: 512,
		Room: func(context.Context) int64 { return room }}
	if err := s.Connect(ctx, &env, &reacher{t: t, l: l}); err != nil {
		t.Fatal(err)
	}
	imp, err := s.Open(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	return imp.(*Importer)
}

// target is where a copy of acme's archive goes, with room as given.
func (l *liveServer) target(room int64) source.CopyTarget {
	return source.CopyTarget{Dest: remote.StagingDir(l.id) + "/.nested/" + liveID("acme"), MaxBytes: room, BandwidthKiB: 512,
		Open: func(ctx context.Context, p string) (*remote.Archive, error) {
			return remote.OpenArchive(ctx, l.env.Agent, l.id, p)
		}}
}

// The scan has pkgacct pack each account's settings alone and copies
// them, reads the home and MySQL on the server, and leaves out an account
// whose pkgacct failed with what it printed last; a copy has the archive
// made anew, whole when the site, mail and databases are chosen, which
// the copy's data comes out of, and the secrets are read on the server
// as they are after it: the mailboxes', the database users' and the FTP
// accounts'.
func TestLiveTransfer(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()
	l := newLiveServer(t, nil)

	inv, err := l.open(t, 1<<30).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" || inv.Accounts[0].Account.Plan == "" {
		t.Fatalf("accounts: %+v", inv.Accounts)
	}
	if inv.Source.Version != "11.124.0.5" || inv.Source.Hostname != "cpanel.example.net" {
		t.Errorf("the source: %+v", inv.Source)
	}
	for _, w := range []string{`broken doesn't come over: pkgacct didn't make the account's archive: pkgacct failed after "ERROR: the account broken has no home directory"`,
		"/home/cpmove-<account>.tar.gz", "PostgreSQL database acme_reports doesn't come over", "acme_shop@localhost's grant on acme\\_% is on a pattern"} {
		if !warned(inv, w) {
			t.Errorf("no warning of %q among %+v", w, inv.Warnings)
		}
	}
	items := inv.Accounts[0].Items
	for _, key := range []string{"site:example.com", "database:acme_wp", "database:acme_shop", "database_user:acme_wp", "database_user:acme_shop",
		"mailbox:jo@example.com", "mailbox:sales@example.com", "autoresponder:sales@example.com", "dns_zone:example.com"} {
		if find(items, key) == nil {
			t.Errorf("no %s", key)
		}
	}
	if find(items, "database_user:other_user") != nil {
		t.Error("another account's database user came over")
	}
	if db := find(items, "database:acme_wp"); db == nil || db.Database.Engine != "mariadb" || db.Database.Version != "10.6" || db.Data[0].SizeBytes != 65536 {
		t.Errorf("acme_wp: %+v", db)
	}
	// du sizes jo's Maildir, as the fixture's files take.
	if box := find(items, "mailbox:jo@example.com"); box == nil || box.Data[0].SizeBytes == 0 {
		t.Errorf("jo's mail: %+v", box)
	}
	if site := find(items, "site:example.com"); site == nil || site.Data[0].SizeBytes == 0 {
		t.Errorf("example.com's files: %+v", site)
	}
	if l.sim.Made() != 1 {
		t.Fatalf("the scan had %d archives made", l.sim.Made())
	}
	for _, q := range l.sim.Started() {
		if q.Get("tarroot") != "/home" || q.Get("compressionsetting") != "compress" || q.Get("low_priority") != "1" ||
			q.Get("skiphomedir") != "1" || q.Get("skipacctdb") != "1" {
			t.Errorf("the scan's pkgacct was started with %v", q)
		}
	}
	files := l.env.Machine.Backend().Files
	if got, err := files.ReadFile(ctx, remote.StagingDir(l.id)+"/.cpanel/acme.tar.gz", 1<<24); err != nil || string(got) != string(l.sim.Archive()) {
		t.Fatalf("the settings the scan read: %d bytes, %v", len(got), err)
	}

	// The copy's own importer, as the sync job opens one.
	imp := l.open(t, 1<<30)
	ts := transfersOf(t, imp, items)
	kept, ok := ts["#"+liveID("acme")]
	if !ok || kept.SizeBytes < 65536+32768 || !imp.Copies(kept) {
		t.Fatalf("the transfer that keeps acme's archive: %+v", kept)
	}
	if home := ts["#"+homeID("acme")]; home.Archive != liveID("acme") || home.Path != "cpmove-acme/homedir.tar" || home.SizeBytes == 0 {
		t.Errorf("homedir.tar's transfer: %+v", home)
	}
	if tr := ts["site:example.com files"]; tr.Archive != homeID("acme") || tr.Path != "public_html" {
		t.Errorf("example.com's transfer: %+v", tr)
	}
	if tr := ts["database:acme_wp dump"]; tr.Archive != liveID("acme") || tr.Path != "cpmove-acme/mysql/acme_wp.sql" {
		t.Errorf("acme_wp's transfer: %+v", tr)
	}
	// jo and the designer's FTP account change their passwords before the
	// copy.
	l.sim.Change(map[string]string{
		"homedir/etc/example.com/shadow": "jo:$6$renewedsalt$zyxwvutsrqponmlkjihgfedcbaZYXWVUTSRQPONMLKJIHGFEDCBA9876543210zyxwvutsrqpon:19700:0:99999:7:::\n",
		"proftpdpasswd": "designer@example.com:$6$renewedftp$4uDoQK0wH3aPzZ6V0JvL2bmFQ6q8b5yJ0bbZVZp2wWJ6bS8rU1Q0r3aV7mK3p9Fz6nE1jT0yQe8cL4sD2fG5h1" +
			":1001:1001::/home/acme/public_html/designer:/bin/ftpsh\n",
	})
	stats, err := imp.Copy(ctx, kept, l.target(1<<30))
	if err != nil {
		t.Fatal(err)
	}
	if stats.Bytes != int64(len(l.sim.Archive())) || l.sim.Made() != 2 {
		t.Fatalf("the copy: %+v, %d archives made", stats, l.sim.Made())
	}
	if q := l.sim.Started()[len(l.sim.Started())-1]; q.Get("user") != "acme" || q.Has("skiphomedir") || q.Has("skipacctdb") {
		t.Errorf("the copy's pkgacct was started with %v", q)
	}
	secrets := secretsOf(t, imp, items)
	if h := secrets["mailbox:jo@example.com passwordHash"]; !strings.Contains(h, "$6$renewedsalt$") {
		t.Errorf("jo's hash isn't the one jo has now: %q", h)
	}
	if h := secrets["database_user:acme_wp passwordHash"]; h != "*02C9A294B198A7CA52D0A0069FC975EB6A1AB7B7" {
		t.Errorf("acme_wp's hash: %q", h)
	}
	if h := secrets["sftp_user:designer@example.com passwordHash"]; !strings.Contains(h, "$6$renewedftp$") {
		t.Errorf("the designer's FTP hash isn't the one it has now: %q", h)
	}

	// A disk without room for the archive fails the copy before it is
	// copied.
	if _, err := l.open(t, 1<<30).Copy(ctx, kept, l.target(1024)); err == nil || !strings.Contains(err.Error(), "room") {
		t.Errorf("a copy with no room for it: %v", err)
	}
	for _, a := range l.sim.Auth() {
		if a != "whm root:whm-token" {
			t.Fatalf("WHM was asked with %q", a)
		}
	}
}

// A copy has pkgacct pack what the items chosen of the account need: the
// home for mail and sites, the databases for their dumps, and neither
// for a certificate, whose chain is written from the settings.
func TestLivePacksWhatIsChosen(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	defer func(old func() time.Time) { now = old }(now)
	now = func() time.Time { return time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	l := newLiveServer(t, nil)
	inv, err := l.open(t, 1<<30).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	for _, tc := range []struct {
		keys                  []string
		skipHome, skipDatabas bool
	}{
		{[]string{"mailbox:jo@example.com"}, false, true},
		{[]string{"database:acme_wp"}, true, false},
		{[]string{"certificate:example.com", "database:acme_wp"}, true, false},
		{[]string{"site:example.com", "database:acme_shop"}, false, false},
	} {
		var chosen []capabilities.ArchiveItem
		for _, key := range tc.keys {
			it := find(items, key)
			if it == nil {
				t.Fatalf("no %s", key)
			}
			chosen = append(chosen, *it)
		}
		imp := l.open(t, 1<<30)
		kept, ok := transfersOf(t, imp, chosen)["#"+liveID("acme")]
		if !ok {
			t.Fatalf("%v: no archive is kept", tc.keys)
		}
		if _, err := imp.Copy(ctx, kept, l.target(1<<30)); err != nil {
			t.Fatal(err)
		}
		q := l.sim.Started()[len(l.sim.Started())-1]
		if q.Get("skiphomedir") == "1" != tc.skipHome || q.Get("skipacctdb") == "1" != tc.skipDatabas {
			t.Errorf("%v: pkgacct was started with %v", tc.keys, q)
		}
	}
}

// A scan whose staging directory has no room for an account's settings
// leaves the account out and says why, and one that has no account
// fails.
func TestLiveNoRoom(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	l := newLiveServer(t, nil)
	_, err := l.open(t, 1024).Scan(context.Background())
	if err == nil || !strings.Contains(err.Error(), "room") {
		t.Fatalf("a scan without room: %v", err)
	}
	if _, err := l.env.Machine.Backend().Files.Stat(context.Background(), remote.StagingDir(l.id)+"/.cpanel/acme.tar.gz"); err == nil {
		t.Error("the archive was copied without room for it")
	}
}

// pkgacct prints nothing while it packs a large home, so one that writes
// nothing either for longer than it may is taken to have stopped, and its
// account is left out with the last line it printed, while one that
// writes is waited on until its archive is made: on a WHM that says the
// session runs, as one stuck on a hung mount does, as on one that can't
// say how a session stands, whose log alone says when it is done.
func TestLivePkgacctStalls(t *testing.T) {
	defer func(every, stall time.Duration) { pollEvery, stallAfter = every, stall }(pollEvery, stallAfter)
	pollEvery, stallAfter = time.Millisecond, time.Nanosecond
	ctx := context.Background()

	for _, noState := range []bool{false, true} {
		l := newLiveServer(t, nil)
		l.sim.Polls, l.sim.NoState = 6, noState
		_, err := l.open(t, 1<<30).Scan(ctx)
		if err == nil || !strings.Contains(err.Error(), `acme doesn't come over: pkgacct didn't make the account's archive: pkgacct stopped after "Copying homedir..."`) {
			t.Fatalf("without the session's state %v, a scan of an account whose pkgacct stopped: %v", noState, err)
		}
		if l.sim.Made() != 0 {
			t.Fatalf("without the session's state %v, pkgacct made %d archives", noState, l.sim.Made())
		}

		l = newLiveServer(t, nil)
		l.sim.Polls, l.sim.Writes, l.sim.NoState = 6, true, noState
		inv, err := l.open(t, 1<<30).Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(inv.Accounts) != 1 || l.sim.Made() != 1 {
			t.Fatalf("without the session's state %v, a scan of an account whose pkgacct writes: %d accounts, %d archives made",
				noState, len(inv.Accounts), l.sim.Made())
		}
	}
}

// pkgacct is given a while to pack an account's settings, after which the
// account is left out with why, and the others come over all the same.
func TestLiveSettingsTakeLong(t *testing.T) {
	defer func(every, settings time.Duration) { pollEvery, settingsFor = every, settings }(pollEvery, settingsFor)
	// acme's pkgacct is done in a few milliseconds, which a busy machine
	// running every package's tests at once can stretch well past 50.
	pollEvery, settingsFor = time.Millisecond, time.Second
	l := newLiveServer(t, nil)
	l.sim.AddAccount("bravo", "bravo.example")
	l.sim.Hangs = []string{"bravo"}
	inv, err := l.open(t, 1<<30).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" {
		t.Fatalf("accounts: %+v", inv.Accounts)
	}
	if !warned(inv, "bravo doesn't come over: pkgacct didn't make the account's archive: pkgacct wasn't done after 1s; scan again once that is seen to") {
		t.Errorf("no warning of bravo among %+v", inv.Warnings)
	}
}

// A scan keeps to its job's time: the accounts it is done with when the
// time nearly runs out come over, and those it isn't, here two whose
// pkgacct never finishes, are left out and named, rather than the scan
// failing; it ends early enough for the plan to be worked out.
func TestLiveScanKeepsToItsTime(t *testing.T) {
	defer func(every, reserve time.Duration) { pollEvery, scanReserve = every, reserve }(pollEvery, scanReserve)
	pollEvery, scanReserve = time.Millisecond, time.Second
	l := newLiveServer(t, nil)
	for _, user := range []string{"bravo", "charlie", "delta", "echo"} {
		l.sim.AddAccount(user, user+".example")
	}
	l.sim.Hangs = []string{"bravo", "charlie"}
	imp := l.open(t, 1<<30)
	deadline := time.Now().Add(4 * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(deadline); left < 500*time.Millisecond {
		t.Errorf("the scan left %s of its time for the plan", left)
	}
	var slugs []string
	for _, acct := range inv.Accounts {
		slugs = append(slugs, acct.Account.Slug)
	}
	if !slices.Equal(slugs, []string{"acme", "delta", "echo"}) {
		t.Errorf("accounts: %v", slugs)
	}
	if !warned(inv, "2 of the 6 accounts don't come over, as the scan's time ran out before it was done with them: bravo, charlie; scan again for them") {
		t.Errorf("no warning of bravo and charlie among %+v", inv.Warnings)
	}
}

// On a server with more accounts than one scan reads in its time, each
// scan starts with the accounts read longest ago, before them those no
// scan has read, as those the last scan's time ran out before, so they
// come over in turn rather than being left out every time.
func TestLiveScanTakesTurns(t *testing.T) {
	defer func(every, reserve time.Duration) { pollEvery, scanReserve = every, reserve }(pollEvery, scanReserve)
	pollEvery, scanReserve = time.Millisecond, time.Second
	ctx := context.Background()
	l := newLiveServer(t, nil)
	for _, user := range []string{"bravo", "charlie", "delta", "echo"} {
		l.sim.AddAccount(user, user+".example")
	}
	// delta and echo, the last in WHM's order, are left out of the first
	// scan, which has had no scan before it to go by.
	l.sim.Hangs = []string{"delta", "echo"}
	scan := func(d time.Duration) (*hooks.ImportInventory, error) {
		ctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return l.open(t, 1<<30).Scan(ctx)
	}
	inv, err := scan(4 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !warned(inv, "2 of the 6 accounts don't come over, as the scan's time ran out before it was done with them: delta, echo; scan again for them, as the next scan starts with them") {
		t.Fatalf("no warning of delta and echo among %+v", inv.Warnings)
	}
	imp := l.open(t, 1<<30)
	imp.live = newLive(imp.env)
	users := []string{"acme", "bravo", "broken", "charlie", "delta", "echo"}
	order := imp.scanOrder(ctx, users)
	if !slices.Equal(order[:3], []string{"broken", "delta", "echo"}) || !slices.Equal(slices.Sorted(slices.Values(order[3:])), []string{"acme", "bravo", "charlie"}) {
		t.Fatalf("the next scan's order: %v", order)
	}
	// The settings kept longest go first among those the first scan read.
	files := l.env.Machine.Backend().Files
	newest, at := "", time.Time{}
	for _, user := range order[3:] {
		info, err := files.Stat(ctx, imp.settingsPath(user))
		if err != nil {
			t.Fatal(err)
		}
		if info.ModTime.Before(at) {
			t.Errorf("%s, whose settings are older than those before it, comes after them: %v", user, order)
		}
		newest, at = user, info.ModTime
	}

	// A second scan, through which every pkgacct but broken's hangs,
	// starts with broken, delta and echo, and when broken's fails, the
	// account read longest ago; the account read last is the one it never
	// gets to.
	l.sim.Hang("acme", "bravo", "charlie", "delta", "echo")
	before := len(l.sim.Started())
	if _, err := scan(2 * time.Second); err == nil {
		t.Fatal("a scan that read no account didn't fail")
	}
	var started []string
	for _, q := range l.sim.Started()[before:] {
		started = append(started, q.Get("user"))
	}
	slices.Sort(started)
	want := slices.DeleteFunc(slices.Clone(users), func(u string) bool { return u == newest })
	if !slices.Equal(started, want) {
		t.Errorf("the second scan had pkgacct pack %v, not all but %s", started, newest)
	}
}

// An account the scan's time runs out on while it is read, its settings
// copied, keeps no settings, as one no scan read, so the next scan starts
// with it rather than taking it as read just now.
func TestLiveScanCutWhileReading(t *testing.T) {
	defer func(every, reserve time.Duration) { pollEvery, scanReserve = every, reserve }(pollEvery, scanReserve)
	pollEvery, scanReserve = time.Millisecond, time.Second
	ctx := context.Background()
	l := newLiveServer(t, nil)
	l.sim.AddAccount("bravo", "bravo.example")
	l.sim.Stall("list_mysql_databases_and_users", "bravo")
	// The scan ends a second before this, which leaves acme, read while
	// bravo stalls, room on a busy machine.
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	inv, err := l.open(t, 1<<30).Scan(sctx)
	if err != nil {
		t.Fatal(err)
	}
	if !warned(inv, "1 of the 3 accounts don't come over, as the scan's time ran out before it was done with them: bravo; scan again for them") {
		t.Fatalf("no warning of bravo among %+v", inv.Warnings)
	}
	imp := l.open(t, 1<<30)
	files := l.env.Machine.Backend().Files
	if _, err := files.Stat(ctx, imp.settingsPath("bravo")); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("bravo's settings, copied before the scan's time ran out on it, are kept: %v", err)
	}
	if _, err := files.Stat(ctx, imp.settingsPath("acme")); err != nil {
		t.Errorf("acme's settings, which the scan read: %v", err)
	}
	imp.live = newLive(imp.env)
	if order := imp.scanOrder(ctx, []string{"acme", "bravo", "broken"}); !slices.Equal(order, []string{"bravo", "broken", "acme"}) {
		t.Errorf("the next scan's order: %v", order)
	}
}

// A WHM that won't list an account's databases, as one whose token lacks
// the ACL for it, has the scan bring the account over without them and say
// so, while a copy, which can't tell which of the databases chosen are the
// account's, stops.
func TestLiveDatabasesNotListed(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()
	l := newLiveServer(t, nil)
	l.sim.Refuse("list_mysql_databases_and_users")
	inv, err := l.open(t, 1<<30).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" {
		t.Fatalf("accounts: %+v", inv.Accounts)
	}
	if !warned(inv, "acme's databases don't come over, as WHM doesn't list them: WHM refused list_mysql_databases_and_users: Access denied") {
		t.Errorf("no warning of acme's databases among %+v", inv.Warnings)
	}
	items := inv.Accounts[0].Items
	for _, it := range items {
		if it.Type == capabilities.ItemDatabase || it.Type == capabilities.ItemDatabaseUser {
			t.Errorf("%s came over", it.Key)
		}
	}
	site := find(items, "site:example.com")
	if site == nil || find(items, "mailbox:jo@example.com") == nil {
		t.Fatalf("acme's items: %+v", items)
	}
	if _, err := l.open(t, 1<<30).Transfers(ctx, []capabilities.ArchiveItem{*site}); err == nil || !strings.Contains(err.Error(), "WHM doesn't list acme's databases") {
		t.Errorf("a copy of an account whose databases WHM doesn't list: %v", err)
	}
}

// listaccts is asked for the accounts' names alone, which keeps its
// answer small on a server of many accounts, and the answer of a WHM that
// lists every field of every account all the same is read whole.
func TestLiveListsAccounts(t *testing.T) {
	const many = 20000
	for _, honoursWant := range []bool{true, false} {
		var mu sync.Mutex
		var wants []string
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			mu.Lock()
			wants = append(wants, q.Get("want"))
			mu.Unlock()
			var b strings.Builder
			b.WriteString(`{"metadata":{"result":1,"version":1,"reason":"OK"},"data":{"acct":[`)
			for i := range many {
				if i > 0 {
					b.WriteByte(',')
				}
				user := fmt.Sprintf("user%05d", i)
				if honoursWant && q.Get("want") == "user" {
					fmt.Fprintf(&b, `{"user":%q}`, user)
					continue
				}
				// Every field WHM lists of an account, as it does without want.
				fmt.Fprintf(&b, `{"user":%q,"domain":"%s.example","email":"owner@%s.example","plan":"Business","owner":"root",`+
					`"ip":"192.0.2.10","ipv6":[],"partition":"home","shell":"/bin/bash","theme":"jupiter","startdate":"24 Jan 15 10:00",`+
					`"unix_startdate":1706090400,"suspended":0,"suspendreason":"not suspended","suspendtime":null,"is_locked":0,`+
					`"disklimit":"10240M","diskused":"1024M","inodeslimit":"unlimited","inodesused":12345,"maxaddons":"5","maxftp":"unlimited",`+
					`"maxlst":"unlimited","maxparked":"unlimited","maxpop":"50","maxsql":"10","maxsub":"unlimited","max_defer_fail_percentage":"unlimited",`+
					`"max_email_per_hour":"unlimited","min_defer_fail_to_trigger_protection":5,"outgoing_mail_hold":0,"outgoing_mail_suspended":0,`+
					`"backup":1,"legacy_backup":0,"has_backup":1,"temporary":0,"uid":%d,"mailbox_format":"maildir","child_nodes":[]}`,
					user, user, user, 1000+i)
			}
			b.WriteString(`]}}`)
			_, _ = io.WriteString(w, b.String())
		}))
		srv.Config.ErrorLog = log.New(io.Discard, "", 0)
		srv.StartTLS()
		sum := sha256.Sum256(srv.Certificate().Raw)
		dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, srv.Listener.Addr().String())
		}
		api, err := source.NewAPIClient(whmSettings(source.APISettings{URL: "https://192.0.2.40:2087/", CertSHA256: hex.EncodeToString(sum[:])}), "whm-token", dial)
		if err != nil {
			t.Fatal(err)
		}
		users, err := (&live{api: api}).accounts(context.Background())
		srv.Close()
		if err != nil {
			t.Fatalf("listing the accounts of a WHM that honours want %v: %v", honoursWant, err)
		}
		if len(users) != many || users[0] != "user00000" || users[many-1] != fmt.Sprintf("user%05d", many-1) {
			t.Errorf("listing the accounts of a WHM that honours want %v: %d accounts", honoursWant, len(users))
		}
		if !slices.Equal(wants, []string{"user"}) {
			t.Errorf("listaccts was asked for %q", wants)
		}
	}
}

// WHM is asked with root's token as "whm root:<token>" when the settings
// leave the header as it comes, and below its own json-api/ whether the
// URL names it or not; SSH goes to the API's host.
func TestConnect(t *testing.T) {
	for _, tc := range []struct {
		in             source.APISettings
		url, h, prefix string
	}{
		{source.APISettings{URL: "https://cpanel.example.net:2087"}, "https://cpanel.example.net:2087", "Authorization", "whm root:"},
		{source.APISettings{URL: "https://cpanel.example.net:2087/json-api/", Header: "Authorization", Prefix: "Bearer "}, "https://cpanel.example.net:2087/", "Authorization", "whm root:"},
		{source.APISettings{URL: "https://cpanel.example.net:2087/cpsess123/json-api", Header: "authorization", Prefix: "whm reseller:"}, "https://cpanel.example.net:2087/cpsess123/", "authorization", "whm reseller:"},
		{source.APISettings{URL: "https://cpanel.example.net/whm/", Header: "X-Token"}, "https://cpanel.example.net/whm/", "X-Token", ""},
		{source.APISettings{URL: "https://cpanel.example.net:2087/json-api/json-api/?x=1"}, "https://cpanel.example.net:2087/?x=1", "Authorization", "whm root:"},
	} {
		got := whmSettings(tc.in)
		if got.URL != tc.url || got.Header != tc.h || got.Prefix != tc.prefix {
			t.Errorf("whmSettings(%+v) = %+v", tc.in, got)
		}
	}

	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	l := newLiveServer(t, nil)
	env := source.Env{Migration: l.id, Settings: l.settings(), Reach: source.ReachAPI}
	env.Settings.Options[fieldPort] = "2222"
	r := &reacher{t: t, l: l}
	if err := connect(context.Background(), &env, r); err != nil {
		t.Fatal(err)
	}
	if len(r.api) != 1 || r.api[0].Prefix != "whm root:" || r.api[0].URL != "https://192.0.2.40:2087/" {
		t.Errorf("the API was opened with %+v", r.api)
	}
	if len(r.ssh) != 1 || r.ssh[0].Host != "192.0.2.40" || r.ssh[0].Port != 2222 || r.ssh[0].User != "root" || r.ssh[0].Password != source.OptionSecret(fieldPass) {
		t.Errorf("SSH was opened with %+v", r.ssh)
	}
	var ver struct {
		Version string `json:"version"`
	}
	if err := newLive(env).whm(context.Background(), "version", nil, &ver); err != nil || ver.Version != "11.124.0.5" {
		t.Errorf("WHM's version: %q %v", ver.Version, err)
	}
}

// A package's limits come over as its plan's, WHM's unlimited and a limit
// past any a server could reach as none, never as one that wrapped
// around.
func TestPlanOf(t *testing.T) {
	plan, ok := planOf(whmPackage{Name: "Business", Quota: "10240", MaxPOP: "50", MaxSQL: float64(10), MaxSub: "unlimited", MaxAddon: "5"})
	if want := map[string]int64{"web.disk": 10240 << 20, "web.sites": 6, "mail.mailboxes": 50, "databases.databases": 10}; !ok || plan.name != "Business" || !maps.Equal(plan.limits, want) {
		t.Errorf("Business = %+v", plan)
	}
	huge, ok := planOf(whmPackage{Name: "Huge", Quota: "17592186044417", MaxAddon: "9223372036854775807", MaxPOP: float64(1e300), MaxSQL: "-1"})
	if !ok || len(huge.limits) != 0 {
		t.Errorf("Huge = %+v", huge)
	}
	if _, ok := planOf(whmPackage{Name: "  "}); ok {
		t.Error("a package with no name came over")
	}
}

// The secrets are read on the server after the copies, whatever became
// of the copy's archive: the hashes of a domain gone from the account
// among them, from its shadow file in the home.
func TestLiveSecretsAfterCopy(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()
	l := newLiveServer(t, map[string]string{
		"homedir/etc/gone.example/passwd": "old:x:1001:1001::/home/acme/mail/gone.example/old:/home/acme\n",
		"homedir/etc/gone.example/shadow": "old:$6$gonesalt$abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstu:19700::::::\n",
	})
	inv, err := l.open(t, 1<<30).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	if find(items, "mailbox:old@gone.example") == nil {
		t.Fatal("old@gone.example isn't listed")
	}
	imp := l.open(t, 1<<30)
	kept := transfersOf(t, imp, items)["#"+liveID("acme")]
	target := l.target(1 << 30)
	if _, err := imp.Copy(ctx, kept, target); err != nil {
		t.Fatal(err)
	}
	if err := l.env.Machine.Backend().Files.Remove(ctx, target.Dest); err != nil {
		t.Fatal(err)
	}
	secrets := secretsOf(t, imp, items)
	if h := secrets["mailbox:jo@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$saltsalt$") {
		t.Errorf("jo's hash: %q", h)
	}
	if h := secrets["mailbox:old@gone.example passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$gonesalt$") {
		t.Errorf("old@gone.example's hash: %q", h)
	}
}

// A file of the home the account swaps for a link after the listing, to
// what only root may read, isn't read through it: the automatic reply
// whose file it was doesn't come over, rather than with what the link
// leads to.
func TestLiveHomeFollowsNoLink(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()
	// What the link leads to stands for a file of root's: it is in the
	// home here only as the simulation's files are all there is.
	l := newLiveServer(t, map[string]string{
		"homedir/.root/secret": "From: root@cpanel.example.net\nSubject: Root's own\n\nThe root password is hunter2.\n",
	})
	// The listing finds the file the simulation has, and a read that
	// follows links reads what the link leads to.
	l.src.Sim.Links = map[string]string{"/home/acme/.autorespond/sales@example.com": "/home/acme/.root/secret"}
	inv, err := l.open(t, 1<<30).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hunter2") {
		t.Fatal("the scan read what the link leads to")
	}
	if find(inv.Accounts[0].Items, "mailbox:jo@example.com") == nil {
		t.Error("the rest of the home wasn't read")
	}
}

// grep leaves the home's own directories that hold none of the files read
// out of its look through the home, by their names, which it leaves out
// wherever they are, so a directory on the way to a file read that is
// named as one of the home's is looked through all the same: etc/
// example.net/ beside example.net/, where example.net's site is, and
// public_html/tmp/ beside tmp/. More base names than one grep looks for
// are looked for by as many as it takes, none of them reading every file.
func TestLiveHomeDirectoriesNamedAlike(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()
	changes := map[string]string{
		"homedir/etc/example.net/shadow":            "info:$6$netsalt$abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstu:19700::::::\n",
		"homedir/tmp/":                              "",
		"homedir/public_html/tmp/.htaccess":         "AuthType Basic\nAuthName \"Drafts\"\nAuthUserFile \"/home/acme/.htpasswds/public_html/tmp/passwd\"\nRequire valid-user\n",
		"homedir/.htpasswds/public_html/tmp/passwd": "drafts:$apr1$fixture1$kCBp7rTt4cG2Lzv5pVZ8M1\n",
	}
	passwd := "info:x:1001:1001::/home/acme/mail/example.net/info:/home/acme\n"
	for i := range 120 {
		box := fmt.Sprintf("box%03d", i)
		passwd += box + ":x:1001:1001::/home/acme/mail/example.net/" + box + ":/home/acme\n"
		changes["homedir/.autorespond/"+box+"@example.net"] = "From: " + box + "@example.net\nSubject: Away\n\nBack soon.\n"
	}
	changes["homedir/etc/example.net/passwd"] = passwd
	l := newLiveServer(t, changes)
	imp := l.open(t, 1<<30)
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	for _, key := range []string{"mailbox:info@example.net", "mailbox:jo@example.com", "autoresponder:box000@example.net",
		"autoresponder:box119@example.net", "autoresponder:sales@example.com"} {
		if find(items, key) == nil {
			t.Errorf("no %s", key)
		}
	}
	if res := imp.Htaccess()["site:example.com"]; !slices.Contains(res.PasswordFiles, "/home/acme/.htpasswds/public_html/tmp/passwd") {
		t.Errorf("public_html/tmp/.htaccess wasn't read: %+v", res)
	}
	if h := secretsOf(t, l.open(t, 1<<30), items)["mailbox:info@example.net passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$netsalt$") {
		t.Errorf("info@example.net's hash: %q", h)
	}
	greps := 0
	for _, argv := range l.src.Sim.Ran() {
		if path.Base(argv[0]) != "grep" || !slices.Contains(argv, "-r") {
			continue
		}
		greps++
		if !slices.ContainsFunc(argv, func(a string) bool { return strings.HasPrefix(a, "--include=") }) {
			t.Errorf("a grep read every file: %q", argv)
		}
	}
	if greps < 2 {
		t.Errorf("%d greps read the home", greps)
	}
}

// A file of the home that prints more than one command keeps is read by a
// grep of its own, which keeps what it can of it and leaves the file out:
// the plan says so, and the rest of the home is read all the same.
func TestLiveHomeReadCutShort(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	l := newLiveServer(t, map[string]string{"homedir/etc/example.com/quota": strings.Repeat("jo:1048576\n", 1<<20)})
	imp := l.open(t, 1<<30)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !warned(inv, "acme: more of the home's files are read than one read takes: its files named quota print more than 8 MiB") {
		t.Errorf("no warning of the quota files among %+v", inv.Warnings)
	}
	items := inv.Accounts[0].Items
	for _, key := range []string{"mailbox:jo@example.com", "mailbox:sales@example.com", "autoresponder:sales@example.com"} {
		if find(items, key) == nil {
			t.Errorf("no %s", key)
		}
	}
	if res := imp.Htaccess()["site:example.com"]; !res.Apache || len(res.PasswordFiles) != 1 {
		t.Errorf("example.com's .htaccess files: %+v", res)
	}
}

// What find and du can't read of a live home the plan says, a warning for
// each read, but not what isn't there, as bravo's .autorespond/ isn't, and
// the rest of the home is read all the same.
func TestLiveHomeUnreadable(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	l := newLiveServer(t, nil)
	l.sim.AddAccount("bravo", "bravo.example")
	l.src.Sim.Failing = []string{"/home/acme/public_html/shop"}
	inv, err := l.open(t, 1<<30).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{
		"acme's home couldn't all be listed, so the plan may be missing some of its mailboxes, their settings or what its .htaccess files say: " +
			"find: '/home/acme/public_html/shop': Input/output error (and 1 more)",
		"acme's sites and mail couldn't all be sized, so the plan may give them less room than they take: " +
			"du: cannot read directory '/home/acme/public_html/shop': Input/output error (and 1 more)",
	} {
		if !warned(inv, w) {
			t.Errorf("no warning of %q among %+v", w, inv.Warnings)
		}
	}
	for _, w := range inv.Warnings {
		if strings.Contains(w.Message, "couldn't all be") && !strings.HasPrefix(w.Message, "acme's ") {
			t.Errorf("a warning of what isn't there: %s", w.Message)
		}
	}
	var acme, bravo []capabilities.ArchiveItem
	for _, acct := range inv.Accounts {
		switch acct.Account.Slug {
		case "acme":
			acme = acct.Items
		case "bravo":
			bravo = acct.Items
		}
	}
	for _, key := range []string{"mailbox:jo@example.com", "autoresponder:sales@example.com"} {
		if find(acme, key) == nil {
			t.Errorf("no %s", key)
		}
	}
	if site := find(acme, "site:example.com"); site == nil || site.Data[0].SizeBytes == 0 {
		t.Errorf("example.com's files: %+v", site)
	}
	if find(bravo, "mailbox:info@bravo.example") == nil {
		t.Errorf("bravo's items: %+v", bravo)
	}
}

func TestUnread(t *testing.T) {
	for _, c := range []struct {
		res  remote.RunOutput
		want []string
	}{
		{remote.RunOutput{}, nil},
		{remote.RunOutput{Stderr: "find: '/home/acme/.autorespond': No such file or directory", ExitCode: 1}, nil},
		{remote.RunOutput{Stderr: "find: '/home/acme/.autorespond': No such file or directory\nfind: '/home/acme/mail/example.com': Permission denied", ExitCode: 1},
			[]string{"find: '/home/acme/mail/example.com': Permission denied"}},
		// Run keeps the start of what is printed as errors, which may cut
		// the last line.
		// What isn't there alone can't fill what is kept (homeBatches), so
		// what was cut of more of it may have said what couldn't be read.
		{remote.RunOutput{Stderr: strings.Repeat("du: cannot access '/home/acme/mail/gone': No such file or directory\n", 70)[:remote.MaxStderr], ExitCode: 1},
			[]string{"it printed more of what it couldn't read than is kept, and what is kept says only what isn't there"}},
		{remote.RunOutput{Stderr: ("du: cannot read directory '/home/acme/mail/x/cur': Permission denied\n" +
			strings.Repeat("du: cannot access '/home/acme/mail/gone': No such file or directory\n", 70))[:remote.MaxStderr], ExitCode: 1},
			[]string{"du: cannot read directory '/home/acme/mail/x/cur': Permission denied"}},
		{remote.RunOutput{ExitCode: 137}, []string{"it exited with 137"}},
	} {
		if got := unread(c.res); !slices.Equal(got, c.want) {
			t.Errorf("unread(%+v) = %q, want %q", c.res, got, c.want)
		}
	}
}

// Each find or du is given as many paths as what it prints of those that
// aren't there fits in what is kept of what it prints as errors, up to
// homeBatch, and a path too long for that alone, the paths in their
// order.
func TestHomeBatches(t *testing.T) {
	var paths []string
	for i := range 250 {
		paths = append(paths, fmt.Sprintf("/home/acme/mail/example.com/box%03d", i))
	}
	paths = append(paths, "/home/acme/"+strings.Repeat("x", remote.MaxStderr), "/home/acme/a")
	size := func(b []string) int {
		n := 0
		for _, p := range b {
			n += len(p) + missingLine
		}
		return n
	}
	batches := homeBatches(paths)
	var got []string
	for i, b := range batches {
		if len(b) == 0 || len(b) > homeBatch || len(b) > 1 && size(b) > remote.MaxStderr {
			t.Errorf("a batch of %d paths, %d bytes of what isn't there", len(b), size(b))
		}
		if i+1 < len(batches) && len(b) < homeBatch && size(b)+len(batches[i+1][0])+missingLine <= remote.MaxStderr {
			t.Errorf("batch %d of %d paths had room for the next path", i, len(b))
		}
		got = append(got, b...)
	}
	if !slices.Equal(got, paths) {
		t.Errorf("the batches have %d paths, not the %d given in their order", len(got), len(paths))
	}
	if n := len(batches); n < 8 {
		t.Errorf("%d paths in %d batches", len(paths), n)
	}
}

// What a live home's find and du couldn't read the plan says even after
// what they print of many paths that aren't there, as of sites whose
// document roots are gone.
func TestLiveHomeUnreadableAfterGone(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	main := "---\naddon_domains:\n  example.net: net.example.com\nmain_domain: example.com\nparked_domains:\n  - example.org\nsub_domains:\n" +
		"  - net.example.com\n  - shop.example.com\n"
	changes := map[string]string{"homedir/zz/index.html": "<p>zz</p>\n"}
	for i := range 80 {
		d := fmt.Sprintf("gone%02d.example.com", i)
		main += "  - " + d + "\n"
		changes["userdata/"+d] = fmt.Sprintf("documentroot: /home/acme/gone%02d\nhomedir: /home/acme\nservername: %s\nuser: acme\n", i, d)
	}
	main += "  - zz.example.com\n"
	changes["userdata/zz.example.com"] = "documentroot: /home/acme/zz\nhomedir: /home/acme\nservername: zz.example.com\nuser: acme\n"
	changes["userdata/main"] = main
	l := newLiveServer(t, changes)
	l.src.Sim.Failing = []string{"/home/acme/zz"}
	inv, err := l.open(t, 1<<30).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if find(inv.Accounts[0].Items, "site:zz.example.com") == nil {
		t.Fatalf("no site:zz.example.com among %d items", len(inv.Accounts[0].Items))
	}
	for _, w := range []string{
		"acme's home couldn't all be listed, so the plan may be missing some of its mailboxes, their settings or what its .htaccess files say: " +
			"find: '/home/acme/zz': Input/output error",
		"acme's sites and mail couldn't all be sized, so the plan may give them less room than they take: " +
			"du: cannot read directory '/home/acme/zz': Input/output error",
	} {
		if !warned(inv, w) {
			t.Errorf("no warning of %q among %+v", w, inv.Warnings)
		}
	}
	if warned(inv, "than is kept") {
		t.Errorf("what couldn't be read was cut: %+v", inv.Warnings)
	}
}

// MariaDB before 10.4 and MySQL before 5.7 keep a database user's hash in
// Password rather than authentication_string, so on such a server that is
// where the scan and the secrets read it.
func TestLiveOlderMySQL(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()
	l := newLiveServer(t, nil)
	l.sim.Answer("version", "10.3.39-MariaDB\n")
	l.sim.Answer("users", "acme_wp\tlocalhost\t\nacme_shop\tlocalhost\t\n")
	l.sim.Answer("users_password", "acme_wp\tlocalhost\t*02C9A294B198A7CA52D0A0069FC975EB6A1AB7B7\nacme_shop\tlocalhost\t*85D2306085AEF16F9749D85E6EEF83447459765A\n")
	inv, err := l.open(t, 1<<30).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	if db := find(items, "database:acme_wp"); db == nil || db.Database.Engine != "mariadb" || db.Database.Version != "10.3" {
		t.Errorf("acme_wp: %+v", db)
	}
	if warned(inv, "password hash isn't one the databases here take") {
		t.Errorf("a hash was taken for one that can't be used: %+v", inv.Warnings)
	}
	if h := secretsOf(t, l.open(t, 1<<30), items)["database_user:acme_shop passwordHash"]; h != "*85D2306085AEF16F9749D85E6EEF83447459765A" {
		t.Errorf("acme_shop's hash: %q", h)
	}
}

// The users' hashes are read from Password on the versions that keep them
// there, and from authentication_string on later ones and on a version
// that doesn't read as one.
func TestUsersQuery(t *testing.T) {
	for v, want := range map[string]string{
		"10.3.39-MariaDB": "users_password", "5.5.68-MariaDB": "users_password", "10.4.32-MariaDB-log": "users",
		"10.11.6-MariaDB": "users", "11.4.2-MariaDB": "users", "5.6.51": "users_password", "5.7.44-log": "users",
		"8.0.36": "users", "8.4.0-cll-lve": "users", "unknown": "users",
	} {
		if got := usersQuery(v); got != want {
			t.Errorf("usersQuery(%q) = %s, want %s", v, got, want)
		}
	}
}

// A scan packs several accounts' settings and reads them on the server a
// few at a time, and each comes over with its own sites, mail and
// databases, whatever order they were read in.
func TestLiveScanAccounts(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	l := newLiveServer(t, nil)
	others := []string{"bravo", "charlie", "delta", "echo", "foxtrot", "golf"}
	for _, user := range others {
		l.sim.AddAccount(user, user+".example")
	}
	inv, err := l.open(t, 1<<30).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != len(others)+1 {
		t.Fatalf("%d accounts came over", len(inv.Accounts))
	}
	var items []capabilities.ArchiveItem
	for _, acct := range inv.Accounts {
		items = append(items, acct.Items...)
		if acct.Account.Slug == "acme" {
			if find(acct.Items, "database:acme_wp") == nil || find(acct.Items, "mailbox:jo@example.com") == nil {
				t.Errorf("acme: %+v", acct.Items)
			}
			continue
		}
		domain := acct.Account.Slug + ".example"
		for _, key := range []string{"site:" + domain, "mailbox:info@" + domain} {
			if find(acct.Items, key) == nil {
				t.Errorf("%s: no %s", acct.Account.Slug, key)
			}
		}
		for _, it := range acct.Items {
			if it.Type == capabilities.ItemDatabase || strings.Contains(it.Key, "example.com") {
				t.Errorf("%s has %s", acct.Account.Slug, it.Key)
			}
		}
	}
	secrets := secretsOf(t, l.open(t, 1<<30), items)
	for _, user := range others {
		if h := secrets["mailbox:info@"+user+".example passwordHash"]; !strings.Contains(h, "$6$"+user+"$") {
			t.Errorf("info@%s.example's hash: %q", user, h)
		}
	}
}

// Live, a certificate's chain is written from the settings the scan
// copied, with the CA bundle beside it, as it is from an archive, so a
// copy of a certificate alone has pkgacct pack nothing.
func TestLiveCertificateChain(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	defer func(old func() time.Time) { now = old }(now)
	now = func() time.Time { return time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	l := newLiveServer(t, nil)
	inv, err := l.open(t, 1<<30).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cert := find(inv.Accounts[0].Items, "certificate:example.com")
	if cert == nil {
		t.Fatal("no certificate:example.com")
	}
	imp := l.open(t, 1<<30)
	ts := transfersOf(t, imp, []capabilities.ArchiveItem{*cert})
	tr, ok := ts["certificate:example.com pem"]
	if len(ts) != 1 || !ok || tr.Archive != "" || !imp.Copies(tr) {
		t.Fatalf("the transfers of a certificate alone: %+v", ts)
	}
	started := len(l.sim.Started())
	dest := remote.StagingDir(l.id) + "/acme/certificate/example.com.pem"
	write := func(ctx context.Context, data []byte) error {
		return remote.WriteFile(ctx, l.env.Agent, l.id, dest, data)
	}
	if _, err := imp.Copy(ctx, tr, source.CopyTarget{Dest: dest, MaxBytes: 1 << 30, Write: write}); err != nil {
		t.Fatal(err)
	}
	got, err := l.env.Machine.Backend().Files.ReadFile(ctx, dest, 1<<20)
	if err != nil || strings.Count(string(got), "-----BEGIN CERTIFICATE-----") != 2 || strings.Contains(string(got), "PRIVATE") {
		t.Errorf("example.com's chain: %q %v", got, err)
	}
	if n := len(l.sim.Started()); n != started {
		t.Errorf("writing a certificate's chain had pkgacct pack %d archives", n-started)
	}
}

// An answer of the server's MySQL that fills what is kept of it fails
// rather than coming back without its last rows, and the plan says the
// databases come over without their users.
func TestLiveAnswerCutShort(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	defer func(n int) { queryOutput = n }(queryOutput)
	queryOutput = 16
	l := newLiveServer(t, nil)
	inv, err := l.open(t, 1<<30).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !warned(inv, "cut short") || !warned(inv, "database users don't come over") {
		t.Errorf("warnings = %+v", inv.Warnings)
	}
}
