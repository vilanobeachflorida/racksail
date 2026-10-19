package identity

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What people change about how they and others sign in, outside the
// change pipeline, takes a dry run: every check runs, so what would be
// refused is refused the same way, and nothing changes, is sent or is
// recorded.
func TestDryRunsChangeNothing(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	ada := h.admin("ada")
	bob := h.user("bob", store.ServerScope(), auth.Grant{Role: auth.RoleReadOnly, Scope: store.ServerScope()})
	actor, _ := h.signIn("ada")
	_, otherSecret := h.signIn("ada")
	bobActor, bobSecret := h.signIn("bob")
	other := h.actor(otherSecret)
	mine, err := h.svc.CreateToken(ctx, actor, TokenInput{Name: "deploys"})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := h.svc.CreateToken(ctx, bobActor, TokenInput{Name: "backups"})
	if err != nil {
		t.Fatal(err)
	}
	// What else ada has, put in place once she is signed in, since second
	// steps would ask for themselves.
	now := h.clock.now()
	laptop, phone := store.NewID(PrefixPasskey), store.NewID(PrefixPasskey)
	for i, id := range []store.ID{laptop, phone} {
		if err := h.store.AddPasskey(ctx, &Passkey{ID: id, User: ada.ID, Name: []string{"laptop", "phone"}[i], CredentialID: string(id), Credential: json.RawMessage(`{}`), CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	device := store.NewID(PrefixDevice)
	if err := h.store.AddDevice(ctx, &Device{ID: device, User: ada.ID, Hash: "device", Name: "Firefox", CreatedAt: now, LastUsedAt: now, ExpiresAt: now.AddDate(0, 1, 0)}); err != nil {
		t.Fatal(err)
	}
	provider := store.NewID("idp")
	if err := h.store.LinkIdentity(ctx, &Link{User: ada.ID, Provider: provider, Subject: "ada", Username: "ada", LinkedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.EnableMFA(ctx, &MFAEnrollment{User: ada.ID, Method: "sms", EnabledAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetTOTP(ctx, ada.ID, true, 0); err != nil {
		t.Fatal(err)
	}
	audits, _, err := h.log.QueryAudit(ctx, events.Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	published := h.eventTypes()

	dry := WithDryRun(ctx, true)
	missing := store.NewID(PrefixDevice)
	check := func(what string, err error, refused *i18n.Def) {
		t.Helper()
		switch {
		case refused == nil && err != nil:
			t.Errorf("%s: %v", what, err)
		case refused != nil && !refused.Is(err):
			t.Errorf("%s = %v, want it refused as the real one would be", what, err)
		}
	}
	view, err := h.svc.RenamePasskey(dry, actor, laptop, "work")
	check("renaming a passkey", err, nil)
	if view.Name != "work" {
		t.Errorf("a dry run of a rename answers %+v", view)
	}
	check("removing a passkey", h.svc.RemovePasskey(dry, actor, laptop), nil)
	check("removing a passkey there isn't", h.svc.RemovePasskey(dry, actor, missing), store.ErrNotFound)
	check("unlinking an identity", h.svc.UnlinkMine(dry, actor, provider), nil)
	check("unlinking an identity that isn't linked", h.svc.UnlinkMine(dry, actor, store.NewID("idp")), store.ErrNotFound)
	check("turning off a second step", h.svc.DisableMFA(dry, actor, "sms"), nil)
	check("turning off a second step that is off", h.svc.DisableMFA(dry, actor, "email"), store.ErrNotFound)
	check("keeping preferences", h.svc.SetPreferences(dry, actor, json.RawMessage(`{"theme":"dark"}`)), nil)
	check("keeping preferences that aren't an object", h.svc.SetPreferences(dry, actor, json.RawMessage(`[]`)), i18n.ErrBadRequest)
	check("removing the authenticator app", h.svc.RemoveTOTP(dry, actor), nil)
	check("ending a session", h.svc.EndMySession(dry, actor, store.ID(other.SessionID)), nil)
	check("ending someone else's session", h.svc.EndMySession(dry, actor, store.ID(bobActor.SessionID)), store.ErrNotFound)
	if n, err := h.svc.EndOtherSessions(dry, actor); err != nil || n != 1 {
		t.Errorf("ending the other sessions = %d, %v", n, err)
	}
	check("forgetting a browser", h.svc.ForgetDevice(dry, actor, device), nil)
	check("forgetting a browser there isn't", h.svc.ForgetDevice(dry, actor, missing), store.ErrNotFound)
	check("forgetting every browser", h.svc.ForgetDevice(dry, actor, ""), nil)
	check("revoking a token", h.svc.RevokeMyToken(dry, actor, mine.ID), nil)
	check("revoking someone else's token as your own", h.svc.RevokeMyToken(dry, actor, theirs.ID), store.ErrNotFound)
	check("revoking a user's token", h.svc.RevokeUserToken(dry, actor, bob.ID, theirs.ID), nil)
	check("revoking a user's token as that user", h.svc.RevokeUserToken(dry, bobActor, ada.ID, mine.ID), i18n.ErrForbidden)
	check("setting a user's password", h.svc.SetUserPassword(dry, actor, bob.ID, PasswordSetting{Password: "a brand new passphrase"}), nil)
	check("setting a weak password", h.svc.SetUserPassword(dry, actor, bob.ID, PasswordSetting{Password: "bob"}), i18n.ErrInvalid)
	check("asking a user to choose a password", h.svc.SetUserPassword(dry, actor, bob.ID, PasswordSetting{MustChange: true}), nil)
	settings, _ := json.Marshal(notify.NtfySettings{Server: "https://ntfy.example.com", Topic: "alerts"})
	check("choosing where alerts go", h.svc.SetAlertChannel(dry, actor, AlertChannelInput{Type: "ntfy", Settings: settings}), nil)
	check("choosing a channel with bad settings", h.svc.SetAlertChannel(dry, actor, AlertChannelInput{Type: "ntfy", Settings: json.RawMessage(`{"topic":""}`)}), i18n.ErrInvalid)
	check("testing alerts that go nowhere", h.svc.TestAlert(dry, actor), store.ErrNotFound)

	// Everything is as it was. What was refused is in the audit log, as
	// every refusal is, and nothing else is.
	after, _, err := h.log.QueryAudit(ctx, events.Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range after[:len(after)-len(audits)] {
		if r.Outcome != events.OutcomeDenied {
			t.Errorf("a dry run was recorded: %s %s", r.Action, r.Summary)
		}
	}
	for typ, n := range h.eventTypes() {
		if n != published[typ] {
			t.Errorf("a dry run published %s", typ)
		}
	}
	keys, _ := h.store.Passkeys(ctx, ada.ID)
	if len(keys) != 2 || !hasPasskey(keys, laptop, "laptop") {
		t.Errorf("ada's passkeys = %+v", keys)
	}
	if links, _ := h.store.Links(ctx, ada.ID); len(links) != 1 {
		t.Errorf("ada's links = %+v", links)
	}
	if enrolled, _ := h.store.MFAMethods(ctx, ada.ID); len(enrolled) != 1 {
		t.Errorf("ada's second steps = %+v", enrolled)
	}
	if devices, _ := h.store.Devices(ctx, ada.ID); len(devices) != 1 {
		t.Errorf("ada's trusted browsers = %+v", devices)
	}
	u := h.get(ada.ID)
	if !u.TOTP || u.AlertChannel != "" || len(u.Preferences) != 0 {
		t.Errorf("ada's credentials changed: TOTP %v, alerts %q, preferences %s", u.TOTP, u.AlertChannel, u.Preferences)
	}
	if _, err := h.authenticate(otherSecret); err != nil {
		t.Errorf("ada's other session ended: %v", err)
	}
	if _, err := h.bearer(mine.Token, client.IP); err != nil {
		t.Errorf("ada's token stopped working: %v", err)
	}
	if _, err := h.bearer(theirs.Token, client.IP); err != nil {
		t.Errorf("bob's token stopped working: %v", err)
	}
	if _, err := h.authenticate(bobSecret); err != nil {
		t.Errorf("bob was signed out: %v", err)
	}
	if b := h.get(bob.ID); b.MustChangePassword {
		t.Error("bob must choose a new password")
	}
	h.mustSignIn("bob", password)
}

func hasPasskey(keys []*Passkey, id store.ID, name string) bool {
	for _, k := range keys {
		if k.ID == id {
			return k.Name == name
		}
	}
	return false
}
