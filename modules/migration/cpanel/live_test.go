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
	"path"
	"slices"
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

// The backups the simulated server has made of acme, oldest first: each
// full backup cPanel is asked for is the next.
var simBackups = []string{"backup-11.17.2026_01-00-00_acme.tar.gz", "backup-11.17.2026_02-00-00_acme.tar.gz"}

// whmSim answers WHM's API as a server with the account acme does,
// signed in with root's token.
type whmSim struct {
	mu   sync.Mutex
	made int
	auth []string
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
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"result": 1, "version": 1}, "data": data})
	}
	uapi := func(data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"status": 1, "data": data}})
	}
	q := r.URL.Query()
	switch path.Base(r.URL.Path) {
	case "version":
		whm(map[string]any{"version": "11.124.0.5"})
	case "gethostname":
		whm(map[string]any{"hostname": "cpanel.example.net"})
	case "listaccts":
		whm(map[string]any{"acct": []map[string]any{{"user": "acme", "domain": "example.com", "email": "owner@example.com", "plan": "Business", "partition": "home", "suspended": 0}}})
	case "listpkgs":
		whm(map[string]any{"pkg": []map[string]any{{"name": "Business", "QUOTA": "10240", "MAXPOP": "50", "MAXSQL": 10, "MAXSUB": "unlimited", "MAXADDON": "5"}}})
	case "cpanel":
		if q.Get("cpanel_jsonapi_user") != "acme" || q.Get("cpanel_jsonapi_module") != "Backup" {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"status": 0, "errors": []string{"No such function"}}})
			return
		}
		switch q.Get("cpanel_jsonapi_func") {
		case "fullbackup_to_homedir":
			s.made++
			uapi(nil)
		case "list_backups":
			uapi(simBackups[:min(s.made, len(simBackups))])
		}
	default:
		http.NotFound(w, r)
	}
}

func TestLiveTransfer(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	ctx := context.Background()

	backup := fixtures.CPanelBackup("backup-11.17.2026_01-00-00_acme", false)
	tree := fstest.MapFS{
		"source.json": {Data: []byte(`{"hostname": "cpanel.example.net", "hostKeySeed": "cpanel synthetic host key",
			"passwords": {"root": "cpanel-demo-password"}, "owners": {"/home/acme": "acme"}, "modes": {"/home/acme": "711"}}`)},
		"files/home/acme/public_html/index.php": {Data: []byte("<?php echo 'live';\n")},
	}
	for _, name := range simBackups {
		tree["files/home/acme/"+name] = &fstest.MapFile{Data: backup}
	}
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.40", tree, nil)
	// The staging root is there, as the module's installation makes it.
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if err := env.Machine.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}

	sim := &whmSim{}
	srv := httptest.NewUnstartedServer(sim)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().Raw)
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	settings := source.Settings{
		API:     &source.APISettings{URL: "https://192.0.2.40:2087", CertSHA256: hex.EncodeToString(sum[:]), Header: "Authorization", Prefix: "whm root:"},
		Options: map[string]string{fieldHostKey: src.Fingerprint, fieldPass: "set"},
	}
	api, err := source.NewAPIClient(*settings.API, "whm-token", dial)
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewID("mig")
	s, _ := source.Lookup(Name)
	imp, err := s.Open(ctx, source.Env{Migration: id, Settings: settings, Reach: source.ReachAPI, API: api, Session: env.Dial(t, src, id)})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" || inv.Accounts[0].Account.Plan == "" {
		t.Fatalf("accounts: %+v", inv.Accounts)
	}
	items := inv.Accounts[0].Items
	for _, key := range []string{"site:example.com", "database:acme_wp", "mailbox:jo@example.com", "dns_zone:example.com"} {
		if find(items, key) == nil {
			t.Errorf("no %s", key)
		}
	}
	if sim.made != 1 {
		t.Fatalf("the scan had %d backups made", sim.made)
	}

	ts, err := imp.Transfers(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if err := hooks.ValidateTransfers(ts); err != nil {
		t.Fatal(err)
	}
	keeping := slices.IndexFunc(ts, func(tr hooks.ImportTransfer) bool { return tr.ID == liveID("acme") })
	if keeping < 0 {
		t.Fatalf("no transfer keeps acme's archive: %+v", ts)
	}
	for _, tr := range ts {
		if tr.Item != "" && tr.Archive != liveID("acme") {
			t.Errorf("%s isn't read from acme's archive: %+v", tr.Item, tr)
		}
	}
	copier := imp.(source.Copier)
	if !copier.Copies(ts[keeping]) {
		t.Fatal("the importer doesn't copy acme's archive itself")
	}
	dest := remote.StagingDir(id) + "/.nested/" + liveID("acme")
	stats, err := copier.Copy(ctx, ts[keeping], source.CopyTarget{Dest: dest})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Bytes != int64(len(backup)) || sim.made != 2 {
		t.Fatalf("the copy: %+v, %d backups made", stats, sim.made)
	}
	got, err := env.Machine.Backend().Files.ReadFile(ctx, dest, 1<<24)
	if err != nil || string(got) != string(backup) {
		t.Fatalf("the copied archive: %d bytes, %v", len(got), err)
	}
	for _, a := range sim.auth {
		if a != "whm root:whm-token" {
			t.Fatalf("WHM was asked with %q", a)
		}
	}
}
