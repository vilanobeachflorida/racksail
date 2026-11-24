package cpanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// liveServer is a simulated cPanel server, with WHM's API and SSH, and the
// machine whose migration reads it.
type liveServer struct {
	env *remotetest.Env
	src *remotetest.Source
	sim *fixtures.CPanelServer
	srv *httptest.Server
	id  store.ID
}

// newLiveServer serves a cPanel server whose pkgacct makes archives, the
// first for the first pkgacct of acme, and the last for any after them.
func newLiveServer(t *testing.T, archives ...[]byte) *liveServer {
	t.Helper()
	ctx := context.Background()
	sim := fixtures.NewCPanelServer("whm-token", archives...)
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.40", sim, nil)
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

// The scan has pkgacct make each account's archive, waits on its log,
// copies it and reads it, an account whose archive can't be had left out
// with why; a copy has the archive made anew, which the copy's data comes
// out of where the scan found it, and the secrets kept are the copy's.
func TestLiveTransfer(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()
	first := fixtures.CPanelBackup("cpmove-acme", true)
	second := fixtures.CPanelBackupWith("cpmove-acme", true, map[string]string{
		"homedir/etc/example.com/shadow": "jo:$6$renewedsalt$zyxwvutsrqponmlkjihgfedcbaZYXWVUTSRQPONMLKJIHGFEDCBA9876543210zyxwvutsrqpon:19700:0:99999:7:::\n",
	})
	l := newLiveServer(t, first, second)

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
	for _, w := range []string{"broken doesn't come over", "/home/cpmove-<account>.tar.gz", "into the migration's staging directory"} {
		if !warned(inv, w) {
			t.Errorf("no warning of %q among %+v", w, inv.Warnings)
		}
	}
	items := inv.Accounts[0].Items
	for _, key := range []string{"site:example.com", "database:acme_wp", "mailbox:jo@example.com", "dns_zone:example.com"} {
		if find(items, key) == nil {
			t.Errorf("no %s", key)
		}
	}
	if l.sim.Made() != 1 {
		t.Fatalf("the scan had %d archives made", l.sim.Made())
	}
	for _, q := range l.sim.Started() {
		if q.Get("tarroot") != "/home" || q.Get("compressionsetting") != "compress" || q.Get("low_priority") != "1" {
			t.Errorf("pkgacct was started with %v", q)
		}
	}
	files := l.env.Machine.Backend().Files
	if got, err := files.ReadFile(ctx, remote.StagingDir(l.id)+"/.cpanel/acme.tar.gz", 1<<24); err != nil || string(got) != string(first) {
		t.Fatalf("the archive the scan read: %d bytes, %v", len(got), err)
	}

	// The copy's own importer, as the sync job opens one.
	imp := l.open(t, 1<<30)
	ts := transfersOf(t, imp, items)
	kept, ok := ts["#"+liveID("acme")]
	if !ok || kept.SizeBytes != int64(len(first)) || !imp.Copies(kept) {
		t.Fatalf("the transfer that keeps acme's archive: %+v", kept)
	}
	if home := ts["#"+homeID("acme")]; home.Archive != liveID("acme") || home.Path != "cpmove-acme/homedir.tar" {
		t.Errorf("homedir.tar's transfer: %+v", home)
	}
	if tr := ts["site:example.com files"]; tr.Archive != homeID("acme") || tr.Path != "public_html" {
		t.Errorf("example.com's transfer: %+v", tr)
	}
	if tr := ts["database:acme_wp dump"]; tr.Archive != liveID("acme") || tr.Path != "cpmove-acme/mysql/acme_wp.sql" {
		t.Errorf("acme_wp's transfer: %+v", tr)
	}
	dest := remote.StagingDir(l.id) + "/.nested/" + liveID("acme")
	target := source.CopyTarget{Dest: dest, MaxBytes: 1 << 30, BandwidthKiB: 512, Open: func(ctx context.Context, p string) (*remote.Archive, error) {
		return remote.OpenArchive(ctx, l.env.Agent, l.id, p)
	}}
	stats, err := imp.Copy(ctx, kept, target)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Bytes != int64(len(second)) || l.sim.Made() != 2 {
		t.Fatalf("the copy: %+v, %d archives made", stats, l.sim.Made())
	}
	if h := secretsOf(t, imp, items)["mailbox:jo@example.com passwordHash"]; !strings.Contains(h, "$6$renewedsalt$") {
		t.Errorf("jo's hash isn't the one the copy brought: %q", h)
	}

	// A disk without room for the archive fails the copy before it is
	// copied.
	small := target
	small.MaxBytes = 1024
	if _, err := l.open(t, 1<<30).Copy(ctx, kept, small); err == nil || !strings.Contains(err.Error(), "room") {
		t.Errorf("a copy with no room for it: %v", err)
	}
	for _, a := range l.sim.Auth() {
		if a != "whm root:whm-token" {
			t.Fatalf("WHM was asked with %q", a)
		}
	}
}

// An archive pkgacct lays out otherwise than the one the scan read, such
// as with its home no longer in homedir.tar, isn't copied from, as its
// data isn't where the scan found it.
func TestLiveLayoutChanged(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()
	l := newLiveServer(t, fixtures.CPanelBackup("cpmove-acme", true), fixtures.CPanelBackup("cpmove-acme", false))
	inv, err := l.open(t, 1<<30).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	imp := l.open(t, 1<<30)
	kept := transfersOf(t, imp, inv.Accounts[0].Items)["#"+liveID("acme")]
	_, err = imp.Copy(ctx, kept, source.CopyTarget{Dest: remote.StagingDir(l.id) + "/.nested/" + liveID("acme"), MaxBytes: 1 << 30,
		Open: func(ctx context.Context, p string) (*remote.Archive, error) {
			return remote.OpenArchive(ctx, l.env.Agent, l.id, p)
		}})
	if err == nil || !strings.Contains(err.Error(), "scan again") {
		t.Fatalf("a copy from an archive laid out otherwise: %v", err)
	}
}

// A scan whose staging directory has no room for an account's archive
// leaves the account out and says why, and one that has no account
// fails.
func TestLiveNoRoom(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	l := newLiveServer(t, fixtures.CPanelBackup("cpmove-acme", true))
	_, err := l.open(t, 1024).Scan(context.Background())
	if err == nil || !strings.Contains(err.Error(), "room") {
		t.Fatalf("a scan without room: %v", err)
	}
	if _, err := l.env.Machine.Backend().Files.Stat(context.Background(), remote.StagingDir(l.id)+"/.cpanel/acme.tar.gz"); err == nil {
		t.Error("the archive was copied without room for it")
	}
}

// pkgacct prints nothing while it packs a large home: one that writes
// nothing either for longer than it may is taken to have stopped, and its
// account is left out with the last line it printed, while one that
// writes is waited on until its archive is made.
func TestLivePkgacctStalls(t *testing.T) {
	defer func(every, stall time.Duration) { pollEvery, stallAfter = every, stall }(pollEvery, stallAfter)
	pollEvery, stallAfter = time.Millisecond, time.Nanosecond
	ctx := context.Background()

	l := newLiveServer(t, fixtures.CPanelBackup("cpmove-acme", true))
	l.sim.Polls = 6
	_, err := l.open(t, 1<<30).Scan(ctx)
	if err == nil || !strings.Contains(err.Error(), `acme doesn't come over: pkgacct didn't make the account's archive: pkgacct stopped after "Copying homedir..."`) {
		t.Fatalf("a scan of an account whose pkgacct stopped: %v", err)
	}
	if l.sim.Made() != 0 {
		t.Fatalf("pkgacct made %d archives", l.sim.Made())
	}

	l = newLiveServer(t, fixtures.CPanelBackup("cpmove-acme", true))
	l.sim.Polls, l.sim.Writes = 6, true
	inv, err := l.open(t, 1<<30).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != 1 || l.sim.Made() != 1 {
		t.Fatalf("a scan of an account whose pkgacct writes: %d accounts, %d archives made", len(inv.Accounts), l.sim.Made())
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
	l := newLiveServer(t, fixtures.CPanelBackup("cpmove-acme", true))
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

// A copy's archive goes once its data is out, before the secrets are
// kept: the hashes of its account's domains are the copy's all the same,
// and those of a domain gone from the account come from the archive the
// scan kept.
func TestLiveSecretsAfterCopy(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()
	gone := map[string]string{
		"homedir/etc/gone.example/passwd": "old:x:1001:1001::/home/acme/mail/gone.example/old:/home/acme\n",
		"homedir/etc/gone.example/shadow": "old:$6$gonesalt$abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstu:19700::::::\n",
	}
	renewed := maps.Clone(gone)
	renewed["homedir/etc/example.com/shadow"] = "jo:$6$renewedsalt$zyxwvutsrqponmlkjihgfedcbaZYXWVUTSRQPONMLKJIHGFEDCBA9876543210zyxwvutsrqpon:19700:0:99999:7:::\n"
	l := newLiveServer(t, fixtures.CPanelBackupWith("cpmove-acme", true, gone), fixtures.CPanelBackupWith("cpmove-acme", true, renewed))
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
	dest := remote.StagingDir(l.id) + "/.nested/" + liveID("acme")
	if _, err := imp.Copy(ctx, kept, source.CopyTarget{Dest: dest, MaxBytes: 1 << 30, Open: func(ctx context.Context, p string) (*remote.Archive, error) {
		return remote.OpenArchive(ctx, l.env.Agent, l.id, p)
	}}); err != nil {
		t.Fatal(err)
	}
	if err := l.env.Machine.Backend().Files.Remove(ctx, dest); err != nil {
		t.Fatal(err)
	}
	secrets := secretsOf(t, imp, items)
	if h := secrets["mailbox:jo@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$renewedsalt$") {
		t.Errorf("jo's hash isn't the copy's: %q", h)
	}
	if h := secrets["mailbox:old@gone.example passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$gonesalt$") {
		t.Errorf("old@gone.example's hash: %q", h)
	}
}
