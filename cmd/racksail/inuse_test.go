package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/backups"
	"github.com/vilanobeachflorida/racksail/modules/containers"
	"github.com/vilanobeachflorida/racksail/modules/files"
	"github.com/vilanobeachflorida/racksail/modules/hosting"
	"github.com/vilanobeachflorida/racksail/modules/shares"
	"github.com/vilanobeachflorida/racksail/modules/storage"
)

// createFor makes a resource of an account.
func (s *stickServer) createFor(acct store.ID, kind, prefix string, spec any, secrets map[string]string) store.ID {
	s.t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		s.t.Fatal(err)
	}
	id := store.NewID(prefix)
	s.must(changeset.Change{Op: changeset.OpCreate, Kind: kind, ID: id, Scope: store.AccountScope(acct), Spec: raw, Secrets: secrets})
	return id
}

// looksAgain has everything checked again, as the panel does every few
// minutes, and fails for what isn't as it should be.
func (s *stickServer) looksAgain() {
	s.t.Helper()
	if err := s.core.runner.ReconcileAll(s.t.Context()); err != nil {
		s.t.Errorf("checking everything again: %v", err)
	}
	for _, kind := range []string{storage.Pool.Name(), storage.Volume.Name(), shares.Share.Name(), containers.AppKind.Name(), files.SFTPUser.Name(), hosting.Customer.Name()} {
		page, err := s.core.services.Store.List(s.t.Context(), store.Query{Kind: kind})
		if err != nil {
			s.t.Fatal(err)
		}
		for _, res := range page.Items {
			var st store.Status
			if err := json.Unmarshal(res.Status, &st); err != nil {
				s.t.Fatal(err)
			}
			if st.Phase != store.PhaseReady {
				s.t.Errorf("%s is %s after it was checked again: %s", res.ID, st.Phase, res.Status)
			}
		}
	}
}

// inBackup lists the names of what the newest backup has in a folder.
func (s *stickServer) inBackup(dir string) string {
	s.t.Helper()
	var there struct {
		Points []backups.PointView `json:"points"`
	}
	s.ask(http.MethodGet, "/backups/points?source=backup", nil, &there)
	if len(there.Points) == 0 {
		s.t.Fatal("there is no backup")
	}
	var held struct {
		Entries []backups.FileEntry `json:"entries"`
	}
	s.ask(http.MethodGet, "/backups/points/"+url.PathEscape(there.Points[0].ID)+"/files?dir="+url.QueryEscape(dir), nil, &held)
	var names []string
	for _, e := range held.Entries {
		names = append(names, e.Name)
	}
	return strings.Join(names, ", ")
}

// write writes a file of the server.
func (s *stickServer) write(p, text string) {
	s.t.Helper()
	if err := s.machine.Backend().Files.WriteFile(s.t.Context(), p, []byte(text), 0o644, system.Owner{}); err != nil {
		s.t.Fatal(err)
	}
}

// An app has the share it uses mounted for itself, from the pool's own disks.
// The pool is still where it was made, and backups hold what is in the share.
func TestAPoolWhoseShareAnAppUses(t *testing.T) {
	for _, spec := range []storage.PoolSpec{
		{Name: "tank", Type: storage.TypeBtrfs, Layout: "raid1"},
		{Name: "tank", Type: storage.TypeMD, Layout: "raid1"},
	} {
		t.Run(string(spec.Type), func(t *testing.T) {
			ctx := t.Context()
			s := newServerOn(t, devMachine{})
			pool := s.makePoolOf(spec, "H0001", "H0002")
			for _, id := range []string{"shares", "containers", "backups"} {
				s.turnOn(id)
			}
			share := s.create(shares.Share.Name(), shares.Share.Info().Prefix, shares.ShareSpec{Name: "Media", Pool: pool, OpenFiles: true, Protocols: shares.Protocols{SMB: true}}, nil)
			o, err := shares.Share.Get(ctx, s.core.services.Store, share)
			if err != nil || !strings.HasPrefix(o.Status.Path, system.DataDisksDir+"/tank/") {
				t.Fatalf("the share is in %q (%v)", o.Status.Path, err)
			}
			s.write(o.Status.Path+"/film.mkv", "a film")
			s.create(containers.AppKind.Name(), containers.AppKind.Info().Prefix, containers.AppSpec{
				Name: "plex", Image: "ghcr.io/example/plex:1", Volumes: []containers.AppVolume{{Type: "share", Share: share, Path: "/media", ReadOnly: true}},
			}, nil)
			if !s.mounted(system.PinsDir + "/docker/plex/0") {
				t.Fatalf("the app's folders are %v", s.machine.Pins())
			}
			s.looksAgain()

			s.backupKey()
			dest := s.create(backups.Destination.Name(), backups.Destination.Info().Prefix, backups.DestinationSpec{Name: "disk", Type: backups.TypeLocal}, nil)
			policy := s.create(backups.Policy.Name(), backups.Policy.Info().Prefix, backups.PolicySpec{
				Name: "everything", Target: backups.Target{Server: true}, Frequency: backups.FrequencyWeekly, Paused: true, Destinations: []store.ID{dest},
			}, nil)
			if run := s.backUpAccount(policy); run.Outcome != backups.OutcomeSucceeded {
				t.Errorf("the backup ended %s: %s", run.Outcome, run.Message)
			}
			if got := s.inBackup(o.Status.Path); got != "film.mkv" {
				t.Errorf("the backup has %q of the share", got)
			}
		})
	}
}

// An account's SFTP user has all of its folder mounted, which is a subvolume
// of its own for an account with a disk limit. The limit holds all the same,
// and backups have the account's files.
func TestAnAccountWithADiskLimitAndAnSFTPUser(t *testing.T) {
	s := newServerOn(t, devMachine{})
	for _, id := range []string{"web", "hosting", "files", "backups"} {
		s.turnOn(id)
	}
	acct := s.account("acme", "Acme")
	const limit = 5 << 30
	plan := s.create(hosting.Plan.Name(), hosting.Plan.Info().Prefix, hosting.PlanSpec{Name: "Small", Code: "small", Limits: map[string]int64{hosting.MeterDisk: limit}}, nil)
	s.createFor(acct, hosting.Customer.Name(), hosting.Customer.Info().Prefix, hosting.CustomerSpec{Plan: plan}, nil)
	s.createFor(acct, files.SFTPUser.Name(), files.SFTPUser.Info().Prefix, files.SFTPUserSpec{Name: "anna"}, map[string]string{"password": "a long pass phrase of anna"})
	dir, seen := system.AccountDir("acme"), path.Join(system.SFTPJailsDir, "acme-anna", "acme")
	if !s.mounted(seen) {
		t.Fatal("the user doesn't see the account's folder")
	}
	s.write(dir+"/letter.txt", "Dear Anna")
	s.looksAgain()
	if q, err := s.machine.Backend().Btrfs.Quota(t.Context(), dir); err != nil || q.LimitBytes != limit {
		t.Errorf("the account's limit is %+v, %v", q, err)
	}
	if run := s.backUpAccount(s.accountPolicy(acct)); run.Outcome != backups.OutcomeSucceeded {
		t.Errorf("the backup ended %s: %s", run.Outcome, run.Message)
	}
	if got := s.inBackup(dir); !strings.Contains(got, "letter.txt") {
		t.Errorf("the backup has %q of the account", got)
	}

	// None of those mounts outlives a reboot.
	s.machine.Reboot()
	if s.mounted(seen) {
		t.Error("the user's folder is still mounted")
	}
	s.looksAgain()
	if !s.mounted(seen) {
		t.Error("the user doesn't see the account's folder after a reboot")
	}
}
