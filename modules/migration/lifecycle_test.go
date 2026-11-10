package migration

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

func standIns() []modules.Module {
	var out []modules.Module
	for _, id := range []string{"web", "hosting", "databases", "dns", "mail", "files", "storage", "shares", "containers", "vms", "network"} {
		out = append(out, modulestest.StandIn(id))
	}
	return out
}

// Turned on, the module installs nothing; a migration makes its user and
// staging directory and installs sshpass to sign in with a password;
// removing the module takes all of it away.
func TestLifecycle(t *testing.T) {
	_, fp := remote.HostKeyFor("lifecycle")
	modulestest.Lifecycle(t, New(), modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			spec := MigrationSpec{Name: "Old server", Source: cwp.Name,
				Settings: source.Settings{SSH: &source.SSHSettings{Host: "192.0.2.50", User: "root", HostKey: fp}}}
			return []changeset.Change{{
				Op: changeset.OpCreate, Kind: KindMigration, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
				Secrets: map[string]string{"settings.ssh.password": "secret"},
			}}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			if _, err := e.Machine.Backend().Files.Stat(t.Context(), remote.StagingRoot); err != nil {
				t.Errorf("the staging directory isn't there: %v", err)
			}
		},
		Packages: []string{"sshpass"},
	}, standIns()...)
}
