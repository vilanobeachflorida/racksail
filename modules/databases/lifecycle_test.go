package databases

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// lifecycleUse makes a MariaDB server from Debian, one from MariaDB's
// archives and a PostgreSQL server, with a database and a user on each,
// and checks they run.
func lifecycleUse(keep bool) modulestest.Use {
	return modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			scope := store.ServerScope()
			var changes []changeset.Change
			for _, s := range []struct{ name, engine, version string }{{"maria", engineMariaDB, ""}, {"legacy", engineMariaDB, "11.4"}, {"reports", enginePostgreSQL, ""}} {
				srv, db := store.NewID(Server.Info().Prefix), store.NewID(Database.Info().Prefix)
				changes = append(changes,
					changeset.Change{Op: changeset.OpCreate, Kind: Server.Name(), ID: srv, Scope: scope, Spec: mustJSON(ServerSpec{Name: s.name, Engine: s.engine, Version: s.version})},
					changeset.Change{Op: changeset.OpCreate, Kind: Database.Name(), ID: db, Scope: scope, Spec: mustJSON(DatabaseSpec{Server: srv, Name: s.name + "_app"})},
					changeset.Change{Op: changeset.OpCreate, Kind: User.Name(), Scope: scope, Spec: mustJSON(UserSpec{Server: srv, Username: s.name + "_app", Grants: []Grant{{Database: db, Access: accessAll}}}),
						Secrets: map[string]string{"password": "lifecycle-password"}},
				)
			}
			return changes
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			e.RequireUnit(t, "racksail-db-maria.service", "active")
			e.RequireUnit(t, "racksail-db-legacy.service", "active")
			e.RequireUnit(t, "racksail-db-reports.service", "active")
		},
		Packages: []string{"postgresql-17", "postgresql-client-17", "postgresql-common"},
		KeepData: keep,
		Kept:     []string{"/var/lib/racksail-db"},
	}
}

// TestLifecycle turns the module on, uses it, turns it off and on again,
// and removes it with its data: nothing it installed, wrote or started is
// left.
func TestLifecycle(t *testing.T) {
	modulestest.Lifecycle(t, New(), lifecycleUse(false),
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())),
		modulestest.StandIn("web", capabilities.Edge.Provide(capabilitiestest.NewEdge())),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
	)
}

// TestLifecycleKeepingData removes the module but keeps the servers' data.
func TestLifecycleKeepingData(t *testing.T) {
	modulestest.Lifecycle(t, New(), lifecycleUse(true),
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())),
		modulestest.StandIn("web", capabilities.Edge.Provide(capabilitiestest.NewEdge())),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
	)
}
