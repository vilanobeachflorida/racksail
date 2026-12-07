package containers

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// web2 stands in for a cluster of the panel's own server and one more, a
// simulated server of its own.
type web2 struct {
	id      store.ID
	panel   agent.Client
	machine *sim.Machine
	agent   agent.Client
}

func (w *web2) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return []capabilities.ClusterServer{
		{Name: "panel", Address: netip.MustParseAddr("192.168.1.10"), Online: true},
		{ID: w.id, Name: "web2", Address: netip.MustParseAddr("192.168.1.12"), Online: true, Roles: []string{"web"}},
	}, nil
}

func (w *web2) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	if server == "" {
		return w.panel, nil
	}
	return w.agent, nil
}

func (w *web2) Moved(ctx context.Context, resource, server store.ID) error { return nil }

// An app of an account that runs on another server of the cluster runs in
// the account's engine there, and its output, what it uses, its images,
// its health and its metrics are read there; the module's transitions
// leave that engine to its server.
func TestAppOnAnotherServer(t *testing.T) {
	f := newFakes()
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), machine: m, agent: agent.NewLocal(m.Backend(), nil)}
	e := modulestest.New(t, modulestest.Options{Capabilities: f.core()},
		append(f.standIns(), modulestest.StandIn("cluster", capabilities.Servers.Provide(w)), New())...)
	f.passwords.secrets = e.Services.Secrets
	for _, id := range []string{"storage", "shares", "backups", "databases", "cluster", "containers"} {
		e.TurnOn(t, id)
	}
	w.panel = e.Agent
	ctx := context.Background()

	// The account runs on web2, with its user and its directory there.
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	slug := acct.Spec.Slug
	b := m.Backend()
	if err := b.Users.CreateUser(ctx, system.User{Name: slug, UID: 20001, Home: system.AccountDir(slug), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/srv/racksail", system.AccountsDir, system.AccountDir(slug)} {
		if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, scope.ID)
		if err != nil {
			return err
		}
		r.Server = w.id
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	cs := e.MustApply(t, changeset.Request{Title: "Add notes", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Server: w.id, Spec: spec(t, AppSpec{Name: "notes", Image: "ghcr.io/example/notes:2"}),
	}}})
	id := cs.Changes[0].ID
	named := system.EngineRef{Runtime: system.RuntimePodman, User: slug}
	if c, ok := m.ContainerState(named, "notes"); !ok || c.State != "running" {
		t.Fatalf("the app's container on web2 = %+v", c)
	}
	if _, ok := e.Machine.ContainerState(named, "notes"); ok {
		t.Fatal("the app's container is on the panel's own server")
	}

	svc := e.Services
	admin := auth.WithActor(ctx, e.Admin)
	wl, err := loadWorkload(admin, svc, AppKind.Name(), id)
	if err != nil {
		t.Fatal(err)
	}
	if lines, err := readLogs(admin, svc, wl, "", 0, time.Time{}); err != nil || len(lines) == 0 {
		t.Errorf("the app's output = %+v, %v", lines, err)
	}
	if use, err := readStats(admin, svc, wl); err != nil || len(use) != 1 || use[0].Container != "notes" {
		t.Errorf("what the app uses = %+v, %v", use, err)
	}
	images, err := moduleOf(t, e).listImages(admin, svc, scope)
	if err != nil || len(images.Body.Images) == 0 {
		t.Errorf("the account's images = %+v, %v", images, err)
	}

	mod := moduleOf(t, e)
	if err := mod.watch(ctx); err != nil {
		t.Fatal(err)
	}
	if !m.CrashContainer(named, "notes", 137) {
		t.Fatal("the app doesn't run on web2")
	}
	if err := mod.watch(ctx); err != nil {
		t.Fatal(err)
	}
	if crashed := eventsOf(t, e, EventAppCrashed.Name); len(crashed) != 1 || crashed[0].Subject != id {
		t.Errorf("crashed: %+v", crashed)
	}
	samples, err := (&monitoringTargets{m: mod}).Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	restarts := false
	for _, s := range samples {
		if s.Name == "racksail_containers_restarts" && s.Resource == id {
			restarts = true
		}
	}
	if !restarts {
		t.Errorf("the app's container isn't measured: %+v", samples)
	}

	engines, err := enginesInUse(ctx, e.Store)
	if err != nil {
		t.Fatal(err)
	}
	for _, eng := range engines {
		if strings.Contains(eng.String(), slug) {
			t.Errorf("the module's transitions take the account's engine on web2: %v", engines)
		}
	}

	// Removed with its data, the module clears on web2 what the engines
	// kept there, as on the panel's own server, once its software is gone.
	m.ResetCalls()
	e.Remove(t, "containers", false)
	if _, ok := m.ContainerState(named, "notes"); ok {
		t.Error("the app's container is still on web2")
	}
	if installed, _ := b.Packages.Installed(ctx, "podman"); len(installed) != 0 {
		t.Error("Podman is still installed on web2")
	}
	for _, eng := range []string{"docker", "podman"} {
		if !slices.Contains(m.Calls(), sim.Call{Area: "containers", Op: "remove_engine_data", Target: eng}) {
			t.Errorf("what %s kept on web2 wasn't removed: %v", eng, m.Calls())
		}
	}
}
