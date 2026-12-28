package containers

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// stateOf is how a container of the server's Docker Engine is.
func stateOf(e *modulestest.Env, name string) string {
	c, ok := e.Machine.ContainerState(docker, name)
	if !ok {
		return "not there"
	}
	return c.State
}

// backupOf is how a kind of the module is backed up and restored.
func backupOf(t *testing.T, e *modulestest.Env, kind string) modules.Backup {
	t.Helper()
	list := moduleOf(t, e).Backups()
	i := slices.IndexFunc(list, func(b modules.Backup) bool { return b.Kind == kind })
	if i < 0 {
		t.Fatalf("%s isn't backed up", kind)
	}
	return list[i]
}

// control runs what stops or starts a resource around a restore, and returns
// the containers it did that to, in order.
func control(t *testing.T, e *modulestest.Env, id store.ID, steps func(context.Context, *store.Resource) ([]agent.Step, error)) []string {
	t.Helper()
	ctx := context.Background()
	r, err := e.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	list, err := steps(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, list, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range list {
		out = append(out, s.Input.(ControlInput).Name)
	}
	return out
}

// An app made for data that a restore is still to put back is made, and
// doesn't start on empty folders, where it would set itself up anew. It
// starts once the restore is over.
func TestAnAppWaitsForItsData(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := auth.WithActor(context.Background(), e.Admin)
	id := store.NewID(AppKind.Info().Prefix)
	f.restores.Await(id)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: AppKind.Name(), ID: id, Scope: store.ServerScope(), Spec: spec(t, AppSpec{
			Name: "wiki", Image: "nginx:1.27", Volumes: []AppVolume{{Name: "data", Path: "/data"}}, Web: &AppWeb{Port: 80},
			HealthCheck: &AppHealthCheck{Shell: "curl -f http://localhost/"},
		}),
	}}})
	// checks counts what says that it is down when it doesn't answer.
	checks := func() int {
		t.Helper()
		targets, err := (&monitoringTargets{moduleOf(t, e)}).Targets(ctx, e.Store)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(targets, func(m capabilities.MonitoringTarget) bool { return m.Resource == id })
		if i < 0 {
			t.Fatal("the app isn't watched at all")
		}
		return len(targets[i].Checks)
	}
	if n := checks(); n != 0 {
		t.Errorf("%d checks say the app that waits is down", n)
	}
	if got := stateOf(e, "wiki"); got == "running" || got == "not there" {
		t.Fatalf("the app that waits for its data is %s", got)
	}
	st := appStatus(t, e, id)
	if st.Phase != store.PhasePending || st.Code != ErrAwaitsData.Code || !strings.Contains(st.Message, "wiki") || st.Image.Digest == "" {
		t.Errorf("its status = %+v", st)
	}
	// Nobody starts it by hand either.
	restart := changeset.Change{Op: changeset.OpAction, Kind: AppKind.Name(), ID: id, Action: "restart"}
	if err := refusal(t, e, restart); !has(err, ErrAwaitsData) {
		t.Errorf("starting it again was refused with %v", err)
	}
	// Turning the module off and on again doesn't.
	e.TurnOff(t, "containers")
	e.TurnOn(t, "containers")
	if got := stateOf(e, "wiki"); got == "running" {
		t.Error("turning the module on started the app that waits for its data")
	}
	f.restores.Await()
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if st := appStatus(t, e, id); stateOf(e, "wiki") != "running" || st.Phase != store.PhaseReady || st.Code != "" {
		t.Errorf("once its data is back it is %s, its status %+v", stateOf(e, "wiki"), st)
	}
	if n := checks(); n != 1 {
		t.Errorf("once its data is back it has %d checks", n)
	}
}

// An app that runs goes on until the restore stops it, and nothing starts it
// again before the restore is over, nor says that it crashed.
func TestAnAppStopsForARestore(t *testing.T) {
	l := newLoopEnv(t)
	f := l.fakes
	ctx := context.Background()
	id := create(t, l.Env, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "wiki", Image: "nginx:1.27", Volumes: []AppVolume{{Name: "data", Path: "/data"}},
	}, nil)
	l.watch(t)
	f.restores.Await(id)
	if err := l.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if st := appStatus(t, l.Env, id); stateOf(l.Env, "wiki") != "running" || st.Phase != store.PhaseReady {
		t.Fatalf("while its data is brought back the app is %s, its status %+v", stateOf(l.Env, "wiki"), st)
	}
	b := backupOf(t, l.Env, AppKind.Name())
	control(t, l.Env, id, b.Stop)
	l.watch(t)
	if err := l.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if st := appStatus(t, l.Env, id); stateOf(l.Env, "wiki") != "exited" || st.Phase != store.PhasePending || st.Code != ErrAwaitsData.Code {
		t.Errorf("while its data is put in place the app is %s, its status %+v", stateOf(l.Env, "wiki"), st)
	}
	// Changed settings make its container anew, which waits as well.
	app, err := AppKind.Get(ctx, l.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	next := app.Spec
	next.Env = map[string]string{"TITLE": "Ours"}
	l.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: id, Spec: spec(t, next)}}})
	if got := stateOf(l.Env, "wiki"); got == "running" || got == "not there" {
		t.Errorf("made anew while it waits, the app is %s", got)
	}
	control(t, l.Env, id, b.Start)
	f.restores.Await()
	if err := l.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	l.watch(t)
	if st := appStatus(t, l.Env, id); stateOf(l.Env, "wiki") != "running" || st.Phase != store.PhaseReady {
		t.Errorf("after the restore the app is %s, its status %+v", stateOf(l.Env, "wiki"), st)
	}
	if evs := eventsOf(t, l.Env, EventAppCrashed.Name); len(evs) != 0 {
		t.Errorf("the restore's stop counts as a crash: %+v", evs)
	}
	// One that really crashes does.
	if !l.Machine.CrashContainer(docker, "wiki", 1) {
		t.Fatal("the app doesn't run")
	}
	l.watch(t)
	if evs := eventsOf(t, l.Env, EventAppCrashed.Name); len(evs) != 1 {
		t.Errorf("a crash after the restore = %+v", evs)
	}
	// What a person stopped isn't started for a restore.
	action(t, l.Env, AppKind.Name(), id, "stop", nil)
	if got := append(control(t, l.Env, id, b.Stop), control(t, l.Env, id, b.Start)...); len(got) != 0 {
		t.Errorf("a restore stops and starts %v, which a person stopped", got)
	}
}

// Rolling an app back together with its data works when the version before
// can't run on the data the new one made of it: the app is made from the
// image before, and starts once its data is as it was.
func TestRollingBackWaitsForTheDataBefore(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := auth.WithActor(context.Background(), e.Admin)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "wiki", Image: "nginx:1.27", Volumes: []AppVolume{{Name: "data", Path: "/data"}},
	}, nil)
	first := appStatus(t, e, id).Image.Digest
	if _, err := e.Machine.PublishImage("nginx:1.27"); err != nil {
		t.Fatal(err)
	}
	if _, err := moduleOf(t, e).workloadUpdates(ctx, e.Services, AppKind.Name(), id, true); err != nil {
		t.Fatal(err)
	}
	action(t, e, AppKind.Name(), id, "apply_update", nil)
	e.Machine.CrashLoop(docker, "wiki", 1, "the database is from a newer version")
	// The restore is in the change set with the app, which finds it there.
	f.restores.Await(id)
	action(t, e, AppKind.Name(), id, "roll_back", RollbackInput{RestoreData: true})
	if got := f.snapshots.Restored(); len(got) != 1 {
		t.Fatalf("rolling back put back %v", got)
	}
	st := appStatus(t, e, id)
	if st.Image.Digest != first || st.Phase != store.PhasePending || stateOf(e, "wiki") == "running" {
		t.Errorf("until its data is back the app is %s, its status %+v", stateOf(e, "wiki"), st)
	}
	e.Machine.FixCrash(docker, "wiki")
	f.restores.Await()
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if st := appStatus(t, e, id); stateOf(e, "wiki") != "running" || st.Phase != store.PhaseReady || st.Image.Digest != first {
		t.Errorf("with its data back the app is %s, its status %+v", stateOf(e, "wiki"), st)
	}
}

// A stack's services stop before those they depend on and start after them,
// and none of them starts while the stack waits for its data.
func TestAStackStopsForARestore(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := auth.WithActor(context.Background(), e.Admin)
	id := store.NewID(StackKind.Info().Prefix)
	f.restores.Await(id)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: StackKind.Name(), ID: id, Scope: store.ServerScope(), Spec: spec(t, StackSpec{Name: "shop", Compose: `
services:
  web:
    image: nginx:1.27
    depends_on: [api]
  api:
    image: nginx:1.27
    depends_on: [db]
  db:
    image: postgres:17
    volumes: ["db:/var/lib/postgresql/data"]
volumes:
  db:
`}),
	}}})
	services := []string{"shop-db", "shop-api", "shop-web"}
	stack := func() StackStatus {
		t.Helper()
		s, err := StackKind.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		return s.Status
	}
	for _, name := range services {
		if got := stateOf(e, name); got == "running" || got == "not there" {
			t.Errorf("while the stack waits for its data, %s is %s", name, got)
		}
	}
	if st := stack(); st.Phase != store.PhasePending || st.Code != ErrAwaitsData.Code {
		t.Errorf("its status = %+v", st.Status)
	}
	if err := refusal(t, e, changeset.Change{Op: changeset.OpAction, Kind: StackKind.Name(), ID: id, Action: "restart"}); !has(err, ErrAwaitsData) {
		t.Errorf("starting it again was refused with %v", err)
	}
	f.restores.Await()
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if st := stack(); st.Phase != store.PhaseReady || stateOf(e, "shop-db") != "running" {
		t.Fatalf("once its data is back, its database is %s and its status %+v", stateOf(e, "shop-db"), st.Status)
	}
	b := backupOf(t, e, StackKind.Name())
	stopped := control(t, e, id, b.Stop)
	for _, name := range services {
		if got := stateOf(e, name); got != "exited" {
			t.Errorf("stopped for a restore, %s is %s", name, got)
		}
	}
	started := control(t, e, id, b.Start)
	if !slices.Equal(started, services) || !slices.Equal(stopped, []string{"shop-web", "shop-api", "shop-db"}) {
		t.Errorf("the services stopped as %v and started as %v", stopped, started)
	}
}

// What an app or a stack has files open in is its own data, what isn't
// backed up of it included, and the server's folders it writes to. Those it
// can't write to it only reads.
func TestWhatContainersHaveOpen(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	for _, dir := range []string{"/mnt", "/mnt/racksail", "/mnt/racksail/tank", "/mnt/racksail/tank/films", "/mnt/racksail/tank/downloads"} {
		if err := e.Machine.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	app := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "media", Image: "jellyfin/jellyfin:10.10", Volumes: []AppVolume{
		{Name: "config", Path: "/config"}, {Name: "cache", Path: "/cache", Exclude: true}, {Type: VolumeTmpfs, Path: "/tmp"},
		{Type: VolumeHost, Source: "/mnt/racksail/tank/films", Path: "/films", ReadOnly: true},
		{Type: VolumeHost, Source: "/mnt/racksail/tank/downloads", Path: "/downloads"},
	}}, nil)
	stack := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{Name: "fetch", Compose: `
services:
  fetcher:
    image: nginx:1.27
    volumes: ["state:/state", "/mnt/racksail/tank/films:/films:ro", "/mnt/racksail/tank/downloads:/downloads:ro"]
  sorter:
    image: nginx:1.27
    volumes: ["/mnt/racksail/tank/downloads:/downloads", "./rules:/rules"]
volumes:
  state:
`}, nil)
	for id, tc := range map[store.ID]struct {
		kind        string
		uses, reads []string
	}{
		app: {AppKind.Name(), []string{"/srv/racksail/apps/media/config", "/srv/racksail/apps/media/cache", "/mnt/racksail/tank/downloads"},
			[]string{"/mnt/racksail/tank/films"}},
		stack: {StackKind.Name(), []string{"/srv/racksail/apps/fetch", "/mnt/racksail/tank/downloads"}, []string{"/mnt/racksail/tank/films"}},
	} {
		r, err := e.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		b := backupOf(t, e, tc.kind)
		if got, err := b.Uses(ctx, r); err != nil || !slices.Equal(got, tc.uses) {
			t.Errorf("%s has files open in %v, %v; want %v", tc.kind, got, err, tc.uses)
		}
		if got, err := b.Reads(ctx, r); err != nil || !slices.Equal(got, tc.reads) {
			t.Errorf("%s only reads %v, %v; want %v", tc.kind, got, err, tc.reads)
		}
	}
}

// Stopping a container that can't be running is no failure, so a restore
// goes on. One whose engine should run and doesn't answer may go on without
// it, so it isn't taken for stopped.
func TestStoppingWhatDoesntRun(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	stop := func(in ControlInput) (agent.Result, error) {
		in.Verb = "stop"
		return ControlContainer.Call(ctx, e.Agent, in, agent.CallOptions{})
	}
	podman := system.EngineRef{Runtime: system.RuntimePodman}
	if res, err := stop(ControlInput{Engine: podman, Name: "wiki"}); err != nil || res.Changed {
		t.Errorf("stopping a container of an engine that isn't installed = %+v, %v", res, err)
	}
	if res, err := stop(ControlInput{Engine: system.EngineRef{Runtime: system.RuntimePodman, User: "gone"}, Name: "wiki"}); err != nil || res.Changed {
		t.Errorf("stopping a container of an account that isn't there = %+v, %v", res, err)
	}
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "wiki", Image: "nginx:1.27"}, nil)
	if res, err := stop(ControlInput{Engine: docker, Name: "other"}); err != nil || res.Changed {
		t.Errorf("stopping a container that isn't there = %+v, %v", res, err)
	}
	if _, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: docker, Name: "other", Verb: "start"}, agent.CallOptions{}); err == nil {
		t.Error("a container that isn't there was started")
	}
	for _, unit := range []string{"docker.socket", "docker.service"} {
		if err := e.Machine.Backend().Units.Stop(ctx, unit); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := stop(ControlInput{Engine: docker, Name: "wiki"}); !ErrEngineStopped.Is(err) {
		t.Errorf("stopping a container of an engine that doesn't answer = %v", err)
	}
	// An account's containers stop with its engine.
	own := system.EngineRef{Runtime: system.RuntimePodman, User: "acme"}
	if err := e.Machine.Backend().Users.CreateUser(ctx, system.User{Name: "acme", UID: 20001, Home: system.AccountDir("acme"), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	if res, err := stop(ControlInput{Engine: own, Name: "blog"}); err != nil || res.Changed {
		t.Errorf("stopping a container of an account's engine that is stopped = %+v, %v", res, err)
	}
}
