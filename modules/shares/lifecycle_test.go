package shares

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// lifecycleUse makes a share user in a group and a share reached over SMB,
// NFS and WebDAV, and checks the three servers run for it, and what
// announces the server to Macs and Windows.
func lifecycleUse(keep bool) modulestest.Use {
	return modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			server := store.ServerScope()
			user, group := store.NewID(User.Info().Prefix), store.NewID(Group.Info().Prefix)
			return []changeset.Change{
				create(nil, Group.Name(), group, server, GroupSpec{Name: "family"}, nil),
				create(nil, User.Name(), user, server, UserSpec{Name: "alice", Groups: []store.ID{group}}, map[string]string{"password": "lifecycle password"}),
				create(nil, Share.Name(), store.NewID(Share.Info().Prefix), server, ShareSpec{
					Name: "Media", Protocols: Protocols{SMB: true, NFS: true, WebDAV: true},
					Access:     []Grant{{User: user, Access: AccessWrite}, {Group: group, Access: AccessRead}},
					RecycleBin: RecycleBin{Enabled: true}, NFS: NFSSettings{Clients: []NFSClient{{Network: "192.168.1.0/24"}}},
				}, nil),
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			e.RequireUnit(t, smbdUnit, "active")
			e.RequireUnit(t, nfsUnit, "active")
			e.RequireUnit(t, webdavUnits[0], "active")
			// Turning the module on has its shares reconciled again, which
			// sets up what announces the server; no queue runs here.
			if err := each(context.Background(), e.Store, Share, func(s *store.Object[ShareSpec, ShareStatus]) error {
				return e.Runner.Reconcile(context.Background(), s.ID, nil)
			}); err != nil {
				t.Fatal(err)
			}
			e.RequireUnit(t, avahiUnit, "active")
			e.RequireUnit(t, wsddUnit, "active")
		},
		KeepData: keep,
	}
}

// TestLifecycle turns the module on, uses it, turns it off and on again,
// and removes it with its data: nothing it installed, wrote or started is
// left.
func TestLifecycle(t *testing.T) {
	modulestest.Lifecycle(t, New(), lifecycleUse(false),
		newNetwork(), modulestest.StandIn("storage", capabilities.Storage.Provide(capabilitiestest.NewStorage())))
}

// TestLifecycleKeepingData removes the module but keeps its shares, share
// users and groups: the software, the services and the Linux users go all
// the same.
func TestLifecycleKeepingData(t *testing.T) {
	modulestest.Lifecycle(t, New(), lifecycleUse(true),
		newNetwork(), modulestest.StandIn("storage", capabilities.Storage.Provide(capabilitiestest.NewStorage())))
}
