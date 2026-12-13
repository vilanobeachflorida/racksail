package backups

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The key ceremony makes the backup key and shows it once: the person
// keeps it somewhere safe, away from the server, and types it back, and
// only then does the panel keep it. Replacing it is the same ceremony;
// the destinations then move to the new key, and the old one stops
// opening them. The panel keeps the keys it replaced, for a destination
// that was away and for the secrets in older backups and archives.

// KeyState is the backup key as people may see it, never the key itself.
type KeyState struct {
	// Exists says the key ceremony made the key.
	Exists      bool      `json:"exists" doc:"Whether the key ceremony made the backup key"`
	ID          store.ID  `json:"id,omitempty" doc:"The key's resource"`
	Fingerprint string    `json:"fingerprint,omitempty" doc:"What tells the key apart without showing it" example:"7f3a-91c2"`
	Recipient   string    `json:"recipient,omitempty" doc:"The age recipient made from the key, which archives' secrets can be encrypted to"`
	Confirmed   time.Time `json:"confirmed,omitzero" doc:"When the person shown the key confirmed they saved it"`
	AgeDays     int       `json:"ageDays,omitempty" doc:"How old the key is, in days"`
	// RotationDue says the key is older than the settings keep one.
	RotationDue bool `json:"rotationDue,omitempty" doc:"Whether the key is older than the module's settings keep one, so a new one is suggested"`
	// Replacing says destinations are still moving from a key it
	// replaced.
	Replacing    bool       `json:"replacing,omitempty" doc:"Whether destinations are still moving from a key it replaced"`
	Destinations []store.ID `json:"destinations,omitempty" doc:"The destinations whose repositories open with the key"`
	Pending      []store.ID `json:"pending,omitempty" doc:"The destinations still opening with a key it replaced"`
	// PendingKeys says which replaced key each pending destination still
	// opens with, which its saved copy is kept for until it moved.
	PendingKeys map[store.ID]string `json:"pendingKeys,omitempty" doc:"The fingerprint of the replaced key each pending destination's repository still opens with, by destination; one whose repository isn't made yet has none"`
}

// keyState describes the backup key.
func (m *Module) keyState(ctx context.Context, svc *modules.Services) (KeyState, error) {
	keys, _, err := Key.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil || len(keys) == 0 || keys[0].Deleted() {
		return KeyState{}, err
	}
	k := keys[0]
	now := m.clock()
	st := KeyState{
		Exists: true, ID: k.ID, Fingerprint: k.Spec.Fingerprint, Recipient: k.Spec.Recipient, Confirmed: k.Spec.Confirmed,
		AgeDays: int(now.Sub(k.Spec.Confirmed).Hours() / 24), RotationDue: keyRotationDays(k.Spec.Confirmed, now, m.settingsOf(ctx)) >= 0,
		Destinations: k.Status.Destinations, Pending: k.Status.Pending, Replacing: len(k.Status.Pending) > 0,
	}
	for _, id := range k.Status.Pending {
		d, err := Destination.Get(ctx, svc.Store, id)
		if err != nil || d.Deleted() || d.Status.Key == "" || d.Status.Key == k.Spec.Fingerprint {
			continue
		}
		if st.PendingKeys == nil {
			st.PendingKeys = map[store.ID]string{}
		}
		st.PendingKeys[id] = d.Status.Key
	}
	return st, nil
}

// KeyStateOutput is the backup key's state.
type KeyStateOutput struct {
	Body KeyState
}

// Ceremony is a key shown once, waiting to be typed back.
type Ceremony struct {
	// Ceremony names it for the confirmation.
	Ceremony string `json:"ceremony" doc:"The ceremony, which the confirmation names"`
	// Key is the new backup key, shown this once.
	Key         string    `json:"key" doc:"The new backup key, shown this once: write it down or keep it in a password manager, away from this server" example:"7G2K-QW9D-..."`
	Fingerprint string    `json:"fingerprint" doc:"What tells the new key apart without showing it"`
	Expires     time.Time `json:"expires" doc:"When the ceremony ends if the key isn't typed back"`
	// Replaces is the fingerprint of the key the new one replaces.
	Replaces string `json:"replaces,omitempty" doc:"The fingerprint of the key the new one replaces, when there is one"`
}

// CeremonyOutput is a key shown once.
type CeremonyOutput struct {
	Body Ceremony
}

type confirmInput struct {
	Ceremony string `path:"ceremony" doc:"The ceremony, as beginning it answered"`
	api.ChangeParams
	Body struct {
		// Key is the key as the person saved it.
		Key string `json:"key" minLength:"1" maxLength:"200" doc:"The key, typed or pasted as it was saved; dashes, spaces and case don't matter"`
	}
}

func (m *Module) registerKey(a huma.API, svc *modules.Services) {
	keyRead := auth.KindPermission(Key.Name(), "read")
	op := huma.Operation{
		OperationID: "getBackupsKeyState", Method: http.MethodGet, Path: api.Prefix + "/backups/key", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Show the backup key's state",
		Description: "Says whether the key ceremony made the backup key, its fingerprint, how old it is and whether a new one is suggested, and which " +
			"destinations open with it. The key itself is never shown again.",
	}
	api.Describe(&op, api.Info{Kind: Key.Name(), Operation: "state", Permission: string(keyRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*KeyStateOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, keyRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		st, err := m.keyState(ctx, svc)
		if err != nil {
			return nil, err
		}
		return &KeyStateOutput{Body: st}, nil
	})

	op = huma.Operation{
		OperationID: "beginBackupsKeyCeremony", Method: http.MethodPost, Path: api.Prefix + "/backups/key/ceremony", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Make a new backup key and show it once",
		Description: "Makes a new backup key and shows it this once, to the person who asked. Nothing is kept until they type it back with " +
			"confirmBackupsKeyCeremony within half an hour: keep it somewhere safe away from this server, since restoring a server whose panel " +
			"is gone needs it. When there is a key already, the new one replaces it once confirmed.",
	}
	api.Describe(&op, api.Info{Kind: Key.Name(), Operation: "ceremony", Permission: string(PermKey), Risk: store.RiskHigh, StepUp: true, Session: true})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*CeremonyOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermKey, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		id, cer, err := m.ceremonies.begin(actor.String(), m.clock())
		if err != nil {
			return nil, err
		}
		out := &CeremonyOutput{Body: Ceremony{Ceremony: id, Key: cer.Key, Fingerprint: keyFingerprint(cer.Key), Expires: cer.Expires}}
		if st, err := m.keyState(ctx, svc); err == nil && st.Exists {
			out.Body.Replaces = st.Fingerprint
		}
		publish(ctx, svc, events.Event{Type: EventKeyShown, Severity: events.SeverityNotice, Kind: Key.Name(), Scope: store.ServerScope(), Actor: actor,
			Message: "A new backup key was shown in the key ceremony; it is kept once it is typed back."}, KeyEvent{Fingerprint: out.Body.Fingerprint})
		return out, nil
	})

	op = huma.Operation{
		OperationID: "confirmBackupsKeyCeremony", Method: http.MethodPost, Path: api.Prefix + "/backups/key/ceremony/{ceremony}/confirm", Tags: []string{apiTag},
		Security: api.Protected,
		Summary:  "Keep the backup key once it is typed back",
		Description: "Takes the key shown by beginBackupsKeyCeremony as the person saved it and, when it is the key shown, keeps it as the backup key: " +
			"the first one, or the one that replaces the key before, which the destinations then move to. A dry run checks what was typed and " +
			"shows the change without ending the ceremony.",
		Responses: api.ChangeSetResponses(a, "The change that keeps the key, applied"),
	}
	api.Describe(&op, api.Info{Kind: Key.Name(), Operation: "confirm", Permission: string(PermKey), Risk: store.RiskHigh, DryRun: true, StepUp: true, Session: true})
	huma.Register(a, op, func(ctx context.Context, in *confirmInput) (*api.ChangeSetOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermKey, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			var key string
			var err error
			if in.DryRun {
				key, err = m.ceremonies.check(in.Ceremony, actor.String(), in.Body.Key, m.clock())
			} else {
				key, err = m.ceremonies.take(in.Ceremony, actor.String(), in.Body.Key, m.clock())
			}
			if err != nil {
				return changeset.Request{}, err
			}
			return m.keyRequest(ctx, svc, key)
		})
	})
}

// keyRequest is the change that keeps a key the ceremony confirmed: the
// first key, or the one that replaces the key before, which becomes the
// previous key, with every key replaced before it kept as well.
func (m *Module) keyRequest(ctx context.Context, svc *modules.Services, key string) (changeset.Request, error) {
	recipient, err := keyRecipient(key)
	if err != nil {
		return changeset.Request{}, err
	}
	spec := KeySpec{Fingerprint: keyFingerprint(key), Recipient: recipient, Confirmed: m.clock()}
	secretValues := map[string]string{"key": key}
	keys, _, err := Key.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil {
		return changeset.Request{}, err
	}
	if len(keys) == 0 || keys[0].Deleted() {
		raw, err := json.Marshal(spec)
		if err != nil {
			return changeset.Request{}, err
		}
		return changeset.Request{Title: "Keep the backup key " + spec.Fingerprint, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Key.Name(), ID: store.NewID(Key.Info().Prefix), Scope: store.ServerScope(), Spec: raw, Secrets: secretValues,
		}}}, nil
	}
	old := keys[0]
	spec.Previous, spec.Older = old.Spec.Key, old.Spec.retired()
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Request{}, err
	}
	return changeset.Request{Title: "Replace the backup key " + old.Spec.Fingerprint + " with " + spec.Fingerprint, Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Key.Name(), ID: old.ID, Revision: old.Revision, Spec: raw, Secrets: secretValues,
	}}}, nil
}
