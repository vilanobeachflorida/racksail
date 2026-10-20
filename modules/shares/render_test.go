package shares

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
			},
		}},
		{"office.conf", sambaConfig{
			Global: sambaGlobal{Workgroup: "OFFICE"},
			Shares: []sambaShare{
				{Name: "Archive", Path: tankShares + "share_arch/data", ReadOnly: true,
					Read: []string{"@" + unixGroup("staff"), unixUser("carol")}, Write: []string{unixUser("dave")}},
				{Name: "Projects", Comment: "Line one\nvfs objects = evil", Path: tankShares + "share_proj/data",
					Read: []string{unixUser("erin")}, Write: []string{"@" + unixGroup("staff")}, SnapDir: tankShares + "share_proj/snapshots"},
				{Name: "Empty", Path: tankShares + "share_empty/data"},
			},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			golden(t, filepath.Join("samba", tt.name), renderSamba(tt.conf))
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

func TestRenderUserMap(t *testing.T) {
	golden(t, "users.map", renderUserMap([]userMapping{
		{Unix: unixUser("bob"), Name: "bob"},
		{Unix: unixUser("alice"), Name: "alice"},
	}))
}

func TestRenderExports(t *testing.T) {
	golden(t, "exports/racksail.exports", renderExports([]nfsExport{
		{ID: "share_01k7000000000000000000000002", Path: tankShares + "share_media/data", Clients: []NFSClient{
			{Network: "192.168.1.0/24"},
			{Network: "10.0.0.5", Squash: SquashNone},
		}},
		{ID: "share_01k7000000000000000000000001", Path: tankShares + "share_backup/data", ReadOnly: true, Clients: []NFSClient{
			{Network: "192.168.1.0/24", Squash: SquashAll},
			{Network: "fd00::/64"},
		}},
		{ID: "share_01k7000000000000000000000003", Path: "/mnt/racksail/tank/shares/odd name/data", Clients: []NFSClient{
			{Network: "192.168.1.30", ReadOnly: true},
			{Network: "not a network"},
		}},
		{ID: "share_01k7000000000000000000000004", Path: tankShares + "share_none/data"},
	}))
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
