package containers

import (
	"context"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// failing is an engine whose only container runs and fails its check.
type failing struct {
	system.Containers
	said string
}

func (f failing) InspectContainer(context.Context, system.EngineRef, string) (system.ContainerInfo, error) {
	return system.ContainerInfo{Name: "browser", State: "running", Health: "unhealthy", HealthOutput: f.said}, nil
}

func (f failing) Logs(context.Context, system.EngineRef, string, system.LogOptions) ([]system.LogLine, error) {
	return []system.LogLine{{Text: "no bus"}, {Text: "listening"}}, nil
}

// An app that starts and fails its health check isn't installed, and the
// error has what the check printed: a check that runs a program the image
// doesn't have shows nowhere else.
func TestAFailingHealthCheckSaysWhy(t *testing.T) {
	for said, want := range map[string]string{
		"/bin/sh: 1:\ncurl: not found": "the container browser runs but its health check fails (/bin/sh: 1: curl: not found): no bus / listening",
		"":                             "the container browser runs but its health check fails: no bus / listening",
	} {
		_, err := waitFor(context.Background(), failing{said: said}, docker, "browser", true, 5, 0)
		if err == nil || err.Error() != want {
			t.Errorf("a check that printed %q: %v, want %s", said, err, want)
		}
	}
}

// An app whose container fails its health check after it was applied is
// degraded until the check passes again, so what reads its phase, as an
// installation's resource check does, sees that it doesn't work; the watch
// has it reconciled again as soon as the check starts or stops failing,
// rather than at the next resync.
func TestAFailingHealthCheckDegradesTheApp(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "media", Image: "jellyfin/jellyfin:10.10", HealthCheck: &AppHealthCheck{Shell: "curl -f http://localhost:8096/health"},
	}, nil)
	status := func() *AppStatus {
		t.Helper()
		app, err := AppKind.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		return &app.Status
	}
	if st := status(); st.Phase != store.PhaseReady || st.Container == nil || st.Container.Health != "healthy" {
		t.Fatalf("the app starts %s with %+v", st.Phase, st.Container)
	}
	// The queue runs as in the panel, without a resync in the test once its
	// first pass is over.
	run, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(run, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	until := func(what string, ok func(st *AppStatus) bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			st := status()
			if ok(st) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the app is %s (%q, %s) with %+v", what, st.Phase, st.Message, st.Code, st.Container)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for s := e.Runner.Stats(); s.Resyncs == 0 || s.Queued > 0 || s.Running > 0; s = e.Runner.Stats() {
		if time.Now().After(deadline) {
			t.Fatalf("the reconcile queue is still busy: %+v", s)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := m.watch(ctx); err != nil {
		t.Fatal(err)
	}
	if !e.Machine.FailHealthCheck(docker, "media") {
		t.Fatal("the app runs without a health check")
	}
	if st := status(); st.Phase != store.PhaseReady {
		t.Fatalf("the app is %s before anything looked at it", st.Phase)
	}
	if err := m.watch(ctx); err != nil {
		t.Fatal(err)
	}
	until("once the check fails", func(st *AppStatus) bool {
		return st.Phase == store.PhaseDegraded && st.Code == ErrUnhealthy.Code && st.Message == "The health check of media fails." &&
			st.Container != nil && st.Container.Health == "unhealthy"
	})
	// The engine starts the container again, and its check passes.
	containers := e.Machine.Backend().Containers
	if err := containers.StopContainer(ctx, docker, "media", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := containers.StartContainer(ctx, docker, "media"); err != nil {
		t.Fatal(err)
	}
	if err := m.watch(ctx); err != nil {
		t.Fatal(err)
	}
	until("once the check passes again", func(st *AppStatus) bool {
		return st.Phase == store.PhaseReady && st.Code == "" && st.Message == "" && st.Container != nil && st.Container.Health == "healthy"
	})
}

// A stack is degraded while a container of one of its services fails its
// health check, and ready again when it passes; a stopped stack runs no
// container to check.
func TestAFailingHealthCheckDegradesTheStack(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	id := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name:    "pair",
		Compose: "services:\n  db:\n    image: redis:7\n    healthcheck:\n      test: [CMD, redis-cli, ping]\n      interval: 10s\n  web:\n    image: nginx:1.27\n",
	}, nil)
	reconciled := func() *StackStatus {
		t.Helper()
		if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		s, err := StackKind.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		return &s.Status
	}
	if st := reconciled(); st.Phase != store.PhaseReady || len(st.Services) != 2 {
		t.Fatalf("the stack starts %s with %+v", st.Phase, st.Services)
	}
	if !e.Machine.FailHealthCheck(docker, "pair-db") {
		t.Fatal("the db service runs without a health check")
	}
	if st := reconciled(); st.Phase != store.PhaseDegraded || st.Code != ErrUnhealthy.Code || st.Message != "The health check of pair-db fails." {
		t.Errorf("with a failing check the stack is %s: %q (%s)", st.Phase, st.Message, st.Code)
	}
	containers := e.Machine.Backend().Containers
	if err := containers.StopContainer(ctx, docker, "pair-db", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := containers.StartContainer(ctx, docker, "pair-db"); err != nil {
		t.Fatal(err)
	}
	if st := reconciled(); st.Phase != store.PhaseReady || st.Code != "" || st.Message != "" {
		t.Errorf("once the check passes the stack is %s: %q (%s)", st.Phase, st.Message, st.Code)
	}
	if !e.Machine.FailHealthCheck(docker, "pair-db") {
		t.Fatal("the db service runs without a health check")
	}
	action(t, e, StackKind.Name(), id, "stop", nil)
	if st := reconciled(); st.Phase != store.PhaseReady {
		t.Errorf("the stopped stack is %s: %q", st.Phase, st.Message)
	}
}
