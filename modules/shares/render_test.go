package shares

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// golden compares a render with its file under testdata, or rewrites it.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v; run go test -update to write it", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the render; run go test -update if the change is meant:\n%s", file, got)
	}
}

const tankShares = "/mnt/racksail/tank/shares/"

func TestRenderSamba(t *testing.T) {
	tests := []struct {
		name string
		conf sambaConfig
	}{
		{"no-shares.conf", sambaConfig{}},
		{"home.conf", sambaConfig{
			Global: sambaGlobal{Workgroup: "HOME", ServerString: "Basement NAS", Guests: true, Fruit: true},
			Shares: []sambaShare{
				{Name: "Media", Comment: "Films and music", Path: tankShares + "share_media/data",
					Read: []string{"@" + unixGroup("family")}, Write: []string{unixUser("alice")},
					Recycle: true, SnapDir: snapshotDir(tankShares + "share_media/data")},
				{Name: "TimeMachine", Path: tankShares + "share_tm/data", Hidden: true,
					Write: []string{unixUser("alice"), unixUser("bob")}, TimeMachine: true, TimeMachineMax: 500 << 30},
				{Name: "Public", Path: tankShares + "share_public/data", Guest: GuestWrite},
				{Name: "Software", Path: tankShares + "share_soft/data", Guest: GuestRead, ReadOnly: true},
				// Guests read the scans alice files: the share stays read-only
				// to all but her.
				{Name: "Scans", Path: tankShares + "share_scans/data", Guest: GuestRead,
					Read: []string{unixUser("bob")}, Write: []string{unixUser("alice")}},
				// An account held back: nobody gets in, guests neither.
				{Name: "Shop", Path: tankShares + "share_shop/data", Guest: GuestRead,
					Write: []string{unixUser("jo")}, Held: true},
			},
		}},
		{"office.conf", sambaConfig{
			Global: sambaGlobal{Workgroup: "OFFICE"},
			Shares: []sambaShare{
				{Name: "Archive", Path: tankShares + "share_arch/data", ReadOnly: true,
					Read: []string{"@" + unixGroup("staff"), unixUser("carol")}, Write: []string{unixUser("dave")}},
				{Name: "Projects", Comment: "Line one\nvfs objects = evil", Path: tankShares + "share_proj/data",
					Read: []string{unixUser("erin")}, Write: []string{"@" + unixGroup("staff")}, SnapDir: snapshotDir(tankShares + "share_proj/data")},
				{Name: "Empty", Path: tankShares + "share_empty/data"},
			},
		}},
		// What system.samba.global and system.samba.share hooks patched in:
		// a stricter protocol floor and encryption replace Racksail's own
		// settings where they are, another log level still logs the
		// sign-ins Samba refuses, and the rest follow.
		{"patched.conf", sambaConfig{
			Global: sambaGlobal{Workgroup: "OFFICE", Extra: map[string]string{
				"server min protocol": "SMB3_11", "smb encrypt": "required", "hosts allow": "10.0.0.0/8", "log level": "3",
			}},
			Shares: []sambaShare{{Name: "Docs", Path: tankShares + "share_docs/data", Write: []string{unixUser("ann")},
				Extra: map[string]string{"veto files": "/.DS_Store/Thumbs.db/", "max connections": "20"}}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conf := renderSamba(tt.conf)
			golden(t, filepath.Join("samba", tt.name), conf)
			if err := checkSambaConfig(conf); err != nil {
				t.Errorf("the agent refuses the module's own render: %v", err)
			}
		})
	}
}

func TestRenderSambaKeepsValuesOnTheirLine(t *testing.T) {
	out := string(renderSamba(sambaConfig{Shares: []sambaShare{{
		Name: "Docs", Path: "/srv/docs", Comment: "a\r\n[global]\nguest ok = yes",
	}}}))
	sections := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "[") {
			sections++
		}
		if strings.TrimSpace(line) == "guest ok = yes" {
			t.Errorf("the comment added a setting:\n%s", out)
		}
	}
	if sections != 2 {
		t.Errorf("the comment opened a section:\n%s", out)
	}
}

// Who may write, whatever guests may do: a share guests may only read lets
// every share user in too, so it stays read-only to all but its writers,
// and only a share guests may change is writable to everyone it lets in.
func TestRenderSambaWriters(t *testing.T) {
	settingsOf := func(s sambaShare) map[string]string {
		return sambaSettings(string(renderSamba(sambaConfig{Shares: []sambaShare{s}})), s.Name)
	}
	alice, bob := unixUser("alice"), unixUser("bob")
	for _, tt := range []struct {
		name  string
		share sambaShare
		want  map[string]string
	}{
		{"guests read, alice writes", sambaShare{Guest: GuestRead, Read: []string{bob}, Write: []string{alice}},
			map[string]string{"read only": "yes", "guest ok": "yes", "write list": alice, "read list": "", "valid users": ""}},
		{"guests read, nobody writes", sambaShare{Guest: GuestRead, Read: []string{bob}},
			map[string]string{"read only": "yes", "guest ok": "yes", "write list": ""}},
		{"guests write, bob only reads", sambaShare{Guest: GuestWrite, Read: []string{bob}, Write: []string{alice}},
			map[string]string{"read only": "no", "guest ok": "yes", "write list": alice, "read list": bob}},
		{"no guests, alice writes", sambaShare{Read: []string{bob}, Write: []string{alice}},
			map[string]string{"read only": "no", "guest ok": "no", "valid users": alice + " " + bob, "write list": alice, "read list": bob}},
		{"no guests, nobody writes", sambaShare{Read: []string{bob}},
			map[string]string{"read only": "yes", "guest ok": "no", "valid users": bob, "write list": ""}},
		{"read-only for all", sambaShare{Guest: GuestRead, ReadOnly: true, Write: []string{alice}},
			map[string]string{"read only": "yes", "write list": ""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.share.Name, tt.share.Path = "Docs", tankShares+"share_docs/data"
			got := settingsOf(tt.share)
			for key, want := range tt.want {
				if got[key] != want {
					t.Errorf("%s = %q, want %q", key, got[key], want)
				}
			}
		})
	}
}

// An open share's files are its server's apps' too, whichever user they run
// as, as on an Unraid server: what comes over the network is made in the
// group its apps run in, for everyone to read and change. Every other share
// keeps its files to the shares' group.
func TestOpenShare(t *testing.T) {
	media := sambaShare{Name: "media", Path: "/mnt/racksail/array/media", Write: []string{unixUser("jo")}, Open: true}
	docs := sambaShare{Name: "docs", Path: tankShares + "share_docs/data", Write: []string{unixUser("jo")}}
	conf := renderSamba(sambaConfig{Shares: []sambaShare{media, docs}})
	for name, want := range map[string][3]string{"media": {"users", "0666", "0777"}, "docs": {sharesGroup, "0660", "0770"}} {
		got := sambaSettings(string(conf), name)
		for key, v := range map[string]string{"force group": want[0], "create mask": want[1], "force create mode": want[1], "directory mask": want[2], "force directory mode": want[2]} {
			if got[key] != v {
				t.Errorf("%s: %s = %q, want %q", name, key, got[key], v)
			}
		}
	}
	if err := (SambaConfigInput{Config: conf}).Validate(); err != nil {
		t.Errorf("the agent refuses the module's own render: %v", err)
	}
	export := nfsExport{ID: "share_01k7000000000000000000000002", Path: media.Path, Clients: []NFSClient{{Network: "192.168.1.0/24"}}, Open: true}
	if out := string(renderExport(export, 998)); !strings.Contains(out, "all_squash,anonuid=99,anongid=100,") {
		t.Errorf("an open share's clients don't act as Unraid's nobody:\n%s", out)
	}
	for _, open := range []bool{false, true} {
		units, err := webdavUnitFiles(system.PackagedRacksail, open)
		if err != nil {
			t.Fatal(err)
		}
		want := map[bool]string{false: "UMask=0007", true: "UMask=0000"}[open]
		if !slices.ContainsFunc(webdavUnits, func(name string) bool { return strings.Contains(string(units[name]), "\n"+want+"\n") }) {
			t.Errorf("with open shares %v, no unit of the WebDAV server has %s", open, want)
		}
	}
}

// A description ending in a backslash would continue onto the next line,
// which would make a hidden share browsable.
func TestRenderSambaTrailingBackslash(t *testing.T) {
	out := string(renderSamba(sambaConfig{Shares: []sambaShare{{Name: "Scans", Path: tankShares + "s/data", Comment: `Scans\`, Hidden: true, Write: []string{unixUser("ann")}}}}))
	if strings.Contains(out, `\`+"\n") {
		t.Errorf("a line ends in a backslash:\n%s", out)
	}
	if !strings.Contains(out, "browseable = no") {
		t.Errorf("the hidden share lost its setting:\n%s", out)
	}
}

func TestRenderUserMap(t *testing.T) {
	golden(t, "users.map", renderUserMap([]userMapping{
		{Unix: unixUser("bob"), Name: "bob"},
		{Unix: unixUser("alice"), Name: "alice"},
	}))
}

func TestRenderExport(t *testing.T) {
	golden(t, "exports/media.exports", renderExport(nfsExport{ID: "share_01k7000000000000000000000002", Path: tankShares + "share_media/data", Clients: []NFSClient{
		{Network: "192.168.1.0/24"},
		{Network: "10.0.0.5", Squash: SquashNone},
		{Network: "10.0.0.6", Squash: SquashRoot},
	}}, 998))
	golden(t, "exports/backup.exports", renderExport(nfsExport{ID: "share_01k7000000000000000000000001", Path: "/mnt/racksail/tank/shares/odd name/data", ReadOnly: true, Clients: []NFSClient{
		{Network: "fd00::/64"},
		{Network: "192.168.1.30", ReadOnly: true},
		{Network: "not a network"},
	}}, 998))
	golden(t, "exports/none.exports", renderExport(nfsExport{ID: "share_01k7000000000000000000000004", Path: tankShares + "share_none/data"}, 998))
}

func TestRenderNFSServer(t *testing.T) {
	golden(t, "nfs.conf", []byte(nfsServerConf))
}

func TestExportFSIDIsAStableUUID(t *testing.T) {
	a, b := exportFSID("share_a"), exportFSID("share_a")
	if a != b {
		t.Fatalf("the ID changed between calls: %s, %s", a, b)
	}
	if a == exportFSID("share_b") {
		t.Fatal("two shares got one file system ID")
	}
	if len(a) != 36 || a[14] != '5' {
		t.Fatalf("%s isn't a version 5 UUID", a)
	}
}

func TestSambaSize(t *testing.T) {
	for n, want := range map[int64]string{
		500 << 30: "500G", 2 << 40: "2T", 1536 << 20: "1536M", 4096: "4K", 1000: "1000",
	} {
		if got := sambaSize(n); got != want {
			t.Errorf("sambaSize(%d) = %s, want %s", n, got, want)
		}
	}
}

func TestSambaValueTrailingBackslash(t *testing.T) {
	for in, want := range map[string]string{
		`Scans\`:       "Scans",
		`Scans\\ `:     "Scans",
		"a\nb\\\r\n":   "a b",
		`C:\Users\Ana`: `C:\Users\Ana`,
	} {
		if got := sambaValue(in); got != want {
			t.Errorf("sambaValue(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderWebDAV(t *testing.T) {
	shares := []webdavShare{
		{Name: "Media", Path: tankShares + "share_media/data", ReadUsers: []string{"bob"}, WriteUsers: []string{"alice"}, ReadGroups: []string{"family"}},
		{Name: "Public", Path: tankShares + "share_public/data", GuestRead: true, WriteUsers: []string{"alice"}},
		{Name: "Archive", Path: tankShares + "share_arch/data", ReadOnly: true, WriteGroups: []string{"staff"}},
		{Name: "Nobody", Path: tankShares + "share_none/data"},
	}
	conf := renderWebDAV(shares)
	golden(t, "webdav/httpd.conf", conf)
	if err := checkWebDAVConfig(conf); err != nil {
		t.Errorf("the agent refuses the module's own render: %v", err)
	}
	// The edge counts every 401 to a request with credentials as a wrong
	// password, so a share user a share refuses, such as a reader writing,
	// must be answered 403 in every share.
	if n := strings.Count(string(conf), "\n    AuthzSendForbiddenOnFailure On\n"); n != len(shares) {
		t.Errorf("%d of %d shares answer the share users they refuse with 403", n, len(shares))
	}
	units, err := webdavUnitFiles(system.PackagedRacksail, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range webdavUnits {
		golden(t, filepath.Join("webdav", name), units[name])
	}
}

// Apache loads modules and runs programs from its configuration, so the
// agent takes nothing the module doesn't write.
func TestCheckWebDAVConfigRefusesWhatRacksailDoesNotWrite(t *testing.T) {
	base := string(renderWebDAV([]webdavShare{{Name: "Media", Path: tankShares + "m/data", WriteUsers: []string{"alice"}}}))
	for name, extra := range map[string]string{
		"a module":        "LoadModule cgi_module /usr/lib/apache2/modules/mod_cgi.so\n",
		"a program":       "ErrorLog \"|/bin/sh -c id\"\n",
		"the whole disk":  "Alias \"/root\" \"/\"\n",
		"outside":         "<Directory \"/etc\">\n</Directory>\n",
		"traversal":       "Alias \"/up\" \"/mnt/racksail/../../etc\"\n",
		"anyone":          "Require valid-user\n",
		"an include":      "Include /tmp/evil.conf\n",
		"a realm escapes": "AuthName \"Media\" \"x\"\n",
	} {
		if err := checkWebDAVConfig([]byte(base + extra)); err == nil {
			t.Errorf("%s: the configuration was accepted", name)
		}
	}
}

func TestRenderWebDAVGroups(t *testing.T) {
	w := homeWorld()
	golden(t, "webdav/groups", renderWebDAVGroups(w.webdavGroups()))
}
