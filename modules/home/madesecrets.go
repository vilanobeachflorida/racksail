package home

import (
	"context"
	"encoding/json"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// madeSecretsName names the module's list of the secrets it made for the
// clients of other modules' apps, by client, with when each client was
// first found gone. home.sso makes a client's secret while the change that
// makes the client is planned, before the client exists, so a change that
// was only previewed, or planned again when it was applied, leaves a
// secret no client has; the list lets those go, as it does the secrets of
// clients deleted for good.
const madeSecretsName = "made-client-secrets"

// madeSecretsKeptFor is how long the secret of a client that is gone is
// kept: longer than change sets are, so undoing the change that deleted
// the client brings it back with its secret.
const madeSecretsKeptFor = 31 * 24 * time.Hour

// madeSecrets reads the list of the secrets the module made for clients.
func (m *Module) madeSecrets(ctx context.Context) (map[store.ID]time.Time, error) {
	out := map[store.ID]time.Time{}
	v, err := m.keptSecret(ctx, madeSecretsName)
	if err != nil || v == "" {
		return out, err
	}
	return out, json.Unmarshal([]byte(v), &out)
}

func (m *Module) saveMadeSecrets(ctx context.Context, made map[store.ID]time.Time) error {
	raw, err := json.Marshal(made)
	if err != nil {
		return err
	}
	return m.putSecret(ctx, madeSecretsName, raw)
}

// noteMadeSecret adds a client to the list, before its secret is made.
func (m *Module) noteMadeSecret(ctx context.Context, client store.ID) error {
	m.madeMu.Lock()
	defer m.madeMu.Unlock()
	made, err := m.madeSecrets(ctx)
	if err != nil {
		return err
	}
	if _, ok := made[client]; ok {
		return nil
	}
	made[client] = time.Time{}
	return m.saveMadeSecrets(ctx, made)
}

// keepMadeSecrets removes the secrets of clients gone for longer than
// change sets are kept, past which no undo can bring them back.
func (m *Module) keepMadeSecrets(ctx context.Context, now time.Time) error {
	svc := m.services()
	if svc == nil || svc.Secrets == nil {
		return nil
	}
	m.madeMu.Lock()
	defer m.madeMu.Unlock()
	made, err := m.madeSecrets(ctx)
	if err != nil {
		return err
	}
	changed := false
	for id, gone := range made {
		_, err := svc.Store.Get(ctx, id)
		switch {
		case err == nil:
			if !gone.IsZero() {
				made[id], changed = time.Time{}, true
			}
		case !store.ErrNotFound.Is(err):
			return err
		case gone.IsZero():
			made[id], changed = now, true
		case now.Sub(gone) > madeSecretsKeptFor:
			if err := svc.Secrets.Delete(ctx, secrets.NewRef(id, clientSecretName)); err != nil && !secrets.ErrNotFound.Is(err) {
				return err
			}
			delete(made, id)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return m.saveMadeSecrets(ctx, made)
}
