package all

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/modules/backups"
	"github.com/vilanobeachflorida/racksail/modules/home"
)

// The VPN server's private key is made on the server and never reaches the
// panel, with every module registered: the agent's file operations can
// neither read it nor put another key in its place, while backups still
// keep it and a restore puts it back.
func TestVPNServerKeyStaysOnTheServer(t *testing.T) {
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	key := home.ServerKeyPath("wg0")
	for name, in := range map[string]agent.Input{
		"reading it":         agent.ReadFileInput{Path: key},
		"asking about it":    agent.PathInput{Path: key},
		"replacing it":       agent.WriteFileInput{Path: key, Content: []byte("panel's\n"), Mode: 0o640},
		"removing it":        agent.RemovePathInput{Path: key},
		"a link to it":       agent.EnsureSymlinkInput{Path: "/var/lib/racksail/wg0.key", Target: key},
		"a snapshot over it": agent.SnapshotInput{Source: "/srv/racksail/accounts/acme", Dest: key},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	repo := backups.Repo{Name: "offsite", Location: "/mnt/racksail/usb1/backups", Password: strings.Repeat("k", 20)}
	if err := (backups.BackupInput{Repo: repo, Paths: []string{key}, Tags: []string{"racksail"}, Host: "web1"}).Validate(); err != nil {
		t.Errorf("backing the key up: %v", err)
	}
	if err := (backups.PlaceInput{From: backups.StagingDir + "/restore-1" + key, To: key, Replace: true}).Validate(); err != nil {
		t.Errorf("putting the key back: %v", err)
	}
}
