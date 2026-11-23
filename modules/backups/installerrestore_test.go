package backups

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The installer's restore mode leaves the old server's backups for the
// module, which restores the newest once it runs.
func TestRestoreFromTheInstaller(t *testing.T) {
	te := newEnv(t)
	te.m.panelState = statePanel{db: "the old panel's database"}
	key := te.key(t)
	dest := te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "everything", Target: Target{Server: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	te.advance(time.Hour)

	dir := t.TempDir()
	te.Services.Config.Paths.State = dir
	file := filepath.Join(dir, installer.RestoreFile)
	write := func(h installer.RestoreHandover) {
		t.Helper()
		data, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// A wrong key keeps the file and says why for the setup wizard.
	var h installer.RestoreHandover
	h.Source.Destination = map[string]any{"name": "offsite", "type": "local"}
	h.Source.Key = strings.Repeat("A", 32)
	write(h)
	te.m.restoreFromInstaller(ctx, te.Services)
	if _, err := os.Stat(file); err != nil {
		t.Errorf("a restore that didn't start lost its source: %v", err)
	}
	if reason, err := os.ReadFile(filepath.Join(dir, installerRestoreError)); err != nil || len(reason) == 0 {
		t.Errorf("no reason for the wizard: %q, %v", reason, err)
	}

	h.Source.Key = key
	write(h)
	te.m.restoreFromInstaller(ctx, te.Services)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("the installer's restore is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, installerRestoreError)); !os.IsNotExist(err) {
		t.Errorf("the old reason is still there: %v", err)
	}
	list, _, err := te.Queue.List(ctx, jobs.Filter{Type: jobServerRestore, Limit: 10})
	if err != nil || len(list) != 1 {
		t.Fatalf("restore jobs = %+v, %v", list, err)
	}
	if job := te.wait(t, list[0].ID); job.State != jobs.StateSucceeded {
		t.Fatalf("the restore's job = %s %+v", job.State, job.Error)
	}
	eventually(t, "the old panel's state in place", func() bool {
		return te.read(t, "/var/lib/racksail/"+stateDatabase) == "the old panel's database"
	})
}
