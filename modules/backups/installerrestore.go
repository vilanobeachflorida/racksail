package backups

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// The installer's restore mode installs a new server and leaves where the
// old one's backups are, with the destination's credentials and the backup
// key, in the panel's state directory. Once the module runs, it restores
// the old panel from them the way restoreBackupsServer does and removes the
// file, whose secrets the restore's job then keeps in the panel's secrets
// for as long as it runs. A restore that can't start leaves the file, so
// the next start tries again and the setup wizard can say what is wrong.

// installerRestoreError is where the reason the installer's restore didn't
// start waits for the setup wizard.
const installerRestoreError = "restore.error"

// installerRestore is what the installer leaves.
type installerRestore struct {
	Source   ServerSource `json:"source"`
	Snapshot string       `json:"snapshot,omitempty"`
}

// restoreFromInstaller starts the restore the installer left, if it left one.
func (m *Module) restoreFromInstaller(ctx context.Context, svc *modules.Services) {
	dir := svc.Config.Paths.State
	if dir == "" {
		return
	}
	file := filepath.Join(dir, installer.RestoreFile)
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	fail := func(err error) {
		if svc.Log != nil {
			svc.Log.Warn("restoring the server the installer was told to restore", "error", err)
		}
		_ = os.WriteFile(filepath.Join(dir, installerRestoreError), []byte(err.Error()+"\n"), 0o600)
	}
	if err != nil {
		fail(err)
		return
	}
	var h installerRestore
	if err := json.Unmarshal(data, &h); err != nil {
		fail(err)
		return
	}
	ctx = auth.WithActor(ctx, auth.System("installer"))
	snapshot := h.Snapshot
	if snapshot == "" {
		backups, _, err := m.serverBackups(ctx, svc, h.Source)
		if err != nil {
			fail(err)
			return
		}
		if len(backups) == 0 {
			fail(ErrServerRestore.New("reason", "the destination holds no backup of a whole server"))
			return
		}
		snapshot = backups[0].Snapshot
	}
	out, err := m.startServerRestore(ctx, svc, h.Source, snapshot, false)
	if err != nil {
		fail(err)
		return
	}
	if err := os.Remove(file); err != nil && svc.Log != nil {
		svc.Log.Warn("removing the installer's restore", "error", err)
	}
	_ = os.Remove(filepath.Join(dir, installerRestoreError))
	if svc.Log != nil {
		svc.Log.Info("restoring the server from the backup the installer was told to restore", "snapshot", out.Body.Snapshot.Snapshot, "job", out.Body.Job)
	}
}
