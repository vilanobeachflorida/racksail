package all

import (
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/backups"
	"github.com/vilanobeachflorida/racksail/modules/home"
)

// The VPN server's private key is made on the server, and with every
// module registered the agent's file operations can neither read it nor
// put another key in its place. Backups still keep it, encrypted with the
// backup key the panel holds, and a restore puts it back, but only in its
// place, from what the restore itself brought back and with the owner the
// backup holds; a backup reads it where it is, never from a directory
// shown in its place.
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
	keys := path.Dir(key)
	if err := (backups.PlaceInput{From: backups.StagingDir + "/restore-1" + keys, To: keys, Replace: true}).Validate(); err != nil {
		t.Errorf("putting the keys back: %v", err)
	}
	racksail := system.Owner{User: "racksail", Group: "racksail"}
	for name, in := range map[string]backups.PlaceInput{
		"from elsewhere in the staging": {From: backups.StagingDir + "/restore-1/srv/racksail/wg0.key", To: key, Replace: true},
		"from a snapshot":               {From: "/srv/racksail/.snapshots/racksail/bkreq_1/wg0.key", To: key, Replace: true},
		"owned by the panel":            {From: backups.StagingDir + "/restore-1" + key, To: key, Replace: true, Owner: racksail},
		"with the others, by the panel": {From: backups.StagingDir + "/restore-1" + keys, To: keys, Replace: true, Owner: racksail},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("putting the key back %s was accepted", name)
		}
	}
	shown := agent.Snapshot{Source: "/etc/racksail", Path: "/.snapshots/racksail/bkrun_01/etc-racksail-0a1b2c3d"}
	if err := (backups.BackupInput{Repo: repo, Paths: []string{key}, Tags: []string{"racksail"}, Host: "web1", Binds: []agent.Snapshot{shown}}).Validate(); err == nil {
		t.Error("a backup of the key read it from a directory shown in place of what holds it")
	}
	shown = agent.Snapshot{Source: "/srv/racksail", Path: "/.snapshots/racksail/bkrun_01/srv-racksail-0a1b2c3d"}
	if err := (backups.BackupInput{Repo: repo, Paths: []string{"/srv/racksail/accounts"}, Tags: []string{"racksail"}, Host: "web1", Binds: []agent.Snapshot{shown}}).Validate(); err != nil {
		t.Errorf("a backup of the accounts from their snapshot: %v", err)
	}
}
