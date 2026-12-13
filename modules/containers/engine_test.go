package containers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestTheEngineStaysWhileThingsRunInIt(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	server := store.ServerScope()
	// With nothing in it yet, the engine may be chosen.
	engID := create(t, e, EngineKind.Name(), server, EngineSpec{Runtime: system.RuntimePodman}, nil)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: EngineKind.Name(), ID: engID}}})
	// A network runs in Docker Engine, the default, so the settings can't
	// be set up with Podman, by the form that makes them first or later.
	netID := create(t, e, NetworkKind.Name(), server, NetworkSpec{Name: "backend"}, nil)
	err := refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: EngineKind.Name(), Scope: server, Spec: spec(t, EngineSpec{Runtime: system.RuntimePodman})})
	if !has(err, ErrRuntimeInUse) {
		t.Fatalf("setting Podman up under a network: %v", err)
	}
	engID = create(t, e, EngineKind.Name(), server, EngineSpec{LogMaxFiles: 4}, nil)
	eng, _ := EngineKind.Get(ctx, e.Store, engID)
	next := eng.Spec
	next.Runtime = system.RuntimePodman
	if err := refusal(t, e, changeset.Change{Op: changeset.OpUpdate, Kind: EngineKind.Name(), ID: engID, Spec: spec(t, next)}); !has(err, ErrRuntimeInUse) {
		t.Errorf("moving a network to Podman: %v", err)
	}
	// With the network gone, Podman can be chosen; once something runs in
	// it, deleting the settings would move it back to Docker Engine.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: NetworkKind.Name(), ID: netID}}})
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: EngineKind.Name(), ID: engID, Spec: spec(t, next)}}})
	appID := create(t, e, AppKind.Name(), server, AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	podman := system.EngineRef{Runtime: system.RuntimePodman}
	if c, ok := e.Machine.ContainerState(podman, "web"); !ok || c.State != "running" {
		t.Fatalf("the app in Podman: %+v", c)
	}
	if err := refusal(t, e, changeset.Change{Op: changeset.OpDelete, Kind: EngineKind.Name(), ID: engID}); !has(err, ErrRuntimeInUse) {
		t.Errorf("deleting the settings under an app in Podman: %v", err)
	}
	if _, ok := e.Machine.ContainerState(docker, "web"); ok {
		t.Error("the app runs in Docker Engine as well")
	}
	// Removing the app and the settings together goes back to the defaults.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: AppKind.Name(), ID: appID},
		{Op: changeset.OpDelete, Kind: EngineKind.Name(), ID: engID},
	}})
	if _, ok := e.Machine.ContainerState(podman, "web"); ok {
		t.Error("the app's container outlived it")
	}
}

// daemonJSON reads Docker Engine's settings as the simulated server has
// them.
func daemonJSON(t *testing.T, e *modulestest.Env) map[string]any {
	t.Helper()
	raw, err := e.Machine.Backend().Files.ReadFile(context.Background(), dockerConfigFile, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestTurningOffStopsEveryContainer(t *testing.T) {
	for _, runtime := range []string{system.RuntimeDocker, system.RuntimePodman} {
		t.Run(runtime, func(t *testing.T) {
			f := newFakes()
			e := newEnv(t, f)
			server := store.ServerScope()
			if runtime == system.RuntimePodman {
				create(t, e, EngineKind.Name(), server, EngineSpec{Runtime: runtime}, nil)
			}
			eng := system.EngineRef{Runtime: runtime}
			create(t, e, AppKind.Name(), server, AppSpec{Name: "web", Image: "nginx:1.27", Ports: []AppPort{{Container: 80, Host: 8080}}}, nil)
			create(t, e, StackKind.Name(), server, StackSpec{Name: "pair", Compose: "services:\n  db:\n    image: redis:7\n  app:\n    image: nginx:1.27\n    depends_on: [db]\n"}, nil)
			stopped := create(t, e, AppKind.Name(), server, AppSpec{Name: "spare", Image: "nginx:1.27", Stopped: true}, nil)
			names := []string{"web", "pair-db", "pair-app"}
			for _, name := range names {
				if c, ok := e.Machine.ContainerState(eng, name); !ok || c.State != "running" {
					t.Fatalf("%s before: %+v", name, c)
				}
			}
			// Turned off, no container runs any more: Docker Engine would keep
			// them running without it (live-restore), and Podman has no daemon.
			e.TurnOff(t, "containers")
			for _, name := range append(names, "spare") {
				if c, _ := e.Machine.ContainerState(eng, name); c.State == "running" {
					t.Errorf("%s runs while the module is off", name)
				}
			}
			_, service := engineUnits(runtime)
			e.RequireUnit(t, service, "inactive")
			// Turned on again, what ran runs again, and what was stopped stays.
			e.TurnOn(t, "containers")
			for _, name := range names {
				if c, _ := e.Machine.ContainerState(eng, name); c.State != "running" {
					t.Errorf("%s after turning on: %+v", name, c)
				}
			}
			if c, _ := e.Machine.ContainerState(eng, "spare"); c.State == "running" {
				t.Errorf("the stopped app %s started", stopped)
			}
		})
	}
}

func TestStoppingAnAppKeepsItsContainer(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	before, _ := e.Machine.ContainerState(docker, "web")
	action(t, e, AppKind.Name(), id, "stop", nil)
	c, ok := e.Machine.ContainerState(docker, "web")
	if !ok || c.ID != before.ID || c.State != "exited" || c.Restart != "no" {
		t.Fatalf("after stopping: %+v", c)
	}
	// What it wrote is still there to read.
	lines, err := ContainerLogs.Call(ctx, e.Agent, LogsInput{Engine: docker, Name: "web"}, agent.CallOptions{})
	if err != nil || !slices.ContainsFunc(lines.Lines, func(l system.LogLine) bool { return strings.Contains(l.Text, "SIGTERM") }) {
		t.Errorf("the output after stopping: %+v (%v)", lines, err)
	}
	action(t, e, AppKind.Name(), id, "start", nil)
	c, _ = e.Machine.ContainerState(docker, "web")
	if c.ID != before.ID || c.State != "running" || c.Restart != "unless-stopped" {
		t.Errorf("after starting: %+v", c)
	}
}

func TestEngineSettingsAreReadFirst(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	server := store.ServerScope()
	create(t, e, AppKind.Name(), server, AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	// Docker Engine refuses what it doesn't know; nothing is written.
	bad := []byte(`{"live-restore": true, "log-drivr": "json-file"}`)
	_, err := EnsureEngine.Call(ctx, e.Agent, EnsureEngineInput{Engine: docker, Config: bad}, agent.CallOptions{})
	if !ErrSettingsRefused.Is(err) || !strings.Contains(i18n.From(err).Message, "log-drivr") {
		t.Fatalf("settings dockerd refuses: %v", err)
	}
	if doc := daemonJSON(t, e); doc["log-drivr"] != nil || doc["log-driver"] != "json-file" {
		t.Errorf("daemon.json = %v", doc)
	}
	// A hook's patch Docker Engine would refuse is thrown away.
	if err := e.Hooks.Registry.Register(hooks.Registration{
		Point: pointDockerDaemon, Kind: hooks.System, Owner: "addon:tuning", Failure: hooks.Allow, Deadline: time.Second,
		OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
			p.Config["max-concurrent-download"] = 6
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	engID := create(t, e, EngineKind.Name(), server, EngineSpec{LogMaxFiles: 4}, nil)
	if doc := daemonJSON(t, e); doc["max-concurrent-download"] != nil || doc["log-opts"].(map[string]any)["max-file"] != "4" {
		t.Errorf("daemon.json with the patch = %v", doc)
	}
	// Docker Engine that doesn't come back with its new settings gets the
	// ones before back.
	e.Machine.FailNext("units.restart", "docker.service", errors.New("dockerd exited with status 1"))
	eng, _ := EngineKind.Get(ctx, e.Store, engID)
	next := eng.Spec
	next.LogMaxFiles = 7
	cs, err := e.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: EngineKind.Name(), ID: engID, Spec: spec(t, next)}}})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed {
		t.Fatalf("the change set %s: %s", cs.State, cs.Error)
	}
	if doc := daemonJSON(t, e); doc["log-opts"].(map[string]any)["max-file"] != "4" {
		t.Errorf("daemon.json after Docker Engine didn't come back = %v", doc)
	}
	e.RequireUnit(t, "docker.service", "active")
	if c, ok := e.Machine.ContainerState(docker, "web"); !ok || c.State != "running" {
		t.Errorf("the app after the settings went back: %+v", c)
	}
}

func TestIPv6NeedsIP6Tables(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	server := store.ServerScope()
	create(t, e, AppKind.Name(), server, AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	if doc := daemonJSON(t, e); doc["ip6tables"] != nil {
		t.Errorf("ip6tables without IPv6: %v", doc)
	}
	// A network with IPv6 has Docker Engine add the rules that route it,
	// which Debian's Docker Engine 26 has among its experimental features.
	netID := create(t, e, NetworkKind.Name(), server, NetworkSpec{Name: "dual", IPv6: true, Subnet6: "fd00:42::/64"}, nil)
	n, _ := NetworkKind.Get(context.Background(), e.Store, netID)
	if n.Status.Phase != store.PhaseReady {
		t.Fatalf("network %+v", n.Status)
	}
	if doc := daemonJSON(t, e); doc["ip6tables"] != true || doc["experimental"] != true {
		t.Errorf("daemon.json with an IPv6 network = %v", doc)
	}
	if err := dockerdReads([]byte(`{"ip6tables": true}`)); err == nil {
		t.Error("Docker Engine 26 took ip6tables without experimental features")
	}
}

// Moving copied data into an app's volume follows no link an account
// planted in its own directories, so root's move can't land elsewhere.
func TestMovingDataFollowsNoLinks(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	files := e.Machine.Backend().Files
	for _, dir := range []string{"/srv/racksail/migrations", "/srv/racksail/migrations/copy", "/srv/racksail/accounts", "/srv/racksail/accounts/acme"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, "/srv/racksail/migrations/copy/db.sqlite", []byte("data"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "/etc", "/srv/racksail/accounts/acme/apps"); err != nil {
		t.Fatal(err)
	}
	_, err := MoveData.Call(ctx, e.Agent, MoveDataInput{From: "/srv/racksail/migrations/copy", To: "/srv/racksail/accounts/acme/apps/cron.d"}, agent.CallOptions{})
	if err == nil {
		t.Fatal("the move followed the account's link")
	}
	if _, err := files.Stat(ctx, "/srv/racksail/migrations/copy/db.sqlite"); err != nil {
		t.Errorf("the copied data went: %v", err)
	}
	// Without the link, the data moves into place.
	if err := files.Remove(ctx, "/srv/racksail/accounts/acme/apps"); err != nil {
		t.Fatal(err)
	}
	if _, err := MoveData.Call(ctx, e.Agent, MoveDataInput{From: "/srv/racksail/migrations/copy", To: "/srv/racksail/accounts/acme/apps"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if raw, err := files.ReadFile(ctx, "/srv/racksail/accounts/acme/apps/db.sqlite", 100); err != nil || string(raw) != "data" {
		t.Errorf("the moved data: %q %v", raw, err)
	}
}

// A registry login goes only to the registry it is for, so a stack that
// mixes private and public images never hands it to another registry.
func TestRegistryLoginStaysWithItsRegistry(t *testing.T) {
	ghcr := &system.RegistryAuth{Server: "ghcr.io", Username: "me", Password: "token"}
	hub := &system.RegistryAuth{Server: "index.docker.io", Username: "me", Password: "token"}
	for _, c := range []struct {
		image string
		auth  *system.RegistryAuth
		gets  bool
	}{
		{"ghcr.io/me/private:1", ghcr, true},
		{"nginx:1.27", ghcr, false},
		{"registry.example.com/ghcr.io:1", ghcr, false},
		{"nginx:1.27", hub, true},
		{"docker.io/library/redis:7", hub, true},
		{"ghcr.io/me/private:1", nil, false},
	} {
		if got := authFor(c.image, c.auth); (got != nil) != c.gets {
			t.Errorf("%s with a login for %v: %v", c.image, c.auth, got)
		}
	}
}

// A stack's registry login travels in an account's archive as a secret,
// and comes back as one where the stack is made again.
func TestArchivesCarryAStacksRegistryLogin(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	id := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "private", Compose: "services:\n  app:\n    image: ghcr.io/example/app:1\n",
		Registry: &RegistryLogin{Server: "ghcr.io", Username: "me"},
	}, map[string]string{"registry.password": "ghp_token"})
	res, err := e.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	archive := &appArchive{m: moduleOf(t, e)}
	out, err := archive.Export(ctx, e.Store, res, "/srv/racksail/archive")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(out.Secrets, func(s capabilities.ArchiveSecret) bool {
		return s.Name == "spec.registry.password" && s.Value == "ghp_token"
	}) {
		t.Fatalf("the archive's secrets are %+v", out.Secrets)
	}
	var spec StackSpec
	if err := json.Unmarshal(res.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	plan, err := archive.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: store.ServerScope(), Items: out.Items, Secrets: out.Secrets,
		Resources: map[store.ID]capabilities.ArchivedResource{id: {Kind: StackKind.Name(), ID: id, Spec: res.Spec}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Secrets["registry.password"] != "ghp_token" {
		t.Fatalf("the stack is made again with %+v", plan.Changes)
	}
	var made StackSpec
	if err := json.Unmarshal(plan.Changes[0].Spec, &made); err != nil {
		t.Fatal(err)
	}
	if made.Registry == nil || made.Registry.Password != "" || made.Registry.Username != "me" {
		t.Errorf("the stack's login is made again as %+v", made.Registry)
	}
}

// The app data volume stays on the pool it was made on: choosing another
// pool is refused rather than kept as a setting the data never follows,
// and so is clearing it while an app keeps its data there. Once none
// does, clearing it and choosing the other pool gives that pool a volume
// of its own.
func TestAppDataStaysOnItsPool(t *testing.T) {
	f := newFakes()
	tank, ssd := store.NewID("pool"), store.NewID("pool")
	f.storage = capabilitiestest.NewStorage(
		capabilities.StoragePool{ID: tank, Name: "tank", Type: "btrfs", Mount: "/mnt/racksail/tank", SizeBytes: 4 << 40, FreeBytes: 3 << 40, Default: true, Quotas: true, Healthy: true},
		capabilities.StoragePool{ID: ssd, Name: "ssd", Type: "btrfs", Mount: "/mnt/racksail/ssd", SizeBytes: 1 << 40, FreeBytes: 1 << 40, Quotas: true, Healthy: true},
	)
	e := newEnv(t, f)
	ctx := context.Background()
	server := store.ServerScope()
	engID := create(t, e, EngineKind.Name(), server, EngineSpec{DataPool: tank}, nil)
	eng, _ := EngineKind.Get(ctx, e.Store, engID)
	if !strings.HasPrefix(eng.Spec.DataPath, "/mnt/racksail/tank/") {
		t.Fatalf("the app data is at %q", eng.Spec.DataPath)
	}
	update := func(s EngineSpec) changeset.Change {
		return changeset.Change{Op: changeset.OpUpdate, Kind: EngineKind.Name(), ID: engID, Spec: spec(t, s)}
	}
	moved := eng.Spec
	moved.DataPool = ssd
	if err := refusal(t, e, update(moved)); !has(err, ErrDataPoolSet) {
		t.Errorf("moving the app data to another pool: %v", err)
	}
	appID := create(t, e, AppKind.Name(), server, AppSpec{Name: "web", Image: "nginx:1.27", Volumes: []AppVolume{{Name: "html", Path: "/usr/share/nginx/html"}}}, nil)
	cleared := eng.Spec
	cleared.DataPool = ""
	if err := refusal(t, e, update(cleared)); !has(err, ErrDataPathInUse) {
		t.Errorf("clearing the pool while an app keeps its data there: %v", err)
	}
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: AppKind.Name(), ID: appID}}})
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{update(cleared)}})
	eng, _ = EngineKind.Get(ctx, e.Store, engID)
	if eng.Spec.DataPath != "" {
		t.Errorf("the app data is at %q once the pool is cleared", eng.Spec.DataPath)
	}
	moved = eng.Spec
	moved.DataPool = ssd
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{update(moved)}})
	eng, _ = EngineKind.Get(ctx, e.Store, engID)
	if !strings.HasPrefix(eng.Spec.DataPath, "/mnt/racksail/ssd/") {
		t.Errorf("the app data is at %q on the other pool", eng.Spec.DataPath)
	}
}
