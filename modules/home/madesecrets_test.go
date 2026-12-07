package home

import (
	"context"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The secrets home.sso makes for clients go once the clients are gone for
// longer than undo could bring them back: a client that never came, as
// for a change that was only previewed, or one deleted with its owner.
// A client that is there keeps its secret.
func TestMadeClientSecretsGoWithTheirClients(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	te.Services.Config.Panel.Hostname = "panel.example.com"
	sso := &singleSignOn{m: te.m}
	owner := capabilities.Owner{ID: store.NewID("tapp"), Kind: "containers.app", Scope: store.ServerScope()}
	req := capabilities.SignOnRequest{Owner: owner, Name: "Wiki", RedirectURIs: []string{"https://wiki.example.com/oauth"}}
	previewed, err := sso.Ensure(ctx, te.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	made, err := sso.Ensure(ctx, te.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if previewed.Secret == made.Secret {
		t.Fatalf("both plans name the secret %s", made.Secret)
	}
	if err := capabilitiesContribute(t, te, made.Changes); err != nil {
		t.Fatal(err)
	}
	kept := func(ref string) bool {
		t.Helper()
		_, err := te.Services.Secrets.Get(ctx, secrets.Ref(ref))
		if err != nil && !secrets.ErrNotFound.Is(err) {
			t.Fatal(err)
		}
		return err == nil
	}
	sweep := func(at time.Time) {
		t.Helper()
		if err := te.m.keepMadeSecrets(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	sweep(now)
	sweep(now.Add(madeSecretsKeptFor - time.Hour))
	if !kept(previewed.Secret) || !kept(made.Secret) {
		t.Fatal("a secret went while a change set could still use it")
	}
	sweep(now.Add(madeSecretsKeptFor + time.Hour))
	if kept(previewed.Secret) {
		t.Error("the secret of a client that never came is still kept")
	}
	if !kept(made.Secret) {
		t.Fatal("the secret of a client that is there went")
	}
	// The client goes with its owner, and its secret after undo can't
	// bring it back.
	release, err := sso.Release(ctx, te.Store, owner.ID)
	if err != nil || len(release) != 1 || release[0].Op != changeset.OpDelete {
		t.Fatalf("releasing: %+v, %v", release, err)
	}
	if err := capabilitiesContribute(t, te, release); err != nil {
		t.Fatal(err)
	}
	// The times are the clock's, as the module's own sweep, which runs
	// while it is on, reads it.
	gone := time.Now().UTC()
	sweep(gone)
	sweep(gone.Add(madeSecretsKeptFor - time.Hour))
	if !kept(made.Secret) {
		t.Fatal("the secret of a deleted client went while undo could bring it back")
	}
	// The module's daily sweep is what removes it.
	te.m.runTask(ctx, "sweep", gone.Add(madeSecretsKeptFor+time.Hour))
	if kept(made.Secret) {
		t.Error("the secret of a client deleted for good is still kept")
	}
	if list, err := te.m.madeSecrets(ctx); err != nil || len(list) != 0 {
		t.Errorf("the list still has %v: %v", list, err)
	}
}
