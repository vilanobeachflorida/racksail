package source

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// A source's declaration is checked when it registers: a source that
// can't be reached, or whose fields can't be kept as it says, never
// comes up.
func TestCheckSource(t *testing.T) {
	ok := Source{Name: "panel", Title: "A panel", Reaches: []Reach{ReachAPI, ReachDownload}, Fields: []Field{
		{Name: "reseller", Title: "Reseller"},
		{Name: "token", Title: "Token", Secret: true, Reaches: []Reach{ReachAPI}},
	}}
	checkSource(ok)
	for name, change := range map[string]func(*Source){
		"no reach":            func(s *Source) { s.Reaches = nil },
		"unknown reach":       func(s *Source) { s.Reaches = []Reach{"ftp"} },
		"reach twice":         func(s *Source) { s.Reaches = []Reach{ReachAPI, ReachAPI} },
		"field without title": func(s *Source) { s.Fields = []Field{{Name: "reseller"}} },
		"field named twice":   func(s *Source) { s.Fields = []Field{{Name: "a", Title: "A"}, {Name: "a", Title: "A"}} },
		"field of a bad name": func(s *Source) { s.Fields = []Field{{Name: "Re Seller", Title: "R"}} },
		"secret of a long name": func(s *Source) {
			s.Fields = []Field{{Name: "a" + strings.Repeat("b", maxSecretField), Title: "Key", Secret: true}}
		},
		"secret name unmarked": func(s *Source) { s.Fields = []Field{{Name: "password", Title: "Password"}} },
		"secret with choices":  func(s *Source) { s.Fields = []Field{{Name: "key", Title: "Key", Secret: true, Choices: []string{"a"}}} },
		"field of other reach": func(s *Source) { s.Fields = []Field{{Name: "path", Title: "Path", Reaches: []Reach{ReachMounted}}} },
	} {
		s := ok
		s.Fields = slices.Clone(ok.Fields)
		change(&s)
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: the source was taken", name)
				}
			}()
			checkSource(s)
		}()
	}
}

// A source's secret fields can be called anything, as many as it needs,
// so long as every source keeps a name secret or none does; once the kind
// marked the names it keeps secret, a source registered later can't bring
// a new one, which the kind would keep in the clear.
func TestSecretFieldNames(t *testing.T) {
	mu.Lock()
	before, wasSealed := maps.Clone(sources), sealed
	sealed = false
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		sources, sealed = before, wasSealed
		mu.Unlock()
	})
	open := func(context.Context, Env) (hooks.Importer, error) { return nil, errors.New("not opened") }
	panics := func(name string, s Source) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s: the source was taken", name)
			}
		}()
		Register(s)
	}
	Register(Source{Name: "two-secrets", Title: "Two secrets", Reaches: []Reach{ReachAPI}, Open: open, Fields: []Field{
		{Name: "account", Title: "Account"},
		{Name: "whmToken", Title: "WHM token", Secret: true},
		{Name: "rootKey", Title: "Root key", Secret: true, Multiline: true},
	}})
	panics("a secret kept in the clear elsewhere", Source{Name: "clear-elsewhere", Title: "C", Reaches: []Reach{ReachAPI}, Open: open,
		Fields: []Field{{Name: "account", Title: "Account", Secret: true}}})
	panics("a secret's name in the clear", Source{Name: "in-the-clear", Title: "C", Reaches: []Reach{ReachAPI}, Open: open,
		Fields: []Field{{Name: "whmToken", Title: "Token"}}})

	got := SensitiveSettings()
	for _, want := range []string{"options.whmToken", "options.rootKey", "options.passphrase", "api.token"} {
		if !slices.Contains(got, want) {
			t.Errorf("%s isn't sensitive: %v", want, got)
		}
	}
	if slices.Contains(got, "options.account") || !MultilineSecret("rootKey") || MultilineSecret("whmToken") {
		t.Errorf("the sensitive settings are %v", got)
	}
	if errs := CheckAddonOptions(map[string]string{"whmToken": "secret://migration/x"}); len(errs) != 0 {
		t.Errorf("an add-on's option of a secret's name: %v", paths(errs))
	}

	Register(Source{Name: "same-secret", Title: "S", Reaches: []Reach{ReachAPI}, Open: open,
		Fields: []Field{{Name: "whmToken", Title: "Token", Secret: true}, {Name: "notes", Title: "Notes"}}})
	panics("a new secret once sealed", Source{Name: "late-secret", Title: "L", Reaches: []Reach{ReachAPI}, Open: open,
		Fields: []Field{{Name: "mysqlPassword", Title: "MySQL password", Secret: true}}})
	if slices.Contains(SecretFieldNames(), "mysqlPassword") {
		t.Error("a source refused left its secret's name")
	}
}

func paths(errs []i18n.FieldError) []string {
	var out []string
	for _, e := range errs {
		out = append(out, e.Path)
	}
	return out
}

// Settings are checked as the source declares them: the reach chosen,
// that reach's block alone, and the options its fields allow.
func TestSourceCheck(t *testing.T) {
	s := Source{Name: "backups", Title: "Backups", Reaches: []Reach{ReachUpload, ReachDownload, ReachMounted}, Fields: []Field{
		{Name: "account", Title: "Account", Required: true},
		{Name: "format", Title: "Format", Choices: []string{"full", "partial"}},
		{Name: "passphrase", Title: "Passphrase", Secret: true},
		{Name: "share", Title: "Share", Reaches: []Reach{ReachMounted}},
	}}
	up := &UploadSettings{Name: "backup.tar.gz", SizeBytes: 1 << 20}
	opts := map[string]string{"account": "acme"}
	if errs := s.Check(Settings{Upload: up, Options: opts}); len(errs) != 0 {
		t.Fatalf("valid settings were refused: %v", paths(errs))
	}
	if errs := s.Check(Settings{Reach: ReachMounted, Mounted: &MountedSettings{Path: "/media/old"}, Options: map[string]string{"account": "a", "share": "www"}}); len(errs) != 0 {
		t.Fatalf("a mounted directory was refused: %v", paths(errs))
	}
	for want, set := range map[string]Settings{
		"spec.settings.reach":            {Reach: ReachSSH, SSH: &SSHSettings{Host: "old.example.net"}, Options: opts},
		"spec.settings.upload.name":      {Upload: &UploadSettings{Name: "../backup.tar", SizeBytes: 1}, Options: opts},
		"spec.settings.upload.sizeBytes": {Upload: &UploadSettings{Name: "backup.tar", SizeBytes: 0}, Options: opts},
		"spec.settings.upload.sha256":    {Upload: &UploadSettings{Name: "backup.tar", SizeBytes: 1, SHA256: "abc"}, Options: opts},
		"spec.settings.ssh":              {Upload: up, SSH: &SSHSettings{Host: "old.example.net"}, Options: opts},
		"spec.settings.download.url":     {Reach: ReachDownload, Download: &DownloadSettings{URL: "https://user:pw@old.example.net/b.tar"}, Options: opts},
		"spec.settings.download.certSha256": {Reach: ReachDownload, Download: &DownloadSettings{URL: "https://old.example.net/b.tar", CertSHA256: "SHA256:abc"},
			Options: opts},
		"spec.settings.mounted.path":     {Reach: ReachMounted, Mounted: &MountedSettings{Path: "/home/old"}, Options: opts},
		"spec.settings.options.account":  {Upload: up},
		"spec.settings.options.format":   {Upload: up, Options: map[string]string{"account": "a", "format": "most"}},
		"spec.settings.options.share":    {Upload: up, Options: map[string]string{"account": "a", "share": "www"}},
		"spec.settings.options.colour":   {Upload: up, Options: map[string]string{"account": "a", "colour": "red"}},
		"spec.settings.options.account ": {Upload: up, Options: map[string]string{"account": "two\nlines"}},
	} {
		got := paths(s.Check(set))
		if !slices.Contains(got, strings.TrimSpace(want)) {
			t.Errorf("%s: fields %v", want, got)
		}
	}
}

// An add-on's importer takes options the migration doesn't know, checked
// as names and text alone; those named as secrets hold references, which
// the change pipeline checks.
func TestCheckAddonOptions(t *testing.T) {
	if errs := CheckAddonOptions(map[string]string{"account": "acme", "notes": "two\nlines", "token": "secret://migration/x"}); len(errs) != 0 {
		t.Errorf("valid options were refused: %v", paths(errs))
	}
	for want, opts := range map[string]map[string]string{
		"spec.settings.options":       {"Bad Name": "x"},
		"spec.settings.options.notes": {"notes": strings.Repeat("x", maxMultilineOption+1)},
		"spec.settings.options.blob":  {"blob": "\xff\xfe"},
	} {
		if got := paths(CheckAddonOptions(opts)); !slices.Contains(got, want) {
			t.Errorf("%s: fields %v", want, got)
		}
	}
}

// Defaults fill what a reach takes when the settings leave it out.
func TestSettingsDefaults(t *testing.T) {
	set := Settings{
		SSH:      &SSHSettings{Host: " old.example.net "},
		Download: &DownloadSettings{URL: " https://old.example.net/b.tar "},
		API:      &APISettings{URL: "https://panel.example.net/api/", Header: "X-Api-Key"},
		Mounted:  &MountedSettings{Path: " /mnt/old "},
	}
	set.Defaults()
	if set.SSH.Host != "old.example.net" || set.SSH.User != "root" {
		t.Errorf("ssh = %+v", set.SSH)
	}
	if set.Download.URL != "https://old.example.net/b.tar" || set.Download.Header != "Authorization" || set.Download.Prefix != "Bearer " {
		t.Errorf("download = %+v", set.Download)
	}
	if set.API.Header != "X-Api-Key" || set.API.Prefix != "" {
		t.Errorf("an API's own header was changed: %+v", set.API)
	}
	if set.Mounted.Path != "/mnt/old" {
		t.Errorf("mounted = %+v", set.Mounted)
	}
	// A download sends its header only with a token.
	if ep := set.DownloadEndpoint(); ep.Header != "" || ep.Secret != "" {
		t.Errorf("a download without a token sends %+v", ep)
	}
	set.Download.Token = "mig_x/settings.download.token.chg_y"
	if ep := set.DownloadEndpoint(); ep.Header != "Authorization" || ep.Prefix != "Bearer " || ep.Secret != SettingDownloadToken {
		t.Errorf("a download with a token sends %+v", ep)
	}
}

// The API client stays on the API's host, follows no redirect, signs in
// with its token, and takes the server's certificate when it is the one
// pinned, never otherwise.
func TestAPIClient(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/accounts":
			_, _ = w.Write([]byte(`{"accounts":["acme","bolt"],"page":"` + r.URL.Query().Get("page") + `"}`))
		case "/api/v1/moved":
			http.Redirect(w, r, "https://elsewhere.example.net/", http.StatusFound)
		case "/api/v1/large":
			_, _ = w.Write([]byte(strings.Repeat("x", 2048)))
		default:
			http.NotFound(w, r)
		}
	}))
	// The refused handshakes are the test's own.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().Raw)
	pin := hex.EncodeToString(sum[:])
	// Every host name reaches the test's server, as the panel's dialer
	// reaches the address the name checked out at.
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	set := APISettings{URL: "https://panel.example.net:2087/api/v1", CertSHA256: pin, Header: "Authorization", Prefix: "Bearer "}
	c, err := NewAPIClient(set, "s3cret", dial)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var got struct {
		Accounts []string `json:"accounts"`
		Page     string   `json:"page"`
	}
	if err := c.GetJSON(ctx, "accounts", url.Values{"page": {"2"}}, &got); err != nil || len(got.Accounts) != 2 || got.Page != "2" {
		t.Fatalf("accounts = %+v, %v", got, err)
	}
	if _, err := c.Get(ctx, "moved", nil, 0); !errors.Is(err, ErrAPI) {
		t.Errorf("a redirect was followed: %v", err)
	}
	if _, err := c.Get(ctx, "large", nil, 1024); err == nil {
		t.Error("an answer past the most asked for was taken")
	}
	for _, p := range []string{"https://elsewhere.example.net/x", "http:x", "https://user@panel.example.net/x"} {
		if _, err := c.URL(p, nil); err == nil {
			t.Errorf("%s was asked for", p)
		}
	}
	if u, err := c.URL("//elsewhere.example.net/x", nil); err != nil || !strings.HasPrefix(u, "https://panel.example.net:2087/") {
		t.Errorf("a path like a host's = %q %v", u, err)
	}
	ep, err := c.Download("exports/acme.tar.gz", nil)
	if err != nil || ep.URL != "https://panel.example.net:2087/api/v1/exports/acme.tar.gz" || ep.CertSHA256 != pin || ep.Secret != SettingAPIToken || ep.Prefix != "Bearer " {
		t.Errorf("the download = %+v %v", ep, err)
	}

	wrong := set
	wrong.CertSHA256 = strings.Repeat("0", 64)
	if c, err := NewAPIClient(wrong, "s3cret", dial); err != nil {
		t.Fatal(err)
	} else if _, err := c.Get(ctx, "accounts", nil, 0); err == nil || !strings.Contains(err.Error(), "isn't the one pinned") {
		t.Errorf("another certificate than the one pinned: %v", err)
	}
	unpinned := set
	unpinned.CertSHA256 = ""
	if c, err := NewAPIClient(unpinned, "s3cret", dial); err != nil {
		t.Fatal(err)
	} else if _, err := c.Get(ctx, "accounts", nil, 0); err == nil {
		t.Error("a certificate no authority signed was taken unpinned")
	}
	if c, err := NewAPIClient(set, "wrong", dial); err != nil {
		t.Fatal(err)
	} else if _, err := c.Get(ctx, "accounts", nil, 0); !errors.Is(err, ErrAPI) || !strings.Contains(err.Error(), "401") {
		t.Errorf("a wrong token: %v", err)
	}
	if _, err := NewAPIClient(APISettings{URL: "http://panel.example.net/"}, "t", dial); err == nil {
		t.Error("an API over plain HTTP was taken")
	}
	if _, err := NewAPIClient(set, "two\nlines", dial); err == nil {
		t.Error("a token of two lines was taken")
	}
}

// reached records what the connect step opened.
type reached struct{ calls []string }

func (r *reached) SSH(context.Context, *hooks.SSHEndpoint) (*remote.Session, error) {
	r.calls = append(r.calls, "ssh")
	return nil, nil
}

func (r *reached) Uploaded(context.Context) (*remote.Archive, error) {
	r.calls = append(r.calls, "uploaded")
	return &remote.Archive{}, nil
}

func (r *reached) Fetch(_ context.Context, ep hooks.HTTPEndpoint, name string) (*remote.Archive, error) {
	r.calls = append(r.calls, "fetch "+ep.URL+" "+name)
	return &remote.Archive{}, nil
}

func (r *reached) API(_ context.Context, s APISettings) (*APIClient, error) {
	r.calls = append(r.calls, "api "+s.URL)
	return &APIClient{}, nil
}

func (r *reached) Mount(_ context.Context, p string) (*remote.Mounted, error) {
	r.calls = append(r.calls, "mount "+p)
	return &remote.Mounted{}, nil
}

// The shared connect step opens what the chosen reach reaches, into the
// source's Env.
func TestConnectReach(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		env  Env
		want string
		ok   func(Env) bool
	}{
		{Env{Reach: ReachUpload}, "uploaded", func(e Env) bool { return e.Archive != nil }},
		{Env{Reach: ReachDownload, Settings: Settings{Download: &DownloadSettings{URL: "https://old.example.net/b.tar"}}}, "fetch https://old.example.net/b.tar source", func(e Env) bool { return e.Archive != nil }},
		{Env{Reach: ReachAPI, Settings: Settings{API: &APISettings{URL: "https://panel.example.net/api/"}}}, "api https://panel.example.net/api/", func(e Env) bool { return e.API != nil }},
		{Env{Reach: ReachMounted, Settings: Settings{Mounted: &MountedSettings{Path: "/mnt/old"}}}, "mount /mnt/old", func(e Env) bool { return e.Mounted != nil }},
		{Env{Reach: ReachSSH, Settings: Settings{SSH: &SSHSettings{Host: "old.example.net", User: "root"}}}, "ssh", func(Env) bool { return true }},
	} {
		r := &reached{}
		env := c.env
		if err := ConnectReach(ctx, &env, r); err != nil || len(r.calls) != 1 || r.calls[0] != c.want || !c.ok(env) {
			t.Errorf("%s: %v, %v", c.env.Reach, r.calls, err)
		}
	}
	for _, env := range []Env{{Reach: ReachDownload}, {Reach: ReachAPI}, {Reach: ReachMounted}, {Reach: ReachAddon}} {
		if err := ConnectReach(ctx, &env, &reached{}); err == nil {
			t.Errorf("%s connected without its settings", env.Reach)
		}
	}
}
