package containers

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The kernel picks none of the ports apps are given for something else.
func TestPortsAppsAreGivenAreKept(t *testing.T) {
	if firstLocalPort < system.FirstGivenPort || lastLocalPort > system.LastGivenPort || firstAccountPort < system.FirstGivenPort || lastAccountPort > system.LastGivenPort {
		t.Error("system.KeepGivenPorts leaves out ports apps are given")
	}
}

// New settings that leave out an app's local port and data directory keep
// the ones chosen when it was made, rather than the first port free then.
func TestUpdatesKeepTheLocalPort(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	add := func(name string) store.ID {
		cs := e.MustApply(t, changeset.Request{Title: "Add " + name, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
				Name: name, Image: "nginx:1.27", Web: &AppWeb{Port: 80},
			}),
		}}})
		return cs.Changes[0].ID
	}
	first, second := add("first"), add("second")
	was, err := AppKind.Get(ctx, e.Store, second)
	if err != nil || was.Spec.Web.LocalPort != firstLocalPort+1 {
		t.Fatalf("the second app as made = %+v (%v)", was, err)
	}
	e.MustApply(t, changeset.Request{Title: "Remove first", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: AppKind.Name(), ID: first}}})

	changed := was.Spec
	changed.Web = &AppWeb{Port: 80, HealthPath: "/"}
	changed.DataDir = ""
	e.MustApply(t, changeset.Request{Title: "Change second", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: second, Spec: spec(t, changed)}}})
	got, err := AppKind.Get(ctx, e.Store, second)
	if err != nil || got.Spec.Web.LocalPort != was.Spec.Web.LocalPort || got.Spec.DataDir != was.Spec.DataDir {
		t.Errorf("the app went from port %d and %s to %+v (%v)", was.Spec.Web.LocalPort, was.Spec.DataDir, got.Spec, err)
	}
}
