package cpanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// swapFS is a server's files that change while it is read, as the
// archives pkgacct writes do.
type swapFS struct {
	mu    sync.Mutex
	files fstest.MapFS
}

func (s *swapFS) Open(name string) (fs.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.files.Open(name)
}

func (s *swapFS) set(name string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[name] = &fstest.MapFile{Data: data, Mode: 0o600}
}

// whmSim answers WHM's API as a server with the accounts acme and broken
// does, signed in with root's token: pkgacct writes acme's next archive
// once its log has been read twice, and broken's session can't be read.
type whmSim struct {
	mu       sync.Mutex
	files    *swapFS
	archives [][]byte
	made     int
	polls    map[string]int
	started  []url.Values
	auth     []string
}

func (s *whmSim) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	if r.Header.Get("Authorization") != "whm root:whm-token" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	whm := func(data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"result": 1, "version": 1, "reason": "OK"}, "data": data})
	}
	refuse := func(reason string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"result": 0, "version": 1, "reason": reason}})
	}
	q := r.URL.Query()
	if q.Get("api.version") != "1" || path.Dir(r.URL.Path) != "/json-api" {
		http.NotFound(w, r)
		return
	}
	switch path.Base(r.URL.Path) {
	case "version":
		whm(map[string]any{"version": "11.124.0.5"})
	case "gethostname":
		whm(map[string]any{"hostname": "cpanel.example.net"})
	case "listaccts":
		whm(map[string]any{"acct": []map[string]any{{"user": "broken", "domain": "broken.example"}, {"user": "acme", "domain": "example.com"}}})
	case "listpkgs":
		whm(map[string]any{"pkg": []map[string]any{{"name": "Business", "QUOTA": "10240", "MAXPOP": "50", "MAXSQL": 10, "MAXSUB": "unlimited", "MAXADDON": "5"}}})
	case "start_background_pkgacct":
		s.started = append(s.started, q)
		whm(map[string]any{"session_id": q.Get("user") + "-" + strconv.Itoa(len(s.started)), "complete_master_log": "master.log"})
	case "fetch_pkgacct_master_log":
		id := q.Get("session_id")
		if strings.HasPrefix(id, "broken-") {
			refuse("The session " + id + " doesn't exist.")
			return
		}
		s.polls[id]++
		lines := `{"contents":"pkgacct started.\n","partial":0}` + "\n" + `{"contents":"Copying homedir...","partial":1}` + "\n"
		if s.polls[id] >= 2 {
			if s.polls[id] == 2 {
				s.files.set("files/home/cpmove-acme.tar.gz", s.archives[min(s.made, len(s.archives)-1)])
				s.made++
			}
			lines += `{"contents":"Done\n","partial":0}` + "\n" + `{"contents":"pkgacct completed\n","partial":0}` + "\n"
		}
		whm(map[string]any{"log": lines})
	default:
		http.NotFound(w, r)
	}
}

// liveServer is a simulated cPanel server, with WHM's API and SSH, and the
// machine whose migration reads it.
type liveServer struct {
	env *remotetest.Env
	src *remotetest.Source
	sim *whmSim
	srv *httptest.Server
	id  store.ID
}

// newLiveServer serves a cPanel server whose pkgacct makes archives, the
// first for the first pkgacct of acme, and the last for any after them.
func newLiveServer(t *testing.T, archives ...[]byte) *liveServer {
	t.Helper()
	ctx := context.Background()
	files := &swapFS{files: fstest.MapFS{
		"source.json": {Data: []byte(`{"hostname": "cpanel.example.net", "hostKeySeed": "cpanel synthetic host key",
			"passwords": {"root": "cpanel-demo-password"}, "owners": {"/home/acme": "acme"}, "modes": {"/home/acme": "711"}}`)},
		"files/home/acme/public_html/index.php": {Data: []byte("<?php echo 'live';\n")},
	}}
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.40", files, nil)
	// The staging root is there, as the module's installation makes it.
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if err := env.Machine.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	sim := &whmSim{files: files, archives: archives, polls: map[string]int{}}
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
	if l.sim.made != 1 {
		t.Fatalf("the scan had %d archives made", l.sim.made)
	}
	for _, q := range l.sim.started {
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
	if stats.Bytes != int64(len(second)) || l.sim.made != 2 {
		t.Fatalf("the copy: %+v, %d archives made", stats, l.sim.made)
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
	for _, a := range l.sim.auth {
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
		Open: func(ctx context.Context, p string) (*remote.Archive, error) { return remote.OpenArchive(ctx, l.env.Agent, l.id, p) }})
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
