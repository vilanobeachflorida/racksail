package containers

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestBackupsCoverAppData(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	appID := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "media", Image: "jellyfin/jellyfin:10.10",
		Volumes: []AppVolume{{Name: "config", Path: "/config"}, {Name: "cache", Path: "/cache", Exclude: true}, {Type: VolumeTmpfs, Path: "/tmp", SizeMB: 64}},
	}, nil)
	stackID := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "pair", Compose: "services:\n  web:\n    image: nginx\n  cache:\n    image: redis:7\n",
	}, nil)
	backups := map[string]modules.Backup{}
	for _, b := range m.Backups() {
		backups[b.Kind] = b
	}
	app, err := e.Store.Get(ctx, appID)
	if err != nil {
		t.Fatal(err)
	}
	// Data volumes are backed up, but not those left out, nor memory.
	paths, err := backups[AppKind.Name()].Paths(ctx, app)
	if err != nil || !slices.Equal(paths, []string{"/srv/racksail/apps/media/config"}) {
		t.Errorf("the app's paths are %v, %v", paths, err)
	}
	// The container is paused while the snapshot is taken.
	pause, err := backups[AppKind.Name()].Quiesce(ctx, app)
	if err != nil || len(pause) != 1 {
		t.Fatalf("pausing the app: %+v, %v", pause, err)
	}
	in, _ := inputOf[ControlInput](pause[0])
	if pause[0].Op != ControlContainer.Name() || in.Verb != "pause" || in.Name != "media" || in.Engine != docker {
		t.Errorf("pausing the app: %+v", in)
	}
	if _, err := ControlContainer.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if c, _ := e.Machine.ContainerState(docker, "media"); c.State != "paused" {
		t.Errorf("the paused app is %s", c.State)
	}
	resume, err := backups[AppKind.Name()].Resume(ctx, app)
	if err != nil || len(resume) != 1 {
		t.Fatalf("resuming the app: %+v, %v", resume, err)
	}
	in, _ = inputOf[ControlInput](resume[0])
	if in.Verb != "unpause" || in.Name != "media" {
		t.Errorf("resuming the app: %+v", in)
	}
	if _, err := ControlContainer.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if c, _ := e.Machine.ContainerState(docker, "media"); c.State != "running" {
		t.Errorf("the resumed app is %s", c.State)
	}
	// A stack's data directory is backed up whole, with every service
	// paused.
	stack, err := StackKind.Get(ctx, e.Store, stackID)
	if err != nil {
		t.Fatal(err)
	}
	res, _ := e.Store.Get(ctx, stackID)
	paths, err = backups[StackKind.Name()].Paths(ctx, res)
	if err != nil || !slices.Equal(paths, []string{stack.Spec.DataDir}) {
		t.Errorf("the stack's paths are %v, %v", paths, err)
	}
	pause, err = backups[StackKind.Name()].Quiesce(ctx, res)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range pause {
		in, _ := inputOf[ControlInput](s)
		if in.Verb != "pause" {
			t.Errorf("pausing the stack: %+v", in)
		}
		names = append(names, in.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"pair-cache", "pair-web"}) {
		t.Errorf("the stack pauses %v", names)
	}
	// A stopped app has nothing to pause.
	action(t, e, AppKind.Name(), appID, "stop", nil)
	app, _ = e.Store.Get(ctx, appID)
	if steps, err := backups[AppKind.Name()].Quiesce(ctx, app); err != nil || len(steps) != 0 {
		t.Errorf("pausing a stopped app: %+v, %v", steps, err)
	}
}

// An app that is still paused, as when the panel stopped while a snapshot of
// its data was taken, goes on once it is reconciled. One that is to stop or to
// be made again then ends on its own rather than being killed.
func TestAppsLeftPausedGoOn(t *testing.T) {
	e := newEnv(t, newFakes())
	ctx := context.Background()
	spec := AppSpec{Name: "media", Image: "jellyfin/jellyfin:10.10", Volumes: []AppVolume{{Name: "config", Path: "/config"}}}
	id := create(t, e, AppKind.Name(), store.ServerScope(), spec, nil)
	after := func(what string, do func(), state string, ops ...string) {
		t.Helper()
		if _, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: docker, Name: "media", Verb: "pause"}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if c, _ := e.Machine.ContainerState(docker, "media"); c.State != "paused" {
			t.Fatalf("the app is %s before %s", c.State, what)
		}
		e.Machine.ResetCalls()
		do()
		var got []string
		for _, c := range e.Machine.Calls() {
			if c.Area == "containers" && c.Target == "media" && slices.Contains([]string{"unpause", "start", "stop", "remove", "create"}, c.Op) {
				got = append(got, c.Op)
			}
		}
		if !slices.Equal(got, ops) {
			t.Errorf("%s: the engine did %v, want %v", what, got, ops)
		}
		if c, _ := e.Machine.ContainerState(docker, "media"); c.State != state {
			t.Errorf("after %s the app is %s, want %s", what, c.State, state)
		}
	}
	after("its reconcile", func() {
		if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
			t.Error(err)
		}
	}, "running", "unpause")
	after("a change of its settings", func() {
		spec.Env = map[string]string{"TZ": "UTC"}
		e.MustApply(t, changeset.Request{Title: "Change media", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: id, Spec: modulestest.JSON(t, spec),
		}}})
	}, "running", "unpause", "stop", "remove", "create", "start")
	after("stopping it", func() { action(t, e, AppKind.Name(), id, "stop", nil) }, "exited", "unpause", "stop")
}

func TestMonitoringTargetsAndSamples(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	appID := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "media", Image: "jellyfin/jellyfin:10.10", Web: &AppWeb{Port: 8096, HealthPath: "/health"},
	}, nil)
	stackID := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "pair", Compose: "services:\n  web:\n    image: nginx\n  cache:\n    image: redis:7\n",
		Web: []StackWeb{{Service: "web", Port: 80}},
	}, nil)
	app, err := AppKind.Get(ctx, e.Store, appID)
	if err != nil {
		t.Fatal(err)
	}
	mt := &monitoringTargets{m: m}
	targets, err := mt.Targets(ctx, e.Store)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]capabilities.MonitoringTarget{}
	var engine *capabilities.MonitoringTarget
	for i, tg := range targets {
		byName[tg.Name] = tg
		if tg.Resource == "" {
			engine = &targets[i]
		}
	}
	media := byName["media"]
	if media.Resource != appID || media.Kind != AppKind.Name() || len(media.Units) != 1 {
		t.Errorf("the app's target: %+v", media)
	}
	port := strconv.Itoa(int(app.Spec.Web.LocalPort))
	if len(media.Checks) != 1 || !strings.Contains(media.Checks[0].Target, port) || !strings.Contains(media.Checks[0].Target, "/health") {
		t.Errorf("the app's web interface is checked with %+v, at port %s", media.Checks, port)
	}
	pair := byName["pair"]
	if pair.Resource != stackID || len(pair.Units) != 2 || len(pair.Checks) != 1 {
		t.Errorf("the stack's target: %+v", pair)
	}
	if engine == nil || len(engine.Checks) != 1 || engine.Checks[0].Type != reconcile.CheckUnit {
		t.Errorf("the engine's target: %+v", engine)
	}
	samples, err := mt.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	find := func(name, label, value string) (capabilities.MetricSample, bool) {
		i := slices.IndexFunc(samples, func(s capabilities.MetricSample) bool { return s.Name == name && s.Labels[label] == value })
		if i < 0 {
			return capabilities.MetricSample{}, false
		}
		return samples[i], true
	}
	if s, ok := find("racksail_containers_running", "engine", docker.String()); !ok || s.Value != 3 {
		t.Errorf("running containers: %+v", s)
	}
	for _, name := range []string{"racksail_containers_cpu_percent", "racksail_containers_memory_bytes", "racksail_containers_restarts"} {
		if s, ok := find(name, "container", "media"); !ok || s.Resource != appID {
			t.Errorf("%s of the app: %+v", name, s)
		}
	}
	if s, ok := find("racksail_containers_memory_bytes", "container", "pair-cache"); !ok || s.Resource != stackID {
		t.Errorf("memory of the stack's service: %+v", s)
	}
	if s, ok := find("racksail_containers_update_available", "app", "media"); !ok || s.Value != 0 {
		t.Errorf("the app's update: %+v", s)
	}
	// A stopped app isn't watched as one that runs.
	action(t, e, AppKind.Name(), appID, "stop", nil)
	targets, err = mt.Targets(ctx, e.Store)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(targets, func(tg capabilities.MonitoringTarget) bool { return tg.Resource == appID }) {
		t.Error("a stopped app is a target")
	}
}

func eventsOf(t *testing.T, e *modulestest.Env, typ string) []events.Event {
	t.Helper()
	list, _, err := e.Events.QueryEvents(context.Background(), events.Query{Types: []string{typ}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestWatchSaysWhenContainersFail(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "media", Image: "jellyfin/jellyfin:10.10", HealthCheck: &AppHealthCheck{Shell: "curl -f http://localhost:8096/health"},
	}, nil)
	if err := m.watch(ctx); err != nil {
		t.Fatal(err)
	}
	if !e.Machine.FailHealthCheck(docker, "media") {
		t.Fatal("the app runs without a health check")
	}
	if err := m.watch(ctx); err != nil {
		t.Fatal(err)
	}
	unhealthy := eventsOf(t, e, EventAppUnhealthy.Name)
	if len(unhealthy) != 1 || unhealthy[0].Subject != id {
		t.Errorf("unhealthy: %+v", unhealthy)
	}
	if !e.Machine.CrashContainer(docker, "media", 137) {
		t.Fatal("the app doesn't run")
	}
	if err := m.watch(ctx); err != nil {
		t.Fatal(err)
	}
	crashed := eventsOf(t, e, EventAppCrashed.Name)
	if len(crashed) != 1 || crashed[0].Subject != id || !strings.Contains(crashed[0].Message, "137") {
		t.Errorf("crashed: %+v", crashed)
	}
	// What was said once isn't said again.
	if err := m.watch(ctx); err != nil {
		t.Fatal(err)
	}
	if n, k := len(eventsOf(t, e, EventAppCrashed.Name)), len(eventsOf(t, e, EventAppUnhealthy.Name)); n != 1 || k != 1 {
		t.Errorf("events again: %d crashed, %d unhealthy", n, k)
	}
	// The containers of apps that are gone are forgotten.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: AppKind.Name(), ID: id}}})
	if err := m.watch(ctx); err != nil {
		t.Fatal(err)
	}
	m.health.mu.Lock()
	kept := len(m.health.seen)
	m.health.mu.Unlock()
	if kept != 0 {
		t.Errorf("the watch keeps %d containers of apps that are gone", kept)
	}
}

func TestArchivesCarryAnAppsDataAndSecrets(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "media", Image: "jellyfin/jellyfin:10.10", SecretEnvNames: []string{"API_KEY"},
		Volumes: []AppVolume{{Name: "config", Path: "/config"}, {Name: "cache", Path: "/cache", Exclude: true}},
		Ports:   []AppPort{{Container: 8096, Host: 8096}}, Web: &AppWeb{Port: 8096},
	}, map[string]string{"secretEnv": "API_KEY=k3y"})
	res, err := e.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	archive := &appArchive{m: moduleOf(t, e)}
	out, err := archive.Export(ctx, e.Store, res, "/srv/racksail/archive")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 {
		t.Fatalf("items %+v", out.Items)
	}
	item := out.Items[0]
	if item.App.Image != "jellyfin/jellyfin:10.10" || item.App.WebPort != 8096 || len(item.App.Ports) != 1 || item.App.Network != "bridge" {
		t.Errorf("the item: %+v", item.App)
	}
	// Only the data that is backed up travels, packed by the steps.
	if len(out.Contents) != 1 || out.Contents[0].Name != "config" || out.Contents[0].Path != "data/containers/media/config.tar.zst" {
		t.Errorf("contents %+v", out.Contents)
	}
	if len(out.Steps) != 2 || out.Steps[1].Op != agent.CreateArchive.Name() {
		t.Fatalf("steps %+v", out.Steps)
	}
	pack, _ := inputOf[agent.CreateArchiveInput](out.Steps[1])
	if pack.Source != "apps/media/config" || pack.Dest != "archive/data/containers/media/config.tar.zst" {
		t.Errorf("packing %+v", pack)
	}
	if len(out.Secrets) != 1 || out.Secrets[0].Name != "spec.secretEnv" || out.Secrets[0].Value != "API_KEY=k3y" {
		t.Errorf("secrets %+v", out.Secrets)
	}
	// The import makes the app again with its secret, and unpacks its data
	// into its new data directory.
	tar := "/srv/racksail/import/data/containers/media/config.tar.zst"
	req := capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: capabilities.ProductRacksail}, Items: out.Items, Secrets: out.Secrets,
		Resources: map[store.ID]capabilities.ArchivedResource{id: {Kind: AppKind.Name(), ID: id, Spec: res.Spec}},
		Data:      []capabilities.ImportData{{Item: item.Key, Name: "config", Type: capabilities.ContentAppData, Format: capabilities.FormatTar, Path: tar}},
	}
	plan, err := archive.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Secrets["secretEnv"] != "API_KEY=k3y" || plan.IDs[item.Key] != plan.Changes[0].ID {
		t.Fatalf("changes %+v", plan.Changes)
	}
	var made AppSpec
	if err := json.Unmarshal(plan.Changes[0].Spec, &made); err != nil {
		t.Fatal(err)
	}
	if made.SecretEnv != "" || made.Web.LocalPort != 0 || !strings.HasPrefix(made.DataDir, "/srv/racksail/apps/") {
		t.Errorf("the app is made again as %+v", made)
	}
	if len(plan.Steps) != 1 {
		t.Fatalf("steps %+v", plan.Steps)
	}
	unpack, _ := inputOf[agent.ExtractArchiveInput](plan.Steps[0])
	if plan.Steps[0].Op != agent.ExtractArchive.Name() || !strings.HasSuffix(unpack.Archive, "data/containers/media/config.tar.zst") || !strings.HasSuffix(unpack.Dest, "/config") {
		t.Errorf("unpacking %+v", plan.Steps[0])
	}
	// An account's import leaves out an app on a port accounts can't take.
	req.Scope = e.Account(t)
	plan, err = archive.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 0 || len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0].Reason, "8096") {
		t.Errorf("an account's import: %+v", plan)
	}
}

func TestArchivedStacksNameOnlyTheirOwnImages(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	archive := &appArchive{m: moduleOf(t, e)}
	for _, c := range []struct{ compose, image string }{
		{"services:\n  app:\n    image: ghcr.io/example/app:1\n", "ghcr.io/example/app:1"},
		// A file that doesn't parse names no image rather than a made-up one,
		// nor does a stack that builds it.
		{"services: [", ""},
		{"services:\n  app:\n    build: ./app\n", ""},
	} {
		obj := &store.Object[StackSpec, StackStatus]{ID: store.NewID(StackKind.Info().Prefix), Spec: StackSpec{Name: "kept", Compose: c.compose}}
		out, err := archive.exportStack(ctx, obj, "/srv/racksail/archive")
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Items) != 1 || out.Items[0].App.Image != c.image {
			t.Errorf("%q: items %+v", c.compose, out.Items)
		}
		if err := out.Validate(obj.ID); err != nil {
			t.Errorf("%q: an archive can't hold it: %v", c.compose, err)
		}
		if c.image != "" {
			continue
		}
		// Without the stack's own settings there is nothing to run.
		plan, err := archive.Import(ctx, e.Store, capabilities.ArchiveImport{
			Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: capabilities.ProductRacksail}, Items: out.Items,
		})
		if err != nil || len(plan.Changes) != 0 || len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0].Reason, "image") {
			t.Errorf("%q: importing it without its settings: %+v, %v", c.compose, plan, err)
		}
	}
}

// Engines take variables a shell can't set and values of several lines, and
// publish one port on two addresses, so an archive holds apps that do.
func TestArchivesHoldWhatEnginesTake(t *testing.T) {
	e := newEnv(t, newFakes())
	ctx := context.Background()
	archive := &appArchive{m: moduleOf(t, e)}
	env := map[string]string{"discovery.type": "single-node", "MOTD": "Hello,\nyou"}
	obj := &store.Object[AppSpec, AppStatus]{ID: store.NewID(AppKind.Info().Prefix), Spec: AppSpec{
		Name: "search", Image: "docker.io/library/nginx:1.27", Env: env, Ports: []AppPort{
			{Address: "192.0.2.1", Host: 9200, Container: 9200, Protocol: "tcp"}, {Address: "192.0.2.2", Host: 9200, Container: 9200, Protocol: "tcp"},
			{Host: 9200, Container: 9200, Protocol: "udp"},
		},
	}}
	out, err := archive.exportApp(ctx, e.Store, obj, "/srv/racksail/archive")
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Validate(obj.ID); err != nil {
		t.Errorf("an archive can't hold it: %v", err)
	}
	if app := out.Items[0].App; !maps.Equal(app.Env, env) || len(app.Ports) != 2 {
		t.Errorf("the archive has it as %+v", app)
	}
}

func TestMigratedAppsAreImported(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	archive := &appArchive{m: moduleOf(t, e)}
	plex := capabilities.ArchiveItem{Type: capabilities.ItemApp, Key: "app:plex", Title: "Plex", Data: []capabilities.ItemData{
		{Name: "config", Type: capabilities.ContentAppData, Format: capabilities.FormatTar},
	}, App: &capabilities.AppItem{
		Name: "Plex_Media.Server", Image: "plexinc/pms-docker:latest", Network: "bridge", WebPort: 32400,
		Ports:   []capabilities.AppPort{{Host: 32400, Container: 32400}, {Host: 1900, Container: 1900, Protocol: "udp"}},
		Volumes: []capabilities.AppVolume{{Data: "config", Path: "/config"}, {Share: "share:media", Path: "/media", ReadOnly: true}},
		Env:     map[string]string{"TZ": "Europe/Amsterdam"},
	}}
	pihole := capabilities.ArchiveItem{Type: capabilities.ItemApp, Key: "app:pihole", Title: "Pi-hole", App: &capabilities.AppItem{
		Name: "pihole", Image: "pihole/pihole:2024.07.0", Network: "host",
	}}
	req := capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: "unraid"}, Items: []capabilities.ArchiveItem{plex, pihole},
		Data: []capabilities.ImportData{{Item: "app:plex", Name: "config", Type: capabilities.ContentAppData, Path: "/mnt/disk1/appdata/plex", Unpacked: true, InPlace: true}},
	}
	// Without its share, an app that mounts one is left out.
	plan, err := archive.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Skipped) != 1 || plan.Skipped[0].Key != "app:plex" || !strings.Contains(plan.Skipped[0].Reason, "share:media") {
		t.Errorf("skipped %+v", plan.Skipped)
	}
	share := store.NewID("shr")
	req.IDs = map[string]store.ID{"share:media": share}
	plan, err = archive.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 2 || len(plan.Skipped) != 0 {
		t.Fatalf("changes %+v, skipped %+v", plan.Changes, plan.Skipped)
	}
	var made, host AppSpec
	if err := json.Unmarshal(plan.Changes[0].Spec, &made); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(plan.Changes[1].Spec, &host); err != nil {
		t.Fatal(err)
	}
	if made.Name != "plex-media-server" || made.Image != "plexinc/pms-docker:latest" || made.Env["TZ"] != "Europe/Amsterdam" || !strings.Contains(made.Source, "unraid") {
		t.Errorf("the app is made as %+v", made)
	}
	if len(made.Ports) != 2 || made.Ports[1].Protocol != "udp" || made.Web == nil || made.Web.Port != 32400 {
		t.Errorf("ports %+v, web %+v", made.Ports, made.Web)
	}
	// Data on disks that became the server's stays where it is, and the
	// share is the imported one.
	if !slices.ContainsFunc(made.Volumes, func(v AppVolume) bool {
		return v.Type == VolumeHost && v.Source == "/mnt/disk1/appdata/plex" && v.Path == "/config"
	}) || !slices.ContainsFunc(made.Volumes, func(v AppVolume) bool { return v.Type == VolumeShare && v.Share == share && v.ReadOnly }) {
		t.Errorf("volumes %+v", made.Volumes)
	}
	if len(plan.Steps) != 0 {
		t.Errorf("data taken in place is moved: %+v", plan.Steps)
	}
	if host.Network.Mode != NetworkHost || !slices.Contains(host.AcceptRisks, RiskHostNetwork) {
		t.Errorf("an app on the server's network is made as %+v", host)
	}
}

// A stack writes the secrets and configs it has the values of into its
// directory from the panel's own secrets whenever it is applied: neither
// its archive nor its backups carry them, though a volume's data by the
// same name travels.
func TestStacksKeepTheirSecretsOutOfArchives(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	b := e.Machine.Backend()
	id := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "pg", Compose: "services:\n  db:\n    image: postgres:17\n    volumes: [data:/var/lib/postgresql/data]\n" +
			"    secrets: [db]\nvolumes:\n  data: {}\nsecrets:\n  db:\n    environment: DB_PASSWORD\n",
		SecretEnvNames: []string{"DB_PASSWORD"},
	}, map[string]string{"secretEnv": "DB_PASSWORD=hunter2"})
	st, err := StackKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	secret := path.Join(st.Spec.DataDir, generatedDir, "secrets", "db")
	if data, err := b.Files.ReadFile(ctx, secret, 0); err != nil || string(data) != "hunter2" {
		t.Fatalf("the stack's secret: %q, %v", data, err)
	}
	kept := path.Join(st.Spec.DataDir, "volumes", "data", generatedDir)
	if err := b.Files.Mkdir(ctx, kept, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, path.Join(kept, "PG_VERSION"), []byte("17"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}

	res, err := e.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	archive := &appArchive{m: moduleOf(t, e)}
	out, err := archive.Export(ctx, e.Store, res, "/srv/racksail/archive")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range out.Steps {
		raw, err := json.Marshal(s.Input)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Agent.Call(ctx, s.Op, raw, agent.CallOptions{}); err != nil {
			t.Fatalf("%s: %v", s.Title, err)
		}
	}
	if len(out.Contents) != 1 {
		t.Fatalf("contents %+v", out.Contents)
	}
	unpack := agent.ExtractArchiveInput{Root: "/srv/racksail", Archive: path.Join("archive", out.Contents[0].Path), Dest: "unpacked", Format: system.FormatTarZst}
	if _, err := agent.ExtractArchive.Call(ctx, e.Agent, unpack, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Files.Stat(ctx, path.Join("/srv/racksail/unpacked", generatedDir)); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the archive carries the stack's written secrets: %v", err)
	}
	if data, err := b.Files.ReadFile(ctx, path.Join("/srv/racksail/unpacked/volumes/data", generatedDir, "PG_VERSION"), 0); err != nil || string(data) != "17" {
		t.Errorf("the volume's own data: %q, %v", data, err)
	}

	for _, bk := range moduleOf(t, e).Backups() {
		if bk.Kind == StackKind.Name() && !slices.Equal(bk.Exclude, []string{generatedDir}) {
			t.Errorf("a stack's backups leave out %v", bk.Exclude)
		}
	}
}
