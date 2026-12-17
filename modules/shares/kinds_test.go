package shares

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestKindsAreWellDefined(t *testing.T) {
	for _, err := range []error{Share.Err(), User.Err(), Group.Err()} {
		if err != nil {
			t.Error(err)
		}
	}
}

// invalidPaths returns the fields a validation error names.
func invalidPaths(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	var e *i18n.Error
	if !errors.As(err, &e) {
		t.Fatalf("%v isn't a validation error", err)
	}
	var paths []string
	for _, f := range e.Fields {
		paths = append(paths, f.Path)
	}
	return paths
}

func TestValidateShare(t *testing.T) {
	ctx := context.Background()
	obj := &store.Object[ShareSpec, ShareStatus]{Spec: ShareSpec{Name: "Media"}}
	if err := defaultShare(ctx, obj); err != nil {
		t.Fatal(err)
	}
	if !obj.Spec.Protocols.SMB || obj.Spec.Guest != GuestOff {
		t.Fatalf("defaults = %+v", obj.Spec)
	}
	if err := validateShare(ctx, obj, nil); err != nil {
		t.Fatalf("a defaulted share: %v", err)
	}
	obj.Spec.Access = []Grant{{User: store.NewID("site"), Access: AccessRead}}
	if got := invalidPaths(t, validateShare(ctx, obj, nil)); len(got) != 1 || got[0] != "spec.access[0].user" {
		t.Errorf("a site's ID as a user: %v", got)
	}
	old := &store.Object[ShareSpec, ShareStatus]{Spec: ShareSpec{Name: "Media", Protocols: Protocols{SMB: true}, Pool: store.NewID("pool")}}
	moved := &store.Object[ShareSpec, ShareStatus]{Spec: ShareSpec{Name: "Media", Protocols: Protocols{SMB: true}, Pool: store.NewID("pool")}}
	if got := invalidPaths(t, validateShare(ctx, moved, old)); len(got) != 1 || got[0] != "spec.pool" {
		t.Errorf("moving a share to another pool: %v", got)
	}
	opened := &store.Object[ShareSpec, ShareStatus]{Spec: old.Spec}
	opened.Spec.OpenFiles = true
	if got := invalidPaths(t, validateShare(ctx, opened, old)); len(got) != 1 || got[0] != "spec.openFiles" {
		t.Errorf("opening the files of a share that is there: %v", got)
	}
	opened.Scope = store.Scope{Level: store.ScopeAccount, ID: store.NewID("acct")}
	if got := invalidPaths(t, validateShare(ctx, opened, nil)); len(got) != 1 || got[0] != "spec.openFiles" {
		t.Errorf("an account's share open to everything on the server: %v", got)
	}
}

// A share whose settings name a field it doesn't have, as days for the
// recycle bin's keepDays, is refused, rather than made without the
// retention someone asked for.
func TestShareSettingsKeepNoMisspelledField(t *testing.T) {
	ctx := context.Background()
	for spec, path := range map[string]string{
		`{"name":"Media","recycleBin":{"enabled":true,"days":7}}`:        "spec.recycleBin.days",
		`{"name":"Media","snapshots":{"enabled":true,"every":"hourly"}}`: "spec.snapshots.every",
		`{"name":"Media","protocols":{"smb":true},"bogus":1}`:            "spec.bogus",
	} {
		r := &store.Resource{Meta: store.Meta{ID: store.NewID("share"), Kind: Share.Name(), Scope: store.ServerScope()}, Spec: json.RawMessage(spec)}
		if got := invalidPaths(t, Share.Default(ctx, r)); len(got) != 1 || got[0] != path {
			t.Errorf("%s: %v", spec, got)
		}
	}
	r := &store.Resource{Meta: store.Meta{ID: store.NewID("share"), Kind: Share.Name(), Scope: store.ServerScope()},
		Spec: json.RawMessage(`{"name":"Media","recycleBin":{"enabled":true,"keepDays":7}}`)}
	if err := Share.Default(ctx, r); err != nil {
		t.Errorf("the recycle bin's own fields: %v", err)
	}
}

func TestValidateUserAndGroup(t *testing.T) {
	ctx := context.Background()
	user := &store.Object[UserSpec, UserStatus]{Spec: UserSpec{Name: "alice"}}
	if got := invalidPaths(t, validateUser(ctx, user, nil)); len(got) != 1 || got[0] != "spec.password" {
		t.Errorf("a new user without a password: %v", got)
	}
	user.Spec.Password = "shuser_01k7000000000000000000000001/password"
	user.Spec.Groups = []store.ID{store.NewID("shuser")}
	if got := invalidPaths(t, validateUser(ctx, user, nil)); len(got) != 1 || got[0] != "spec.groups[0]" {
		t.Errorf("a user's ID as a group: %v", got)
	}
	renamed := &store.Object[UserSpec, UserStatus]{Spec: UserSpec{Name: "alicia", Password: user.Spec.Password}}
	if got := invalidPaths(t, validateUser(ctx, renamed, &store.Object[UserSpec, UserStatus]{Spec: UserSpec{Name: "alice"}})); len(got) != 1 || got[0] != "spec.name" {
		t.Errorf("renaming a user: %v", got)
	}
	group := &store.Object[GroupSpec, GroupStatus]{Spec: GroupSpec{Name: "family"}}
	if err := validateGroup(ctx, group, nil); err != nil {
		t.Errorf("a plain group: %v", err)
	}
	if got := invalidPaths(t, validateGroup(ctx, &store.Object[GroupSpec, GroupStatus]{Spec: GroupSpec{Name: "kin"}}, group)); len(got) != 1 || got[0] != "spec.name" {
		t.Errorf("renaming a group: %v", got)
	}
}
