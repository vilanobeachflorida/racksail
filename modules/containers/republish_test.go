package containers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestPublishesAgainWhatTheEdgeLost(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	app := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "jellyfin", Image: "jellyfin/jellyfin:10.10", SecretEnvNames: []string{"TOKEN"},
		Web: &AppWeb{Port: 8096, Publish: true, Access: AccessPublic, Host: "media.example.com"},
	}, map[string]string{"secretEnv": "TOKEN=kept"})
	stack := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "wiki", Compose: "services:\n  app:\n    image: ghcr.io/example/wiki:1\n",
		Web: []StackWeb{{Service: "app", Port: 3000, Publish: true, Access: AccessPanel}},
	}, nil)
	quiet := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "quiet", Image: "nginx:1.27", Web: &AppWeb{Port: 80},
	}, nil)
	// The panel's state comes back from a backup, which keeps no
	// publications.
	for _, id := range []store.ID{app, stack} {
		if _, err := f.edge.Unpublish(ctx, e.Store, id); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := m.republish(ctx, now); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	pubs, err := f.edge.Publications(ctx, e.Store, app)
	if err != nil || len(pubs) != 1 || pubs[0].Host != "media.example.com" {
		t.Fatalf("the app's publications: %+v, %v", pubs, err)
	}
	if pubs, _ := f.edge.Publications(ctx, e.Store, stack); len(pubs) != 1 || pubs[0].Access != "panel" {
		t.Fatalf("the stack's publications: %+v", pubs)
	}
	if pubs, _ := f.edge.Publications(ctx, e.Store, quiet); len(pubs) != 0 {
		t.Errorf("an interface nobody asked to publish was published: %+v", pubs)
	}
	got, err := AppKind.Get(ctx, e.Store, app)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status.Web == nil || got.Status.Web.URL != "https://media.example.com" || got.Status.Web.Note != "" {
		t.Errorf("the app's status: %+v", got.Status.Web)
	}
	// The app runs as it did, its secret variables kept.
	if c, _ := e.Machine.ContainerSpecOf(docker, "jellyfin"); !slices.Contains(c.Env, "TOKEN=kept") {
		t.Errorf("the app's variables: %v", c.Env)
	}
	// What is published is left alone.
	before := changesOf(t, e.Services.Pipeline, app)
	if err := m.republish(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if after := changesOf(t, e.Services.Pipeline, app); after != before {
		t.Errorf("%d more changes of what is published", after-before)
	}
}

// What an interface's pages load isn't below the path they start at, so the
// edge serves the whole of it, and the path is only where it is opened. One
// that was published at that path alone is published again.
func TestWebInterfacesArePublishedWhole(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	app := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "plex", Image: "plexinc/pms-docker:1.43",
		Web: &AppWeb{Port: 32400, Path: "/web", Publish: true, Access: AccessPublic, Host: "media.example.com"},
	}, nil)
	stack := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "wiki", Compose: "services:\n  app:\n    image: ghcr.io/example/wiki:1\n",
		Web: []StackWeb{{Service: "app", Port: 3000, Path: "/", Publish: true, Access: AccessPublic, Host: "wiki.example.com"}},
	}, nil)
	check := func(when string) {
		t.Helper()
		for id, host := range map[store.ID]string{app: "media.example.com", stack: "wiki.example.com"} {
			if pubs, err := f.edge.Publications(ctx, e.Store, id); err != nil || len(pubs) != 1 || pubs[0].Host != host || pubs[0].Path != "" {
				t.Errorf("%s, %s is published as %+v, %v", when, host, pubs, err)
			}
		}
		a, err := AppKind.Get(ctx, e.Store, app)
		if err != nil {
			t.Fatal(err)
		}
		s, err := StackKind.Get(ctx, e.Store, stack)
		if err != nil {
			t.Fatal(err)
		}
		if a.Status.Web == nil || a.Status.Web.URL != "https://media.example.com/web" || len(s.Status.Web) != 1 || s.Status.Web[0].URL != "https://wiki.example.com/" {
			t.Errorf("%s, they are opened at %+v and %+v", when, a.Status.Web, s.Status.Web)
		}
	}
	check("at first")
	pubs, err := f.edge.Publications(ctx, e.Store, app)
	if err != nil || len(pubs) != 1 {
		t.Fatalf("the app's publications: %+v, %v", pubs, err)
	}
	pubs[0].Path = "/web"
	if _, err := f.edge.Publish(ctx, e.Store, capabilities.PublishRequest{
		Owner: capabilities.Owner{ID: app, Kind: AppKind.Name(), Scope: store.ServerScope()}, Publications: pubs,
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.republish(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	check("published again")
}

// A server at home without a full name has no name to give an interface, so
// each gets a port of the server, says which, and keeps it while the
// interface and the app change, until it is given a host.
func TestInterfacesWithoutAName(t *testing.T) {
	f := newFakes()
	f.edge.Nameless = true
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	was := AppSpec{Name: "plex", Image: "plexinc/pms-docker:1.43", Web: &AppWeb{Port: 32400, Path: "/web", Publish: true, Access: AccessPublic}}
	app := create(t, e, AppKind.Name(), store.ServerScope(), was, nil)
	stack := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "wiki", Compose: "services:\n  app:\n    image: ghcr.io/example/wiki:1\n  admin:\n    image: ghcr.io/example/admin:1\n",
		Web: []StackWeb{{Service: "app", Port: 3000, Publish: true, Access: AccessPublic}, {Service: "admin", Port: 3001, Publish: true, Access: AccessPanel}},
	}, nil)
	web := func() WebState {
		t.Helper()
		a, err := AppKind.Get(ctx, e.Store, app)
		if err != nil || a.Status.Web == nil {
			t.Fatalf("the app's web interface: %+v, %v", a, err)
		}
		return *a.Status.Web
	}
	if ws := web(); ws.Port != 62000 || ws.Path != "/web" || ws.URL != "" || ws.Note != "" {
		t.Errorf("the app is at %+v", ws)
	}
	s, err := StackKind.Get(ctx, e.Store, stack)
	if err != nil || len(s.Status.Web) != 2 || s.Status.Web[0].Port != 62001 || s.Status.Web[1].Port != 62002 {
		t.Errorf("the stack's interfaces are at %+v, %v", s.Status.Web, err)
	}

	// Nothing is lost, so nothing is published again.
	before := changesOf(t, e.Services.Pipeline, app)
	if err := m.republish(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if after := changesOf(t, e.Services.Pipeline, app); after != before {
		t.Errorf("%d more changes of what is published", after-before)
	}
	was.Web.Access = AccessPanel
	e.MustApply(t, changeset.Request{Title: "Ask for the panel's sign-in", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: app, Spec: spec(t, was)}}})
	if ws := web(); ws.Port != 62000 {
		t.Errorf("after a change the app is at %+v", ws)
	}
	was.Web.Host = "media.example.com"
	e.MustApply(t, changeset.Request{Title: "Give it a name", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: app, Spec: spec(t, was)}}})
	if ws := web(); ws.Port != 0 || ws.Path != "" || ws.URL != "https://media.example.com/web" {
		t.Errorf("with a name the app is at %+v", ws)
	}
}

// changesOf counts the change sets that changed a resource.
func changesOf(t *testing.T, pipe changeset.Pipeline, id store.ID) int {
	t.Helper()
	list, _, err := pipe.List(context.Background(), changeset.ListQuery{Resource: id, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

func TestRepublishingWaitsAfterATry(t *testing.T) {
	r := newRepublishTries()
	id := store.NewID(AppKind.Info().Prefix)
	now := time.Now()
	if !r.try(id, 3, now) {
		t.Fatal("the first try isn't due")
	}
	if r.try(id, 3, now.Add(time.Minute)) {
		t.Error("the same settings were tried again at once")
	}
	if !r.try(id, 4, now.Add(2*time.Minute)) {
		t.Error("new settings weren't tried")
	}
	if !r.try(id, 4, now.Add(2*time.Minute+republishAgain)) {
		t.Error("the settings weren't tried again later")
	}
	r.forget(id)
	if !r.try(id, 4, now.Add(3*time.Minute+republishAgain)) {
		t.Error("a forgotten owner wasn't tried")
	}
}

func TestAMissingPublicationIsNoted(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	m := moduleOf(t, e)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "jellyfin", Image: "jellyfin/jellyfin:10.10", Web: &AppWeb{Port: 8096, Publish: true, Access: AccessPublic},
	}, nil)
	if _, err := f.edge.Unpublish(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	app, err := AppKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	ws := m.webState(ctx, id, app.Spec.Web, app.Spec.Network.Mode)
	if ws.URL != "" || ws.NoteCode != ErrNotPublished.Code || ws.Note == "" {
		t.Errorf("web state %+v", ws)
	}
}
