package containers

import (
	"context"
	"slices"
	"testing"
	"time"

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
