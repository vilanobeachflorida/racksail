package containers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestWindowOpened(t *testing.T) {
	at := func(day int, hh, mm int) time.Time { return time.Date(2026, 10, day, hh, mm, 0, 0, time.UTC) }
	for _, c := range []struct {
		window string
		now    time.Time
		open   bool
		opened time.Time
	}{
		{"03:00-05:00", at(19, 2, 59), false, time.Time{}},
		{"03:00-05:00", at(19, 3, 0), true, at(19, 3, 0)},
		{"03:00-05:00", at(19, 4, 59), true, at(19, 3, 0)},
		{"03:00-05:00", at(19, 5, 0), false, time.Time{}},
		// A window past midnight opened the evening before.
		{"22:30-01:15", at(19, 23, 0), true, at(19, 22, 30)},
		{"22:30-01:15", at(20, 0, 40), true, at(19, 22, 30)},
		{"22:30-01:15", at(20, 1, 15), false, time.Time{}},
		{"22:30-01:15", at(19, 12, 0), false, time.Time{}},
		{"03:00-03:00", at(19, 3, 0), false, time.Time{}},
		{"3-5", at(19, 4, 0), false, time.Time{}},
		{"", at(19, 4, 0), false, time.Time{}},
	} {
		opened, open := windowOpened(c.window, c.now)
		if open != c.open || !opened.Equal(c.opened) {
			t.Errorf("%q at %s: %v %s, want %v %s", c.window, c.now.Format("15:04"), open, opened, c.open, c.opened)
		}
	}
}

func TestScheduleOfChecks(t *testing.T) {
	start := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	s := &schedule{started: start}
	settings := EngineSpec{UpdateCheckHours: 12}
	if s.checkDue(settings, start.Add(time.Minute)) {
		t.Error("a check was due as the panel started")
	}
	if !s.checkDue(settings, start.Add(firstCheckIn)) {
		t.Error("the first check wasn't due")
	}
	s.checked = start.Add(firstCheckIn)
	if s.checkDue(settings, s.checked.Add(11*time.Hour)) || !s.checkDue(settings, s.checked.Add(12*time.Hour)) {
		t.Error("checks don't follow the engine's settings")
	}
	// A change of the settings counts at once.
	if !s.checkDue(EngineSpec{UpdateCheckHours: 1}, s.checked.Add(time.Hour)) {
		t.Error("a shorter interval didn't count")
	}
	if s.checkDue(EngineSpec{UpdateCheckHours: 12, NoUpdateChecks: true}, s.checked.Add(48*time.Hour)) {
		t.Error("checks ran although they are off")
	}
}

// updatesOf lists the change sets that updated a resource.
func updatesOf(t *testing.T, pipe changeset.Pipeline, id store.ID) int {
	t.Helper()
	list, _, err := pipe.List(context.Background(), changeset.ListQuery{Resource: id, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, cs := range list {
		for _, ch := range cs.Changes {
			if ch.ID == id && ch.Action == "apply_update" {
				n++
			}
		}
	}
	return n
}

func TestAutomaticUpdatesInTheWindow(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "web", Image: "nginx:1.27", Updates: AppUpdates{Policy: UpdateAuto},
	}, nil)
	manual := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "docs", Image: "nginx:1.27", Updates: AppUpdates{Policy: UpdateNotify},
	}, nil)
	latest, err := e.Machine.PublishImage("nginx:1.27")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.checkAll(ctx, false); err != nil {
		t.Fatal(err)
	}
	settings := EngineSpec{UpdateWindow: "02:00-04:00"}
	pipe := e.Services.Pipeline
	outside := time.Date(2026, 10, 19, 14, 0, 0, 0, time.UTC)
	if err := m.autoUpdate(ctx, settings, outside); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if n := updatesOf(t, pipe, id); n != 0 {
		t.Fatalf("%d updates outside the window", n)
	}
	// In the window, the app is updated once, however often the loop looks
	// while its update runs.
	inside := time.Date(2026, 10, 20, 2, 30, 0, 0, time.UTC)
	for range 3 {
		if err := m.autoUpdate(ctx, settings, inside); err != nil {
			t.Fatal(err)
		}
	}
	e.Settle(t)
	if n := updatesOf(t, pipe, id); n != 1 {
		t.Fatalf("%d updates in the window", n)
	}
	app, _ := AppKind.Get(ctx, e.Store, id)
	if app.Status.Image.Digest != latest {
		t.Errorf("the app runs %s, not %s", app.Status.Image.Digest, latest)
	}
	if n := updatesOf(t, pipe, manual); n != 0 {
		t.Errorf("an app without automatic updates was updated %d times", n)
	}
	// Once it runs the newest image, there is nothing more to do.
	if err := m.autoUpdate(ctx, settings, inside.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if n := updatesOf(t, pipe, id); n != 1 {
		t.Errorf("%d updates once it was current", n)
	}
}

func TestTheLoopLooksAtTheWindowEveryRound(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "web", Image: "nginx:1.27", Updates: AppUpdates{Policy: UpdateAuto},
	}, nil)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: EngineKind.Name(), Scope: store.ServerScope(), Spec: spec(t, EngineSpec{UpdateWindow: "03:00-05:00"}),
	}}})
	if _, err := e.Machine.PublishImage("nginx:1.27"); err != nil {
		t.Fatal(err)
	}
	// The panel started in the afternoon; the first check finds the image.
	start := time.Date(2026, 10, 19, 15, 7, 0, 0, time.UTC)
	s := &schedule{started: start}
	m.tick(ctx, s, start.Add(firstCheckIn))
	if s.checked.IsZero() {
		t.Fatal("the first round didn't check")
	}
	e.Settle(t)
	if n := updatesOf(t, e.Services.Pipeline, id); n != 0 {
		t.Fatalf("%d updates in the afternoon", n)
	}
	// No check falls in the window, but the window is looked at anyway.
	m.tick(ctx, s, time.Date(2026, 10, 20, 3, 1, 0, 0, time.UTC))
	e.Settle(t)
	if n := updatesOf(t, e.Services.Pipeline, id); n != 1 {
		t.Fatalf("%d updates in the window", n)
	}
}

// Podman keeps a multi-arch image by its list's digest, which the registry
// answers for the tag, and by its platform's: either is the image an app
// runs, so neither looks like an update of the other. The platform's of
// nginx:1.26 sorts first, as the app's own digest.
func TestPodmansMultiArchImagesAreCurrent(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	server := store.ServerScope()
	create(t, e, EngineKind.Name(), server, EngineSpec{Runtime: system.RuntimePodman, UpdateWindow: "00:00-23:59"}, nil)
	id := create(t, e, AppKind.Name(), server, AppSpec{Name: "web", Image: "nginx:1.26", Updates: AppUpdates{Policy: UpdateAuto}}, nil)
	app, err := AppKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	list, err := e.Machine.RegistryDigest("nginx:1.26")
	if err != nil {
		t.Fatal(err)
	}
	if len(app.Status.Image.Digests) != 2 || !slices.Contains(app.Status.Image.Digests, list) || app.Status.Image.Digest == list {
		t.Fatalf("the image is %s, known by %v, the registry's list by %s", app.Status.Image.Digest, app.Status.Image.Digests, list)
	}
	m := moduleOf(t, e)
	svc, err := m.serviceSet()
	if err != nil {
		t.Fatal(err)
	}
	check, err := m.checkApp(ctx, svc, app)
	if err != nil || check.Available {
		t.Fatalf("the image the app runs is its own update: %+v, %v", check, err)
	}
	// Nothing is updated, and no snapshot taken, while it is current.
	if err := m.autoUpdate(ctx, EngineSpec{UpdateWindow: "00:00-23:59"}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if n := updatesOf(t, e.Services.Pipeline, id); n != 0 {
		t.Errorf("%d updates of a current app", n)
	}
	// A new version is one.
	if _, err := e.Machine.PublishImage("nginx:1.26"); err != nil {
		t.Fatal(err)
	}
	if check, err := m.checkApp(ctx, svc, app); err != nil || !check.Available {
		t.Errorf("a new version isn't an update: %+v, %v", check, err)
	}
}

// A check asked for by hand reaches the status of what it checked, which
// the app's and the stack's pages read, as soon as the reconcile queue
// gets to them, not at the next resync.
func TestACheckByHandReachesTheStatus(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := auth.WithActor(context.Background(), e.Admin)
	app := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	stack := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{Name: "pair", Compose: "services:\n  db:\n    image: redis:7\n  app:\n    image: nginx:1.27\n"}, nil)
	if _, err := e.Machine.PublishImage("nginx:1.27"); err != nil {
		t.Fatal(err)
	}
	// The queue runs as in the panel. Its first pass reconciles everything
	// before the check, and its resync doesn't come again in the test.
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
	queueIdle(t, e)
	statuses := func() (*store.Object[AppSpec, AppStatus], *store.Object[StackSpec, StackStatus]) {
		a, err := AppKind.Get(ctx, e.Store, app)
		if err != nil {
			t.Fatal(err)
		}
		st, err := StackKind.Get(ctx, e.Store, stack)
		if err != nil {
			t.Fatal(err)
		}
		return a, st
	}
	if a, st := statuses(); a.Status.Update.CheckedAt != nil || len(st.Status.Services) != 2 || st.Status.Services[0].Update.CheckedAt != nil {
		t.Fatalf("a check is in the status before any: %+v, %+v", a.Status.Update, st.Status.Services)
	}
	m := moduleOf(t, e)
	if got, err := m.workloadUpdates(ctx, e.Services, AppKind.Name(), app, true); err != nil || len(got) != 1 || !got[0].Available {
		t.Fatalf("the app's check %+v: %v", got, err)
	}
	if got, err := m.workloadUpdates(ctx, e.Services, StackKind.Name(), stack, true); err != nil || len(got) != 2 {
		t.Fatalf("the stack's checks %+v: %v", got, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		a, st := statuses()
		checked := a.Status.Update.CheckedAt != nil && a.Status.Update.Available && len(st.Status.Services) == 2
		for _, s := range st.Status.Services {
			checked = checked && s.Update.CheckedAt != nil && s.Update.Available == (s.Name == "app")
		}
		if checked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the app's status says %+v, the stack's services %+v", a.Status.Update, st.Status.Services)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// queueIdle waits until the reconcile queue made its first pass and has
// nothing left to do for a while.
func queueIdle(t *testing.T, e *modulestest.Env) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last int64 = -1
	quiet := 0
	for quiet < 5 {
		if time.Now().After(deadline) {
			t.Fatalf("the reconcile queue is still busy: %+v", e.Runner.Stats())
		}
		time.Sleep(20 * time.Millisecond)
		s := e.Runner.Stats()
		if s.Resyncs > 0 && s.Queued == 0 && s.Running == 0 && s.Reconciles == last {
			quiet++
		} else {
			quiet = 0
		}
		last = s.Reconciles
	}
}
