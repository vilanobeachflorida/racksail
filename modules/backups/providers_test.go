package backups

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// vaultTarget is a provider's destination: an S3 bucket it names, which
// opens with the secret the provider is given.
type vaultTarget struct{ settings map[string]any }

func (v vaultTarget) Repository(context.Context) (TargetRepository, error) {
	secret, _ := v.settings["secret"].(string)
	folder, _ := v.settings["folder"].(string)
	return TargetRepository{Location: "s3:https://s3.vault.example/backups/" + folder, Env: map[string]string{"AWS_ACCESS_KEY_ID": "vault", "AWS_SECRET_ACCESS_KEY": secret}}, nil
}

// An add-on's destinations are listed for people to choose from, and a
// destination of one reaches the repository it says, with its secret,
// which is kept apart from its settings.
func TestProviderDestinations(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	if err := te.Hooks.Registry.Register(hooks.Registration{Point: hooks.ProvideBackupTarget, Kind: hooks.Provide, Owner: "addon:vault", Provider: &hooks.Provider{
		Name: "vault", Title: "Vault", Description: "Keeps backups in the vault.", Settings: map[string]any{},
		Open: func(_ context.Context, raw json.RawMessage) (any, error) {
			var settings map[string]any
			err := json.Unmarshal(raw, &settings)
			return vaultTarget{settings: settings}, err
		},
	}}); err != nil {
		t.Fatal(err)
	}
	var out ProvidersOutput
	if code := call(t, http.MethodGet, te.apiServer(t, te.Admin).URL+"/api/v1/backups/providers", nil, &out.Body); code != http.StatusOK {
		t.Fatalf("listing the providers = %d", code)
	}
	if len(out.Body.Providers) != 1 || out.Body.Providers[0].Name != "vault" || out.Body.Providers[0].Owner != "addon:vault" || len(out.Body.Providers[0].Schema) == 0 {
		t.Fatalf("the providers = %+v", out.Body.Providers)
	}

	id := store.NewID(Destination.Info().Prefix)
	spec := DestinationSpec{Name: "vault", Type: TypeProvider, Provider: &ProviderSpec{Name: "vault", Settings: map[string]any{"folder": "web1"}}}
	te.MustApply(t, changeset.Request{Title: "Back up to the vault", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Destination.Name(), ID: id, Scope: store.ServerScope(), Spec: mustJSON(spec),
		Secrets: map[string]string{"provider.secret": "open sesame"},
	}}})
	d := statusOf(t, te, Destination, id, "the provider's repository made", func(st DestinationStatus) bool {
		return st.Phase == store.PhaseReady && st.Repository != ""
	})
	if d.Location != "provider:vault" {
		t.Errorf("the destination is at %q", d.Location)
	}
	got, err := Destination.Get(ctx, te.Store, id)
	if err != nil || got.Spec.Provider.Secret == "" || got.Spec.Provider.Secret == "open sesame" {
		t.Errorf("the provider's secret is kept as %q, %v", got.Spec.Provider.Secret, err)
	}

	spec.Provider.Settings = map[string]any{"secret": "in the open"}
	spec.Name = "open"
	_, err = te.Submit(t, changeset.Request{Title: "A secret in the settings", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Destination.Name(), Scope: store.ServerScope(), Spec: mustJSON(spec),
	}}})
	if f := i18n.From(err); f == nil || len(f.Fields) == 0 || f.Fields[0].Path != "spec.provider.settings" {
		t.Errorf("a secret in a provider's settings: %v", err)
	}
}
