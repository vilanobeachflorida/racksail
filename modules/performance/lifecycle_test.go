package performance

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/databases"
)

// TestLifecycle turns the module on, uses it to measure a MariaDB server of
// the databases module, turns it off and on again, and removes it: nothing
// it installed, wrote or started is left, and the server it measured is
// as it was.
func TestLifecycle(t *testing.T) {
	m := New()
	var server store.ID
	modulestest.Lifecycle(t, m, modulestest.Use{
		Setup: func(t *testing.T, e *modulestest.Env) {
			e.TurnOn(t, "databases")
			server = store.NewID("dbserver")
			e.MustApply(t, changeset.Request{Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: kindServer, ID: server, Scope: store.ServerScope(),
				Spec: modulestest.JSON(t, map[string]any{"name": "main", "engine": "mariadb"}),
			}}})
			e.RequireUnit(t, "racksail-db-main.service", "active")
		},
		Changes: func(e *modulestest.Env) []changeset.Change {
			return []changeset.Change{{
				Op: changeset.OpCreate, Kind: Profile.Name(), Scope: store.ServerScope(),
				Spec: modulestest.JSON(t, ProfileSpec{Target: server, AutoTune: AutoTune{Enabled: true, MaxMemoryMB: 1024}}),
			}}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			if err := m.Round(context.Background()); err != nil {
				t.Fatal(err)
			}
			f, ok, err := m.store().Findings(context.Background(), server)
			if err != nil || !ok || f.State != stateMeasured {
				t.Fatalf("the server wasn't measured: %+v, %v", f, err)
			}
		},
		Packages: []string{"jpegoptim", "optipng", "webp"},
	},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
		modulestest.StandIn("web"),
		modulestest.StandIn("hosting"),
		databases.New(),
	)
}
