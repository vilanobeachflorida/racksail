package databases

import (
	"context"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The kernel picks none of the ports accounts' servers are given for
// something else.
func TestPortsServersAreGivenAreKept(t *testing.T) {
	if accountPortFirst < system.FirstGivenPort || accountPortLast > system.LastGivenPort {
		t.Error("system.KeepGivenPorts leaves out ports accounts' servers are given")
	}
	for _, e := range engines {
		if system.KernelPicks(e.Port) {
			t.Errorf("the kernel may pick %s's port, %d", e.Title, e.Port)
		}
	}
}

// Apps the edge serves at a port of the server have none a database server
// listens on, and no new one listens on theirs.
func TestServersAndAppsKeepApart(t *testing.T) {
	ctx := context.Background()
	te := newEnvWith(t, modulestest.Options{Kinds: []store.Kind{publishing.PublicationKind}})
	id := te.server(t, "first", enginePostgreSQL, "16")
	used, err := te.m.UsedPorts(ctx, te.Store)
	if err != nil || !slices.Equal(used, []int{te.serverObj(t, id).Spec.Port}) {
		t.Errorf("the ports servers use = %v, %v", used, err)
	}
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		pub := publishing.PublicationKind.New(store.ServerScope(), publishing.PublicationSpec{
			Owner: store.NewID("app"), Name: "web", Port: 62000, Access: capabilities.EdgePublic, Permission: "containers.app.read",
			Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:56000"},
		})
		r, err := publishing.PublicationKind.Encode(pub)
		if err != nil {
			return err
		}
		return tx.Create(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	at := func(port int) error {
		_, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Server.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, ServerSpec{Name: "second", Engine: enginePostgreSQL, Version: "16", Port: port}),
		}}})
		return err
	}
	if err := at(62000); !i18n.ErrInvalid.Is(err) {
		t.Errorf("a server on an app's port = %v", err)
	}
	if err := at(62001); err != nil {
		t.Errorf("a server on the port after it = %v", err)
	}
}

// New settings that leave a server's version and port out keep the ones
// it was made with, rather than the version that is the default now and
// the first port that is free, while what else they leave out gets the
// defaults a new server's settings do.
func TestUpdatesKeepTheVersionAndPort(t *testing.T) {
	te := newEnv(t)
	first := te.server(t, "first", enginePostgreSQL, "16")
	second := te.server(t, "second", enginePostgreSQL, "16")
	was := te.serverObj(t, second)
	if was.Spec.Port == te.serverObj(t, first).Spec.Port {
		t.Fatalf("both servers are on port %d", was.Spec.Port)
	}
	te.apply(t, "Delete first", changeset.Change{Op: changeset.OpDelete, Kind: Server.Name(), ID: first})

	spec := was.Spec
	spec.Version, spec.Port, spec.MemoryMB = "", 0, 0
	te.apply(t, "Change second", changeset.Change{Op: changeset.OpUpdate, Kind: Server.Name(), ID: second, Revision: was.Revision, Spec: modulestest.JSON(t, spec)})
	got := te.serverObj(t, second)
	if got.Spec.Version != "16" || got.Spec.Port != was.Spec.Port {
		t.Errorf("the update moved the server to PostgreSQL %s on port %d, from 16 on %d", got.Spec.Version, got.Spec.Port, was.Spec.Port)
	}
	if got.Spec.MemoryMB != defaultMemoryMB {
		t.Errorf("the memory left out = %d MB", got.Spec.MemoryMB)
	}
}
