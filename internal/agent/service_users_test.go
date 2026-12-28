package agent

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A server that takes another's place makes the users of its services with the
// numbers they had there, whatever it made or its packages did before, so the
// files that name them by number are still theirs.
func TestServiceUsersKeepTheirNumbers(t *testing.T) {
	ctx := context.Background()
	old, client := newLocal(t)
	users := old.Backend().Users
	ensure := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if _, err := EnsureUser.Call(ctx, client, EnsureUserInput{Name: name, System: true, Locked: true, Home: "/nonexistent"}, CallOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := EnsureGroup.Call(ctx, client, EnsureGroupInput{Name: "racksail-shares", System: true}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	ensure("racksail-share-gone", "racksail-share-anna", "racksail-share-ben", "racksail-mail")
	if err := users.DeleteUser(ctx, "racksail-share-gone"); err != nil {
		t.Fatal(err)
	}
	if err := users.CreateUser(ctx, system.User{Name: "shop", UID: system.AccountUIDMin, Home: system.AccountDir("shop")}); err != nil {
		t.Fatal(err)
	}
	had, err := ListServiceUsers.Call(ctx, client, Empty{}, CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(had.Users)); !slices.Equal(got, []string{"racksail-mail", "racksail-share-anna", "racksail-share-ben"}) {
		t.Errorf("the users of its services are %q", got)
	}
	if got := slices.Sorted(maps.Keys(had.Groups)); !slices.Equal(got, []string{"racksail-mail", "racksail-share-anna", "racksail-share-ben", "racksail-shares"}) {
		t.Errorf("the groups of its services are %q", got)
	}
	for name, id := range had.Users {
		if id > system.ServiceIDMax {
			t.Errorf("%s has the number %d, which another server's packages may take", name, id)
		}
	}

	// numbers are those on a machine, of the names there are.
	numbers := func(m *sim.Machine) ServiceUsers {
		t.Helper()
		got, err := ListServiceUsers.Call(ctx, NewLocal(m.Backend(), nil), Empty{}, CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	same := func(a, b ServiceUsers) bool { return maps.Equal(a.Users, b.Users) && maps.Equal(a.Groups, b.Groups) }
	fresh := sim.New(sim.Options{Hostname: "another"})
	for range 2 {
		others, err := MakeServiceUsers(ctx, fresh.Backend().Users, had)
		if err != nil || len(others) > 0 || !same(numbers(fresh), had) {
			t.Fatalf("on a new server they are %+v, without %q: %v", numbers(fresh), others, err)
		}
	}
	// The modules find them there, and go on from them.
	if _, err := EnsureUser.Call(ctx, NewLocal(fresh.Backend(), nil), EnsureUserInput{
		Name: "racksail-share-anna", System: true, Locked: true, Home: "/nonexistent", Groups: []string{"racksail-shares"}, Comment: "Anna",
	}, CallOptions{}); err != nil {
		t.Error(err)
	}

	// Where some are taken, those get others, which are nobody else's.
	taken := sim.New(sim.Options{Hostname: "taken"})
	b := taken.Backend().Users
	for name, id := range map[string]int{"racksail-dav": had.Users["racksail-share-ben"], "racksail-mail": 500} {
		if err := b.CreateUser(ctx, system.User{Name: name, UID: id, Home: "/nonexistent", System: true}); err != nil {
			t.Fatal(err)
		}
	}
	others, err := MakeServiceUsers(ctx, b, had)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"the group racksail-mail", "the group racksail-share-ben", "racksail-mail", "racksail-share-ben"}; !slices.Equal(others, want) {
		t.Errorf("%q have other numbers, not %q", others, want)
	}
	got := numbers(taken)
	if got.Users["racksail-share-anna"] != had.Users["racksail-share-anna"] || got.Groups["racksail-shares"] != had.Groups["racksail-shares"] || got.Users["racksail-mail"] != 500 {
		t.Errorf("those that weren't taken are %+v", got)
	}
	ben, err := b.LookupUser(ctx, "racksail-share-ben")
	if err != nil || ben.UID == had.Users["racksail-share-ben"] || ben.UID == had.Users["racksail-mail"] || ben.UID == had.Users["racksail-share-anna"] {
		t.Errorf("the one whose number was taken is %+v, %v", ben, err)
	}

	// Nothing else is made of what a backup says.
	odd := ServiceUsers{Users: map[string]int{"racksail": 640, "racksail-edge": 641, "postgres": 642, "racksail-x": 0, "racksail-y": 1000}, Groups: map[string]int{"docker": 643, "racksail-z": 5}}
	before := numbers(fresh)
	if others, err := MakeServiceUsers(ctx, fresh.Backend().Users, odd); err != nil || len(others) > 0 || !same(numbers(fresh), before) {
		t.Errorf("a backup had %+v made: %q, %v", numbers(fresh), others, err)
	}
}
