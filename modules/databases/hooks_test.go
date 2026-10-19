package databases

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// networkWithoutFirewall is a network module whose manifest names the
// firewall but whose code doesn't provide it yet, as a panel can have
// while that module is being built.
type networkWithoutFirewall struct{ modules.Base }

func newNetworkWithoutFirewall() modules.Module {
	return networkWithoutFirewall{Base: modules.NewBase([]byte(`id: network
name: Network
description: Names the firewall without providing it.
version: 0.0.0
license: AGPL-3.0-or-later
category: operations
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
upstream: []
capabilities: {provides: [network.firewall]}
`))}
}

// TestWithoutTheFirewall runs the module on a panel whose network module
// provides no firewall yet: servers and users that need no openings go
// ahead, and a user who would need one is refused with the reason.
func TestWithoutTheFirewall(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{},
		newNetworkWithoutFirewall(),
		modulestest.StandIn("web", capabilities.Edge.Provide(capabilitiestest.NewEdge())),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
		m,
	)
	e.TurnOn(t, "databases")
	srv, db, user := store.NewID(Server.Info().Prefix), store.NewID(Database.Info().Prefix), store.NewID(User.Info().Prefix)
	scope := store.ServerScope()
	e.MustApply(t, changeset.Request{Title: "A server with a database and a user", Changes: []changeset.Change{
		create(t, Server.Name(), srv, scope, ServerSpec{Name: "main", Engine: engineMariaDB, RemoteAccess: true}, nil),
		create(t, Database.Name(), db, scope, DatabaseSpec{Server: srv, Name: "app"}, nil),
		create(t, User.Name(), user, scope, UserSpec{Server: srv, Username: "app", Grants: []Grant{{Database: db, Access: accessAll}}}, map[string]string{"password": "a-long-password"}),
	}})
	e.RequireUnit(t, "racksail-db-main.service", "active")
	u, err := User.Get(t.Context(), e.Store, user)
	if err != nil {
		t.Fatal(err)
	}
	spec := u.Spec
	spec.RemoteHosts = []string{"198.51.100.7"}
	if _, err := e.Submit(t, changeset.Request{Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: User.Name(), ID: user, Spec: modulestest.JSON(t, spec)},
	}}); !capabilities.ErrNotProvided.Is(err) {
		t.Errorf("a remote user without the firewall: %v", err)
	}
}
