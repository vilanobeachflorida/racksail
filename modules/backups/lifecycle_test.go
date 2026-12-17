package backups

import (
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// lifecycleUse keeps a backup key, sets up a destination on this server's
// disk, which installs restic and makes its repository, and adds a policy
// that backs the server up there.
func lifecycleUse(keep bool) modulestest.Use {
	return modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			key, err := newBackupKey()
			if err != nil {
				panic(err)
			}
			recipient, err := keyRecipient(key)
			if err != nil {
				panic(err)
			}
			dest := store.NewID(Destination.Info().Prefix)
			server := store.ServerScope()
			return []changeset.Change{
				{
					Op: changeset.OpCreate, Kind: Key.Name(), ID: store.NewID(Key.Info().Prefix), Scope: server,
					Spec:    mustJSON(KeySpec{Fingerprint: keyFingerprint(key), Recipient: recipient, Confirmed: time.Now().UTC()}),
					Secrets: map[string]string{"key": key},
				},
				{Op: changeset.OpCreate, Kind: Destination.Name(), ID: dest, Scope: server, Spec: mustJSON(DestinationSpec{Name: "local", Type: TypeLocal})},
				{Op: changeset.OpCreate, Kind: Policy.Name(), Scope: server, Spec: mustJSON(PolicySpec{
					Name: "nightly", Target: Target{Server: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest},
				})},
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			dests, _, err := Destination.List(ctx, e.Store, store.Query{Limit: 10})
			if err != nil || len(dests) != 1 {
				t.Fatalf("destinations = %v, %v", dests, err)
			}
			if d := dests[0]; d.Status.Phase != store.PhaseReady || d.Status.Repository == "" || d.Status.Restic != resticRelease.Version {
				t.Errorf("the destination = %+v", d.Status)
			}
			if _, err := e.Machine.Backend().Files.Stat(ctx, resticDir()); err != nil {
				t.Errorf("restic isn't installed: %v", err)
			}
			if _, err := e.Machine.Backend().Files.Stat(ctx, localRepository("local")+"/config"); err != nil {
				t.Errorf("the repository wasn't made: %v", err)
			}
		},
		KeepData: keep,
		// A repository on this server's disk holds backups, which may be
		// all that is left of something, so it outlives its destination;
		// what describes restore points stays with the data.
		Kept: append([]string{LocalRepositories}, map[bool][]string{true: {WorkDir}}[keep]...),
	}
}

// lifecycleDeps are stand-ins of the modules the backups module uses.
func lifecycleDeps() []modules.Module {
	return []modules.Module{
		modulestest.StandIn("storage"),
		modulestest.StandIn("hosting", capabilities.Plans.Provide(capabilitiestest.NewPlans())),
		modulestest.StandIn("cluster", capabilities.Servers.Provide(capabilitiestest.NewCluster(capabilities.ClusterServer{Name: "panel", Online: true}, nil))),
	}
}

// TestLifecycle turns the module on, which installs nothing, uses it,
// which installs restic and makes a repository, and removes it with its
// data: nothing it installed, wrote or started is left but the
// repository, which holds backups.
func TestLifecycle(t *testing.T) {
	modulestest.Lifecycle(t, New(), lifecycleUse(false), lifecycleDeps()...)
}

// TestLifecycleKeepingData removes the module but keeps its resources and
// what describes its restore points.
func TestLifecycleKeepingData(t *testing.T) {
	modulestest.Lifecycle(t, New(), lifecycleUse(true), lifecycleDeps()...)
}
