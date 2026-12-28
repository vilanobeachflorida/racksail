package containers

import (
	"context"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The kernel picks none of the ports apps are given for something else.
func TestPortsAppsAreGivenAreKept(t *testing.T) {
	if firstLocalPort < system.FirstGivenPort || lastLocalPort > system.LastGivenPort || firstAccountPort < system.FirstGivenPort || lastAccountPort > system.LastGivenPort {
		t.Error("system.KeepGivenPorts leaves out ports apps are given")
	}
}

// The edge serves apps that have no name at ports of the server. It gets
// none that an app or a stack publishes, stopped or not, and none publishes
// one it serves an app at.
func TestPublishedPortsAndTheEdgesKeepApart(t *testing.T) {
	ctx := context.Background()
	f := newFakes()
	e := newEnvWith(t, f, modulestest.Options{Kinds: []store.Kind{publishing.PublicationKind}})
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "game", Image: "nginx", Ports: []AppPort{{Container: 80, Host: 62100}, {Container: 53, Host: 62101, Protocol: "udp"}}, Stopped: true,
	}, nil)
	create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{Name: "pair", Compose: "services:\n  web:\n    image: nginx\n    ports: ['62102:80']\n"}, nil)
	containers, _ := e.Registry.Get("containers")
	used, err := containers.(modules.PortProvider).UsedPorts(ctx, e.Store)
	slices.Sort(used)
	if err != nil || !slices.Equal(used, []int{62100, 62102}) {
		t.Errorf("the ports apps and stacks use = %v, %v", used, err)
	}

	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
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
	app := func(p AppPort) changeset.Change {
		return changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{Name: "web", Image: "nginx", Ports: []AppPort{p}})}
	}
	stack := changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: store.ServerScope(), Spec: spec(t, StackSpec{
		Name: "web", Compose: "services:\n  web:\n    image: nginx\n    ports: ['62000:80']\n",
	})}
	for name, ch := range map[string]changeset.Change{
		"an app": app(AppPort{Container: 80, Host: 62000}), "an app on the loopback address": app(AppPort{Container: 80, Host: 62000, Address: "127.0.0.1"}), "a stack": stack,
	} {
		if err := refusal(t, e, ch); !has(err, ErrPortTakenElsewhere) {
			t.Errorf("%s publishing a port the edge serves an app at = %v", name, err)
		}
	}
	for name, p := range map[string]AppPort{"over UDP": {Container: 80, Host: 62000, Protocol: "udp"}, "the next one": {Container: 80, Host: 62001}} {
		if _, err := e.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{app(p)}}); err != nil {
			t.Errorf("publishing %s = %v", name, err)
		}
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
