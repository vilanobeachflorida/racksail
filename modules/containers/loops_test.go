package containers

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// watchClock is the watch's clock in a test, which only moves when the
// test says.
type watchClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *watchClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *watchClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// loopEnv is a panel whose reconcile queue runs as it does in the panel,
// without a resync in the test once its first pass is over, and whose
// watch looks when the test says, a minute later each time.
type loopEnv struct {
	*modulestest.Env
	m     *Module
	clock *watchClock
}

func newLoopEnv(t *testing.T) *loopEnv {
	t.Helper()
	e := newEnv(t, newFakes())
	l := &loopEnv{Env: e, m: moduleOf(t, e), clock: &watchClock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}}
	// The module's own watch may be looking as it starts.
	l.m.health.mu.Lock()
	l.m.health.now = l.clock.now
	l.m.health.mu.Unlock()
	return l
}

// run starts the reconcile queue and waits for its first pass.
func (l *loopEnv) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.Runner.Run(ctx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	deadline := time.Now().Add(10 * time.Second)
	for s := l.Runner.Stats(); s.Resyncs == 0 || s.Queued > 0 || s.Running > 0; s = l.Runner.Stats() {
		if time.Now().After(deadline) {
			t.Fatalf("the reconcile queue is still busy: %+v", s)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// watch has the watch look a minute after it last did.
func (l *loopEnv) watch(t *testing.T) {
	t.Helper()
	l.clock.add(time.Minute)
	if err := l.m.watch(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// keepsStopping reports whether the watch finds a container keeps stopping.
func (l *loopEnv) keepsStopping(name string) bool {
	loop, _ := l.m.health.loop(docker, name)
	return loop != nil
}

// watchUntil has the watch look, a minute apart, until it finds whether a
// container keeps stopping, at most for the minutes given.
func (l *loopEnv) watchUntil(t *testing.T, name string, keeps bool, minutes int) {
	t.Helper()
	for range minutes {
		l.watch(t)
		if l.keepsStopping(name) == keeps {
			return
		}
	}
	t.Fatalf("after %d minutes the watch doesn't find whether %s keeps stopping is %v", minutes, name, keeps)
}

func appStatus(t *testing.T, e *modulestest.Env, id store.ID) *AppStatus {
	t.Helper()
	app, err := AppKind.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return &app.Status
}

// until waits for what the queue does in the background.
func until(t *testing.T, what string, ok func() bool, says func() string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %s", what, says())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// crashLoops are the crashed events that say a container keeps stopping.
func crashLoops(t *testing.T, e *modulestest.Env, typ string) int {
	t.Helper()
	n := 0
	for _, ev := range eventsOf(t, e, typ) {
		if strings.Contains(ev.Message, "keeps stopping") {
			n++
		}
	}
	return n
}

// An app whose container keeps stopping as it starts isn't installed: its
// engine answers that it runs each time it starts it again, and its health
// check never passes, so the install would otherwise wait for the check
// and then call it installed. It fails once the engine started it again a
// few times, with the end of what it wrote, which says why.
func TestAnAppThatNeverStaysUpIsntInstalled(t *testing.T) {
	e := newEnv(t, newFakes())
	e.Machine.CrashLoop(docker, "media", 1, "Error: the config file has no [server] section")
	cs, err := e.Submit(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
			Name: "media", Image: "jellyfin/jellyfin:10.10", HealthCheck: &AppHealthCheck{Shell: "curl -f http://localhost:8096/health"},
		}),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed {
		t.Fatalf("the install %s: %s", cs.State, cs.Error)
	}
	for _, want := range []string{"the container media keeps stopping: the engine started it again 3 times as it started", "Error: the config file has no [server] section"} {
		if !strings.Contains(cs.Error, want) {
			t.Errorf("the install failed with %q, without %q", cs.Error, want)
		}
	}
	// The app says so too, and once its program starts, it is ready.
	id := cs.Changes[0].ID
	if st := appStatus(t, e, id); st.Phase != store.PhaseFailed || !strings.Contains(st.Message, "keeps stopping") {
		t.Errorf("the app that never stayed up is %s (%q)", st.Phase, st.Message)
	}
	e.Machine.FixCrash(docker, "media")
	if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	if st := appStatus(t, e, id); st.Phase != store.PhaseReady || st.Container == nil || st.Container.Health != "healthy" {
		t.Errorf("the app once it starts is %s (%q) with %+v", st.Phase, st.Message, st.Container)
	}
}

// An app whose container keeps stopping after it was installed, as one
// without a health check is installed as soon as it runs, is degraded once
// the watch finds its engine started it again three times in fifteen
// minutes, with what it last wrote, which an installation's resource check
// and the screens read; it is told once. It stays so after the panel
// restarts, and until fifteen minutes pass without, once it stays up.
func TestAnAppThatKeepsStoppingIsDegraded(t *testing.T) {
	l := newLoopEnv(t)
	ctx := context.Background()
	id := create(t, l.Env, AppKind.Name(), store.ServerScope(), AppSpec{Name: "notes", Image: "ghcr.io/example/notes:1"}, nil)
	l.run(t)
	status := func() *AppStatus { return appStatus(t, l.Env, id) }
	says := func() string {
		st := status()
		return string(st.Phase) + " (" + st.Message + ")"
	}
	l.watch(t)
	l.Machine.CrashLoop(docker, "notes", 1, "Error: DATABASE_URL isn't set")
	l.watchUntil(t, "notes", true, 15)
	until(t, "once it keeps stopping", func() bool {
		st := status()
		return st.Phase == store.PhaseDegraded && st.Code == ErrRestartingSaid.Code && st.Params["container"] == "notes" &&
			st.Message == "The container notes keeps stopping, and the engine keeps starting it again. It last said: Starting ghcr.io/example/notes:1 / Error: DATABASE_URL isn't set"
	}, says)
	if n := crashLoops(t, l.Env, EventAppCrashed.Name); n != 1 {
		t.Errorf("%d events say the app keeps stopping", n)
	}
	// What was said once isn't said again, nor each crash.
	for range 3 {
		l.watch(t)
	}
	if n, all := crashLoops(t, l.Env, EventAppCrashed.Name), len(eventsOf(t, l.Env, EventAppCrashed.Name)); n != 1 || all != 1 {
		t.Errorf("events again: %d say it keeps stopping, of %d", n, all)
	}
	// After the panel restarts, its watch has yet to count anything: the
	// app stays degraded, and isn't told again.
	l.m.health.mu.Lock()
	l.m.health.seen = map[string]watched{}
	l.m.health.mu.Unlock()
	l.m.health.loopMu.Lock()
	l.m.health.loops, l.m.health.remadeKeys = map[string]*restartLoop{}, map[string]bool{}
	l.m.health.loopMu.Unlock()
	if err := l.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if st := status(); st.Phase != store.PhaseDegraded || st.Code != ErrRestartingSaid.Code {
		t.Errorf("after the panel restarted the app is %s", says())
	}
	for range 2 {
		l.watch(t)
	}
	if !l.keepsStopping("notes") || crashLoops(t, l.Env, EventAppCrashed.Name) != 1 {
		t.Errorf("after the panel restarted, the watch finds it keeps stopping: %v, told %d times", l.keepsStopping("notes"), crashLoops(t, l.Env, EventAppCrashed.Name))
	}
	// Once its program starts, the app stays up, and fifteen minutes on it
	// is ready again.
	l.Machine.FixCrash(docker, "notes")
	l.watchUntil(t, "notes", false, 20)
	until(t, "once it stays up", func() bool {
		st := status()
		return st.Phase == store.PhaseReady && st.Code == "" && st.Message == "" && st.Params == nil
	}, says)
	if c, ok := l.Machine.ContainerState(docker, "notes"); !ok || c.State != "running" {
		t.Errorf("the container once it stays up: %+v", c)
	}
}

// Fixing an app's settings, which makes its container again, makes it
// ready at once: what the watch counted was of the container before.
func TestFixingAnAppThatKeepsStoppingMakesItReady(t *testing.T) {
	l := newLoopEnv(t)
	id := create(t, l.Env, AppKind.Name(), store.ServerScope(), AppSpec{Name: "notes", Image: "ghcr.io/example/notes:1"}, nil)
	l.run(t)
	l.watch(t)
	l.Machine.CrashLoop(docker, "notes", 1, "Error: DATABASE_URL isn't set")
	l.watchUntil(t, "notes", true, 15)
	until(t, "once it keeps stopping", func() bool { return appStatus(t, l.Env, id).Phase == store.PhaseDegraded }, func() string {
		return string(appStatus(t, l.Env, id).Phase)
	})
	l.Machine.FixCrash(docker, "notes")
	app, err := AppKind.Get(context.Background(), l.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	next := app.Spec
	next.Env = map[string]string{"DATABASE_URL": "postgres://db/notes"}
	l.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: id, Spec: spec(t, next)}}})
	if st := appStatus(t, l.Env, id); st.Phase != store.PhaseReady || st.Code != "" {
		t.Errorf("the app made again with its fix is %s (%q)", st.Phase, st.Message)
	}
	// The watch counts its restarts from then on.
	for range 3 {
		l.watch(t)
	}
	if l.keepsStopping("notes") {
		t.Error("the watch finds the app made again keeps stopping")
	}
	if st := appStatus(t, l.Env, id); st.Phase != store.PhaseReady {
		t.Errorf("the app made again with its fix is %s (%q) once the watch looked", st.Phase, st.Message)
	}
}

// An app whose container crashed once, and its engine started again, isn't
// one that keeps stopping, however long it runs on.
func TestAnAppThatCrashedOnceIsntDegraded(t *testing.T) {
	l := newLoopEnv(t)
	ctx := context.Background()
	id := create(t, l.Env, AppKind.Name(), store.ServerScope(), AppSpec{Name: "notes", Image: "ghcr.io/example/notes:1"}, nil)
	l.run(t)
	l.watch(t)
	// It dies once, and the engine starts it again.
	l.Machine.CrashLoop(docker, "notes", 137, "Killed")
	if _, err := l.Machine.Backend().Containers.InspectContainer(ctx, docker, "notes"); err != nil {
		t.Fatal(err)
	}
	l.Machine.FixCrash(docker, "notes")
	for range 30 {
		l.watch(t)
		if l.keepsStopping("notes") {
			t.Fatal("the watch finds an app that crashed once keeps stopping")
		}
	}
	c, ok := l.Machine.ContainerState(docker, "notes")
	if !ok || c.State != "running" || c.RestartCount != 1 {
		t.Fatalf("the container that crashed once: %+v", c)
	}
	if err := l.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if st := appStatus(t, l.Env, id); st.Phase != store.PhaseReady || st.Code != "" {
		t.Errorf("the app that crashed once is %s (%q)", st.Phase, st.Message)
	}
	if n := crashLoops(t, l.Env, EventAppCrashed.Name); n != 0 {
		t.Errorf("%d events say the app that crashed once keeps stopping", n)
	}
}

// A stack is degraded while a container of one of its services keeps
// stopping, which its status names.
func TestAStackWhoseServiceKeepsStoppingIsDegraded(t *testing.T) {
	l := newLoopEnv(t)
	id := create(t, l.Env, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "pair", Compose: "services:\n  db:\n    image: redis:7\n  web:\n    image: nginx:1.27\n",
	}, nil)
	l.run(t)
	l.watch(t)
	l.Machine.CrashLoop(docker, "pair-web", 1, "nginx: [emerg] host not found in upstream")
	l.watchUntil(t, "pair-web", true, 15)
	status := func() *StackStatus {
		s, err := StackKind.Get(context.Background(), l.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		return &s.Status
	}
	until(t, "once its web service keeps stopping", func() bool {
		st := status()
		return st.Phase == store.PhaseDegraded && st.Code == ErrRestartingSaid.Code && st.Params["container"] == "pair-web" &&
			strings.Contains(st.Message, "nginx: [emerg] host not found in upstream")
	}, func() string { st := status(); return string(st.Phase) + " (" + st.Message + ")" })
	if n := crashLoops(t, l.Env, EventStackCrashed.Name); n != 1 {
		t.Errorf("%d events say the stack's service keeps stopping", n)
	}
}
