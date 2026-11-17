package containers

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// accountOnServer makes an account with its user on the server, whose own
// rootless Podman runs the account's apps.
func accountOnServer(t *testing.T, e *modulestest.Env, uid int) store.Scope {
	t.Helper()
	ctx := context.Background()
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	slug := acct.Spec.Slug
	home := system.AccountDir(slug)
	b := e.Machine.Backend()
	if err := b.Users.CreateUser(ctx, system.User{Name: slug, UID: uid, Home: home, Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/srv/racksail", system.AccountsDir, home} {
		if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	return scope
}

// notInPlan checks that a change was refused for what the account's plan
// leaves out, at the field that asks for it, and says so naming the plan.
func notInPlan(t *testing.T, err error, path string) {
	t.Helper()
	if !has(err, capabilities.ErrNotInPlan) {
		t.Fatalf("refused for something else: %v", err)
	}
	fields := i18n.From(err).Fields
	if len(fields) != 1 || fields[0].Path != path || fields[0].Params["plan"] != "Basic" || fields[0].Params["feature"] != "containers" {
		t.Errorf("refused at %+v, want %s", fields, path)
	}
	if msg := fields[0].Message; msg != "The account's plan, Basic, doesn't include container images. Choose a plan that does, or leave it off." {
		t.Errorf("the refusal says %q", msg)
	}
}

// An account runs container images only on a hosting plan that includes
// them. Making an app or a stack, or starting one that was stopped, is
// refused on a plan without them; what runs from before keeps running and
// its settings change, until someone stops it.
func TestAccountsRunContainersOnlyOnPlansWithThem(t *testing.T) {
	f := newFakes()
	f.plans = capabilitiestest.NewPlans()
	e := newEnv(t, f)
	ctx := context.Background()
	scope := accountOnServer(t, e, 20001)
	acct := scope.ID
	basic := capabilities.AccountPlan{ID: "plan_basic", Name: "Basic", Isolation: capabilities.IsolationSandbox}
	pro := capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Features: []string{capabilities.FeatureContainers}}
	notes := AppSpec{Name: "notes", Image: "ghcr.io/example/notes:2", Volumes: []AppVolume{{Name: "data", Path: "/data"}}}
	pad := StackSpec{Name: "pad", Compose: "services:\n  web:\n    image: nginx:1.27\n"}

	// On a plan without container images, neither an app nor a stack is
	// made, even one made stopped, since making it pulls its image.
	f.plans.Put(acct, basic)
	notInPlan(t, refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Spec: spec(t, notes)}), "spec.image")
	notInPlan(t, refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: scope, Spec: spec(t, pad)}), "spec.compose")
	stopped := notes
	stopped.Stopped = true
	notInPlan(t, refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Spec: spec(t, stopped)}), "spec.image")
	if !slices.Contains(f.plans.Requests, acct) {
		t.Errorf("the account's plan wasn't asked: %v", f.plans.Requests)
	}
	// The server's own apps are on no plan.
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)

	// On a plan with them, the account's app and stack run.
	f.plans.Put(acct, pro)
	app := create(t, e, AppKind.Name(), scope, notes, nil)
	stack := create(t, e, StackKind.Name(), scope, pad, nil)
	if a, _ := AppKind.Get(ctx, e.Store, app); a.Status.Phase != store.PhaseReady {
		t.Fatalf("the app on a plan with containers: %+v", a.Status)
	}
	action(t, e, AppKind.Name(), app, "stop", nil)

	// Once the account is on a plan without them, what runs keeps running
	// and its settings change, and so do those of what is stopped.
	f.plans.Put(acct, basic)
	st, err := StackKind.Get(ctx, e.Store, stack)
	if err != nil {
		t.Fatal(err)
	}
	described := st.Spec
	described.Description = "Shared notes"
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: StackKind.Name(), ID: stack, Spec: spec(t, described)}}})
	a, err := AppKind.Get(ctx, e.Store, app)
	if err != nil {
		t.Fatal(err)
	}
	quiet := a.Spec
	quiet.Env = map[string]string{"TZ": "UTC"}
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: app, Spec: spec(t, quiet)}}})
	if a, _ := AppKind.Get(ctx, e.Store, app); !a.Spec.Stopped || a.Spec.Env["TZ"] != "UTC" {
		t.Errorf("the stopped app's settings = %+v", a.Spec)
	}
	// What is stopped doesn't start again, by its action or its settings.
	notInPlan(t, refusal(t, e, changeset.Change{Op: changeset.OpAction, Kind: AppKind.Name(), ID: app, Action: "start"}), "spec.stopped")
	running := quiet
	running.Stopped = false
	notInPlan(t, refusal(t, e, changeset.Change{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: app, Spec: spec(t, running)}), "spec.stopped")
	action(t, e, StackKind.Name(), stack, "stop", nil)
	notInPlan(t, refusal(t, e, changeset.Change{Op: changeset.OpAction, Kind: StackKind.Name(), ID: stack, Action: "start"}), "spec.stopped")
	// Removing it needs nothing of the plan.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: StackKind.Name(), ID: stack}}})

	// An account without hosting, or a server without the hosting module,
	// holds nothing back.
	f.plans.Remove(acct)
	action(t, e, AppKind.Name(), app, "start", nil)
	action(t, e, AppKind.Name(), app, "stop", nil)
	f.plans.Put(acct, basic)
	e.SetAvailable(t, "hosting", false)
	action(t, e, AppKind.Name(), app, "start", nil)
	if a, _ := AppKind.Get(ctx, e.Store, app); a.Spec.Stopped || a.Status.Container == nil || a.Status.Container.State != "running" {
		t.Errorf("the app started without the hosting module: %+v %+v", a.Spec, a.Status.Container)
	}
}

func TestAppsWaitForTheirOwnHealthCheck(t *testing.T) {
	for _, c := range []struct {
		name  string
		check *AppHealthCheck
		want  int
	}{
		{"no check of its own", nil, 60},
		{"the image's check turned off", &AppHealthCheck{Disabled: true}, 60},
		// Four rounds of the defaults, 30 seconds apart and 10 each.
		{"the defaults", &AppHealthCheck{Shell: "true"}, 160},
		{"a slow starter", &AppHealthCheck{Shell: "true", IntervalSeconds: 30, TimeoutSeconds: 10, Retries: 10}, 440},
		{"a start period", &AppHealthCheck{Shell: "true", IntervalSeconds: 5, TimeoutSeconds: 1, Retries: 2, StartPeriodSeconds: 120}, 138},
		{"a quick check", &AppHealthCheck{Shell: "true", IntervalSeconds: 5, TimeoutSeconds: 2, Retries: 3}, 60},
		{"longer than a step waits", &AppHealthCheck{Shell: "true", IntervalSeconds: 120, TimeoutSeconds: 30, Retries: 10}, maxWaitSeconds},
	} {
		if got := appWait(c.check); got != c.want {
			t.Errorf("%s: applying waits %d seconds, not %d", c.name, got, c.want)
		}
	}
}
